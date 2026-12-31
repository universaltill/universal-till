package pages

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Owner request 2026-12-30: Settings > Shop details has the same address form
// as a customer address, the country included. The shop's country is one fact
// (store.country) with tax and fiscal effects, so a change here runs the same
// invariant as every other writer of it (fiscal_country_change.go) and needs
// an explicit confirmation.

func shopDetailsCard(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, `id="settings-shop-details"`)
	j := strings.Index(body, `id="settings-currency"`)
	if i < 0 || j < i {
		t.Fatal("no Shop details card on the page")
	}
	return body[i:j]
}

// changeForm is the form as the page posts it: the country picked, the one
// the page was rendered with, and the one the operator confirmed.
func changeForm(to, was, confirmed string) url.Values {
	f := fullForm()
	f.Set("country", to)
	f.Set("country_was", was)
	f.Set("country_confirmed", confirmed)
	return f
}

func TestShopDetailsCard_CountryPickerIsTheSharedOne(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	setCountry(t, d, "GB")
	card := shopDetailsCard(t, getAs(mux, "/settings", &mgrUser).Body.String())
	for _, want := range []string{
		"data-country-pick", `role="combobox"`, `value="United Kingdom"`,
		`data-code="FI" data-name="Finland"`, `data-code="ZW"`,
		`name="country_was" value="GB"`,
	} {
		if !strings.Contains(card, want) {
			t.Errorf("card has no %s", want)
		}
	}
	// One country: exactly one field posts it, and the old control is gone.
	if n := strings.Count(card, ` name="country"`); n != 1 {
		t.Errorf("%d fields post the country, want 1", n)
	}
	for _, no := range []string{"<datalist", "data-sd-country", `name="details_country"`} {
		if strings.Contains(card, no) {
			t.Errorf("card still has %s", no)
		}
	}
}

func TestShopDetailsSave_ConfirmedCountryChangeRunsTheSharedPath(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	setCountry(t, d, "GB")
	rec := postForm(mux, "/api/settings/shop-details", changeForm("DE", "GB", "DE"), &mgrUser)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("save = %d %s", rec.Code, rec.Body.String())
	}
	if got := setting7720(t, d, common.KeyCountry); got != "DE" {
		t.Fatalf("country = %q, want DE", got)
	}
	st := d.CurrentState()
	if st.Country != "DE" || st.Locale != "de-DE" || setting7720(t, d, common.KeyLocale) != "de-DE" {
		t.Fatalf("live country %q locale %q, stored locale %q: want DE and its language", st.Country, st.Locale, setting7720(t, d, common.KeyLocale))
	}
	if rec.Header().Get("HX-Refresh") != "true" {
		t.Error("the page must be drawn again after a country change")
	}
	wantPending(t, d, specDE)
}

func TestShopDetailsSave_UnconfirmedCountryChangeIsRefused(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	setCountry(t, d, "GB")
	for _, confirmed := range []string{"", "FR"} {
		rec := postForm(mux, "/api/settings/shop-details", changeForm("DE", "GB", confirmed), &mgrUser)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), en("settings.shop_details.error.country_confirm")) {
			t.Fatalf("confirmed=%q: %d %s", confirmed, rec.Code, rec.Body.String())
		}
	}
	if got := setting7720(t, d, common.KeyCountry); got != "GB" {
		t.Fatalf("country = %q, want GB", got)
	}
	if got := setting7720(t, d, "shop.details.line1"); got != "" {
		t.Fatalf("a refused save stored the address %q", got)
	}
	wantPending(t, d)
}

// A posted country that is in no list is refused with the reason, never
// dropped in silence, and nothing of that save is stored.
func TestShopDetailsSave_UnknownCountryIsRefused(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	for _, stored := range []string{"GB", ""} {
		setCountry(t, d, stored)
		for _, picked := range []string{"QQ", "Atlantis"} {
			rec := postForm(mux, "/api/settings/shop-details", changeForm(picked, stored, picked), &mgrUser)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), en("address.country_unknown")) {
				t.Fatalf("stored=%q picked=%q: %d %s", stored, picked, rec.Code, rec.Body.String())
			}
		}
		if got := setting7720(t, d, common.KeyCountry); got != stored {
			t.Fatalf("country = %q, want %q", got, stored)
		}
	}
	if got := setting7720(t, d, "shop.details.line1"); got != "" {
		t.Fatalf("a refused save stored the address %q", got)
	}
}

// A page opened before the country changed elsewhere must not put the old one back.
func TestShopDetailsSave_StalePageKeepsTheCurrentCountry(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	setCountry(t, d, "DE")
	if rec := postForm(mux, "/api/settings/shop-details", changeForm("GB", "GB", ""), &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("save = %d %s", rec.Code, rec.Body.String())
	}
	if got := setting7720(t, d, common.KeyCountry); got != "DE" {
		t.Fatalf("country = %q, want DE", got)
	}
}

// The first country a shop without one picks is no change to confirm, but its
// packs are queued as for any other writer.
func TestShopDetailsSave_FirstCountryQueuesItsPacks(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	setCountry(t, d, "")
	if rec := postForm(mux, "/api/settings/shop-details", changeForm("DE", "", ""), &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("save = %d %s", rec.Code, rec.Body.String())
	}
	if d.CurrentState().Country != "DE" {
		t.Fatalf("live country = %q", d.CurrentState().Country)
	}
	wantPending(t, d, specDE)
}

func TestShopDetails_CountryLockedWhileSigningDeviceIsConfirmed(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	setCountry(t, d, "DE")
	key := fiscal.SigningDeviceConfiguredKey("DE")
	if err := d.Settings.Set(t.Context(), key, "true"); err != nil {
		t.Fatal(err)
	}
	card := shopDetailsCard(t, getAs(mux, "/settings", &mgrUser).Body.String())
	if strings.Contains(card, "data-country-pick") || !strings.Contains(card, "Germany") || !strings.Contains(card, en("settings.shop_details.country_locked_hint")) {
		t.Fatal("a manager must see the country's name and why it is fixed, not a picker")
	}
	rec := postForm(mux, "/api/settings/shop-details", changeForm("ES", "DE", "ES"), &mgrUser)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), en("fiscaldevice.error.owner_required_country_change")) {
		t.Fatalf("manager change = %d %s", rec.Code, rec.Body.String())
	}
	if setting7720(t, d, common.KeyCountry) != "DE" || setting7720(t, d, key) != "true" {
		t.Fatal("a refused change touched the country or its signing state")
	}
	// The address itself still saves.
	if rec := postForm(mux, "/api/settings/shop-details", changeForm("DE", "DE", ""), &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("address save = %d %s", rec.Code, rec.Body.String())
	}
	owner := auth.User{ID: "o1", Role: "admin", DisplayName: "Owner"}
	card = shopDetailsCard(t, getAs(mux, "/settings", &owner).Body.String())
	if !strings.Contains(card, "data-country-pick") {
		t.Fatal("the owner may still change it")
	}
	if rec := postForm(mux, "/api/settings/shop-details", changeForm("ES", "DE", "ES"), &owner); rec.Code != http.StatusNoContent {
		t.Fatalf("owner change = %d %s", rec.Code, rec.Body.String())
	}
	if setting7720(t, d, common.KeyCountry) != "ES" || setting7720(t, d, key) != "" {
		t.Fatal("the old country's signing state must be cleared with the change")
	}
}

// A cashier's save asks for a manager PIN; the prompt carries the choice.
func TestShopDetailsSave_ElevationCarriesTheConfirmedCountry(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	setCountry(t, d, "GB")
	body := postForm(mux, "/api/settings/shop-details", changeForm("DE", "GB", "DE"), &cashUser).Body.String()
	for _, want := range []string{`name="country" value="DE"`, `name="country_was" value="GB"`, `name="country_confirmed" value="DE"`} {
		if !strings.Contains(body, want) {
			t.Errorf("prompt has no %s", want)
		}
	}
}

// A joined till sends the change to its main till, which decides.
func TestShopDetailsSave_JoinedTillCountryGoesThroughMain(t *testing.T) {
	main, mux, dp := newCountrySyncPair(t)
	rec := postForm(mux, "/api/settings/shop-details", changeForm("DE", "GB", "DE"), &ownerOnReplica)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("save = %d %s", rec.Code, rec.Body.String())
	}
	wantCountryThroughMain(t, main, dp)
	if got := mustSetting(t, main.dp, "store.city"); got != "Leeds" {
		t.Fatalf("main city = %q", got)
	}
}
