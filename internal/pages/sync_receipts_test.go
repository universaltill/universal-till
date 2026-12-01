package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#3707 (ADR-0149 §5): GET /api/sync/receipts, the main till's
// today-only receipt list for a replica's phone-link picker. Per-till sync
// bearer, behind sync.receipts_to_replicas (default off), capped, audited.

func newSyncReceiptsDeps(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	chdirRoot(t)
	dbase := openPagesTestDB(t)
	t.Cleanup(func() { dbase.Close() })
	dp := &common.Deps{Db: dbase}
	mux := http.NewServeMux()
	registerSyncReceipts(mux, dp)
	seedSyncOrdersTill(t, dp, "Till 2", "bearer-t2")
	return mux, dp
}

func seedReceipt(t *testing.T, dp *common.Deps, id string, at time.Time) {
	t.Helper()
	if _, err := dp.Db.Exec(`INSERT INTO sales(id, receipt_no, status, sale_type, till_id, currency,
		subtotal, discount_total, tax_total, total, created_at) VALUES(?, ?, 'completed', 'sale', 'till-a', 'GBP', 500, 0, 0, 500, ?)`,
		id, "R-"+id, at.UTC().Format("2006-01-02 15:04:05")); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO payments(id, sale_id, method_id, amount, change_given, tip_amount,
		masked_pan, auth_code, terminal_id, trace_id, reference) VALUES(?, ?, 'card', 500, 0, 50,
		'************4242', 'AUTHCODE9', 'TERMID7', 'TRACEID5', 'REFXYZ')`, "p-"+id, id); err != nil {
		t.Fatal(err)
	}
}

func flagReceipts(t *testing.T, dp *common.Deps, on bool) {
	t.Helper()
	v := "0"
	if on {
		v = "1"
	}
	if err := data.NewSettingsRepo(dp.Db).Set(context.Background(), data.SyncReceiptsToReplicasKey, v); err != nil {
		t.Fatal(err)
	}
}

func getSyncReceipts(mux *http.ServeMux, query, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/api/sync/receipts"+query, nil)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

type syncReceiptsResp struct {
	Data struct {
		Receipts  []data.ReceiptViewRow `json:"receipts"`
		Truncated bool                  `json:"truncated"`
	} `json:"data"`
	Error any `json:"error"`
}

func TestSyncReceipts_BearerRequired(t *testing.T) {
	mux, dp := newSyncReceiptsDeps(t)
	flagReceipts(t, dp, true)
	seedReceipt(t, dp, "s1", time.Now())
	for name, bearer := range map[string]string{"missing": "", "wrong": "nope"} {
		rec := getSyncReceipts(mux, "", bearer)
		if rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "R-s1") {
			t.Errorf("%s bearer: %d %q, want 401 and no receipt data", name, rec.Code, rec.Body.String())
		}
	}
}

func TestSyncReceipts_RevokedTillRefused(t *testing.T) {
	mux, dp := newSyncReceiptsDeps(t)
	flagReceipts(t, dp, true)
	seedReceipt(t, dp, "s1", time.Now())
	tills := data.NewTillsRepo(dp.Db)
	list, err := tills.ListTills(context.Background())
	if err != nil || len(list) != 1 {
		t.Fatalf("tills = %v, %v", list, err)
	}
	if err := tills.DeleteTill(context.Background(), list[0].ID); err != nil {
		t.Fatal(err)
	}
	rec := getSyncReceipts(mux, "", "bearer-t2")
	if rec.Code != http.StatusUnauthorized || strings.Contains(rec.Body.String(), "R-s1") {
		t.Fatalf("revoked till: %d %q, want 401 and no data", rec.Code, rec.Body.String())
	}
}

func TestSyncReceipts_FlagOffIs404(t *testing.T) {
	mux, dp := newSyncReceiptsDeps(t)
	seedReceipt(t, dp, "s1", time.Now())
	// Never set: the default is off.
	if rec := getSyncReceipts(mux, "", "bearer-t2"); rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "R-s1") {
		t.Fatalf("flag unset: %d %q, want 404 and no data", rec.Code, rec.Body.String())
	}
	flagReceipts(t, dp, false)
	if rec := getSyncReceipts(mux, "", "bearer-t2"); rec.Code != http.StatusNotFound {
		t.Fatalf("flag 0: %d, want 404", rec.Code)
	}
}

func TestSyncReceipts_ReplicaIs404(t *testing.T) {
	mux, dp := newSyncReceiptsDeps(t)
	flagReceipts(t, dp, true)
	if err := data.NewSettingsRepo(dp.Db).Set(context.Background(), "sync.primary_url", "https://main.lan:8443"); err != nil {
		t.Fatal(err)
	}
	if rec := getSyncReceipts(mux, "", "bearer-t2"); rec.Code != http.StatusNotFound {
		t.Fatalf("replica: %d, want 404 (only main answers)", rec.Code)
	}
}

func TestSyncReceipts_ServesTodayOnlyAndAudits(t *testing.T) {
	mux, dp := newSyncReceiptsDeps(t)
	flagReceipts(t, dp, true)
	now := time.Now()
	seedReceipt(t, dp, "old", now.Add(-48*time.Hour))
	seedReceipt(t, dp, "s1", now.Add(-2*time.Second))

	rec := getSyncReceipts(mux, "", "bearer-t2")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	var resp syncReceiptsResp
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Data.Receipts) != 1 || resp.Data.Receipts[0].ReceiptNo != "R-s1" || resp.Data.Receipts[0].TipMinor != 50 || resp.Data.Truncated {
		t.Fatalf("receipts = %+v truncated=%v, want only R-s1 (tip 50), not truncated; R-old is 2 days back", resp.Data.Receipts, resp.Data.Truncated)
	}
	// Idempotent: a second GET answers the same and adds one more audit row.
	if rec2 := getSyncReceipts(mux, "", "bearer-t2"); rec2.Body.String() != rec.Body.String() {
		t.Fatalf("not idempotent:\n%s\n%s", rec.Body.String(), rec2.Body.String())
	}
	var n int
	var payload string
	_ = dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action='sync_receipts_read'`).Scan(&n)
	_ = dp.Db.QueryRow(`SELECT data_json FROM audit_log WHERE action='sync_receipts_read' LIMIT 1`).Scan(&payload)
	if n != 2 {
		t.Fatalf("audit rows = %d, want 2 (one per call)", n)
	}
	if strings.Contains(payload, "R-s1") || !strings.Contains(payload, `"count":1`) {
		t.Fatalf("audit payload %q: want the count only, no receipt data", payload)
	}
}

func TestSyncReceipts_OtherBusinessDatesAre400(t *testing.T) {
	mux, dp := newSyncReceiptsDeps(t)
	flagReceipts(t, dp, true)
	seedReceipt(t, dp, "s1", time.Now().Add(-2*time.Second))
	for _, d := range []string{
		time.Now().AddDate(0, 0, -2).Format("2006-01-02"),
		time.Now().AddDate(0, 0, 2).Format("2006-01-02"),
		"garbage",
	} {
		rec := getSyncReceipts(mux, "?business_date="+d, "bearer-t2")
		if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), "R-s1") {
			t.Errorf("business_date=%s: %d %q, want 400 and no receipts", d, rec.Code, rec.Body.String())
		}
	}
}

// The body is the sales.receipts.v1 row shape: no card detail, no customer.
func TestSyncReceipts_NoCardOrCustomerFields(t *testing.T) {
	mux, dp := newSyncReceiptsDeps(t)
	flagReceipts(t, dp, true)
	seedReceipt(t, dp, "s1", time.Now().Add(-2*time.Second))
	rec := getSyncReceipts(mux, "", "bearer-t2")
	for _, secret := range []string{"4242", "AUTHCODE9", "TERMID7", "TRACEID5", "REFXYZ"} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("body leaks %q: %s", secret, rec.Body.String())
		}
	}
	var raw struct {
		Data struct {
			Receipts []map[string]json.RawMessage `json:"receipts"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil || len(raw.Data.Receipts) != 1 {
		t.Fatalf("decode: %v %s", err, rec.Body.String())
	}
	var keys []string
	for k := range raw.Data.Receipts[0] {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	want := "business_date cashier_id created_at currency discount_minor fiscal_signed id lines payments receipt_no sale_type subtotal_minor tax_minor till_id tip_minor total_minor"
	if got := strings.Join(keys, " "); got != want {
		t.Fatalf("receipt keys:\n got  %s\n want %s", got, want)
	}
}
