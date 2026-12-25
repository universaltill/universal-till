package pages

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The shop's own currency symbol is saved from the currency card through
// POST /api/settings/save and applies at once.
func TestSettingsSave_CurrencyOwnSymbol(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()
	if rec := postForm(mux, "/api/settings/save", url.Values{"currency": {"KES"}}, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("currency=KES = %d", rec.Code)
	}

	// A text that cannot be a symbol, or a bad position, is a 400 and writes nothing.
	for _, bad := range []url.Values{
		{"currency_symbol_set": {"1"}, "currency_symbol": {"K Sh"}, "currency_symbol_position": {"before"}},
		{"currency_symbol_set": {"1"}, "currency_symbol": {"12"}, "currency_symbol_position": {"before"}},
		{"currency_symbol_set": {"1"}, "currency_symbol": {"<b>"}, "currency_symbol_position": {"before"}},
		{"currency_symbol_set": {"1"}, "currency_symbol": {"KSh"}, "currency_symbol_position": {"middle"}},
	} {
		if rec := postForm(mux, "/api/settings/save", bad, &mgrUser); rec.Code != http.StatusBadRequest {
			t.Fatalf("save %v = %d, want 400", bad, rec.Code)
		}
	}
	if v, ok, _ := d.Settings.Get(t.Context(), common.KeyCurrencyOwnSymbol); ok && v != "" {
		t.Fatalf("a refused symbol was stored: %q", v)
	}

	// A cashier is asked for a manager PIN, nothing written.
	rec := postForm(mux, "/api/settings/save", url.Values{"currency_symbol_set": {"1"}, "currency_symbol": {"KSh"}, "currency_symbol_position": {"before"}}, &cashUser)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "elevation-dialog") {
		t.Fatalf("cashier save = %d, want the elevation prompt", rec.Code)
	}
	if v, ok, _ := d.Settings.Get(t.Context(), common.KeyCurrencyOwnSymbol); ok && v != "" {
		t.Fatalf("an un-elevated cashier stored %q", v)
	}

	rec = postForm(mux, "/api/settings/save", url.Values{"currency_symbol_set": {"1"}, "currency_symbol": {" KSh "}, "currency_symbol_position": {"before"}}, &mgrUser)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("save own symbol = %d (%s)", rec.Code, rec.Body.String())
	}
	if v, _, _ := d.Settings.Get(t.Context(), common.KeyCurrencyOwnSymbol); v != "KES:before:KSh" {
		t.Fatalf("stored = %q, want KES:before:KSh", v)
	}
	if got := d.CurrentState().CurrencyOwnSymbol; got != "KES:before:KSh" {
		t.Fatalf("state = %q", got)
	}
	if got := httpx.FormatMoney(150000, "en-GB"); got != "KSh 1,500.00" {
		t.Fatalf("live amount = %q, want %q", got, "KSh 1,500.00")
	}
	var n int
	if err := d.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action='store_settings_saved' AND data_json LIKE '%"currency_own_symbol":"KES:before:KSh"%'`).Scan(&n); err != nil || n == 0 {
		t.Fatalf("no audit row naming the own symbol (n=%d err=%v)", n, err)
	}

	// After the number.
	if rec := postForm(mux, "/api/settings/save", url.Values{"currency_symbol_set": {"1"}, "currency_symbol": {"KSh"}, "currency_symbol_position": {"after"}}, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("save after = %d", rec.Code)
	}
	if got := httpx.FormatMoney(150000, "en-GB"); got != "1,500.00 KSh" {
		t.Fatalf("live amount = %q, want %q", got, "1,500.00 KSh")
	}

	// A save of another field leaves it alone.
	if rec := postForm(mux, "/api/settings/save", url.Values{"currency_display": {"symbol"}}, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("save display = %d", rec.Code)
	}
	if got := d.CurrentState().CurrencyOwnSymbol; got != "KES:after:KSh" {
		t.Fatalf("another field's save changed the own symbol to %q", got)
	}

	// The settings page shows it.
	body := getAs(mux, "/settings", &mgrUser).Body.String()
	for _, want := range []string{`name="currency_symbol"`, `value="KSh"`, `name="currency_symbol_position"`, `name="currency_symbol_set"`, `<option value="after" selected`} {
		if !strings.Contains(body, want) {
			t.Errorf("settings page lacks %q", want)
		}
	}

	// An empty symbol clears it.
	if rec := postForm(mux, "/api/settings/save", url.Values{"currency_symbol_set": {"1"}, "currency_symbol": {""}, "currency_symbol_position": {"after"}}, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("clear = %d", rec.Code)
	}
	if v, _, _ := d.Settings.Get(t.Context(), common.KeyCurrencyOwnSymbol); v != "" {
		t.Fatalf("stored after clear = %q", v)
	}
	if got := httpx.FormatMoney(150000, "en-GB"); got != "KES 1,500.00" {
		t.Fatalf("after clear = %q", got)
	}

	// Choosing another currency drops the symbol of the old one.
	if rec := postForm(mux, "/api/settings/save", url.Values{"currency_symbol_set": {"1"}, "currency_symbol": {"KSh"}, "currency_symbol_position": {"before"}}, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("save own symbol = %d", rec.Code)
	}
	if rec := postForm(mux, "/api/settings/save", url.Values{"currency": {"UGX"}}, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("currency=UGX = %d", rec.Code)
	}
	if v, _, _ := d.Settings.Get(t.Context(), common.KeyCurrencyOwnSymbol); v != "" {
		t.Fatalf("the KES symbol survived the change to UGX: %q", v)
	}
	if got := httpx.FormatMoney(1500, "en-GB"); got != "UGX 1,500" {
		t.Fatalf("UGX amount = %q", got)
	}
}

// The record is a shop-wide setting: a till that receives it (a pull from
// the main till, a cloud directive) loads and publishes it; a malformed
// stored value is ignored.
func TestCurrencyOwnSymbol_LoadedFromTheStore(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()
	ctx := t.Context()
	if err := d.Settings.Set(ctx, common.KeyCurrency, "KES"); err != nil {
		t.Fatal(err)
	}
	if err := d.Settings.Set(ctx, common.KeyCurrencyOwnSymbol, "KES:before:KSh"); err != nil {
		t.Fatal(err)
	}
	st := common.LoadState(ctx, d.Settings, d.Cfg)
	if st.CurrencyOwnSymbol != "KES:before:KSh" {
		t.Fatalf("loaded = %q", st.CurrencyOwnSymbol)
	}
	publishCachedSettings(ctx, d.Settings, st, false)
	if got := httpx.FormatMoney(150000, "en-GB"); got != "KSh 1,500.00" {
		t.Fatalf("published amount = %q", got)
	}
	if err := d.Settings.Set(ctx, common.KeyCurrencyOwnSymbol, "KES:before:<script>"); err != nil {
		t.Fatal(err)
	}
	st = common.LoadState(ctx, d.Settings, d.Cfg)
	if st.CurrencyOwnSymbol != "" {
		t.Fatalf("a malformed record was loaded: %q", st.CurrencyOwnSymbol)
	}
	publishCachedSettings(ctx, d.Settings, st, false)
	if got := httpx.FormatMoney(150000, "en-GB"); got != "KES 1,500.00" {
		t.Fatalf("after a malformed record = %q", got)
	}
}

// The raw key/value table is a second door: a malformed record is refused.
func TestSettingsUpsert_CurrencyOwnSymbol(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()
	if rec := postForm(mux, "/api/settings/upsert", url.Values{"key": {common.KeyCurrencyOwnSymbol}, "value": {"KES:before:<b>"}}, &mgrUser); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed record = %d, want 400", rec.Code)
	}
	if v, ok, _ := d.Settings.Get(t.Context(), common.KeyCurrencyOwnSymbol); ok && v != "" {
		t.Fatalf("a malformed record was stored: %q", v)
	}
}
