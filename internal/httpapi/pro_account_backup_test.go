package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"chatgpt-space-merge/internal/ejh"
	"chatgpt-space-merge/internal/financecalc"
	"chatgpt-space-merge/internal/model"
	"chatgpt-space-merge/internal/store"
)

func TestProAccountBackupFinancialEquivalenceAndNewBusiness(t *testing.T) {
	s, card, _ := ejhAutoCancelAPIFixture(t, true)
	email := "auto-recycle@example.com"
	now := time.Now()
	_, err := s.store.UpdateProAccount(email, func(p *model.MailAccountProfile) {
		p.SpaceMergedOnce = true
		p.UserCostDownstreamIdentity = "42"
		p.UserCostDownstreamSnapshot = 321.25
	})
	if err != nil {
		t.Fatal(err)
	}
	card.Remote.Status = "2"
	card.Remote.StartTime = now.Add(-48 * time.Hour).Format(time.RFC3339)
	card.Remote.CardCurrency = "PHP"
	if _, err = s.store.ImportEJHCard(card.Remote, false); err != nil {
		t.Fatal(err)
	}
	op := ejh.Operation{ID: "financial-opening", CardID: card.ID, OrderNo: card.Remote.OrderNo, Method: "open", Status: "completed", CreatedAt: now.Add(-48 * time.Hour), Result: &ejh.Card{OrderNo: card.Remote.OrderNo, CardAmount: "10000", CardCurrency: "PHP", BillAmount: "200", BillCurrency: "USD"}}
	if err = s.store.EJHPut("operation", op.ID, op); err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.SaveEJHRechargeLedger("1000"); err != nil {
		t.Fatal(err)
	}
	if err = s.store.EJHPut("balance", "latest", map[string]any{"at": now, "data": map[string]any{"abroadList": []any{map[string]any{"currency": "USD", "balance": "990"}}}}); err != nil {
		t.Fatal(err)
	}
	before, err := s.readEJHFinancialDashboard()
	if err != nil {
		t.Fatal(err)
	}
	calculate := func(data map[string]any, mode string) map[string]json.RawMessage {
		t.Helper()
		history := map[string]any{"consumption": data["consumption_history"], "usage_days": []any{}, "recharges": data["recharge_history"], "external_transfers": data["external_transfer_history"]}
		raw, e := financecalc.Calculate(context.Background(), map[string]any{"data": data, "history": history, "mode": mode, "date": now.Format("2006-01-02")})
		if e != nil {
			t.Fatal(e)
		}
		var out map[string]json.RawMessage
		if e = json.Unmarshal(raw, &out); e != nil {
			t.Fatal(e)
		}
		return out
	}
	baseline := map[string]map[string]json.RawMessage{}
	for _, mode := range []string{"all", "day", "week", "month"} {
		baseline[mode] = calculate(before, mode)
	}
	plan, err := s.store.ProAccountCleanupPreview()
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.store.CleanProAccounts("financial-equivalence", plan.Version)
	if err != nil {
		t.Fatal(err)
	}
	if result.CardsDeleted != 1 || result.AccountsDeleted != 1 {
		t.Fatal(result)
	}
	live, err := s.readEJHDashboard(false)
	if err != nil {
		t.Fatal(err)
	}
	if len(live["cards"].([]ejhDisplayCard)) != 0 || len(live["cases"].([]ejh.Case)) != 0 || len(live["trades"].([]ejh.TradeRecord)) != 0 {
		t.Fatal("operational rows remained")
	}
	after, err := s.readEJHFinancialDashboard()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"all", "day", "week", "month"} {
		got := calculate(after, mode)
		for _, key := range []string{"openedAccounts", "summary", "overview", "rows", "events"} {
			if !reflect.DeepEqual(baseline[mode][key], got[key]) {
				t.Fatalf("%s %s changed before=%s after=%s", mode, key, baseline[mode][key], got[key])
			}
		}
	}
	// A new card adds to the retained opening total; old receipts are not reset.
	next := ejh.Card{OrderNo: "fresh-card", Number: "5555555555554444", CVV: "123", Validity: "1299", Status: "1", CardCurrency: "USD", StartTime: now.Format(time.RFC3339)}
	if _, err = s.store.ImportEJHCard(next, true); err != nil {
		t.Fatal("new issuance unavailable", err)
	}
	nextData, err := s.readEJHFinancialDashboard()
	if err != nil {
		t.Fatal(err)
	}
	if len(nextData["cards"].([]ejhDisplayCard)) != 2 {
		t.Fatal("new business replaced archived finance")
	}
}
func TestProAccountBackupAuthAndPrivateDetails(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := &Server{store: st, sessions: map[string]time.Time{}}
	handler := s.Handler()
	for _, path := range []string{"/api/pro-account-backups", "/api/pro-account-backups/cleanup-preview", "/api/pro-account-backups/missing/details", "/api/pro-account-backups/cleanup"} {
		method := "GET"
		if strings.HasSuffix(path, "details") || strings.HasSuffix(path, "cleanup") {
			method = "POST"
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(`{}`)))
		if w.Code != 401 {
			t.Fatal(path, w.Code)
		}
	}
	cookie := &http.Cookie{Name: authCookieName, Value: s.createSession()}
	r := httptest.NewRequest("POST", "/api/pro-account-backups/cleanup", strings.NewReader(`{}`))
	r.AddCookie(cookie)
	r.Header.Set("Origin", "https://outside.invalid")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("cross-origin delete allowed", w.Code)
	}
}

func TestProAccountBackupLateSettlementDoesNotRestoreCard(t *testing.T) {
	s, card, original := ejhAutoCancelAPIFixture(t)
	_, err := s.store.UpdateProAccount("auto-recycle@example.com", func(p *model.MailAccountProfile) { p.SpaceMergedOnce = true })
	if err != nil {
		t.Fatal(err)
	}
	card.Remote.Status = "2"
	if _, err = s.store.ImportEJHCard(card.Remote, false); err != nil {
		t.Fatal(err)
	}
	plan, err := s.store.ProAccountCleanupPreview()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.CleanProAccounts("late-settlement-cleanup", plan.Version); err != nil {
		t.Fatal(err)
	}
	queries := 0
	s.ejh.client.HTTP = ejhFixtureTransport(t, func(method string, data map[string]any) any {
		switch method {
		case "card.list.info":
			return map[string]any{"cardInfos": []ejh.Card{card.Remote}}
		case "card.trade.info":
			queries++
			return map[string]any{"tradeInfos": append(original, ejh.Trade{OrderNo: card.Remote.OrderNo, TradeNo: "closed-late", Type: "17", Status: "2", TradeAmount: "18.8", TradeCurrency: "USD", BillAmount: "18.8", BillCurrency: "USD"})}
		default:
			t.Errorf("unexpected supplier method %s", method)
			return nil
		}
	})
	now := time.Now()
	for range 2 {
		if err = s.syncEJHLocked(context.Background(), now.Add(-24*time.Hour), now); err != nil {
			t.Fatal(err)
		}
	}
	if queries != 1 {
		t.Fatalf("late settlement queries=%d, want 1", queries)
	}
	var absent ejh.CardRecord
	if err = s.store.EJHGet("card", card.ID, &absent); err == nil {
		t.Fatal("card returned to live table")
	}
	data, err := s.readEJHFinancialDashboard()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, v := range data["trades"].([]ejh.TradeRecord) {
		if v.Trade.TradeNo == "closed-late" {
			found = true
		}
	}
	if !found {
		t.Fatal("late settlement lost from finance")
	}
}
