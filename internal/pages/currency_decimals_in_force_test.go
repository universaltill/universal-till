package pages

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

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
	t.Cleanup(forgetCurrencyDecimalsForTests)
	forgetCurrencyDecimalsForTests()
	ctx := t.Context()
	if err := d.Settings.Set(ctx, common.KeyCurrency, "RWF"); err != nil {
		t.Fatal(err)
	}
	st := d.UpdateState(func(s *common.RuntimeState) { s.Currency = "RWF" })
	if _, err := d.Db.ExecContext(ctx, `INSERT INTO sales (id, receipt_no, status, subtotal, total, created_at) VALUES ('s1', 'R-1', 'completed', 150000, 150000, '2026-03-20 17:45:00')`); err != nil {
		t.Fatal(err)
	}

	common.InitCurrencyFromState(st)
	mustSettle(t, ctx, d, st.Currency)
	if got := httpx.FormatMoney(150000, "en-GB"); got != "RWF 1,500.00" {
		t.Fatalf("upgraded till shows %q, want %q", got, "RWF 1,500.00")
	}
	if v, _, _ := d.Settings.Get(ctx, common.KeyCurrencyDecimalsInForce); v != "RWF:2" {
		t.Fatalf("stored decision = %q, want %q", v, "RWF:2")
	}

	// Restart: the process state is gone, the stored decision is read back,
	// even if the sales were to disappear (a restore, a prune).
	forgetCurrencyDecimalsForTests()
	if _, err := d.Db.ExecContext(ctx, `DELETE FROM sales`); err != nil {
		t.Fatal(err)
	}
	mustSettle(t, ctx, d, st.Currency)
	if got := httpx.FormatMoney(150000, "en-GB"); got != "RWF 1,500.00" {
		t.Fatalf("after restart the till shows %q, want %q", got, "RWF 1,500.00")
	}

	// Saving the SAME currency again is refused: the stored amounts would
	// read a hundred times larger. Nothing changes.
	for _, post := range []struct {
		path string
		form url.Values
	}{
		{"/api/settings/save", url.Values{"currency": {"RWF"}}},
		{"/api/settings/upsert", url.Values{"key": {common.KeyCurrency}, "value": {"RWF"}}},
	} {
		rec := postForm(mux, post.path, post.form, &mgrUser)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "RWF") {
			t.Fatalf("%s with the same currency on a legacy till = %d %q, want 409 with a message naming RWF", post.path, rec.Code, rec.Body.String())
		}
	}
	if got := httpx.FormatMoney(150000, "en-GB"); got != "RWF 1,500.00" {
		t.Fatalf("after the refused save the till shows %q, want %q", got, "RWF 1,500.00")
	}
	if v, _, _ := d.Settings.Get(ctx, common.KeyCurrencyDecimalsInForce); v != "RWF:2" {
		t.Fatalf("stored decision after the refused save = %q, want %q", v, "RWF:2")
	}
	// Another currency is a new choice, as before: the data file's decimals.
	if rec := postForm(mux, "/api/settings/save", url.Values{"currency": {"UGX"}}, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("save UGX = %d", rec.Code)
	}
	if got := httpx.FormatMoney(1500, "en-GB"); got != "UGX 1,500" {
		t.Fatalf("after choosing UGX: %q, want %q", got, "UGX 1,500")
	}
}

// A till without sales uses the data file's decimals, and stores that.
func TestCurrencyDecimalsInForce_FreshTillUsesWholeFrancs(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()
	ctx := t.Context()
	st := d.UpdateState(func(s *common.RuntimeState) { s.Currency = "RWF" })
	common.InitCurrencyFromState(st)
	mustSettle(t, ctx, d, st.Currency)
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
	forgetCurrencyDecimalsForTests()
	mustSettle(t, ctx, d, st.Currency)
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
	mustSettle(t, ctx, d, "GBP") // first start of this build, in pounds
	if v, _, _ := d.Settings.Get(ctx, common.KeyCurrencyDecimalsInForce); v != "GBP:2" {
		t.Fatalf("stored decision = %q, want %q", v, "GBP:2")
	}
	httpx.InitCurrency("RWF")
	mustSettle(t, ctx, d, "RWF")
	if got := httpx.FormatMoney(1500, "en-GB"); got != "FRw 1,500" {
		t.Fatalf("currency changed to RWF later: %q, want %q", got, "FRw 1,500")
	}
	if v, _, _ := d.Settings.Get(ctx, common.KeyCurrencyDecimalsInForce); v != "RWF:0" {
		t.Fatalf("stored decision = %q, want %q", v, "RWF:0")
	}
}

func mustSettle(t *testing.T, ctx context.Context, d *common.Deps, code string) {
	t.Helper()
	if err := settleCurrencyDecimals(ctx, d.Settings, d.Db, code); err != nil {
		t.Fatalf("settleCurrencyDecimals(%s): %v", code, err)
	}
}

// forgetCurrencyDecimalsForTests is a process restart: nothing published.
func forgetCurrencyDecimalsForTests() {
	httpx.InitCurrencyDecimalsInForce("", 0)
	currencyDecimalsSettledFor.Store("")
}

// A settings read fault never replaces a decision already in force: a till
// decided on whole francs keeps showing 1500 francs as "FRw 1,500" when the
// re-derive runs with a cancelled context, and a legacy till keeps its two
// decimals. Before, the fault path fell back to two decimals.
func TestCurrencyDecimalsInForce_ReadFaultKeepsThePublishedDecision(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()
	t.Cleanup(forgetCurrencyDecimalsForTests)
	forgetCurrencyDecimalsForTests()
	ctx := t.Context()
	st := d.UpdateState(func(s *common.RuntimeState) { s.Currency = "RWF" })
	common.InitCurrencyFromState(st)
	mustSettle(t, ctx, d, "RWF") // no sales: RWF:0

	dead, cancel := context.WithCancel(ctx)
	cancel()
	publishCachedSettings(dead, d.Settings, st, true)
	if err := settleCurrencyDecimals(dead, d.Settings, d.Db, "RWF"); err != nil {
		t.Fatalf("a fault with a decision in force must not be an error: %v", err)
	}
	if got := httpx.FormatMoney(1500, "en-GB"); got != "FRw 1,500" {
		t.Fatalf("after a settings read fault the till shows %q, want %q", got, "FRw 1,500")
	}
	if n := httpx.ActiveCurrency().Decimals; n != 0 {
		t.Fatalf("after a settings read fault a typed 1500 would be stored with %d decimals, want 0", n)
	}
}

// At start, with nothing decided in this process, a fault is retried and
// then refuses the start: never the earlier decimals, never a guess.
func TestCurrencyDecimalsInForce_StartRefusesOnAFault(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()
	t.Cleanup(forgetCurrencyDecimalsForTests)
	forgetCurrencyDecimalsForTests()
	if err := d.Settings.Set(t.Context(), common.KeyCurrencyDecimalsInForce, "RWF:0"); err != nil {
		t.Fatal(err)
	}
	origWait := currencyDecimalsStartWait
	currencyDecimalsStartWait = time.Millisecond // the real wait is about 10 s
	t.Cleanup(func() { currencyDecimalsStartWait = origWait })
	dead, cancel := context.WithCancel(t.Context())
	cancel()
	err := settleCurrencyDecimals(dead, d.Settings, d.Db, "RWF")
	if err == nil {
		t.Fatal("start with an unreadable decision must be refused")
	}
	if !strings.Contains(err.Error(), "RWF") {
		t.Fatalf("the refusal must name the currency: %v", err)
	}
	// The same start with a working store reads the decision.
	mustSettle(t, t.Context(), d, "RWF")
	httpx.InitCurrency("RWF")
	if got := httpx.FormatMoney(1500, "en-GB"); got != "FRw 1,500" {
		t.Fatalf("after a good start: %q, want %q", got, "FRw 1,500")
	}
}

// The record is shop-wide and is pulled from the main till. A pull that
// leaves no row (an older main till) keeps the decision in force, and the
// row is written again.
func TestCurrencyDecimalsInForce_AbsentRowKeepsThePublishedDecision(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()
	t.Cleanup(forgetCurrencyDecimalsForTests)
	forgetCurrencyDecimalsForTests()
	ctx := t.Context()
	st := d.UpdateState(func(s *common.RuntimeState) { s.Currency = "RWF" })
	common.InitCurrencyFromState(st)
	mustSettle(t, ctx, d, "RWF") // no sales: RWF:0
	if _, err := d.Db.ExecContext(ctx, `INSERT INTO sales (id, receipt_no, status, subtotal, total, created_at) VALUES ('s1', 'R-1', 'completed', 1500, 1500, '2026-03-20 17:45:00')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Db.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, common.KeyCurrencyDecimalsInForce); err != nil {
		t.Fatal(err)
	}
	publishCachedSettings(ctx, d.Settings, st, true)
	mustSettle(t, ctx, d, "RWF")
	if got := httpx.FormatMoney(1500, "en-GB"); got != "FRw 1,500" {
		t.Fatalf("after the row went missing the till shows %q, want %q", got, "FRw 1,500")
	}
	if v, _, _ := d.Settings.Get(ctx, common.KeyCurrencyDecimalsInForce); v != "RWF:0" {
		t.Fatalf("the row was not written again: %q", v)
	}
}

// The main till decides for the shop. Sales made on an additional till are
// replayed into the main till's own sales, so a main till that never sells
// itself still counts them and keeps the earlier decimals.
func TestCurrencyDecimalsInForce_MainTillCountsAdditionalTillSales(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	defer httpx.SnapshotStateForTests()()
	t.Cleanup(forgetCurrencyDecimalsForTests)
	forgetCurrencyDecimalsForTests()
	ctx := t.Context()
	if _, err := dp.Db.Exec(`INSERT INTO tills (id, name, bearer_hash) VALUES ('till-2', 'Replica', 'h2')`); err != nil {
		t.Fatal(err)
	}
	dp.UpdateState(func(s *common.RuntimeState) { s.Currency = "RWF" })
	j := lateJournalSale("rwf-1", "T2-RWF1", time.Now().Add(-10*time.Minute))
	j.Sale.Currency = "RWF"
	if applied, _, err := applyJournal(ctx, dp, "till-2", j); err != nil || !applied {
		t.Fatalf("apply sale: applied=%v err=%v", applied, err)
	}
	httpx.InitCurrency("RWF")
	mustSettle(t, ctx, dp, "RWF")
	if v, _, _ := dp.Settings.Get(ctx, common.KeyCurrencyDecimalsInForce); v != "RWF:2" {
		t.Fatalf("main till with only additional-till sales decided %q, want %q", v, "RWF:2")
	}
}
