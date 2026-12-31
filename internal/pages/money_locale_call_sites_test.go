package pages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Each handler that reads a typed amount reads it by the REQUEST's locale.
// On a three-decimal till in Turkish "1,250" is one dinar and 250 fils and
// "1.250" is refused; in English the reverse. Every test below fails when
// its handler passes "" (the dot rule) instead of the request's locale.
// The item price is not here: the browser converts it and posts minor units
// (TestUtCurrency_BrowserParseFollowsTheLocaleAndRoundTrips).

// dinarTill puts the process on KWD with three decimals. Call it after the
// harness is built (several harnesses set GBP).
func dinarTill(t *testing.T) {
	t.Helper()
	t.Cleanup(httpx.SnapshotStateForTests())
	httpx.InitCurrency("KWD")
	httpx.InitCurrencyDecimalsInForce("KWD", 3)
}

func postFormAt(mux *http.ServeMux, target string, form url.Values, user *auth.User, hx bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if hx {
		req.Header.Set("HX-Request", "true")
	}
	if user != nil {
		req = auth.WithUser(req, *user)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestPromotion_ThreeDecimalAmountFollowsTheRequestLocale(t *testing.T) {
	mux, d := newPromotionsTestMux(t)
	dinarTill(t)
	manager := auth.User{ID: "m1", Role: "manager", DisplayName: "Manager"}
	create := func(lang, code, amount string) string {
		rec := postFormAt(mux, "/api/promotions?lang="+lang, url.Values{"code": {code}, "type": {"amount"}, "value_amount": {amount}}, &manager, false)
		return rec.Header().Get("Location")
	}
	value := func(code string) (v int64) {
		_ = d.Db.QueryRow(`SELECT value FROM promotions WHERE code = ?`, code).Scan(&v)
		return v
	}
	if loc := create("tr", "TRCOMMA", "1,250"); !strings.HasPrefix(loc, "/promotions") || strings.Contains(loc, "err=") || value("TRCOMMA") != 1250 {
		t.Fatalf("tr 1,250: Location %q, stored %d; want 1250", loc, value("TRCOMMA"))
	}
	if loc := create("tr", "TRDOT", "1.250"); !strings.Contains(loc, "promotions.error.value_invalid") {
		t.Fatalf("tr 1.250: Location %q, want value_invalid", loc)
	}
	if loc := create("en", "ENDOT", "1.250"); strings.Contains(loc, "err=") || value("ENDOT") != 1250 {
		t.Fatalf("en 1.250: Location %q, stored %d; want 1250", loc, value("ENDOT"))
	}
	if loc := create("en", "ENCOMMA", "1,250"); !strings.Contains(loc, "promotions.error.value_invalid") {
		t.Fatalf("en 1,250: Location %q, want value_invalid", loc)
	}
}

func TestPaymentsFee_ThreeDecimalFixedFollowsTheRequestLocale(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	dinarTill(t)
	save := func(lang, fixed string) string {
		return postFormAt(mux, "/api/settings/payments-fee?lang="+lang, url.Values{"method": {"card"}, "percent": {"1"}, "fixed": {fixed}}, &mgrUser, false).Body.String()
	}
	stored := func() int64 {
		var fee struct {
			Fixed int64 `json:"fixed"`
		}
		raw, _, _ := d.Settings.Get(t.Context(), "payments.fee.card")
		_ = json.Unmarshal([]byte(raw), &fee)
		return fee.Fixed
	}
	if body := save("tr", "0,250"); !strings.Contains(body, "✓") || stored() != 250 {
		t.Fatalf("tr 0,250: %s, stored %d; want 250", body, stored())
	}
	if body := save("tr", "0.375"); !strings.Contains(body, "range") || stored() != 250 {
		t.Fatalf("tr 0.375: %s, stored %d; want the refusal and 250 kept", body, stored())
	}
	if body := save("en", "0.375"); !strings.Contains(body, "✓") || stored() != 375 {
		t.Fatalf("en 0.375: %s, stored %d; want 375", body, stored())
	}
	if body := save("en", "0,250"); !strings.Contains(body, "range") || stored() != 375 {
		t.Fatalf("en 0,250: %s, stored %d; want the refusal and 375 kept", body, stored())
	}
}

func TestVoucherAdjust_ThreeDecimalBalanceFollowsTheRequestLocale(t *testing.T) {
	mux, d := newVoucherImportTestMux(t)
	dinarTill(t)
	repo := data.NewPOSRepo(d.Db)
	vSeed(t, repo, data.Voucher{ID: "GS-1", OriginalAmountMinor: 9000, CreatedAt: "2026-10-01T10:00:00Z"})
	adjust := func(lang, adjID, expected, newBal string) *httptest.ResponseRecorder {
		return postFormAt(mux, "/vouchers/GS-1/adjust?lang="+lang, adjForm(adjID, expected, newBal, "typo"), &vManager, true)
	}
	if rec := adjust("tr", "6f1c1b2e-6a43-4c55-9d4e-0d3f3a1d2b11", "9000", "1.250"); vBalance(t, repo, "GS-1").BalanceMinor != 9000 {
		t.Fatalf("tr 1.250 changed the balance to %d (%d %s)", vBalance(t, repo, "GS-1").BalanceMinor, rec.Code, rec.Body.String())
	}
	if rec := adjust("tr", "6f1c1b2e-6a43-4c55-9d4e-0d3f3a1d2b12", "9000", "1,250"); vBalance(t, repo, "GS-1").BalanceMinor != 1250 {
		t.Fatalf("tr 1,250: balance %d, want 1250 (%d %s)", vBalance(t, repo, "GS-1").BalanceMinor, rec.Code, rec.Body.String())
	}
	if rec := adjust("en", "6f1c1b2e-6a43-4c55-9d4e-0d3f3a1d2b13", "1250", "2,375"); vBalance(t, repo, "GS-1").BalanceMinor != 1250 {
		t.Fatalf("en 2,375 changed the balance to %d (%d %s)", vBalance(t, repo, "GS-1").BalanceMinor, rec.Code, rec.Body.String())
	}
	if rec := adjust("en", "6f1c1b2e-6a43-4c55-9d4e-0d3f3a1d2b14", "1250", "2.375"); vBalance(t, repo, "GS-1").BalanceMinor != 2375 {
		t.Fatalf("en 2.375: balance %d, want 2375 (%d %s)", vBalance(t, repo, "GS-1").BalanceMinor, rec.Code, rec.Body.String())
	}
}

func TestVoucherTopUp_ThreeDecimalAmountFollowsTheRequestLocale(t *testing.T) {
	for _, c := range []struct{ lang, good, bad string }{{"tr", "1,250", "1.250"}, {"en", "1.250", "1,250"}} {
		t.Run(c.lang, func(t *testing.T) {
			mux, dp := newTopUpTestDeps(t)
			topUpSeedVoucher(t, dp, "GS-1", 1000)
			dinarTill(t)
			topUp := func(amount string) *httptest.ResponseRecorder {
				return postFormAt(mux, "/vouchers/GS-1/top-up?lang="+c.lang, url.Values{"amount": {amount}}, &vManager, true)
			}
			if rec := topUp(c.bad); rec.Code != http.StatusBadRequest || len(dp.Engine.Lines()) != 0 {
				t.Fatalf("%s %s = %d with %d line(s), want 400 and none", c.lang, c.bad, rec.Code, len(dp.Engine.Lines()))
			}
			rec := topUp(c.good)
			lines := dp.Engine.Lines()
			if len(lines) != 1 || lines[0].PriceCents.Minor() != 1250 {
				t.Fatalf("%s %s = %d (%s), basket %+v; want one line of 1250", c.lang, c.good, rec.Code, rec.Body.String(), lines)
			}
		})
	}
}

func TestTender_ThreeDecimalCashGivenFollowsTheRequestLocale(t *testing.T) {
	for _, c := range []struct{ lang, good, bad string }{{"tr", "5,250", "5.250"}, {"en", "5.250", "5,250"}} {
		t.Run(c.lang, func(t *testing.T) {
			mux, dp := newFiscalSignDeps(t)
			t.Cleanup(plugins.SharedBus(dp.Db).ResetSubscribers)
			dinarTill(t)
			if _, err := dp.Engine.Scan("ABC"); err != nil {
				t.Fatal(err)
			}
			tender := func(given string) *httptest.ResponseRecorder {
				return postFormAt(mux, "/api/pos/tender?lang="+c.lang, url.Values{"method": {"cash"}, "given": {given}}, nil, false)
			}
			if rec := tender(c.bad); rec.Code != http.StatusBadRequest || countRows(t, dp, "SELECT COUNT(*) FROM sales") != 0 {
				t.Fatalf("%s given=%s = %d, sales %d; want 400 and no sale", c.lang, c.bad, rec.Code, countRows(t, dp, "SELECT COUNT(*) FROM sales"))
			}
			rec := tender(c.good)
			var amount int64
			if err := dp.Db.QueryRow(`SELECT amount FROM payments`).Scan(&amount); err != nil || amount != 5250 {
				t.Fatalf("%s given=%s: amount %d, %v (%d: %s); want 5250", c.lang, c.good, amount, err, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestPluginSettings_ThreeDecimalMoneyFollowsTheRequestLocale(t *testing.T) {
	f := setupV2Plugin(t, nil)
	dinarTill(t)
	save := func(lang, fee string) *httptest.ResponseRecorder {
		form := validV2Form()
		form.Set("setting_fee", fee)
		return postFormAt(f.mux, "/api/plugins/p1/settings?lang="+lang, form, nil, true)
	}
	if rec := save("tr", "1,250"); rec.Code != http.StatusOK || f.raw(t, "fee") != "1250" {
		t.Fatalf("tr 1,250 = %d, stored %s; want 1250 (%s)", rec.Code, f.raw(t, "fee"), rec.Body.String())
	}
	if rec := save("tr", "2.375"); rec.Code == http.StatusOK || f.raw(t, "fee") != "1250" {
		t.Fatalf("tr 2.375 = %d, stored %s; want a refusal and 1250 kept", rec.Code, f.raw(t, "fee"))
	}
	if rec := save("en", "2.375"); rec.Code != http.StatusOK || f.raw(t, "fee") != "2375" {
		t.Fatalf("en 2.375 = %d, stored %s; want 2375 (%s)", rec.Code, f.raw(t, "fee"), rec.Body.String())
	}
	if rec := save("en", "1,250"); rec.Code == http.StatusOK || f.raw(t, "fee") != "2375" {
		t.Fatalf("en 1,250 = %d, stored %s; want a refusal and 2375 kept", rec.Code, f.raw(t, "fee"))
	}
	// The stored amount is prefilled in the page's own separator.
	get := func(lang string) string {
		rec := httptest.NewRecorder()
		f.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/plugins/p1/settings?lang="+lang, nil))
		return rec.Body.String()
	}
	if tag := inputTag(t, get("tr"), "setting_fee"); !strings.Contains(tag, `value="2,375"`) || !strings.Contains(tag, `pattern="[0-9٠-٩۰-۹]+([,٫][0-9٠-٩۰-۹]{1,3}|\.[0-9٠-٩۰-۹]{1,2})?"`) {
		t.Fatalf("tr page: %s", tag)
	}
	if tag := inputTag(t, get("en"), "setting_fee"); !strings.Contains(tag, `value="2.375"`) || !strings.Contains(tag, `pattern="[0-9٠-٩۰-۹]+([.٫][0-9٠-٩۰-۹]{1,3}|,[0-9٠-٩۰-۹]{1,2})?"`) {
		t.Fatalf("en page: %s", tag)
	}
}
