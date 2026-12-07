package httpapi

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"chatgpt-space-merge/internal/financecalc"
	"chatgpt-space-merge/internal/store"
)

// Explicit offline acceptance against a private snapshot. Never start workers
// or contact a supplier. Normal test runs skip this opt-in data rehearsal.
func TestProAccountBackupProductionSnapshot(t *testing.T) {
	dir := os.Getenv("SPACE_BACKUP_REHEARSAL_DIR")
	if dir == "" {
		t.Skip("requires isolated snapshot")
	}
	if !strings.Contains(filepath.Base(dir), "rehearsal-") {
		t.Fatal("refusing non-rehearsal path")
	}
	marker, err := os.ReadFile(filepath.Join(dir, ".codex-rehearsal"))
	if err != nil || string(marker) != "space-pro-backup-20261207" {
		t.Fatal("missing explicit rehearsal marker")
	}
	t.Setenv("APP_MASTER_KEY", "")
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(dir, "state.db"))+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	profiles := func() map[string]string {
		t.Helper()
		rows, e := db.Query(`SELECT email,profile,encrypted_credentials FROM mail_accounts ORDER BY email`)
		if e != nil {
			t.Fatal(e)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var email, p, c string
			if e = rows.Scan(&email, &p, &c); e != nil {
				t.Fatal(e)
			}
			sum := sha256.Sum256([]byte(p + "|" + c))
			out[email] = fmt.Sprintf("%x", sum)
		}
		if e = rows.Err(); e != nil {
			t.Fatal(e)
		}
		return out
	}
	settings := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, table := range []string{"pro_settings", "ejh_settings", "gptpay_settings", "pro_restock_config", "pro_fallback_config", "client_audit_settings", "card_payment_modes", "ejh_reversal_fee_rates", "pro_merchant_fees"} {
			rows, e := db.Query("SELECT * FROM " + table + " ORDER BY rowid")
			if e != nil {
				t.Fatal(e)
			}
			cols, e := rows.Columns()
			if e != nil {
				t.Fatal(e)
			}
			all := [][]any{}
			for rows.Next() {
				v := make([]any, len(cols))
				ptr := make([]any, len(cols))
				for i := range v {
					ptr[i] = &v[i]
				}
				if e = rows.Scan(ptr...); e != nil {
					t.Fatal(e)
				}
				all = append(all, v)
			}
			e = rows.Err()
			rows.Close()
			if e != nil {
				t.Fatal(e)
			}
			raw, _ := json.Marshal(all)
			out[table] = fmt.Sprintf("%x", sha256.Sum256(raw))
		}
		return out
	}
	s := &Server{store: st}
	calculate := func() map[string]map[string]json.RawMessage {
		t.Helper()
		data, e := s.readEJHFinancialDashboard()
		if e != nil {
			t.Fatal(e)
		}
		days, e := store.EJHRecords[store.EJHConsumptionDay](st, "finance_usage_day")
		if e != nil {
			t.Fatal(e)
		}
		history := map[string]any{"consumption": data["consumption_history"], "usage_days": days, "recharges": data["recharge_history"], "external_transfers": data["external_transfer_history"]}
		out := map[string]map[string]json.RawMessage{}
		for _, mode := range []string{"all", "day", "week", "month"} {
			raw, e := financecalc.Calculate(t.Context(), map[string]any{"data": data, "history": history, "mode": mode, "date": "2026-12-07"})
			if e != nil {
				t.Fatal(e)
			}
			var report map[string]json.RawMessage
			if e = json.Unmarshal(raw, &report); e != nil {
				t.Fatal(e)
			}
			out[mode] = report
		}
		return out
	}
	beforeAccounts, beforeSettings := profiles(), settings()
	beforeFinance := calculate()
	plan, err := st.ProAccountCleanupPreview()
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	result, err := st.CleanProAccounts("production-snapshot-rehearsal", plan.Version)
	if err != nil {
		t.Fatal(err)
	}
	duration := time.Since(started)
	afterFinance := calculate()
	// Account presence is intentionally changed by an actual deletion. All
	// monetary/detail fields must remain byte-identical after removing only
	// this flag; it may change only for an account in the approved delete set.
	deleting := map[string]bool{}
	for _, email := range plan.DeleteEmails {
		deleting[email] = true
	}
	for mode, before := range beforeFinance {
		var oldRows, newRows []map[string]json.RawMessage
		if err = json.Unmarshal(before["openedAccountRows"], &oldRows); err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(afterFinance[mode]["openedAccountRows"], &newRows); err != nil {
			t.Fatal(err)
		}
		if len(oldRows) != len(newRows) {
			t.Fatal("opened account count changed")
		}
		for i := range oldRows {
			var email string
			_ = json.Unmarshal(oldRows[i]["email"], &email)
			if !reflect.DeepEqual(oldRows[i]["deleted"], newRows[i]["deleted"]) && (!deleting[email] || string(newRows[i]["deleted"]) != "true") {
				t.Fatal("unexpected account presence change")
			}
			delete(oldRows[i], "deleted")
			delete(newRows[i], "deleted")
		}
		before["openedAccountRows"], _ = json.Marshal(oldRows)
		afterFinance[mode]["openedAccountRows"], _ = json.Marshal(newRows)
	}
	compared := []string{"openedAccounts", "summary", "overview", "rows", "events", "openedAccountRows", "baseline", "dailyPending", "dailyErrors", "historicalPending", "refundUnallocated", "periodIncomplete"}
	for mode, report := range beforeFinance {
		for _, key := range compared {
			if !reflect.DeepEqual(report[key], afterFinance[mode][key]) {
				t.Fatalf("financial mismatch in %s/%s", mode, key)
			}
		}
	}
	afterAccounts := profiles()
	deleted := map[string]bool{}
	for _, email := range plan.DeleteEmails {
		deleted[email] = true
	}
	for email, hash := range beforeAccounts {
		if deleted[email] {
			if _, ok := afterAccounts[email]; ok {
				t.Fatal("selected account remains")
			}
		} else if afterAccounts[email] != hash {
			t.Fatal("retained account changed")
		}
	}
	if !reflect.DeepEqual(beforeSettings, settings()) {
		t.Fatal("settings or financial fees changed")
	}
	verified := 0
	missing := 0
	for page := 1; ; page++ {
		rows, total, e := st.ProAccountBackups(t.Context(), "", page, 500)
		if e != nil {
			t.Fatal(e)
		}
		for _, row := range rows {
			if _, e = st.ProAccountBackupDetails(row.ID); e != nil {
				t.Fatal("invalid backup", e)
			}
			verified++
			if !row.CredentialsAvailable {
				missing++
			}
		}
		if verified >= total {
			break
		}
	}
	if verified != len(plan.BackupEmails) {
		t.Fatal("backup count mismatch")
	}
	if err = st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	st = reopened
	s.store = reopened
	restarted := calculate()
	for mode, report := range restarted {
		var rows []map[string]json.RawMessage
		if err = json.Unmarshal(report["openedAccountRows"], &rows); err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			delete(row, "deleted")
		}
		restarted[mode]["openedAccountRows"], _ = json.Marshal(rows)
	}
	for mode, report := range afterFinance {
		for _, key := range compared {
			if !reflect.DeepEqual(report[key], restarted[mode][key]) {
				t.Fatalf("restart changed %s/%s", mode, key)
			}
		}
	}
	outcome := map[string]any{"passed": true, "cleanup": result, "duration_seconds": duration.Seconds(), "backups_verified": verified, "missing_original_credentials": missing, "retained_accounts": len(afterAccounts), "retained_categories": plan.Retained, "blocked": plan.Blocked, "financial_periods_equal": []string{"all", "day", "week", "month"}, "settings_unchanged": true, "restart_verified": true}
	raw, _ := json.MarshalIndent(outcome, "", "  ")
	if err = os.WriteFile(filepath.Join(dir, "rehearsal-result.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	t.Log(string(raw))
}
