package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/pages/common"
)

// Found by the 2026-12-20 plugin test (receipt
// temp/plugins-test-1220/09-de-test-sale-receipt-tax-0.87-at-20pct.jpg): a
// German shop set up with the wizard sold crisps at 20 % VAT. Migration 001
// seeds every till with UK starter tax codes and setup never re-rated them;
// the wizard's 19 % only reached lines WITHOUT a tax code.

func starterRate(t *testing.T, d *common.Deps, id string) (rate int, takeaway *int, active bool) {
	t.Helper()
	var tk *int
	var tkv *int64
	if err := d.Db.QueryRow(`SELECT rate_basis_points, takeaway_rate_basis_points, is_active FROM tax_codes WHERE id = ?`, id).Scan(&rate, &tkv, &active); err != nil {
		t.Fatalf("read %s: %v", id, err)
	}
	if tkv != nil {
		v := int(*tkv)
		tk = &v
	}
	return rate, tk, active
}

func TestSetupPOST_GermanShopGetsGermanStarterRates(t *testing.T) {
	mux, d := newRealDBDeps(t)
	rec := postForm(mux, "/api/setup", setupForm(url.Values{
		"country": {"DE"}, "currency": {"EUR"}, "tax_rate_pct": {"19"}, "city": {"Köln"}, "shop_type": {"retail"},
	}), nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("setup POST: %d %.300s", rec.Code, rec.Body.String())
	}
	if r, _, _ := starterRate(t, d, "tax_std"); r != 1900 {
		t.Errorf("German shop: Standard VAT = %d bp, want 1900 (19 %%, §12 Abs. 1 UStG)", r)
	}
	if r, _, active := starterRate(t, d, "tax_red"); r != 700 || !active {
		t.Errorf("German shop: Reduced VAT = %d bp active=%v, want 700 (7 %%, §12 Abs. 2 UStG)", r, active)
	}

	// Sample data loaded afterwards (Import > Sample data) follows the
	// country too: the café code is 19 % eat-in / 7 % takeaway.
	if err := loadSampleData(t.Context(), d.Db); err != nil {
		t.Fatal(err)
	}
	r, tk, _ := starterRate(t, d, "tax_demo_cafe")
	if r != 1900 || tk == nil || *tk != 700 {
		t.Errorf("German shop: sample café code = %d / %v, want 1900 / 700", r, tk)
	}
	// ... and the sample items sit on Germany's codes: butter 7 %, not the
	// UK's zero rate (the refund screenshot showed butter with €0.00 tax).
	var butter string
	if err := d.Db.QueryRow(`SELECT tax_code_id FROM items WHERE id = 'itm009'`).Scan(&butter); err != nil || butter != "tax_red" {
		t.Errorf("German shop: sample butter on %q (err %v), want tax_red (7 %%)", butter, err)
	}
}

func TestSetupPOST_UKShopKeepsUKStarterRates(t *testing.T) {
	mux, d := newRealDBDeps(t)
	rec := postForm(mux, "/api/setup", setupForm(url.Values{"tax_rate_pct": {"20"}}), nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("setup POST: %d %.300s", rec.Code, rec.Body.String())
	}
	if r, _, _ := starterRate(t, d, "tax_std"); r != 2000 {
		t.Errorf("UK shop: Standard VAT = %d, want 2000", r)
	}
	if r, _, active := starterRate(t, d, "tax_red"); r != 500 || !active {
		t.Errorf("UK shop: Reduced VAT = %d active=%v, want 500 active", r, active)
	}
}

// An existing German till that already traded on the UK codes: nothing is
// changed by itself. Tax codes shows a warning, and the manager's explicit,
// confirmed action re-rates the untouched starter codes (audited; past
// sales keep their own stored rate).
func TestStarterTaxCodes_ExistingGermanTillWarnsAndAppliesOnRequest(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, d := newTaxCodesTestDeps(t)
	d.UpdateState(func(s *common.RuntimeState) { s.Country = "DE"; s.TaxRateBP = 1900 })
	// seedForPages renames tax_std to "Standard"; put back the migration's
	// seeded name so it is the untouched starter code a real till has.
	if _, err := d.Db.Exec(`UPDATE tax_codes SET name = 'Standard VAT' WHERE id = 'tax_std'`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Db.Exec(`INSERT INTO sales (id, receipt_no, subtotal, tax_total, total) VALUES ('s-old', 'R-OLD', 100, 17, 117)`); err != nil {
		t.Fatalf("insert sale: %v", err)
	}

	body := getTaxCodesPage(t, mux)
	if !strings.Contains(body, `data-testid="starter-tax-mismatch"`) {
		t.Fatalf("a German till on UK starter rates must show the warning:\n%.2000s", body)
	}
	if !strings.Contains(body, `hx-post="/api/catalog/tax-codes/apply-starter-rates"`) || !strings.Contains(body, `data-confirm-ok=`) {
		t.Fatal("the warning must offer the confirmed apply action")
	}
	if r, _, _ := starterRate(t, d, "tax_std"); r != 2000 {
		t.Fatalf("nothing may change without the action, tax_std = %d", r)
	}

	rec := postFormString(mux, "/api/catalog/tax-codes/apply-starter-rates", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("apply: %d %s", rec.Code, rec.Body.String())
	}
	if r, _, _ := starterRate(t, d, "tax_std"); r != 1900 {
		t.Errorf("after apply tax_std = %d, want 1900", r)
	}
	if r, _, _ := starterRate(t, d, "tax_red"); r != 700 {
		t.Errorf("after apply tax_red = %d, want 700", r)
	}
	var tax int
	if err := d.Db.QueryRow(`SELECT tax_total FROM sales WHERE id = 's-old'`).Scan(&tax); err != nil || tax != 17 {
		t.Fatalf("a past sale must not change: tax_total=%d err=%v", tax, err)
	}
	var audits int
	if err := d.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_type = 'tax_code' AND action = 'starter_rates_applied'`).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("audit rows = %d err=%v, want 2", audits, err)
	}
	if strings.Contains(getTaxCodesPage(t, mux), `data-testid="starter-tax-mismatch"`) {
		t.Error("the warning must go once the codes match")
	}
}

func TestStarterTaxCodes_UKTillNoWarning(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, d := newTaxCodesTestDeps(t)
	d.UpdateState(func(s *common.RuntimeState) { s.Country = "GB"; s.TaxRateBP = 2000 })
	if strings.Contains(getTaxCodesPage(t, mux), `data-testid="starter-tax-mismatch"`) {
		t.Fatal("a UK till on UK starter rates must not be warned")
	}
}

func getTaxCodesPage(t *testing.T, mux *http.ServeMux) string {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/catalog/tax-codes", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /catalog/tax-codes: %d", rec.Code)
	}
	return rec.Body.String()
}
