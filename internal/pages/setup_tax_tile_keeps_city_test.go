package pages

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Found on a German test till 2026-12-20: step 2's town or city (required
// since ut-docs#7717) was lost whenever step 3's German tax tile round-tripped
// the page. "Install" and "Skip for now" each post their own small form
// (country only) and redirect back to /setup?tax_country=DE, which re-rendered
// step 2's city field empty. The operator then went through name, shop type,
// PIN and details, pressed "Start selling", and was sent back to step 2 with
// "Enter your town or city". Every German shop goes through step 3, so every
// German setup hit it.

func newDETaxTileDeps(t *testing.T) (*http.ServeMux, string) {
	t.Helper()
	resetTaxCatalogForTest(t)
	resetSetupLanguageCatalog()
	t.Cleanup(resetSetupLanguageCatalog)
	withOSLocale(t, "", "") // see TestSetupGETResumesStep3ForTaxCountry's comment
	mux, dp := newRealDBDeps(t)
	initTestPaths(t)
	mkt := newFakeMarketplace(t, map[string]string{"listing-tax-de": "ut-plugin-tax-de"})
	mkt.setCatalog(deTaxCatalogEntry("listing-tax-de", "ut-plugin-tax-de", "1.0.0"))
	dp.Cfg.Marketplace = mkt.config()
	return mux, "listing-tax-de"
}

// cityInputValue returns the value attribute of step 2's city input.
func cityInputValue(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, `name="city" value="`)
	if i < 0 {
		t.Fatalf("no step 2 city input in the page:\n%s", body)
	}
	rest := body[i+len(`name="city" value="`):]
	return rest[:strings.Index(rest, `"`)]
}

// Both of step 3's own forms must carry the typed city along with the
// country, or the handler has nothing to hand back.
func TestSetupTaxTileFormsCarryCity(t *testing.T) {
	mux, _ := newDETaxTileDeps(t)
	body := getSetup(mux, "?tax_country=DE", "").Body.String()
	for _, id := range []string{"tax-plugin-install", "tax-plugin-skip"} {
		start := strings.Index(body, `id="`+id+`"`)
		if start < 0 {
			t.Fatalf("form %s not rendered", id)
		}
		form := body[start : start+strings.Index(body[start:], "</form>")]
		if !strings.Contains(form, `name="city" :value="city"`) {
			t.Errorf("form %s must post the typed city, got:\n%s", id, form)
		}
	}
}

// The install and skip doors redirect back with the city, whatever happens
// to the install itself (here the shop is unnamed, so it is queued).
func TestSetupTaxTileRedirectsKeepCity(t *testing.T) {
	mux, _ := newDETaxTileDeps(t)
	for _, path := range []string{"/api/setup/tax-plugin", "/api/setup/tax-plugin-skip"} {
		rec := postForm(mux, path, url.Values{"country": {"DE"}, "city": {"Köln"}}, nil)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: code=%d", path, rec.Code)
		}
		loc, err := url.Parse(rec.Header().Get("Location"))
		if err != nil {
			t.Fatalf("%s: bad Location %q", path, rec.Header().Get("Location"))
		}
		if got := loc.Query().Get("city"); got != "Köln" {
			t.Errorf("%s: redirect %q must carry city=Köln, got %q", path, loc, got)
		}
	}
}

// The resumed page puts the city back into step 2's field.
func TestSetupGETTaxResumeRestoresCity(t *testing.T) {
	mux, _ := newDETaxTileDeps(t)
	body := getSetup(mux, "?tax_country=DE&city="+url.QueryEscape("Köln"), "").Body.String()
	if got := cityInputValue(t, body); got != "Köln" {
		t.Errorf("step 2 city after the tax tile round-trip = %q, want Köln", got)
	}
}

// A city that is not a usable place name is dropped, never echoed, and a
// city without the tax resume is ignored like any other stray parameter.
func TestSetupGETTaxResumeCityIsValidated(t *testing.T) {
	mux, _ := newDETaxTileDeps(t)
	if got := cityInputValue(t, getSetup(mux, "?tax_country=DE&city="+url.QueryEscape("a\x01b"), "").Body.String()); got != "" {
		t.Errorf("an invalid city must not be echoed, got %q", got)
	}
	if got := cityInputValue(t, getSetup(mux, "?city=Berlin", "").Body.String()); got != "" {
		t.Errorf("city without tax_country must be ignored, got %q", got)
	}
}
