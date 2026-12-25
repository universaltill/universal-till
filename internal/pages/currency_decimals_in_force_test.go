package pages

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// An upgraded till that already has sales under "RWF" (hand-set text,
// UT_CURRENCY or a raw settings row; earlier builds wrote it with two
// decimals) keeps two decimals: 150000 stored units stay "RWF 1,500.00".
// The decision is stored once and holds after a restart.
func TestCurrencyDecimalsInForce_UpgradedTillWithSalesKeepsTwoDecimals(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()
	ctx := t.Context()
	if err := d.Settings.Set(ctx, common.KeyCurrency, "RWF"); err != nil {
		t.Fatal(err)
	}
	st := d.UpdateState(func(s *common.RuntimeState) { s.Currency = "RWF" })
	if _, err := d.Db.ExecContext(ctx, `INSERT INTO sales (id, receipt_no, status, subtotal, total, created_at) VALUES ('s1', 'R-1', 'completed', 150000, 150000, '2026-03-20 17:45:00')`); err != nil {
		t.Fatal(err)
	}

	common.InitCurrencyFromState(st)
	settleCurrencyDecimals(ctx, d.Settings, d.Db, st.Currency)
	if got := httpx.FormatMoney(150000, "en-GB"); got != "RWF 1,500.00" {
		t.Fatalf("upgraded till shows %q, want %q", got, "RWF 1,500.00")
	}
	if v, _, _ := d.Settings.Get(ctx, common.KeyCurrencyDecimalsInForce); v != "RWF:2" {
		t.Fatalf("stored decision = %q, want %q", v, "RWF:2")
	}

	// Restart: the process state is gone, the stored decision is read back,
	// even if the sales were to disappear (a restore, a prune).
	httpx.InitCurrencyDecimalsInForce("", 0)
	if _, err := d.Db.ExecContext(ctx, `DELETE FROM sales`); err != nil {
		t.Fatal(err)
	}
	settleCurrencyDecimals(ctx, d.Settings, d.Db, st.Currency)
	if got := httpx.FormatMoney(150000, "en-GB"); got != "RWF 1,500.00" {
		t.Fatalf("after restart the till shows %q, want %q", got, "RWF 1,500.00")
	}

	// A manager who chooses the currency in the new picker gets ISO's
	// decimals from then on.
	if rec := postForm(mux, "/api/settings/save", url.Values{"currency": {"RWF"}}, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("save = %d", rec.Code)
	}
	if got := httpx.FormatMoney(150000, "en-GB"); got != "FRw 150,000" {
		t.Fatalf("after choosing RWF in the picker: %q, want %q", got, "FRw 150,000")
	}
	if v, _, _ := d.Settings.Get(ctx, common.KeyCurrencyDecimalsInForce); v != "RWF:0" {
		t.Fatalf("stored decision after the picker = %q, want %q", v, "RWF:0")
	}
}

// A till without sales uses the data file's decimals, and stores that.
func TestCurrencyDecimalsInForce_FreshTillUsesWholeFrancs(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()
	ctx := t.Context()
	st := d.UpdateState(func(s *common.RuntimeState) { s.Currency = "RWF" })
	common.InitCurrencyFromState(st)
	settleCurrencyDecimals(ctx, d.Settings, d.Db, st.Currency)
	if got := httpx.FormatMoney(150000, "en-GB"); got != "FRw 150,000" {
		t.Fatalf("fresh till shows %q, want %q", got, "FRw 150,000")
	}
	if v, _, _ := d.Settings.Get(ctx, common.KeyCurrencyDecimalsInForce); v != "RWF:0" {
		t.Fatalf("stored decision = %q, want %q", v, "RWF:0")
	}
	// Sales made afterwards do not turn it back.
	if _, err := d.Db.ExecContext(ctx, `INSERT INTO sales (id, receipt_no, status, subtotal, total, created_at) VALUES ('s1', 'R-1', 'completed', 1500, 1500, '2026-03-20 17:45:00')`); err != nil {
		t.Fatal(err)
	}
	httpx.InitCurrencyDecimalsInForce("", 0)
	settleCurrencyDecimals(ctx, d.Settings, d.Db, st.Currency)
	if got := httpx.FormatMoney(1500, "en-GB"); got != "FRw 1,500" {
		t.Fatalf("after restart with sales: %q, want %q", got, "FRw 1,500")
	}
}

// The picker's options carry the ISO country names for the search.
func TestSettingsPage_CurrencyOptionsCarryCountryNames(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()
	body := getAs(mux, "/settings", &mgrUser).Body.String()
	i := strings.Index(body, `<option value="RWF"`)
	if i < 0 || !strings.Contains(body[i:i+200], "RWANDA") {
		t.Error("the RWF option does not carry its country name for the search")
	}
}

// A till with sales in pounds whose currency is changed afterwards (on this
// till or pulled from its main till) uses the data file's decimals for the
// new currency: the earlier-decimals rule is only for the first start of
// this build.
func TestCurrencyDecimalsInForce_CurrencyChangedLaterUsesTheFile(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()
	ctx := t.Context()
	if _, err := d.Db.ExecContext(ctx, `INSERT INTO sales (id, receipt_no, status, subtotal, total, created_at) VALUES ('s1', 'R-1', 'completed', 250, 250, '2026-03-20 17:45:00')`); err != nil {
		t.Fatal(err)
	}
	settleCurrencyDecimals(ctx, d.Settings, d.Db, "GBP") // first start of this build, in pounds
	if v, _, _ := d.Settings.Get(ctx, common.KeyCurrencyDecimalsInForce); v != "GBP:2" {
		t.Fatalf("stored decision = %q, want %q", v, "GBP:2")
	}
	httpx.InitCurrency("RWF")
	settleCurrencyDecimals(ctx, d.Settings, d.Db, "RWF")
	if got := httpx.FormatMoney(1500, "en-GB"); got != "FRw 1,500" {
		t.Fatalf("currency changed to RWF later: %q, want %q", got, "FRw 1,500")
	}
	if v, _, _ := d.Settings.Get(ctx, common.KeyCurrencyDecimalsInForce); v != "RWF:0" {
		t.Fatalf("stored decision = %q, want %q", v, "RWF:0")
	}
}
