package pages

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/addresslookup"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

type fakeFinder struct {
	got      [2]string
	cands    []addresslookup.Candidate
	err      error
	calls    int
	lastArgs url.Values
}

func (f *fakeFinder) Lookup(_ context.Context, country, pc string) ([]addresslookup.Candidate, error) {
	f.calls++
	f.got = [2]string{country, pc}
	return f.cands, f.err
}

func withFinder(t *testing.T, f postcodeLookuper) {
	t.Helper()
	old := postcodeFinder
	postcodeFinder = f
	t.Cleanup(func() { postcodeFinder = old })
}

func TestShopDetailsLookup_OnlyCountryAndPostcodeGoOut(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	_ = d.Settings.Set(t.Context(), common.KeyCountry, "GB")
	f := &fakeFinder{cands: []addresslookup.Candidate{{City: "Manchester", Region: "North West"}}}
	withFinder(t, f)
	rec := postForm(mux, "/api/settings/shop-details/lookup", url.Values{"postcode": {"M1 1AE"}, "city": {"Secret Shop"}, "details_email": {"a@b.co"}}, &mgrUser)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"Manchester"`) {
		t.Fatalf("lookup = %d %s", rec.Code, rec.Body.String())
	}
	if f.got != [2]string{"GB", "M1 1AE"} {
		t.Fatalf("lookup got %v, want only country and postcode", f.got)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("answer must be no-store")
	}
}

func TestShopDetailsLookup_ErrorsAndPermission(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	for _, c := range []struct {
		err  error
		code int
		body string
	}{
		{addresslookup.ErrNotFound, 404, "not_found"},
		{addresslookup.ErrUnsupported, 422, "unsupported"},
		{addresslookup.ErrInvalid, 400, "invalid"},
		{errors.New("boom 10.0.0.1"), 503, "unavailable"},
	} {
		withFinder(t, &fakeFinder{err: c.err})
		rec := postForm(mux, "/api/settings/shop-details/lookup", url.Values{"postcode": {"M1 1AE"}, "country": {"GB"}}, &mgrUser)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.body) || strings.Contains(rec.Body.String(), "10.0.0.1") {
			t.Errorf("%v: %d %s", c.err, rec.Code, rec.Body.String())
		}
	}
	f := &fakeFinder{}
	withFinder(t, f)
	rec := postForm(mux, "/api/settings/shop-details/lookup", url.Values{"postcode": {"M1 1AE"}, "country": {"GB"}}, nil)
	if rec.Code == http.StatusOK || f.calls != 0 {
		t.Errorf("anonymous lookup must be refused: %d, calls=%d", rec.Code, f.calls)
	}
}

func fullForm() url.Values {
	return shopDetailsForm(url.Values{
		"strict": {"1"}, "country": {"GB"}, "details_postcode": {"M1 1AE"}, "details_street": {"High St"}, "details_number": {"1"},
		"details_contact_name": {"A"}, "details_phone": {"0161 123"}, "details_email": {"a@b.co"},
	})
}

func TestShopDetailsSave_StrictNeedsEveryRequiredField(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	_ = d.Settings.Set(t.Context(), common.KeyCountry, "GB")
	for _, drop := range []string{"details_postcode", "details_street", "details_number", "details_contact_name", "details_phone", "details_email", "city"} {
		f := fullForm()
		f.Set(drop, "")
		rec := postForm(mux, "/api/settings/shop-details", f, &mgrUser)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("without %s: %d, want 400", drop, rec.Code)
		}
	}
	if got := setting7720(t, d, shopdetails.KeyStreet); got != "" {
		t.Errorf("a refused save stored %q", got)
	}
	// Website stays optional; a complete form saves.
	rec := postForm(mux, "/api/settings/shop-details", fullForm(), &mgrUser)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("complete form = %d %s", rec.Code, rec.Body.String())
	}
	if setting7720(t, d, shopdetails.KeyPostcode) != "M1 1AE" {
		t.Error("postcode not stored")
	}
}

// The non-strict path (the wizard's own post, the API) keeps accepting partial
// details: nothing but the Settings form's Save insists.
func TestShopDetailsSave_PartialStillAcceptedWithoutStrict(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	rec := postForm(mux, "/api/settings/shop-details", shopDetailsForm(url.Values{"details_street": {"High St"}}), &mgrUser)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("partial = %d", rec.Code)
	}
}

func TestShopDetailsSave_CountryOnlyWhenShopHasNone(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	_ = d.Settings.Set(t.Context(), common.KeyCountry, "")
	f := fullForm()
	f.Set("country", "FI")
	if rec := postForm(mux, "/api/settings/shop-details", f, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("save = %d %s", rec.Code, rec.Body.String())
	}
	if got := setting7720(t, d, common.KeyCountry); got != "FI" {
		t.Fatalf("country = %q, want FI picked from the list", got)
	}
	f.Set("country", "SE")
	postForm(mux, "/api/settings/shop-details", f, &mgrUser)
	if got := setting7720(t, d, common.KeyCountry); got != "FI" {
		t.Fatalf("a set country must not change from this form, got %q", got)
	}
	f.Set("country", "ZZ")
	_ = d.Settings.Set(t.Context(), common.KeyCountry, "")
	if rec := postForm(mux, "/api/settings/shop-details", f, &mgrUser); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown country accepted: %d", rec.Code)
	}
}

func TestShopDetailsCard_AddressOrderAndMissing(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	_ = d.Settings.Set(t.Context(), common.KeyCountry, "")
	rec := getAs(mux, "/settings", &mgrUser)
	body := rec.Body.String()
	i := func(s string) int { return strings.Index(body, s) }
	order := []string{`id="sd-country-input"`, `id="sd-postcode"`, `id="sd-street"`, `id="sd-number"`, `id="sd-city"`, `id="sd-contact_name"`, `id="sd-phone"`, `id="sd-email"`, `id="sd-website"`}
	last := -1
	for _, o := range order {
		p := i(o)
		if p < 0 || p < last {
			t.Fatalf("%s missing or out of order (pos %d after %d)", o, p, last)
		}
		last = p
	}
	if !strings.Contains(body, `<option value="Finland" data-code="FI">`) || !strings.Contains(body, `data-code="ZW"`) {
		t.Error("country list must carry every country")
	}
	if strings.Contains(body, `aria-required="true" data-required data-kind="website"`) {
		t.Error("website must not be required")
	}
	if strings.Contains(body, "showModal") {
		t.Error("no modal on till surfaces")
	}
}
