package pages

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Findings of the independent (Fable) review of PR #3084 (ADR-0275).

// germanTaxCodesDeps is a till in Germany whose starter codes are exactly
// as migration 001 seeded them (seedForPages renames tax_std; undo that).
func germanTaxCodesDeps(t *testing.T, standardBP int) (*http.ServeMux, *common.Deps) {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	mux, d := newTaxCodesTestDeps(t)
	d.UpdateState(func(s *common.RuntimeState) { s.Country = "DE"; s.TaxRateBP = standardBP })
	if _, err := d.Db.Exec(`UPDATE tax_codes SET name = 'Standard VAT' WHERE id = 'tax_std'`); err != nil {
		t.Fatal(err)
	}
	return mux, d
}

func seedTakeawayOverrides(t *testing.T, d *common.Deps, entries map[string]int) {
	t.Helper()
	installTaxDePlugin(t, d.Db)
	if _, err := data.NewPluginRepo(d.Db).MergeAdditiveJSONMapSetting(t.Context(), taxDePluginID, "takeaway_rate_overrides", entries); err != nil {
		t.Fatal(err)
	}
}

// S1: with the tax plugin active, the sample café code's takeaway override
// (copied from the code at the UK's 5 % by an earlier sample-data load)
// stayed at 5 % after "Use these rates": the reconcile is add-only. The
// action replaces an entry still holding the old seeded value, keeps a
// manager's own value, and bumps the bus generation so cached tax answers
// are asked again.
func TestStarterTaxCodes_ApplyUpdatesTheTaxPluginsTakeawayOverride(t *testing.T) {
	isolatePluginsDir(t)
	mux, d := germanTaxCodesDeps(t, 1900)
	if err := data.NewDemoSeedRepo(d.Db).SeedDemoCatalogue(t.Context()); err != nil {
		t.Fatal(err)
	}
	seedTakeawayOverrides(t, d, map[string]int{"tax_demo_cafe": 500, "tax_mine": 600})
	gen := plugins.SharedBus(d.Db).Generation()

	if rec := postFormString(mux, "/api/catalog/tax-codes/apply-starter-rates", ""); rec.Code != http.StatusOK {
		t.Fatalf("apply: %d %s", rec.Code, rec.Body.String())
	}
	if r, tk, _ := starterRate(t, d, "tax_demo_cafe"); r != 1900 || tk == nil || *tk != 700 {
		t.Fatalf("sample café code = %d / %v, want 1900 / 700", r, tk)
	}
	ov := storedTakeawayOverridesDB(t, d.Db)
	if ov["tax_demo_cafe"] != 700 {
		t.Errorf("takeaway override for the café code = %d, want 700 (the plugin would still charge 5 %%)", ov["tax_demo_cafe"])
	}
	if ov["tax_mine"] != 600 {
		t.Errorf("another code's override = %d, want 600 untouched", ov["tax_mine"])
	}
	if plugins.SharedBus(d.Db).Generation() == gen {
		t.Error("bus generation not bumped: cached takeaway answers would stay at 5 %")
	}
}

// S1: a manager's own override (not the old seeded 5 %) is never replaced.
func TestStarterTaxCodes_ApplyKeepsAManagersOwnTakeawayOverride(t *testing.T) {
	isolatePluginsDir(t)
	mux, d := germanTaxCodesDeps(t, 1900)
	if err := data.NewDemoSeedRepo(d.Db).SeedDemoCatalogue(t.Context()); err != nil {
		t.Fatal(err)
	}
	seedTakeawayOverrides(t, d, map[string]int{"tax_demo_cafe": 550})
	if rec := postFormString(mux, "/api/catalog/tax-codes/apply-starter-rates", ""); rec.Code != http.StatusOK {
		t.Fatalf("apply: %d %s", rec.Code, rec.Body.String())
	}
	if got := storedTakeawayOverridesDB(t, d.Db)["tax_demo_cafe"]; got != 550 {
		t.Errorf("a manager's own override = %d, want 550 kept", got)
	}
}

// S5 (+ S1 at sample load): sample data loaded on a German till that has
// already sold gets Germany's rates on the sample items and the café code,
// and the plugin's takeaway override left at 5 % by an earlier load moves
// with it. The till's own codes are the shop's already (edited to 19/7).
func TestLoadSampleData_TradingGermanTillGetsGermanSampleRates(t *testing.T) {
	isolatePluginsDir(t)
	_, d := germanTaxCodesDeps(t, 1900)
	ctx := t.Context()
	if err := d.Settings.Set(ctx, common.KeyTaxRate, "19"); err != nil {
		t.Fatal(err)
	}
	if err := d.Settings.Set(ctx, common.KeyCountry, "DE"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Db.Exec(`INSERT INTO sales (id, receipt_no, subtotal, tax_total, total) VALUES ('s-old', 'R-OLD', 100, 19, 119)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Db.Exec(`UPDATE tax_codes SET rate_basis_points = CASE id WHEN 'tax_std' THEN 1900 ELSE 700 END WHERE id IN ('tax_std', 'tax_red')`); err != nil {
		t.Fatal(err)
	}
	seedTakeawayOverrides(t, d, map[string]int{"tax_demo_cafe": 500})

	if err := loadSampleData(ctx, d.Db); err != nil {
		t.Fatal(err)
	}
	if r, tk, _ := starterRate(t, d, "tax_demo_cafe"); r != 1900 || tk == nil || *tk != 700 {
		t.Errorf("sample café code on a trading till = %d / %v, want 1900 / 700", r, tk)
	}
	var butter string
	if err := d.Db.QueryRow(`SELECT tax_code_id FROM items WHERE id = 'itm009'`).Scan(&butter); err != nil || butter != "tax_red" {
		t.Errorf("sample butter on %q (err %v), want tax_red", butter, err)
	}
	if got := storedTakeawayOverridesDB(t, d.Db)["tax_demo_cafe"]; got != 700 {
		t.Errorf("takeaway override for the café code = %d, want 700", got)
	}
}

// S3: the wizard's rate went onto tax_std with no fiscal check (ADR-0136
// Decision 8). A German shop that typed 16 % keeps the starter code and is
// told to check it.
func TestSetupPOST_GermanShopAtANonStandardRateKeepsStarterCode(t *testing.T) {
	mux, d := newRealDBDeps(t)
	rec := postForm(mux, "/api/setup", setupForm(url.Values{
		"country": {"DE"}, "currency": {"EUR"}, "tax_rate_pct": {"16"}, "city": {"Köln"}, "shop_type": {"retail"},
	}), nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("setup POST: %d %.300s", rec.Code, rec.Body.String())
	}
	if r, _, _ := starterRate(t, d, "tax_std"); r != 2000 {
		t.Errorf("tax_std = %d, want 2000 kept (16 %% is not Germany's standard rate)", r)
	}
	if r, _, _ := starterRate(t, d, "tax_red"); r != 700 {
		t.Errorf("tax_red = %d, want 700", r)
	}
}

func TestStarterTaxCodes_NonStandardRateIsListedForReview(t *testing.T) {
	mux, d := germanTaxCodesDeps(t, 1600)
	body := getTaxCodesPage(t, mux)
	if !strings.Contains(body, `data-starter-review="tax_std"`) {
		t.Fatalf("tax_std must be listed for review at a wizard rate of 16 %%:\n%.3000s", body)
	}
	if rec := postFormString(mux, "/api/catalog/tax-codes/apply-starter-rates", ""); rec.Code != http.StatusOK {
		t.Fatalf("apply: %d", rec.Code)
	}
	if r, _, _ := starterRate(t, d, "tax_std"); r != 2000 {
		t.Errorf("tax_std = %d after apply, want 2000 kept", r)
	}
}

// S4: a cloud-linked starter code still on the UK's 20 % is named.
func TestStarterTaxCodes_CloudLinkedCodeIsListedForReview(t *testing.T) {
	mux, d := germanTaxCodesDeps(t, 1900)
	if _, err := d.Db.Exec(`INSERT INTO cloud_links (entity, cloud_id, local_id, version, updated_at) VALUES ('tax_code', 'c-std', 'tax_std', 1, '2026-01-01T00:00:00Z')`); err != nil { // fixed-date:ok not read by a clock check
		t.Fatal(err)
	}
	if body := getTaxCodesPage(t, mux); !strings.Contains(body, `data-starter-review="tax_std"`) {
		t.Fatalf("a cloud-linked tax_std on 20 %% must be listed for review:\n%.3000s", body)
	}
}

// Nit (a): a country with no name key showed an empty name in the warning.
func TestStarterTaxCodes_UnknownCountryNamedByItsCode(t *testing.T) {
	mux, d := germanTaxCodesDeps(t, 1500)
	d.UpdateState(func(s *common.RuntimeState) { s.Country = "ZZ" })
	body := getTaxCodesPage(t, mux)
	if !strings.Contains(body, `data-testid="starter-tax-mismatch"`) {
		t.Fatalf("expected the warning:\n%.3000s", body)
	}
	if !strings.Contains(body, "not the rates for ZZ.") {
		t.Errorf("the warning must name the country by its code when it has no name:\n%.3000s", body)
	}
}

// Nit (b): the warning's rates are formatted like the table's (locale
// separator and percent sign), not with a hard-coded "%".
func TestStarterRateText_UsesTheLocalesPercent(t *testing.T) {
	tk := 750
	if got, want := starterRateText(1900, &tk, "de"), "19\u00a0% / 7,5\u00a0%"; got != want {
		t.Errorf("starterRateText(de) = %q, want %q", got, want)
	}
	if got, want := starterRateText(2000, nil, "en"), "20%"; got != want {
		t.Errorf("starterRateText(en) = %q, want %q", got, want)
	}
}

// Nit (e): when only the sample items differ, the warning talks about the
// sample items, not about tax codes with another country's rates.
func TestStarterTaxCodes_SampleOnlyWarningTalksAboutSampleItems(t *testing.T) {
	mux, d := germanTaxCodesDeps(t, 1900)
	if err := data.NewDemoSeedRepo(d.Db).SeedDemoCatalogue(t.Context()); err != nil {
		t.Fatal(err)
	}
	// The till's codes are on Germany's rates already; the café code was
	// edited by the shop. Only the sample items' links still differ.
	if _, err := d.Db.Exec(`UPDATE tax_codes SET rate_basis_points = CASE id WHEN 'tax_std' THEN 1900 ELSE 700 END WHERE id IN ('tax_std', 'tax_red')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Db.Exec(`UPDATE tax_codes SET name = 'Café', rate_basis_points = 1900, takeaway_rate_basis_points = 700 WHERE id = 'tax_demo_cafe'`); err != nil {
		t.Fatal(err)
	}
	body := getTaxCodesPage(t, mux)
	if !strings.Contains(body, html.EscapeString(httpx.T("en", "taxcodes.starter.title_sample"))) {
		t.Errorf("sample-only warning must use the sample-items title:\n%.3000s", body)
	}
	if strings.Contains(body, html.EscapeString(httpx.T("en", "taxcodes.starter.title"))) {
		t.Error("sample-only warning must not say tax codes carry another country's rates")
	}
}

// ut-docs#8988: a sample item the shop renamed is never moved, but the page
// says so, by name, and offers no button when nothing else would change.
func TestStarterTaxCodes_RenamedSampleItemIsListedToCheck(t *testing.T) {
	mux, d := germanTaxCodesDeps(t, 1900)
	if err := data.NewDemoSeedRepo(d.Db).SeedDemoCatalogue(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Db.Exec(`UPDATE items SET name = 'Milch <1L>' WHERE id = 'itm008'`); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/catalog/tax-codes/apply-starter-rates", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("apply: %d %s", rec.Code, rec.Body)
	}
	body := getTaxCodesPage(t, mux)
	want := html.EscapeString(strings.Replace(httpx.T("en", "taxcodes.starter.sample_renamed"), "%s", "Milch <1L>", 1))
	if !strings.Contains(body, want) {
		t.Errorf("the renamed item is not listed:\n%.3000s", body)
	}
	if strings.Contains(body, "apply-starter-rates") {
		t.Error("a button that would change nothing")
	}
}
