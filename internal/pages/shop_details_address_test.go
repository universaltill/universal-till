package pages

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/addresslookup"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

type fakeFinder struct {
	got      [2]string
	res      addresslookup.Result
	err      error
	calls    int
	lastArgs url.Values
}

func (f *fakeFinder) Lookup(_ context.Context, country, pc string) (addresslookup.Result, error) {
	f.calls++
	f.got = [2]string{country, pc}
	return f.res, f.err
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
	f := &fakeFinder{res: addresslookup.Result{Postcode: "M1 1AE", Exact: true, Addresses: []addresslookup.Address{{Street: "Newton Street", Number: "113", City: "Manchester", Postcode: "M1 1AE"}}}}
	withFinder(t, f)
	rec := postForm(mux, "/api/settings/shop-details/lookup", url.Values{"postcode": {"M1 1AE"}, "city": {"Secret Shop"}, "details_email": {"a@b.co"}}, &mgrUser)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"street":"Newton Street"`) || !strings.Contains(rec.Body.String(), `"number":"113"`) || !strings.Contains(rec.Body.String(), `"postcode":"M1 1AE"`) {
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
		{addresslookup.ErrBusy, 429, "busy"},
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

func setPlan(t *testing.T, d *common.Deps, plan, status string, confirmed time.Time) {
	t.Helper()
	for k, v := range map[string]string{
		entitlement.KeyPlan: plan, entitlement.KeySubscriptionStatus: status,
		entitlement.KeyLastConfirmedAt: confirmed.UTC().Format(time.RFC3339),
	} {
		if err := d.Settings.Set(t.Context(), k, v); err != nil {
			t.Fatal(err)
		}
	}
}

// Local plan: the tick is shown and unticking stops sharing (details stay local).
func TestShopDetails_LocalPlanShowsTickAndUntickStopsSharing(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	_ = d.Settings.Set(t.Context(), common.KeyCountry, "GB")
	body := getAs(mux, "/settings", &mgrUser).Body.String()
	if !strings.Contains(body, `data-testid="shop-details-share"`) || strings.Contains(body, `data-testid="shop-details-paid"`) {
		t.Fatal("local plan must show the Share tick and no paid statement")
	}
	f := fullForm()
	f.Set("share_details", "on")
	if rec := postForm(mux, "/api/settings/shop-details", f, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("save on = %d", rec.Code)
	}
	if got := setting7720(t, d, shopdetails.KeySharing); got != "on" {
		t.Fatalf("sharing = %q, want on", got)
	}
	f.Del("share_details")
	if rec := postForm(mux, "/api/settings/shop-details", f, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("save unticked = %d", rec.Code)
	}
	if got := setting7720(t, d, shopdetails.KeySharing); got != "off" {
		t.Fatalf("sharing = %q, want off after unticking", got)
	}
	if setting7720(t, d, shopdetails.KeyStreet) != "High St" {
		t.Fatal("unticking keeps the details on the till")
	}
}

// Local plan: emptying every address and contact field and saving still erases them.
func TestShopDetails_LocalPlanEmptyFormErases(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	_ = d.Settings.Set(t.Context(), common.KeyCountry, "GB")
	postForm(mux, "/api/settings/shop-details", fullForm(), &mgrUser)
	empty := shopDetailsForm(url.Values{"strict": {"1"}, "country": {"GB"}})
	if rec := postForm(mux, "/api/settings/shop-details", empty, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("empty strict save = %d %s", rec.Code, rec.Body.String())
	}
	for _, k := range []string{shopdetails.KeyStreet, shopdetails.KeyPostcode, shopdetails.KeyEmail, shopdetails.KeyPhone} {
		if v := setting7720(t, d, k); v != "" {
			t.Errorf("%s = %q, want erased", k, v)
		}
	}
	if setting7720(t, d, shopdetails.KeyCity) != "Leeds" {
		t.Error("the town or city stays")
	}
}

// Paid plan: no tick, sharing forced on by the save whatever the form says, and
// every required field is enforced on the server.
func TestShopDetails_PaidPlanForcesSharingAndRequiredFields(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	_ = d.Settings.Set(t.Context(), common.KeyCountry, "GB")
	setPlan(t, d, "shop", "active", time.Now())
	body := getAs(mux, "/settings", &mgrUser).Body.String()
	if strings.Contains(body, `data-testid="shop-details-share"`) || !strings.Contains(body, `data-testid="shop-details-paid-statement"`) {
		t.Fatal("paid plan: no tick, a statement instead")
	}
	if !strings.Contains(body, `data-paid="1"`) {
		t.Fatal("paid plan marker missing")
	}
	f := fullForm()
	f.Set("share_details", "") // the form says no: not trusted
	if rec := postForm(mux, "/api/settings/shop-details", f, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("paid save = %d %s", rec.Code, rec.Body.String())
	}
	if got := setting7720(t, d, shopdetails.KeySharing); got != "on" {
		t.Fatalf("paid sharing = %q, want on even though the form said no", got)
	}
	// Missing required fields are refused on the server, strict flag or not; an
	// empty form is not an erase on a paid plan.
	for _, drop := range []string{"details_postcode", "details_street", "details_number", "details_contact_name", "details_phone", "details_email"} {
		g := fullForm()
		g.Del("strict")
		g.Set(drop, "")
		if rec := postForm(mux, "/api/settings/shop-details", g, &mgrUser); rec.Code != http.StatusBadRequest {
			t.Errorf("paid without %s = %d, want 400", drop, rec.Code)
		}
	}
	empty := shopDetailsForm(url.Values{"country": {"GB"}})
	if rec := postForm(mux, "/api/settings/shop-details", empty, &mgrUser); rec.Code != http.StatusBadRequest {
		t.Errorf("paid empty form = %d, want 400", rec.Code)
	}
	if setting7720(t, d, shopdetails.KeySharing) != "on" || setting7720(t, d, shopdetails.KeyStreet) != "High St" {
		t.Error("a refused paid save must not change sharing or details")
	}
}

// Unknown, stale or lapsed plan behaves as the local plan: the tick is shown.
func TestShopDetails_UnknownOrStalePlanShowsTick(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	_ = d.Settings.Set(t.Context(), common.KeyCountry, "GB")
	for name, set := range map[string]func(){
		"no cache":     func() {},
		"unknown plan": func() { setPlan(t, d, "platinum", "active", time.Now()) },
		"lapsed":       func() { setPlan(t, d, "shop", "lapsed", time.Now()) },
		"stale":        func() { setPlan(t, d, "shop", "active", time.Now().Add(-400*24*time.Hour)) },
	} {
		set()
		body := getAs(mux, "/settings", &mgrUser).Body.String()
		if !strings.Contains(body, `data-testid="shop-details-share"`) || strings.Contains(body, `data-paid="1"`) {
			t.Errorf("%s: want the tick and no paid marker", name)
		}
	}
}

func TestAddressLookup_FullListIsNotCappedAndOsmOnlyAnswerIsFlagged(t *testing.T) {
	mux, dp := customersRig(t)
	setSetting(t, dp, "store.country", "GB")
	var rows []addresslookup.Address
	for i := 1; i <= 120; i++ {
		rows = append(rows, addresslookup.Address{Street: "Long Road", Number: strconv.Itoa(i), City: "Leeds", Postcode: "LS1 1AA"})
	}
	withFinder(t, &fakeFinder{res: addresslookup.Result{Postcode: "LS1 1AA", Exact: true, Addresses: rows}})
	rec := custDo(mux, http.MethodPost, "/ui/customers/address-lookup", url.Values{"postcode": {"LS1 1AA"}}, map[string]string{"Origin": "http://example.com"})
	if rec.Code != http.StatusOK || strings.Count(rec.Body.String(), `"street":"Long Road"`) != 120 {
		t.Fatalf("lookup = %d with %d rows, want all 120 passed on", rec.Code, strings.Count(rec.Body.String(), `"street":"Long Road"`))
	}
	if !strings.Contains(rec.Body.String(), `"fallback":true`) {
		t.Error("an answer with no cloud source must be flagged fallback")
	}
	withFinder(t, &fakeFinder{res: addresslookup.Result{Postcode: "LS1 1AA", Exact: true, Source: "vendor", Addresses: rows[:2]}})
	rec = custDo(mux, http.MethodPost, "/ui/customers/address-lookup", url.Values{"postcode": {"LS1 1AA"}}, map[string]string{"Origin": "http://example.com"})
	if strings.Contains(rec.Body.String(), `"fallback"`) {
		t.Error("a cloud-sourced answer is not a fallback")
	}
}

func TestAddressLookup_RowsAreSortedDeduplicatedAndStreetOnlyIsFlagged(t *testing.T) {
	mux, dp := customersRig(t)
	setSetting(t, dp, "store.country", "GB")
	withFinder(t, &fakeFinder{res: addresslookup.Result{Postcode: "N3 2SG", Exact: true, Source: "vendor", Addresses: []addresslookup.Address{
		{Street: "Station Road", Number: "10", Postcode: "N3 2SG"}, {Street: "Station Road", Number: "2", Postcode: "N3 2SG"},
		{Street: "Station Road", Number: "Flat 3, 122A", Postcode: "N3 2SG"}, {Street: "Station Road", Number: "2", Postcode: "N3 2SG"},
	}}})
	hdr := map[string]string{"Origin": "http://example.com"}
	body := custDo(mux, http.MethodPost, "/ui/customers/address-lookup", url.Values{"postcode": {"N3 2SG"}}, hdr).Body.String()
	i2, i10, i122 := strings.Index(body, `"number":"2"`), strings.Index(body, `"number":"10"`), strings.Index(body, `"number":"Flat 3, 122A"`)
	if !(i2 >= 0 && i2 < i10 && i10 < i122) || strings.Count(body, `"number":"2"`) != 1 {
		t.Fatalf("rows not numerically sorted and de-duplicated: %s", body)
	}
	if strings.Contains(body, `"street_only"`) {
		t.Error("a list with buildings is not street-only")
	}
	withFinder(t, &fakeFinder{res: addresslookup.Result{Postcode: "75001", Exact: true, Addresses: []addresslookup.Address{{Street: "Rue de Rivoli", Postcode: "75001"}, {Street: "Rue de Rivoli", Postcode: "75001"}, {Street: "Rue Saint-Honoré", Postcode: "75001"}}}})
	body = custDo(mux, http.MethodPost, "/ui/customers/address-lookup", url.Values{"postcode": {"75001"}}, hdr).Body.String()
	if !strings.Contains(body, `"street_only":true`) || strings.Count(body, "Rue de Rivoli") != 1 {
		t.Fatalf("street-only answer = %s", body)
	}
}

func TestAddressLookup_SearchModeKeepsRelevanceOrderTooShortIsRefusedAndNoMatchIsNotFound(t *testing.T) {
	mux, dp := customersRig(t)
	setSetting(t, dp, "store.country", "GB")
	// A finder that is not a Searcher answers a search only for postcode-shaped text.
	f := &fakeFinder{res: addresslookup.Result{Postcode: "N3 2SG", Exact: true, Addresses: []addresslookup.Address{
		{Street: "Station Road", Number: "178", Postcode: "N3 2SG"}, {Street: "Albert Road", Number: "9", Postcode: "N3 2SG"}, {Street: "Albert Road", Number: "9", Postcode: "N3 2SG"}}}}
	withFinder(t, f)
	hdr := map[string]string{"Origin": "http://example.com"}
	post := func(q string) *httptest.ResponseRecorder {
		return custDo(mux, http.MethodPost, "/ui/customers/address-lookup", url.Values{"mode": {"search"}, "q": {q}, "country": {"GB"}}, hdr)
	}
	rec := post("N3 2SG")
	body := rec.Body.String()
	if rec.Code != http.StatusOK || strings.Index(body, "Station Road") > strings.Index(body, "Albert Road") || strings.Count(body, `"number":"9"`) != 1 || !strings.Contains(body, `"searched":true`) {
		t.Fatalf("postcode search = %d %s, want relevance order kept (not re-sorted), one copy of a repeated row", rec.Code, body)
	}
	if rec = post("124 Station Road"); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "not_found") {
		t.Fatalf("street text on the free fallback = %d %s, want a normal not_found", rec.Code, rec.Body.String())
	}
	if rec = post("ab"); rec.Code != http.StatusNotFound && rec.Code != http.StatusBadRequest {
		t.Fatalf("two characters = %d", rec.Code)
	}
}
