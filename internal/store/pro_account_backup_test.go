package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"chatgpt-space-merge/internal/ejh"
	"chatgpt-space-merge/internal/model"
)

func backupFixture(t *testing.T) (*Store, string, string) {
	t.Helper()
	s := transferStore(t)
	card := ejhFixtureCard(t, s)
	email := "backup@example.com"
	transferSource(t, s, email)
	o := transferOrder(email, "backup-paid", "success")
	o.Order.CardID = card.ID
	if err := s.CreateGPTPayOrder(o.Order, o.Snapshot); err != nil {
		t.Fatal(err)
	}
	ejhReceiveForOrder(t, s, card.ID, o.Order.ID)
	at := time.Now()
	_, err := s.UpdateProAccount(email, func(p *model.MailAccountProfile) {
		p.ProMerchant = &model.ProMerchant{RequestID: "merchant-backup", CompletedAt: &at, RetiredAt: &at, Status: "completed"}
		p.UserCostDownstreamIdentity = "123"
		p.UserCostDownstreamSnapshot = 42
	})
	if err != nil {
		t.Fatal(err)
	}
	var c ejh.CardRecord
	if err = s.EJHGet("card", card.ID, &c); err != nil {
		t.Fatal(err)
	}
	c.Remote.Status = "2"
	if _, err = s.ImportEJHCard(c.Remote, false); err != nil {
		t.Fatal(err)
	}
	return s, card.ID, email
}
func TestProAccountBackupDeletesOperationalRowsKeepsFinancialFacts(t *testing.T) {
	s, card, email := backupFixture(t)
	plan, err := s.ProAccountCleanupPreview()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(plan.ClosedCardIDs, card) || !slices.Contains(plan.DeleteEmails, email) {
		t.Fatalf("wrong plan: %+v", plan)
	}
	before, err := s.EJHCases()
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.CleanProAccounts("fixture-cleanup", plan.Version)
	if err != nil {
		t.Fatal(err)
	}
	if result.AccountsDeleted != 1 || result.CardsDeleted != 1 || result.Backups != 1 {
		t.Fatal(result)
	}
	if _, _, err = s.MailAccountCredential(email); err == nil {
		t.Fatal("account still exists", err)
	}
	if _, _, err = s.GPTPayCard(card); err == nil {
		t.Fatal("card still exists", err)
	}
	var old ejh.CardRecord
	if err = s.EJHGet("card", card, &old); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("issuer card retained", err)
	}
	after, err := s.EJHCases()
	if err != nil || len(after) != len(before) {
		t.Fatal("financial case lost", err)
	}
	if after[0].State != before[0].State || after[0].CardType != "ejh" || after[0].ConsumptionTotal == nil || *after[0].ConsumptionTotal != 42 {
		t.Fatalf("changed finance: %+v", after[0])
	}
	if _, _, err = s.GPTPayOrder("backup-paid"); err != nil {
		t.Fatal("order receipt lost", err)
	}
	rows, total, err := s.ProAccountBackups(t.Context(), "BACKUP", 1, 10)
	if err != nil || total != 1 || len(rows) != 1 {
		t.Fatal(rows, total, err)
	}
	if !rows[0].CredentialsAvailable || rows[0].DeletedAt == "" {
		t.Fatal(rows[0])
	}
	bundle, err := s.ProAccountBackupDetails(rows[0].ID)
	if err != nil || bundle.Credentials == nil || bundle.Profile.Email != email || len(bundle.Records["orders"]) != 1 {
		t.Fatal("incomplete backup", err)
	}
	raw, _ := json.Marshal(rows)
	if strings.Contains(string(raw), "access_token") || strings.Contains(string(raw), "encrypted_credentials") {
		t.Fatal("list leaks credentials")
	}
	archive, err := s.EJHArchivedCards()
	if err != nil || len(archive) != 1 || archive[0].Remote.CVV != "" || !strings.HasPrefix(archive[0].Remote.Number, "****") {
		t.Fatal("financial card snapshot invalid", err)
	}
	if _, err = s.ImportEJHCard(archive[0].Remote, false); !errors.Is(err, ErrEJHCardArchived) {
		t.Fatal("archived card reimported", err)
	}
	again, err := s.CleanProAccounts("fixture-cleanup", plan.Version)
	if err != nil || backupDigest(again) != backupDigest(result) {
		t.Fatal("cleanup not idempotent", err)
	}
}
func TestProAccountBackupPreservesWhitelistAndUnpaidMerchant(t *testing.T) {
	s := transferStore(t)
	card := ejhFixtureCard(t, s)
	for _, email := range []string{"unmerged@example.com", "progress@example.com", "unpaid@example.com", "merged@example.com"} {
		transferSource(t, s, email)
	}
	o := transferOrder("unpaid@example.com", "unpaid", "success")
	o.Order.CardID = card.ID
	if err := s.CreateGPTPayOrder(o.Order, o.Snapshot); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	_, _ = s.UpdateProAccount("unpaid@example.com", func(p *model.MailAccountProfile) {
		p.ProMerchant = &model.ProMerchant{RequestID: "unpaid-merchant", CompletedAt: &now, Status: "completed"}
	})
	_, _ = s.UpdateProAccount("progress@example.com", func(p *model.MailAccountProfile) { p.ProAuto.ID = "live-flow"; p.ProAuto.Status = "waiting_quota" })
	_, _ = s.UpdateProAccount("merged@example.com", func(p *model.MailAccountProfile) { p.SpaceMergedOnce = true })
	plan, err := s.ProAccountCleanupPreview()
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.DeleteEmails) != 1 || plan.DeleteEmails[0] != "merged@example.com" {
		t.Fatalf("wrong whitelist: %+v", plan)
	}
	if _, err = s.CleanProAccounts("fixture-whitelist", plan.Version); err != nil {
		t.Fatal(err)
	}
	for _, email := range []string{"unmerged@example.com", "progress@example.com", "unpaid@example.com"} {
		if _, _, err = s.MailAccountCredential(email); err != nil {
			t.Fatal("kept account removed", email, err)
		}
	}
}
func TestProAccountBackupStaleAndRollback(t *testing.T) {
	for _, failure := range []string{"stale", "delete"} {
		t.Run(failure, func(t *testing.T) {
			s, card, email := backupFixture(t)
			plan, err := s.ProAccountCleanupPreview()
			if err != nil {
				t.Fatal(err)
			}
			if failure == "stale" {
				_, err = s.UpdateProAccount(email, func(p *model.MailAccountProfile) { p.Label = "changed" })
			} else {
				_, err = s.db.Exec(`CREATE TRIGGER refuse_backup_delete BEFORE DELETE ON mail_accounts BEGIN SELECT RAISE(ABORT,'fixture refused'); END`)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.CleanProAccounts("fixture-failed", plan.Version); err == nil {
				t.Fatal("failure expected")
			}
			if _, _, err = s.MailAccountCredential(email); err != nil {
				t.Fatal("account removed", err)
			}
			if _, _, err = s.GPTPayCard(card); err != nil {
				t.Fatal("card removed", err)
			}
			_, total, err := s.ProAccountBackups(t.Context(), "", 1, 10)
			if err != nil || total != 0 {
				t.Fatal("partial backup committed", err, total)
			}
		})
	}
}
func TestProAccountBackupMissingCredentialsNeverCopiesUnrelatedEvents(t *testing.T) {
	s, _, email := backupFixture(t)
	if _, err := s.db.Exec(`DELETE FROM mail_accounts WHERE email=?`, email); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO auto_rotation_events VALUES('global','','','','{"private":"unrelated"}','2026-12-07')`); err != nil {
		t.Fatal(err)
	}
	plan, err := s.ProAccountCleanupPreview()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.CleanProAccounts("fixture-old-deleted", plan.Version); err != nil {
		t.Fatal(err)
	}
	rows, _, err := s.ProAccountBackups(t.Context(), email, 1, 10)
	if err != nil || len(rows) != 1 {
		t.Fatal(err)
	}
	b, err := s.ProAccountBackupDetails(rows[0].ID)
	if err != nil || b.Credentials != nil || b.Note == "" || len(b.Records["events"]) != 0 {
		t.Fatal("missing data misrepresented", err)
	}
}

func TestProAccountBackupConcurrentAndRestart(t *testing.T) {
	s, card, _ := backupFixture(t)
	plan, err := s.ProAccountCleanupPreview()
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, e := s.CleanProAccounts("concurrent-same-request", plan.Version)
			if e != nil || result.CardsDeleted != 1 {
				t.Errorf("replay: %+v %v", result, e)
			}
		}()
	}
	wg.Wait()
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(filepath.Dir(s.path))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	rows, total, err := reopened.ProAccountBackups(t.Context(), "", 1, 10)
	if err != nil || total != 1 || len(rows) != 1 {
		t.Fatal("backup missing after restart", err, total)
	}
	if _, err = reopened.ProAccountBackupDetails(rows[0].ID); err != nil {
		t.Fatal(err)
	}
	archived, err := reopened.EJHArchivedCards()
	if err != nil || len(archived) != 1 || archived[0].ID != card {
		t.Fatal("financial archive missing", err)
	}
	if err = reopened.EJHPut("card", card, archived[0].CardRecord); err == nil {
		t.Fatal("stale card write resurrected archived card")
	}
	next, err := reopened.ProAccountCleanupPreview()
	if err != nil || len(next.DeleteEmails) != 0 || len(next.ClosedCardIDs) != 0 {
		t.Fatal("cleanup not stable after restart", next, err)
	}
}
