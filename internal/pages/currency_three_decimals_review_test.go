package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
)

// The stored decision of a three-decimal till is read back. Before, the
// record parser refused any number above 2, so "KWD:3" was unreadable: once
// the till had a sale, the next start fell to the earlier two decimals,
// showed 1250 fils as "KWD 12.50", rewrote the record to "KWD:2" and opened
// the payment-plugin gate.
func TestCurrencyDecimalsInForce_ThreeDecimalRecordSurvivesRestarts(t *testing.T) {
	for raw, want := range map[string]int{"KWD:3": 3, "KWD:2": 2, "RWF:0": 0} {
		code, n, ok := parseCurrencyDecimalsRecord(raw)
		if !ok || n != want || code != raw[:3] {
			t.Errorf("parseCurrencyDecimalsRecord(%q) = %q %d %v, want %d", raw, code, n, ok, want)
		}
	}
	for _, bad := range []string{"KWD:4", "KWD:-1", "KWD:", "KWD:x", ":3", "KWD"} {
		if _, _, ok := parseCurrencyDecimalsRecord(bad); ok {
			t.Errorf("parseCurrencyDecimalsRecord(%q) was accepted", bad)
		}
	}

	mux, _, d := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()
	defer forgetCurrencyDecimalsForTests()
	ctx := t.Context()
	if rec := postForm(mux, "/api/settings/save", url.Values{"currency": {"KWD"}}, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("save KWD = %d (%s)", rec.Code, rec.Body.String())
	}
	if v, _, _ := d.Settings.Get(ctx, common.KeyCurrencyDecimalsInForce); v != "KWD:3" {
		t.Fatalf("stored decision after the save = %q, want KWD:3", v)
	}
	// One sale of 1.250.
	if _, err := d.Db.ExecContext(ctx, `INSERT INTO sales (id, receipt_no, status, currency, subtotal, total, created_at) VALUES ('s-kwd', 'R-KWD-1', 'completed', 'KWD', 1250, 1250, '2026-03-20 17:45:00')`); err != nil {
		t.Fatal(err)
	}
	for start := 1; start <= 3; start++ {
		forgetCurrencyDecimalsForTests() // a restart: nothing published
		st := common.LoadState(ctx, d.Settings, d.Cfg)
		if st.Currency != "KWD" {
			t.Fatalf("start %d: currency %q", start, st.Currency)
		}
		common.InitCurrencyFromState(st)
		mustSettle(t, ctx, d, st.Currency)
		publishCachedSettings(ctx, d.Settings, st, false)
		if got := httpx.FormatMoney(1250, "en-GB"); got != "KWD 1.250" {
			t.Fatalf("start %d: 1250 fils shows %q, want %q", start, got, "KWD 1.250")
		}
		if v, _, _ := d.Settings.Get(ctx, common.KeyCurrencyDecimalsInForce); v != "KWD:3" {
			t.Fatalf("start %d: stored decision = %q, want KWD:3", start, v)
		}
		if n := httpx.ActiveCurrency().Decimals; n != 3 {
			t.Fatalf("start %d: %d decimals in force, want 3", start, n)
		}
		if currencyKeepsEarlierDecimals(ctx, d.Settings, "KWD") {
			t.Fatalf("start %d: the till is taken for one that keeps the earlier two decimals", start)
		}
	}
}

// The gate's own plugin-list read fails: the tender is refused, also for
// cash, as the authorize gate itself does. A two-decimal till never reads
// the list here.
func TestPluginPaymentDecimalsGate_ReadFaultRefuses(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	defer httpx.SnapshotStateForTests()()
	st := dp.UpdateState(func(s *common.RuntimeState) { s.Currency = "KWD" })
	common.InitCurrencyFromState(st)
	httpx.InitCurrencyDecimalsInForce("KWD", 3)
	if _, err := dp.Db.Exec(`DROP TABLE plugin_entries`); err != nil {
		t.Fatal(err)
	}
	cash := []pos.PaymentInput{{MethodID: "cash"}}
	if err := pluginPaymentDecimalsGate(t.Context(), dp, cash); err == nil {
		t.Fatal("a failed plugin-list read let the tender through on a three-decimal till")
	}
	httpx.InitCurrencyDecimalsInForce("KWD", 2)
	if err := pluginPaymentDecimalsGate(t.Context(), dp, cash); err != nil {
		t.Fatalf("a two-decimal till read the plugin list in this gate: %v", err)
	}
}

func postPluginRefund(t *testing.T, mux *http.ServeMux, receiptNo string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/refund", strings.NewReader("receipt="+receiptNo+"&qty_0=2&method=demopay"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// A refund is in the SALE's currency. A payment plugin is asked to refund
// only when the sale's currency is not written with three decimals.
func TestRefund_ThreeDecimalSaleNeverReachesAPaymentPlugin(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp, _ := newRefundTestDeps(t)
	t.Cleanup(func() { plugins.SharedBus(dp.Db).ResetSubscribers() })
	defer httpx.SnapshotStateForTests()()
	st := dp.UpdateState(func(s *common.RuntimeState) { s.Currency = "KWD" })
	common.InitCurrencyFromState(st)
	httpx.InitCurrencyDecimalsInForce("KWD", 3)
	refunds, _ := seedCannotSignCardPlugin(t, dp, nil)
	_, receiptNo := seedCompletedSaleForRefund(t, dp)
	if _, err := dp.Db.Exec(`UPDATE sales SET currency = 'KWD'`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`UPDATE payments SET currency = 'KWD'`); err != nil {
		t.Fatal(err)
	}

	rec := postPluginRefund(t, mux, receiptNo)
	if rec.Code != http.StatusConflict {
		t.Fatalf("plugin refund of a KWD sale = %d (%.300s), want 409", rec.Code, rec.Body.String())
	}
	if want := httpx.T("en", "refund.error.plugin_three_decimals"); want == "refund.error.plugin_three_decimals" || !strings.Contains(rec.Body.String(), want) {
		t.Errorf("refusal text = %.300q, want %q", rec.Body.String(), want)
	}
	if n := len(refunds()); n != 0 {
		t.Fatalf("the plugin was asked to refund %d time(s) in a three-decimal currency", n)
	}
	if n := countRows(t, dp, `SELECT COUNT(*) FROM sales WHERE sale_type = 'return'`); n != 0 {
		t.Fatalf("returns = %d, want 0", n)
	}
}

// The same sale on a till that keeps the earlier two decimals for the code
// is a two-decimal sale: the plugin is asked as before.
func TestRefund_LegacyTwoDecimalDinarSaleStillReachesThePaymentPlugin(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp, _ := newRefundTestDeps(t)
	t.Cleanup(func() { plugins.SharedBus(dp.Db).ResetSubscribers() })
	defer httpx.SnapshotStateForTests()()
	st := dp.UpdateState(func(s *common.RuntimeState) { s.Currency = "KWD" })
	common.InitCurrencyFromState(st)
	httpx.InitCurrencyDecimalsInForce("KWD", 2)
	refunds, _ := seedCannotSignCardPlugin(t, dp, nil)
	_, receiptNo := seedCompletedSaleForRefund(t, dp)
	if _, err := dp.Db.Exec(`UPDATE sales SET currency = 'KWD'`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`UPDATE payments SET currency = 'KWD'`); err != nil {
		t.Fatal(err)
	}
	rec := postPluginRefund(t, mux, receiptNo)
	if n := len(refunds()); n != 1 {
		t.Fatalf("plugin refunds = %d (answer %d %.300s), want 1", n, rec.Code, rec.Body.String())
	}
}

// The rule itself: the sale's currency decides, not the till's.
func TestSaleCurrencyDecimals(t *testing.T) {
	defer httpx.SnapshotStateForTests()()
	httpx.InitCurrency("KWD")
	httpx.InitCurrencyDecimalsInForce("KWD", 3)
	for code, want := range map[string]int{"KWD": 3, "": 3, "GBP": 2, "BHD": 3, "RWF": 0, "ZZZ": 2} {
		if got := saleCurrencyDecimals(code); got != want {
			t.Errorf("on a KWD till, saleCurrencyDecimals(%q) = %d, want %d", code, got, want)
		}
	}
	httpx.InitCurrencyDecimalsInForce("KWD", 2) // a till that keeps the earlier decimals
	if got := saleCurrencyDecimals("KWD"); got != 2 {
		t.Errorf("on a legacy KWD till, saleCurrencyDecimals(KWD) = %d, want 2", got)
	}
	httpx.InitCurrency("GBP")
	if got := saleCurrencyDecimals("KWD"); got != 3 {
		t.Errorf("on a GBP till, a KWD sale has %d decimals, want 3", got)
	}
}

// The refund gate's own plugin-list read fails: the refund is refused and
// nothing is refunded. A sale in a two-decimal currency never reads the
// list in this gate.
func TestRefund_ThreeDecimalGateReadFaultRefuses(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp, _ := newRefundTestDeps(t)
	t.Cleanup(func() { plugins.SharedBus(dp.Db).ResetSubscribers() })
	defer httpx.SnapshotStateForTests()()
	st := dp.UpdateState(func(s *common.RuntimeState) { s.Currency = "KWD" })
	common.InitCurrencyFromState(st)
	httpx.InitCurrencyDecimalsInForce("KWD", 3)
	refunds, _ := seedCannotSignCardPlugin(t, dp, nil)
	_, receiptNo := seedCompletedSaleForRefund(t, dp)
	if _, err := dp.Db.Exec(`UPDATE sales SET currency = 'KWD'`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`ALTER TABLE plugin_entries RENAME TO plugin_entries_gone`); err != nil {
		t.Fatal(err)
	}

	refused, err := pluginRefundRefusedForDecimals(t.Context(), dp, "KWD", "demopay")
	if err == nil || refused {
		t.Fatalf("gate with a failing plugin-list read = refused %v, err %v; want an error", refused, err)
	}
	if refused, err := pluginRefundRefusedForDecimals(t.Context(), dp, "GBP", "demopay"); err != nil || refused {
		t.Fatalf("a two-decimal sale read the plugin list in this gate: refused %v, err %v", refused, err)
	}

	rec := postPluginRefund(t, mux, receiptNo)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("refund with a failing plugin-list read = %d (%.200s), want 500", rec.Code, rec.Body.String())
	}
	if n := len(refunds()); n != 0 {
		t.Fatalf("the plugin was asked to refund %d time(s)", n)
	}
	if n := countRows(t, dp, `SELECT COUNT(*) FROM sales WHERE sale_type = 'return'`); n != 0 {
		t.Fatalf("returns = %d, want 0", n)
	}
}
