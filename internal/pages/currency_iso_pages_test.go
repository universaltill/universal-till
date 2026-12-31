package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
)

// A currency without a denominations list (RWF until its list is verified,
// every generic ISO entry): shift close asks for the counted total only. No
// empty per-note grid, and no count-protocol field that could only ever be
// empty.
func TestShiftsPage_NoDenominationGridWithoutDenominations(t *testing.T) {
	mux, dp := newShiftsPageTestDeps(t)
	ctx := t.Context()
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO registers(id,name,is_active) VALUES('reg1','Front Till',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO shifts(id,register_id,cashier_id,opened_at,opening_cash) VALUES('shift1','reg1','user1','2026-01-01T09:00:00Z',5000)`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { httpx.InitCurrency("GBP") })
	get := func() string {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/shifts", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /shifts = %d", rec.Code)
		}
		return rec.Body.String()
	}

	for _, code := range []string{"RWF", "KES"} {
		httpx.InitCurrency(code)
		body := get()
		for _, gone := range []string{`id="denom-grid"`, `class="denom-count"`, `name="count_protocol"`} {
			if strings.Contains(body, gone) {
				t.Errorf("%s has no denominations, yet /shifts renders %s", code, gone)
			}
		}
		// The single counted total is still there, required, in the
		// currency's own decimals.
		if !strings.Contains(body, `id="closing-cash"`) || !strings.Contains(body, `name="closing_cash"`) {
			t.Errorf("%s: the counted-cash total field is missing", code)
		}
	}
	httpx.InitCurrency("RWF")
	if body := get(); !strings.Contains(body, `pattern="[0-9٠-٩۰-۹]+" data-money-local required`) {
		t.Errorf("RWF: the counted-cash field must take whole francs only")
	}
	httpx.InitCurrency("GBP")
	if body := get(); !strings.Contains(body, `id="denom-grid"`) || !strings.Contains(body, `name="count_protocol"`) {
		t.Error("GBP lost its denominations grid")
	}
}

// First-run setup offers the same currency list as Settings, and a shop
// whose country has no tile ("Other") can sell in its own currency.
func TestSetupWizard_AnyOfferedISOCurrency(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()

	body := getSetup(mux, "?lang=en", "en").Body.String()
	for _, want := range []string{
		`id="setup-currency-search"`, `data-testid="setup-currency-grid"`,
		`data-currency-tile value="RWF"`, `data-currency-tile value="KES"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("setup wizard lacks %q", want)
		}
	}
	if !strings.Contains(body, `data-currency-tile value="KWD"`) {
		t.Error("the setup wizard lacks the three-decimal Kuwaiti dinar")
	}
	if strings.Contains(body, `data-currency-tile value="CLF"`) {
		t.Error("a fund code is offered in the setup wizard")
	}
	// The wizard runs on a touchscreen: the currency is chosen from tiles,
	// never from a native drop-down (the language list on step 1 is the one
	// drop-down the wizard has).
	if n := strings.Count(body, "<select"); n != 1 || !strings.Contains(body, `id="setup-language"`) {
		t.Errorf("setup wizard has %d native drop-downs, want only the language one", n)
	}

	rec := postForm(mux, "/api/setup", url.Values{
		"pin": {"2468"}, "pin_confirm": {"2468"},
		"country": {"OTHER"}, "currency": {"RWF"}, "currency_touched": {"1"},
		"tax_rate_pct": {"18"}, "tax_inclusive": {"on"},
		"store_name": {"Corner Shop"}, "till_name": {"Till 1"}, "city": {"Kigali"},
	}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("wizard setup: code=%d body=%s", rec.Code, rec.Body.String())
	}
	st := d.CurrentState()
	if st.Currency != "RWF" || st.Country != "OTHER" || st.TaxRateBP != 1800 {
		t.Fatalf("state = currency %q country %q tax %d, want RWF OTHER 1800", st.Currency, st.Country, st.TaxRateBP)
	}
	if got := httpx.FormatMoney(1500, "en-GB"); got != "FRw 1,500" {
		t.Fatalf("1500 after setup = %q, want %q", got, "FRw 1,500")
	}
}

// A fixed-amount promotion's list column writes the amount in the shop's
// currency: 500 francs is "FRw 500", never "5.00".
func TestPromotionView_AmountInShopCurrency(t *testing.T) {
	t.Cleanup(func() { httpx.InitCurrency("GBP") })
	httpx.InitCurrency("RWF")
	if got := newPromotionView(data.PromotionAdmin{Type: "amount", Value: 500}, "en-GB").ValueDisplay; got != "FRw 500" {
		t.Errorf("RWF promotion amount = %q, want %q", got, "FRw 500")
	}
	httpx.InitCurrency("GBP")
	if got := newPromotionView(data.PromotionAdmin{Type: "amount", Value: 500}, "en-GB").ValueDisplay; got != "£5.00" {
		t.Errorf("GBP promotion amount = %q, want %q", got, "£5.00")
	}
}
