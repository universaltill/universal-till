package pages

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/settings"
)

// /api/pos/tender voucher wiring (ut-docs#1008), through the REAL handler +
// pos.CompleteSale: issue via the issue_vouchers field (voucher-only sale,
// empty basket), then redeem via a payment's voucher_id — asserting the
// liability rows land and the balance debits. Fixture shape mirrors
// TestPOSTenderSplitPayments (ui_smoke_test.go).
func newVoucherTenderDeps(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	chdirRoot(t)
	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })
	seedForPages(t, db)

	engine := pos.NewServiceWithResolver(pos.Config{TaxRateBasisPoints: 2000, TaxInclusive: false}, stubResolver{
		"ABC": {SKU: "ABC", Name: "Test Item", Qty: 1, PriceCents: 250, ItemID: "itm1", TaxRateBP: 2000},
	})

	setStore := settings.NewStore(db)
	state := common.LoadState(t.Context(), setStore, &config.Config{Theme: "default", Locales: config.Locales{Currency: "GBP", TaxRateBP: 2000}})
	pm, err := plugins.Init(t.Context(), &config.Config{}, db)
	if err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	t.Cleanup(func() { pm.Close(context.Background()) })
	dp := &common.Deps{
		Db:       db,
		State:    state,
		Menu:     []common.MenuItem{{Href: "/", Label: "Home"}},
		Engine:   engine,
		Pm:       pm,
		Settings: setStore,
	}
	t.Cleanup(dp.WaitForAsyncWork)

	mux := http.NewServeMux()
	registerPOSAPI(mux, dp)
	registerVoucherAPI(mux, dp)
	return mux, dp
}

func postTenderJSON(t *testing.T, mux *http.ServeMux, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/pos/tender", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestPOSTender_VoucherIssueAndRedeem(t *testing.T) {
	mux, dp := newVoucherTenderDeps(t)

	// 1. Voucher-only sale: empty basket, one 15.00 voucher, paid in cash.
	rec := postTenderJSON(t, mux, `{"payments":[{"method":"cash","amount":1500}],"issue_vouchers":[{"amount":1500,"code":"GS-T1","holder_label":"Sample Holder"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("voucher-only tender failed: code %d body %s", rec.Code, rec.Body.String())
	}
	var balance int64
	var status string
	if err := dp.Db.QueryRow(`SELECT balance, status FROM vouchers WHERE id = 'GS-T1'`).Scan(&balance, &status); err != nil {
		t.Fatalf("voucher row after issue: %v", err)
	}
	if balance != 1500 || status != "active" {
		t.Fatalf("issued voucher balance=%d status=%q, want 1500/'active'", balance, status)
	}
	var subtotal, taxTotal, total int64
	if err := dp.Db.QueryRow(`SELECT subtotal, tax_total, total FROM sales`).Scan(&subtotal, &taxTotal, &total); err != nil {
		t.Fatalf("read sale: %v", err)
	}
	if subtotal != 0 || taxTotal != 0 || total != 1500 {
		t.Fatalf("voucher-only sale figures subtotal=%d tax=%d total=%d, want 0/0/1500", subtotal, taxTotal, total)
	}

	// 2. Redeem against real goods: 2.50 net + 20% exclusive = 3.00.
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatalf("scan item: %v", err)
	}
	rec = postTenderJSON(t, mux, `{"payments":[{"method":"voucher","amount":300,"voucher_id":"GS-T1"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("redemption tender failed: code %d body %s", rec.Code, rec.Body.String())
	}
	if err := dp.Db.QueryRow(`SELECT balance FROM vouchers WHERE id = 'GS-T1'`).Scan(&balance); err != nil {
		t.Fatalf("voucher row after redemption: %v", err)
	}
	if balance != 1200 {
		t.Fatalf("balance after 3.00 redemption = %d, want 1200", balance)
	}
	var redCount int
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM voucher_transactions WHERE voucher_id = 'GS-T1' AND type = 'redemption'`).Scan(&redCount); err != nil {
		t.Fatalf("count redemptions: %v", err)
	}
	if redCount != 1 {
		t.Fatalf("redemption rows = %d, want 1", redCount)
	}

	// 3. The balance is queryable through the API with the stable id.
	req := httptest.NewRequest(http.MethodGet, "/api/vouchers/GS-T1", nil)
	apiRec := httptest.NewRecorder()
	mux.ServeHTTP(apiRec, req)
	if apiRec.Code != http.StatusOK {
		t.Fatalf("GET /api/vouchers/GS-T1 = %d", apiRec.Code)
	}
	body := apiRec.Body.String()
	for _, want := range []string{`"id":"GS-T1"`, `"balance":1200`, `"holder_label":"Sample Holder"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("balance payload missing %s: %s", want, body)
		}
	}
}

func TestPOSTender_VoucherOverspendLocalizedRejection(t *testing.T) {
	mux, dp := newVoucherTenderDeps(t)

	rec := postTenderJSON(t, mux, `{"payments":[{"method":"cash","amount":100}],"issue_vouchers":[{"amount":100,"code":"GS-T2"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("issue tender failed: code %d body %s", rec.Code, rec.Body.String())
	}

	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatalf("scan item: %v", err)
	}
	// 3.00 due, voucher holds 1.00 -> refused in place: the handler renders
	// the basket back (200, same surface as the insufficient-stock
	// rejection) with the localized voucher toast, and nothing is debited.
	rec = postTenderJSON(t, mux, `{"payments":[{"method":"voucher","amount":300,"voucher_id":"GS-T2"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("overspend rejection should render the basket with a toast (200), got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Voucher balance does not cover") {
		t.Fatalf("overspend rejection missing the localized voucher toast: %s", rec.Body.String())
	}
	var saleCount int
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM sales WHERE tender_type = 'voucher'`).Scan(&saleCount); err != nil {
		t.Fatalf("count voucher sales: %v", err)
	}
	if saleCount != 0 {
		t.Fatalf("refused redemption persisted %d sale(s), want 0", saleCount)
	}
	var balance int64
	if err := dp.Db.QueryRow(`SELECT balance FROM vouchers WHERE id = 'GS-T2'`).Scan(&balance); err != nil {
		t.Fatalf("voucher row: %v", err)
	}
	if balance != 100 {
		t.Fatalf("balance after refused overspend = %d, want 100", balance)
	}
}

// ut-docs#1008 review F3/F6, API boundary: the tender handler rejects a
// voucher issue above the pos.MaxVoucherIssueAmount sanity ceiling (the
// int64-overflow coverage bypass) and a redemption voucher_id longer than
// the 64-character bound every other voucher-id surface enforces — both as
// a 400 before any DB work.
func TestPOSTender_VoucherInputBounds(t *testing.T) {
	mux, dp := newVoucherTenderDeps(t)

	// Issue amount above the ceiling (1,000,000.01 in minor units).
	rec := postTenderJSON(t, mux, `{"payments":[{"method":"cash","amount":100000001}],"issue_vouchers":[{"amount":100000001}]}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized voucher issue: code %d, want 400 (body %s)", rec.Code, rec.Body.String())
	}
	var count int
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM vouchers`).Scan(&count); err != nil {
		t.Fatalf("count vouchers: %v", err)
	}
	if count != 0 {
		t.Fatalf("rejected oversized issue still wrote %d vouchers row(s)", count)
	}

	// Redemption id above the 64-character bound.
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatalf("scan item: %v", err)
	}
	longID := strings.Repeat("x", 65)
	rec = postTenderJSON(t, mux, `{"payments":[{"method":"voucher","amount":300,"voucher_id":"`+longID+`"}]}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("65-char voucher_id: code %d, want 400 (body %s)", rec.Code, rec.Body.String())
	}
}

// ut-docs#1137: the pos_api.go voucher-issue loop only checked each item's
// amount, not the count, so an over-count request did full basket-total
// work (including EnsureStockLocation's DB round-trip) before
// pos.computeSaleTotals correctly rejected it via MaxVoucherIssuesPerSale,
// instead of failing fast at the HTTP boundary the way MaxVoucherIssueAmount
// already does. Proven here the same way
// TestTenderHandler_EnsureStockLocationFailureShowsLocalizedMessageNotRawError
// isolates EnsureStockLocation's own failure path: drop stock_locations out
// from under a live request, so any code path that reaches
// EnsureStockLocation surfaces as a 500 "could not be completed", not the
// boundary's 400 "invalid voucher issue". Before the fix this request got a
// 500 (it ran the whole per-item loop, reached EnsureStockLocation, and only
// then would computeSaleTotals's own count check have fired, had it ever
// gotten that far); after the fix it's rejected before EnsureStockLocation
// is ever called, cap or no cap on the table underneath it.
func TestPOSTender_VoucherIssueCountCapFailsFastAtAPIBoundary(t *testing.T) {
	mux, dp := newVoucherTenderDeps(t)
	// ut-docs#1679: DROP TABLE stock_locations used to force EnsureStockLocation
	// to fail if the code wrongly reached it, but stock_locations now has
	// real incoming FKs that block dropping the whole table under real
	// migrations. Renaming the column EnsureStockLocation's own query
	// selects on (name) forces the identical "no such column" failure for
	// that one call -- name is UNIQUE, so a plain DROP COLUMN is refused
	// ("cannot drop UNIQUE column"), but RENAME COLUMN carries the
	// constraint along and breaks the query just the same. The later
	// `SELECT COUNT(*) FROM vouchers` below stays unaffected, unlike
	// closing the whole *sql.DB would leave it.
	if _, err := dp.Db.Exec(`ALTER TABLE stock_locations RENAME COLUMN name TO name_disabled`); err != nil {
		t.Fatalf("rename stock_locations.name column: %v", err)
	}

	var issues strings.Builder
	for i := 0; i < pos.MaxVoucherIssuesPerSale+1; i++ {
		if i > 0 {
			issues.WriteString(",")
		}
		issues.WriteString(`{"amount":100}`)
	}
	body := fmt.Sprintf(`{"payments":[{"method":"cash","amount":100}],"issue_vouchers":[%s]}`, issues.String())

	rec := postTenderJSON(t, mux, body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("over-cap voucher issue count: code %d, want 400 (body %s)", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "could not be completed") {
		t.Fatalf("rejection reached EnsureStockLocation instead of failing fast at the API boundary: %s", rec.Body.String())
	}
	var count int
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM vouchers`).Scan(&count); err != nil {
		t.Fatalf("count vouchers: %v", err)
	}
	if count != 0 {
		t.Fatalf("rejected over-cap issue still wrote %d vouchers row(s)", count)
	}
}

// ut-docs#1008 review F9: classifyTenderError matches voucher failures by
// errors.Is against the exported sentinels, not by message substring — a
// wrapped-and-reworded error still classifies, which the old substring
// match could not guarantee.
func TestClassifyTenderError_VoucherSentinelsSurviveWrapping(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{fmt.Errorf("some new wording entirely: %w", data.ErrVoucherInsufficientBalance), "pos.toast.voucher_insufficient"},
		{fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", data.ErrVoucherNotFound)), "pos.toast.voucher_invalid"},
		{fmt.Errorf("reworded: %w", data.ErrVoucherNotActive), "pos.toast.voucher_invalid"},
		{fmt.Errorf("payment 1 (amount 5000, outstanding 1000): %w", pos.ErrVoucherOvertender), "pos.toast.voucher_overtender"},
		// ut-docs#1832: with a cashier UI, a preprinted-card code that is
		// already in use (a typo, or a card sold twice) is a REAL operator
		// path now, not an API-client edge — it needs its own wording, not
		// the generic "could not be completed".
		{fmt.Errorf("create voucher %q: %w", "GS-DUP", data.ErrVoucherIDExists), "pos.toast.voucher_code_exists"},
		{errors.New("something else"), "pos.toast.tender_failed"},
	}
	for _, tc := range cases {
		if got := classifyTenderError(tc.err); got != tc.want {
			t.Errorf("classifyTenderError(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

// ut-docs#1832: the receipt the tender handler renders lists the code of
// every voucher the sale issued — including a code the SERVER generated
// because the operator left it blank (pos.CompleteSale assigns a uuid into
// the same VoucherIssues backing array the handler passed, so the handler's
// slice holds the final codes by the time it renders). Driven through the
// real handler + CompleteSale, then cross-checked against the vouchers row
// that actually landed.
func TestPOSTender_ReceiptShowsIssuedVoucherCodes(t *testing.T) {
	mux, dp := newVoucherTenderDeps(t)

	rec := postTenderJSON(t, mux, `{"payments":[{"method":"cash","amount":2500}],"issue_vouchers":[{"amount":1500,"code":"GS-R1"},{"amount":1000}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("voucher-issuing tender failed: code %d body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "GS-R1") {
		t.Fatalf("receipt does not show the preprinted voucher code GS-R1: %s", body)
	}
	var generated string
	if err := dp.Db.QueryRow(`SELECT id FROM vouchers WHERE id != 'GS-R1'`).Scan(&generated); err != nil {
		t.Fatalf("generated voucher row: %v", err)
	}
	if generated == "" {
		t.Fatalf("blank code should have been replaced by a generated one")
	}
	if !strings.Contains(body, generated) {
		t.Fatalf("receipt does not show the server-generated voucher code %q: %s", generated, body)
	}
	if !strings.Contains(body, "Vouchers issued") {
		t.Fatalf("receipt lacks the issued-vouchers heading: %s", body)
	}
}
