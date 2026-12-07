package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"chatgpt-space-merge/internal/ejh"
	"chatgpt-space-merge/internal/gptpay"
	"chatgpt-space-merge/internal/model"
)

// Backups are outside operational account/card tables and never enter workers.
// Financial receipts keep their original IDs, dates and amounts independently.
func (s *Store) initializeProAccountBackups() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS pro_account_backups(
 id TEXT PRIMARY KEY,email TEXT NOT NULL COLLATE NOCASE,account_id TEXT NOT NULL,reason TEXT NOT NULL,
 backed_at TEXT NOT NULL,deleted_at TEXT NOT NULL DEFAULT '',credentials_available INTEGER NOT NULL,
 checksum TEXT NOT NULL,sealed TEXT NOT NULL);
 CREATE INDEX IF NOT EXISTS pro_backup_created ON pro_account_backups(backed_at DESC,id);
 CREATE INDEX IF NOT EXISTS pro_backup_email ON pro_account_backups(email);
 CREATE TABLE IF NOT EXISTS ejh_archived_cards(id TEXT PRIMARY KEY,order_no TEXT NOT NULL UNIQUE,card_key TEXT NOT NULL,sealed TEXT NOT NULL,archived_at TEXT NOT NULL);
 CREATE INDEX IF NOT EXISTS ejh_archived_key ON ejh_archived_cards(card_key);
 CREATE TABLE IF NOT EXISTS pro_finance_case_facts(order_id TEXT PRIMARY KEY,consumption_total REAL,consumption_state TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS pro_account_cleanup_runs(id TEXT PRIMARY KEY,version TEXT NOT NULL,result TEXT NOT NULL,created_at TEXT NOT NULL);`)
	return err
}

type ProAccountBackup struct {
	ID                   string `json:"id"`
	Email                string `json:"email"`
	AccountID            string `json:"account_id"`
	Reason               string `json:"reason"`
	BackedAt             string `json:"backed_at"`
	DeletedAt            string `json:"deleted_at"`
	CredentialsAvailable bool   `json:"credentials_available"`
	Checksum             string `json:"checksum"`
}
type ProBackupBundle struct {
	Email       string                        `json:"email"`
	Profile     model.MailAccountProfile      `json:"profile"`
	Credentials *model.MailAccountCredentials `json:"credentials,omitempty"`
	Records     map[string][]map[string]any   `json:"records"`
	Note        string                        `json:"note,omitempty"`
}
type ProCleanupPlan struct {
	Version       string            `json:"version"`
	ClosedCardIDs []string          `json:"closed_card_ids"`
	BackupEmails  []string          `json:"backup_emails"`
	DeleteEmails  []string          `json:"delete_emails"`
	Retained      map[string]int    `json:"retained"`
	Blocked       map[string]string `json:"blocked"`
}
type ProCleanupResult struct {
	RequestID       string    `json:"request_id"`
	Backups         int       `json:"backups"`
	AccountsDeleted int       `json:"accounts_deleted"`
	CardsDeleted    int       `json:"cards_deleted"`
	At              time.Time `json:"at"`
}
type EJHArchivedCard struct {
	ejh.CardRecord
	Local  *gptpay.Card `json:"local,omitempty"`
	Linked bool         `json:"issuer_linked"`
}
type backupQuery interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}

func backupRows(q backupQuery, query string, args ...any) ([]map[string]any, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for rows.Next() {
		values := make([]any, len(columns))
		dest := make([]any, len(columns))
		for i := range values {
			dest[i] = &values[i]
		}
		if err = rows.Scan(dest...); err != nil {
			return nil, err
		}
		item := map[string]any{}
		for i, k := range columns {
			if b, ok := values[i].([]byte); ok {
				values[i] = string(b)
			}
			item[k] = values[i]
		}
		out = append(out, item)
	}
	return out, rows.Err()
}
func backupString(m map[string]any, key string) string { v, _ := m[key].(string); return v }
func backupDigest(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

type cleanupInputs struct {
	plan     ProCleanupPlan
	cards    map[string]ejh.CardRecord
	cardKeys map[string]string
	accounts map[string]map[string]any
	cases    []ejh.Case
}

func (s *Store) proCleanupInputs(q backupQuery) (cleanupInputs, error) {
	in := cleanupInputs{plan: ProCleanupPlan{ClosedCardIDs: []string{}, BackupEmails: []string{}, DeleteEmails: []string{}, Retained: map[string]int{}, Blocked: map[string]string{}}, cards: map[string]ejh.CardRecord{}, cardKeys: map[string]string{}, accounts: map[string]map[string]any{}}
	cardRows, err := backupRows(q, `SELECT r.id,r.sealed,r.updated_at,l.card_key FROM ejh_records r JOIN ejh_card_links l ON l.card_id=r.id JOIN pro_card_types t ON t.card_key=l.card_key WHERE r.kind='card' AND t.card_type='ejh' ORDER BY r.id`)
	if err != nil {
		return in, err
	}
	versionRows := []any{}
	for _, r := range cardRows {
		raw, e := s.decrypt(backupString(r, "sealed"))
		if e != nil {
			return in, e
		}
		var c ejh.CardRecord
		if e = json.Unmarshal([]byte(raw), &c); e != nil {
			return in, e
		}
		if c.Remote.Status != "2" {
			continue
		}
		var active bool
		key := backupString(r, "card_key")
		if e = q.QueryRow(`SELECT EXISTS(SELECT 1 FROM pro_card_reservations WHERE card_key=?) OR EXISTS(SELECT 1 FROM pro_card_usage WHERE card_key=? AND status NOT IN ('success','failed')) OR EXISTS(SELECT 1 FROM ejh_operation_claims WHERE scope=?)`, key, key, "card:"+c.ID).Scan(&active); e != nil {
			return in, e
		}
		in.cards[c.ID] = c
		in.cardKeys[c.ID] = key
		versionRows = append(versionRows, r)
		if active {
			in.plan.Blocked[c.ID] = "已销卡记录仍关联在途付款或卡片操作，保留待本轮结束"
			continue
		}
		in.plan.ClosedCardIDs = append(in.plan.ClosedCardIDs, c.ID)
	}
	in.cases, err = s.ejhCasesQuery(q, nil)
	if err != nil {
		return in, err
	}
	nexo, err := s.nexovccCasesQuery(q)
	if err != nil {
		return in, err
	}
	returned, successCount := map[string]bool{}, map[string]int{}
	backupSet := map[string]bool{}
	for _, c := range in.cases {
		email := strings.ToLower(c.Email)
		if _, ok := in.cards[c.CardID]; ok {
			backupSet[email] = true
		}
		if _, ok := in.cards[c.EJHCardID]; ok {
			backupSet[email] = true
		}
		if c.CardType != "ejh" || c.PaymentStatus != "success" {
			continue
		}
		if successCount[email] == 0 {
			returned[email] = true
		}
		successCount[email]++
		returned[email] = returned[email] && c.State == "returned"
	}
	for _, c := range nexo {
		if c.PaymentStatus != "success" {
			continue
		}
		email := strings.ToLower(c.Email)
		if successCount[email] == 0 {
			returned[email] = true
		}
		successCount[email]++
		returned[email] = returned[email] && c.State == "returned"
	}
	rows, err := backupRows(q, proAccountsCTE+` SELECT email,profile,encrypted_credentials,updated_at,merge_state FROM accounts ORDER BY email`)
	if err != nil {
		return in, err
	}
	for _, r := range rows {
		email := strings.ToLower(backupString(r, "email"))
		in.accounts[email] = r
		state := backupString(r, "merge_state")
		var p model.MailAccountProfile
		if err = json.Unmarshal([]byte(backupString(r, "profile")), &p); err != nil {
			return in, err
		}
		keep := state == "unmerged" || state == "in_progress" || state == "merchant" && (!returned[email] || successCount[email] == 0)
		if keep {
			in.plan.Retained[state]++
			continue
		}
		reason := ""
		if p.ProWorkflowRunning || p.ProAuto.Status == "running" {
			reason = "账号流程正在执行"
		}
		for _, stage := range p.ProManualStages {
			if stage.Status == "running" {
				reason = "账号手动操作正在执行"
			}
		}
		if p.VM2 != nil && p.VM2.DeletedAt == nil {
			reason = "仍有关联运行环境，保留账号"
		}
		var active bool
		err = q.QueryRow(`SELECT EXISTS(SELECT 1 FROM pro_restock_tasks WHERE email=? AND status NOT IN ('ready','failed','cancelled')) OR EXISTS(SELECT 1 FROM gptpay_orders WHERE email=? AND active=1) OR EXISTS(SELECT 1 FROM pro_card_usage WHERE email=? AND status NOT IN ('success','failed'))`, email, email, email).Scan(&active)
		if err != nil {
			return in, err
		}
		if active {
			reason = "账号仍有在途补货或付款"
		}
		if reason != "" {
			in.plan.Blocked[email] = reason
			continue
		}
		in.plan.DeleteEmails = append(in.plan.DeleteEmails, email)
		backupSet[email] = true
	}
	for email := range backupSet {
		if email != "" {
			in.plan.BackupEmails = append(in.plan.BackupEmails, email)
		}
	}
	sort.Strings(in.plan.BackupEmails)
	for _, email := range in.plan.BackupEmails {
		if r := in.accounts[email]; r != nil {
			versionRows = append(versionRows, r)
		} else {
			r, err := backupRows(q, `SELECT * FROM mail_accounts WHERE email=?`, email)
			if err != nil {
				return in, err
			}
			if len(r) > 0 {
				in.accounts[email] = r[0]
				versionRows = append(versionRows, r[0])
			}
		}
	}
	// Financial states decide retention; protect that decision against a refund
	// arriving between preview and the transactional deletion.
	facts := []any{}
	for _, c := range in.cases {
		if backupSet[strings.ToLower(c.Email)] {
			facts = append(facts, c)
		}
	}
	in.plan.Version = backupDigest([]any{in.plan.ClosedCardIDs, in.plan.BackupEmails, in.plan.DeleteEmails, versionRows, facts})
	return in, nil
}
func (s *Store) ProAccountCleanupPreview() (ProCleanupPlan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	in, err := s.proCleanupInputs(s.db)
	return in.plan, err
}

func (s *Store) backupProAccountTx(tx *sql.Tx, email, reason string, now time.Time) (string, error) {
	b := ProBackupBundle{Email: email, Records: map[string][]map[string]any{}}
	queries := []struct {
		name, query string
		args        []any
	}{
		{"mail_accounts", `SELECT * FROM mail_accounts WHERE email=?`, []any{email}},
		{"mail_messages", `SELECT * FROM mail_messages WHERE account=? ORDER BY received_at,id`, []any{email}},
		{"orders", `SELECT * FROM gptpay_orders WHERE email=? ORDER BY id`, []any{email}},
		{"financial_cases", `SELECT * FROM ejh_cases WHERE email=? ORDER BY id`, []any{email}},
		{"restock_tasks", `SELECT * FROM pro_restock_tasks WHERE email=? ORDER BY id`, []any{email}},
		{"card_usage", `SELECT * FROM pro_card_usage WHERE email=? ORDER BY order_id`, []any{email}},
		{"oai_confirmations", `SELECT * FROM pro_oai_confirmation_accounts WHERE email=?`, []any{email}},
		{"oai_sessions", `SELECT * FROM pro_oai_sessions WHERE email=? ORDER BY mode`, []any{email}},
		{"merchant_requests", `SELECT * FROM pro_merchant_requests WHERE email=?`, []any{email}},
		{"proxy_session", `SELECT * FROM pro_auto_proxies WHERE email=?`, []any{email}},
		{"merge_proxy", `SELECT * FROM pro_merge_v2_proxies WHERE email=?`, []any{email}},
		{"oauth_sessions", `SELECT * FROM pro_oauth_sessions WHERE lower(json_extract(profile,'$.target_email'))=? ORDER BY id`, []any{email}},
		{"team_accounts", `SELECT * FROM free_accounts WHERE lower(json_extract(profile,'$.email'))=? ORDER BY id`, []any{email}},
	}
	for _, v := range queries {
		rows, err := backupRows(tx, v.query, v.args...)
		if err != nil {
			return "", err
		}
		b.Records[v.name] = rows
	}
	if rows := b.Records["mail_accounts"]; len(rows) > 0 {
		if err := json.Unmarshal([]byte(backupString(rows[0], "profile")), &b.Profile); err != nil {
			return "", err
		}
		if secret := backupString(rows[0], "encrypted_credentials"); secret != "" {
			plain, err := s.decrypt(secret)
			if err != nil {
				return "", err
			}
			b.Credentials = &model.MailAccountCredentials{}
			if err = json.Unmarshal([]byte(plain), b.Credentials); err != nil {
				return "", err
			}
		}
	} else {
		b.Profile.Email = email
		b.Note = "账号在本次备份前已删除；仅保留现有订单、财务和流程记录，无法补回已删除的凭据"
	}
	if b.Profile.ID != "" {
		events, err := backupRows(tx, `SELECT * FROM auto_rotation_events WHERE account_id=? ORDER BY created_at,id`, b.Profile.ID)
		if err != nil {
			return "", err
		}
		b.Records["events"] = events
	} else {
		b.Records["events"] = []map[string]any{}
	}
	raw := mustJSON(b)
	sum := backupDigest(b)
	id := EJHID("pro-backup", email+"|"+sum)
	sealed, err := s.encrypt(raw)
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(`INSERT INTO pro_account_backups(id,email,account_id,reason,backed_at,credentials_available,checksum,sealed) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`, id, email, b.Profile.ID, reason, formatTime(now), b.Credentials != nil, sum, sealed)
	if err != nil {
		return "", err
	}
	var saved string
	if err = tx.QueryRow(`SELECT sealed FROM pro_account_backups WHERE id=?`, id).Scan(&saved); err != nil {
		return "", err
	}
	checked, err := s.decrypt(saved)
	if err != nil || checked != raw {
		return "", errors.New("备份校验未通过，未删除账号")
	}
	return id, nil
}

// A single transaction commits verified backups, retained accounting facts and
// real operational deletes. Failed/stale requests leave all business rows intact.
func (s *Store) CleanProAccounts(requestID, version string) (ProCleanupResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := ProCleanupResult{}
	if len(requestID) < 8 || len(requestID) > 100 || version == "" {
		return out, errors.New("请先预览清理范围")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	var oldVersion, old string
	err = tx.QueryRow(`SELECT version,result FROM pro_account_cleanup_runs WHERE id=?`, requestID).Scan(&oldVersion, &old)
	if err == nil {
		if oldVersion != version {
			return out, errors.New("请求编号已用于另一批清理")
		}
		err = json.Unmarshal([]byte(old), &out)
		return out, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	if err = lockProCardAdmission(tx); err != nil {
		return out, err
	}
	in, err := s.proCleanupInputs(tx)
	if err != nil {
		return out, err
	}
	if in.plan.Version != version {
		return out, errors.New("账号、卡片或回款状态已变化，请重新预览；未执行删除")
	}
	now := time.Now()
	out.RequestID = requestID
	out.At = now
	for _, email := range in.plan.BackupEmails {
		reason := "已销卡账号备份 / Pro历史清理"
		if _, err = s.backupProAccountTx(tx, email, reason, now); err != nil {
			return out, err
		}
		out.Backups++
	}
	deleting := map[string]bool{}
	for _, email := range in.plan.DeleteEmails {
		deleting[email] = true
	}
	for _, c := range in.cases {
		if !deleting[strings.ToLower(c.Email)] {
			continue
		}
		if _, err = tx.Exec(`INSERT INTO pro_finance_case_facts VALUES(?,?,?) ON CONFLICT(order_id) DO UPDATE SET consumption_total=excluded.consumption_total,consumption_state=excluded.consumption_state`, c.ID, c.ConsumptionTotal, c.ConsumptionState); err != nil {
			return out, err
		}
	}
	for _, email := range in.plan.DeleteEmails {
		// The original financial ledger and irreversible workspace history remain.
		// These deletes remove the operational account, session and Team projection.
		for _, q := range []string{
			`DELETE FROM auto_rotation_claims WHERE account_id IN (SELECT id FROM free_accounts WHERE lower(json_extract(profile,'$.email'))=?)`,
			`DELETE FROM auto_rotation_seat_reservations WHERE account_id IN (SELECT id FROM free_accounts WHERE lower(json_extract(profile,'$.email'))=?)`,
			`DELETE FROM free_accounts WHERE lower(json_extract(profile,'$.email'))=?`,
			`DELETE FROM pro_card_reservations WHERE email=?`,
			`DELETE FROM pro_merchant_requests WHERE email=?`,
			`DELETE FROM pro_oai_sessions WHERE email=?`,
			`DELETE FROM pro_merge_v2_proxies WHERE email=?`,
			`DELETE FROM pro_oauth_sessions WHERE lower(json_extract(profile,'$.target_email'))=?`,
			`DELETE FROM mail_messages WHERE account=?`,
			`DELETE FROM mail_accounts WHERE email=?`,
		} {
			if _, err = tx.Exec(q, email); err != nil {
				return out, err
			}
		}
		if _, err = tx.Exec(`UPDATE pro_account_backups SET deleted_at=? WHERE email=? AND deleted_at=''`, formatTime(now), email); err != nil {
			return out, err
		}
		out.AccountsDeleted++
	}
	for _, id := range in.plan.ClosedCardIDs {
		c := in.cards[id]
		c.Remote.Number = maskBackupCard(c.Remote.Number)
		c.Remote.CVV = ""
		archived := EJHArchivedCard{CardRecord: c, Linked: true}
		var local string
		err = tx.QueryRow(`SELECT profile FROM gptpay_cards WHERE id=?`, id).Scan(&local)
		if err == nil {
			archived.Local = &gptpay.Card{}
			if err = json.Unmarshal([]byte(local), archived.Local); err != nil {
				return out, err
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return out, err
		}
		sealed, err := s.encrypt(mustJSON(archived))
		if err != nil {
			return out, err
		}
		if _, err = tx.Exec(`INSERT INTO ejh_archived_cards VALUES(?,?,?,?,?)`, id, c.Remote.OrderNo, in.cardKeys[id], sealed, formatTime(now)); err != nil {
			return out, err
		}
		if _, err = tx.Exec(`DELETE FROM gptpay_cards WHERE id IN (SELECT card_id FROM pro_card_identities WHERE card_key=?) OR id=?`, in.cardKeys[id], id); err != nil {
			return out, err
		}
		if _, err = tx.Exec(`DELETE FROM ejh_records WHERE kind='card' AND id=?`, id); err != nil {
			return out, err
		}
		// Operation and trade receipts are retained for accounting, not live cards.
		if _, err = tx.Exec(`DELETE FROM ejh_records WHERE kind='auto_cancel_check' AND id=?`, id); err != nil {
			return out, err
		}
		out.CardsDeleted++
	}
	if _, err = tx.Exec(`INSERT INTO pro_account_cleanup_runs VALUES(?,?,?,?)`, requestID, version, mustJSON(out), formatTime(now)); err != nil {
		return out, err
	}
	return out, tx.Commit()
}
func maskBackupCard(v string) string {
	if len(v) > 4 {
		return "**** " + v[len(v)-4:]
	}
	return "****"
}

func (s *Store) ProAccountBackups(ctx context.Context, query string, page, size int) ([]ProAccountBackup, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []ProAccountBackup{}
	where := `instr(lower(email),lower(?))>0`
	total := 0
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM pro_account_backups WHERE `+where, query).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,email,account_id,reason,backed_at,deleted_at,credentials_available,checksum FROM pro_account_backups WHERE `+where+` ORDER BY backed_at DESC,id LIMIT ? OFFSET ?`, query, size, (page-1)*size)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var v ProAccountBackup
		if err = rows.Scan(&v.ID, &v.Email, &v.AccountID, &v.Reason, &v.BackedAt, &v.DeletedAt, &v.CredentialsAvailable, &v.Checksum); err != nil {
			return nil, 0, err
		}
		out = append(out, v)
	}
	return out, total, rows.Err()
}
func (s *Store) ProAccountBackupDetails(id string) (ProBackupBundle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var sealed, sum string
	var out ProBackupBundle
	if err := s.db.QueryRow(`SELECT sealed,checksum FROM pro_account_backups WHERE id=?`, id).Scan(&sealed, &sum); err != nil {
		return out, err
	}
	raw, err := s.decrypt(sealed)
	if err != nil {
		return out, err
	}
	if err = json.Unmarshal([]byte(raw), &out); err != nil {
		return out, err
	}
	hash := sha256.Sum256([]byte(raw))
	if hex.EncodeToString(hash[:]) != sum {
		return out, errors.New("备份校验失败")
	}
	return out, nil
}
func (s *Store) EJHArchivedCards() ([]EJHArchivedCard, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT sealed FROM ejh_archived_cards ORDER BY archived_at DESC,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EJHArchivedCard{}
	for rows.Next() {
		var sealed string
		if err = rows.Scan(&sealed); err != nil {
			return nil, err
		}
		raw, e := s.decrypt(sealed)
		if e != nil {
			return nil, e
		}
		var c EJHArchivedCard
		if e = json.Unmarshal([]byte(raw), &c); e != nil {
			return nil, e
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
func (s *Store) EJHArchiveReferences() (map[string]bool, map[string]bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.Query(`SELECT id,order_no FROM ejh_archived_cards`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	ids, orders := map[string]bool{}, map[string]bool{}
	for rows.Next() {
		var id, order string
		if err = rows.Scan(&id, &order); err != nil {
			return nil, nil, err
		}
		ids[id] = true
		orders[order] = true
	}
	return ids, orders, rows.Err()
}

var ErrEJHCardArchived = fmt.Errorf("该卡已销卡并完成历史清理，不能重新加入业务卡池")

func (s *Store) EJHCardArchived(order string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var yes bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM ejh_archived_cards WHERE order_no=?)`, order).Scan(&yes)
	return yes, err
}

// Database guards also reject a stale worker's write after cleanup commits.
func (s *Store) initializeProArchiveGuards() error {
	for _, event := range []string{"INSERT", "UPDATE"} {
		queries := []string{
			`CREATE TRIGGER IF NOT EXISTS archived_ejh_` + strings.ToLower(event) + ` BEFORE ` + event + ` ON ejh_records WHEN NEW.kind IN ('card','auto_cancel_check') AND EXISTS(SELECT 1 FROM ejh_archived_cards WHERE id=NEW.id) BEGIN SELECT RAISE(ABORT,'card was archived and removed');END`,
			`CREATE TRIGGER IF NOT EXISTS archived_gptpay_` + strings.ToLower(event) + ` BEFORE ` + event + ` ON gptpay_cards WHEN EXISTS(SELECT 1 FROM ejh_archived_cards a WHERE a.id=NEW.id OR a.card_key IN (SELECT card_key FROM pro_card_identities WHERE card_id=NEW.id)) BEGIN SELECT RAISE(ABORT,'card was archived and removed');END`,
		}
		for _, q := range queries {
			if _, err := s.db.Exec(q); err != nil {
				return err
			}
		}
	}
	return nil
}
