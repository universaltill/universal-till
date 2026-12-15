package pages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7774 AC3: the day-end "done" message shows the ex-tax Net.
func TestEODRun_DoneMessageNetExcludesTax_7774(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newEODAPITestMux(t)
	if _, err := dp.Db.ExecContext(t.Context(), `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('s1','R-s1','completed','sale','GBP',16246,0,3254,19500,datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/reports/eod/run", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Net £162.46") {
		t.Fatalf("done message should carry Net £162.46: %d %s", rec.Code, rec.Body.String())
	}
}

// ut-docs#7774 AC10: the stored/exported/audited net keeps meaning
// gross - refunds; only the display derives the ex-tax figure.
func TestEOD_StoredNetStaysGrossMinusRefunds_7774(t *testing.T) {
	dp := newEODTestDeps(t)
	ctx := t.Context()
	for _, q := range []string{
		`INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('s1','R-s1','completed','sale','GBP',10000,0,2000,12000,datetime('now'))`,
		`INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('r1','R-r1','completed','return','GBP',0,0,200,1200,datetime('now'))`,
	} {
		if _, err := dp.Db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	rep, created, err := generateEOD(ctx, dp, "system", "", "")
	if err != nil || !created {
		t.Fatalf("generateEOD = %v, created=%v", err, created)
	}
	if rep.Net != 10800 || rep.DisplayNet().Minor() != 9000 {
		t.Fatalf("Net = %d display = %d, want 10800 / 9000", rep.Net, rep.DisplayNet().Minor())
	}

	// 1. archived content_json
	var raw string
	if err := dp.Db.QueryRowContext(ctx, `SELECT content_json FROM report_archive WHERE kind='eod'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]float64{"net": 10800, "gross": 12000, "refund_total": 1200, "tax_net": 1800} {
		if m[k] != want {
			t.Errorf("archived %s = %v, want %v", k, m[k], want)
		}
	}
	var typed data.EODReport
	if err := json.Unmarshal([]byte(raw), &typed); err != nil {
		t.Fatal(err)
	}
	again, _ := json.Marshal(typed)
	var m2 map[string]any
	_ = json.Unmarshal(again, &m2)
	for k := range m {
		if _, ok := m2[k]; !ok {
			t.Errorf("archived key %q is not a field of EODReport (struct changed?)", k)
		}
		if strings.Contains(k, "ex_tax") || strings.Contains(k, "display") {
			t.Errorf("unexpected new archive key %q", k)
		}
	}

	// 2. export
	day := time.Now().Format("2006-01-02")
	closes, err := data.NewPOSRepo(dp.Db).EODClosesForExport(ctx, day, day)
	if err != nil || len(closes) == 0 {
		t.Fatalf("EODClosesForExport = %v, %v", closes, err)
	}
	if closes[0].Report.Net != 10800 {
		t.Errorf("export Net = %d, want 10800", closes[0].Report.Net)
	}

	// 3. audit payload
	var payload string
	if err := dp.Db.QueryRowContext(ctx, `SELECT data_json FROM audit_log WHERE action='eod_generated'`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload, `"net":10800`) {
		t.Errorf("audit payload = %s, want net 10800", payload)
	}
}
