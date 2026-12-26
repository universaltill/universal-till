package pages

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Every ISO 4217 currency with 0 or 2 decimals can be chosen in Settings; a
// code the picker does not offer (a fund, a metal, not a currency) is
// refused with a 400 and changes nothing, instead of being stored and then
// written with a guessed two decimals.
func TestSettingsSave_AnyOfferedISOCurrency(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()

	before := d.CurrentState().Currency
	for _, bad := range []string{"CLF", "USN", "XAU", "ZZZ", "RW"} {
		rec := postForm(mux, "/api/settings/save", url.Values{"currency": {bad}}, &mgrUser)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("currency=%q = %d, want 400", bad, rec.Code)
		}
		if got := d.CurrentState().Currency; got != before {
			t.Fatalf("a refused currency %q changed the till to %q", bad, got)
		}
	}
	for _, bad := range []string{"CLF", "ZZZ"} {
		rec := postForm(mux, "/api/settings/upsert", url.Values{"key": {common.KeyCurrency}, "value": {bad}}, &mgrUser)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("upsert store.currency=%q = %d, want 400", bad, rec.Code)
		}
	}

	for _, code := range []string{"RWF", "KES", "UGX", "XOF"} {
		rec := postForm(mux, "/api/settings/save", url.Values{"currency": {code}}, &mgrUser)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("currency=%s = %d, want 204", code, rec.Code)
		}
		if v, _, _ := d.Settings.Get(t.Context(), common.KeyCurrency); v != code {
			t.Fatalf("stored = %q, want %q", v, code)
		}
		if got := httpx.ActiveCurrency().Code; got != code {
			t.Fatalf("httpx published %q, want %q", got, code)
		}
	}
	if rec := postForm(mux, "/api/settings/save", url.Values{"currency": {"RWF"}}, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("RWF = %d", rec.Code)
	}
	if got := httpx.FormatMoney(1500, "en-GB"); got != "FRw 1,500" {
		t.Fatalf("1500 on an RWF till = %q, want %q", got, "FRw 1,500")
	}
}

// The Settings picker lists the curated currencies first under their own
// group, the rest of ISO 4217 under a second one, and has a search field.
func TestSettingsPage_CurrencyPickerGroupsAndSearch(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()
	rec := getAs(mux, "/settings", &mgrUser)
	body := rec.Body.String()
	for _, want := range []string{
		`data-currency-search`, `<optgroup label="Common currencies">`, `<optgroup label="All other currencies">`,
		`<option value="RWF"`, `>Rwandan Franc (FRw)</option>`, `<option value="KES"`, `>Kenyan Shilling (KES)</option>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("settings page lacks %q", want)
		}
	}
	if !strings.Contains(body, `<option value="KWD"`) {
		t.Error("the picker lacks the three-decimal Kuwaiti dinar")
	}
	if strings.Contains(body, `<option value="CLF"`) {
		t.Error("a fund code is offered in the picker")
	}
	commonAt, other := strings.Index(body, `<option value="RWF"`), strings.Index(body, `<optgroup label="All other currencies">`)
	if commonAt < 0 || other < 0 || commonAt > other {
		t.Error("RWF must sit in the common group, before the other currencies")
	}
}
