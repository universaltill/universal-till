package pages

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/paybroker"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Owner report 2026-12-23 (live card test): a card sale refunded from the
// Journal was recorded as cash, because the refund screen preselected cash and
// the server turned an empty method into cash. The card was never refunded.
// The screen now starts on the sale's own method; cash for a card sale is a
// choice the cashier makes, with a warning line.
//
// Rig (newChoiceRig): one line ABC, 2 x 100 + 20% tax = 240; qty_0=1 is 120.

// returnMethods lists the payment method of every recorded return, in order.
func returnMethods(t *testing.T, r *refCardRig) []string {
	t.Helper()
	rows, err := r.dp.Db.Query(`SELECT p.method_id FROM payments p JOIN sales s ON s.id = p.sale_id WHERE s.sale_type = 'return' ORDER BY p.rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

const (
	cashWarningMarker = `data-testid="refund-cash-warning"`
	recordOnlyMarker  = `data-testid="refund-record-only-warning"`
)

var pageOptions = regexp.MustCompile(`<option [^>]*>[^<]*</option>`)

// tagOf is the opening tag that carries marker.
func tagOf(t *testing.T, page, marker string) string {
	t.Helper()
	i := strings.Index(page, marker)
	if i < 0 {
		t.Fatalf("page lacks %s", marker)
	}
	tag := page[strings.LastIndex(page[:i], "<"):]
	return tag[:strings.Index(tag, ">")]
}

func TestRefundPage_CardSaleStartsOnCard_SubmitReachesPluginRefundHook(t *testing.T) {
	rig := newChoiceRig(t)
	rig.sell(t, `[{"method":"demopay","amount":240}]`)
	receipt := rig.receiptNo(t, 1)

	page := getRefundPage(t, rig, receipt)
	f := formFromPage(t, page, receipt)
	if f.Get("method") != "demopay" {
		t.Fatalf("preselected method = %q, want demopay (the sale's own method)", f.Get("method"))
	}
	// Submit the form exactly as rendered: what a cashier who only taps Refund sends.
	if rec := rig.postRefundValues(t, f); rec.Code != http.StatusOK {
		t.Fatalf("refund = %d %s", rec.Code, rec.Body.String())
	}
	calls := rig.refunds()
	if len(calls) != 1 {
		t.Fatalf("payment.demopay.refund calls = %d, want 1", len(calls))
	}
	op, _ := calls[0]["original_payments"].([]any)
	if len(op) != 1 || op[0].(map[string]any)["transaction_ref"] != "pi_1" {
		t.Fatalf("original_payments = %v, want the sale's own reference pi_1", calls[0]["original_payments"])
	}
	if got := returnMethods(t, rig); len(got) != 1 || got[0] != "demopay" {
		t.Fatalf("return payment methods = %v, want [demopay]", got)
	}
}

func TestRefundPage_CashSaleStartsOnCash_NoWarning(t *testing.T) {
	rig := newChoiceRig(t)
	rig.sell(t, `[{"method":"cash","amount":240}]`)
	receipt := rig.receiptNo(t, 1)
	page := getRefundPage(t, rig, receipt)
	if m := formFromPage(t, page, receipt).Get("method"); m != "cash" {
		t.Fatalf("preselected method = %q, want cash", m)
	}
	if strings.Contains(page, cashWarningMarker) {
		t.Fatal("a cash sale needs no cash warning")
	}
	if strings.Contains(page, `<option value="" disabled`) {
		t.Fatal("a cash sale needs no method question")
	}
}

func TestRefundPage_CardSaleCarriesHiddenCashWarning(t *testing.T) {
	rig := newChoiceRig(t)
	rig.sell(t, `[{"method":"demopay","amount":240}]`)
	page := getRefundPage(t, rig, rig.receiptNo(t, 1))
	i := strings.Index(page, cashWarningMarker)
	if i < 0 {
		t.Fatal("a card sale's refund screen must carry the cash warning line")
	}
	tag := page[strings.LastIndex(page[:i], "<"):]
	tag = tag[:strings.Index(tag, ">")]
	if !strings.Contains(tag, " hidden") {
		t.Fatalf("the warning starts hidden (card is preselected): %s", tag)
	}
	// The text names the method the money would have gone back to.
	want := strings.Split(enText(t, "refund.warning.cash_not_original"), "%s")[0]
	if !strings.Contains(html2text(page[i:]), want) {
		t.Fatalf("warning text %q not on the page", want)
	}
}

// html2text unescapes just enough for a text assertion.
func html2text(s string) string {
	return strings.NewReplacer("&#39;", "'", "&amp;", "&", "&#34;", `"`).Replace(s)
}

func TestRefundPage_SplitSaleAsksForMethod(t *testing.T) {
	rig := newChoiceRig(t)
	rig.sell(t, `[{"method":"cash","amount":120},{"method":"demopay","amount":120}]`)
	receipt := rig.receiptNo(t, 1)
	page := getRefundPage(t, rig, receipt)
	if m := formFromPage(t, page, receipt).Get("method"); m != "" {
		t.Fatalf("preselected method = %q, want none: the till cannot know which part is coming back", m)
	}
	for _, want := range []string{`<select name="method" required`, `<option value="" disabled selected>`} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %s", want)
		}
	}
	if strings.Contains(page, cashWarningMarker) {
		t.Error("part of this sale was paid in cash: cash is one of its own methods, no warning")
	}
}

func TestRefundPage_OnlyPaymentWithMoneyLeftIsPreselected(t *testing.T) {
	rig := newChoiceRig(t)
	rig.sell(t, `[{"method":"demopay","amount":120},{"method":"demopay","amount":120}]`)
	receipt := rig.receiptNo(t, 1)
	ids := legPaymentIDs(t, rig, receipt)

	page := getRefundPage(t, rig, receipt)
	f := formFromPage(t, page, receipt)
	if f.Get("method") != "demopay" {
		t.Fatalf("preselected method = %q, want demopay", f.Get("method"))
	}
	if f.Get("refund_leg") != "" {
		t.Fatalf("refund_leg = %q, want no pick while two payments have money left", f.Get("refund_leg"))
	}

	if rec := rig.postRefundLeg(t, receipt, 1, ids[0], "demopay"); rec.Code != http.StatusOK {
		t.Fatalf("refund: %d %s", rec.Code, rec.Body.String())
	}
	f = formFromPage(t, getRefundPage(t, rig, receipt), receipt)
	if f.Get("refund_leg") != ids[1] {
		t.Fatalf("refund_leg = %q, want %q (the only payment with money left)", f.Get("refund_leg"), ids[1])
	}
}

func TestRefund_EmptyMethodOnNonCashSale_Refused400(t *testing.T) {
	for name, payments := range map[string]string{
		"card":  `[{"method":"demopay","amount":240}]`,
		"split": `[{"method":"cash","amount":120},{"method":"demopay","amount":120}]`,
	} {
		t.Run(name, func(t *testing.T) {
			rig := newChoiceRig(t)
			rig.sell(t, payments)
			rec := rig.postRefundValues(t, url.Values{"receipt": {rig.receiptNo(t, 1)}, "qty_0": {"1"}})
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("code = %d, want 400: %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(bodyText(rec), enText(t, "refund.error.method_required")) {
				t.Fatalf("body = %q, want the choose-a-method message", rec.Body.String())
			}
			if n := returnCount(t, rig); n != 0 {
				t.Fatalf("returns = %d, want 0", n)
			}
			if n := len(rig.refunds()); n != 0 {
				t.Fatalf("refund hook calls = %d, want 0", n)
			}
		})
	}
}

func TestRefund_EmptyMethodOnCashSale_StaysCash(t *testing.T) {
	rig := newChoiceRig(t)
	rig.sell(t, `[{"method":"cash","amount":240}]`)
	rec := rig.postRefundValues(t, url.Values{"receipt": {rig.receiptNo(t, 1)}, "qty_0": {"1"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d: %s", rec.Code, rec.Body.String())
	}
	if got := returnMethods(t, rig); len(got) != 1 || got[0] != "cash" {
		t.Fatalf("return payment methods = %v, want [cash]", got)
	}
}

// The shape of the reported sale: a payment entry whose credential stays in
// the cloud (connect.custody "relay", connect.relay_refund). The refund form,
// submitted as rendered, must reach payment.<key>.refund with the original
// payment's own reference, bound to it by core. The entry key is made up.
func TestRefund_RelayCardSale_RenderedFormReachesRefundHookBoundToOriginalPayment(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	dp.AuthSvc = auth.NewService(dp.Db)
	registerRefund(mux, dp)
	rig := &refCardRig{mux: mux, dp: dp}
	rig.exec(t, `UPDATE inventory SET quantity = 100000 WHERE id = 'inv1'`)
	rp := seedReaderPlugin(t, dp, "com.test.relaypay", "relayx", false)
	if _, err := dp.Db.Exec(`UPDATE plugin_entries SET config_json = ? WHERE key = 'relayx'`, relayEntryConfig); err != nil {
		t.Fatal(err)
	}
	// As after a real install: the entry has its own named method row, next to
	// the built-in record-only "card" method (seeded, never asks a provider).
	rig.exec(t, `INSERT INTO payment_methods (id, name, type, is_active, sort_order, plugin_id) VALUES ('relayx', 'Card (Relay)', 'card', 1, 100, 'com.test.relaypay')`)
	if n := countRows(t, dp, `SELECT COUNT(*) FROM payment_methods WHERE id = 'card' AND is_active = 1`); n != 1 {
		t.Fatalf("built-in card method rows = %d, want 1", n)
	}
	wireProviderSource(dp)
	t.Cleanup(func() {
		paybroker.SetProviderSource(testProviderSource)
		paybroker.SetCustodySource(nil)
		paybroker.SetRelayRefundSource(nil)
	})
	var mu sync.Mutex
	var bindings []paybroker.Binding
	rp.onRefund = func(ctx context.Context, _ plugins.Event) error {
		if b, ok := paybroker.BindingFrom(ctx); ok {
			mu.Lock()
			bindings = append(bindings, b)
			mu.Unlock()
		}
		return nil
	}

	rig.sell(t, `[{"method":"relayx","amount":120}]`)
	receipt := rig.receiptNo(t, 1)
	var saleRef string
	if err := dp.Db.QueryRow(`SELECT COALESCE(p.trace_id,'') FROM payments p JOIN sales s ON s.id = p.sale_id WHERE s.receipt_no = ?`, receipt).Scan(&saleRef); err != nil || saleRef == "" {
		t.Fatalf("the sale's payment reference = %q, %v", saleRef, err)
	}

	page := getRefundPage(t, rig, receipt)
	f := formFromPage(t, page, receipt)
	if f.Get("method") != "relayx" {
		t.Fatalf("preselected method = %q, want relayx", f.Get("method"))
	}
	// The exact entry, under its own name; the built-in "card" is not on the
	// list at all (the sale was not paid with it).
	if !strings.Contains(page, `<option value="relayx" selected>Card (Relay)</option>`) {
		t.Fatalf("the selected option must be the entry itself, named Card (Relay): %v", pageOptions.FindAllString(page, -1))
	}
	if strings.Contains(page, `<option value="card"`) {
		t.Fatal("the built-in card method must not be offered for a sale paid by a provider entry")
	}
	if strings.Contains(page, recordOnlyMarker) {
		t.Fatal("no record-only warning: every non-cash method on the list asks the provider")
	}
	if rec := rig.postRefundValues(t, f); rec.Code != http.StatusOK {
		t.Fatalf("refund = %d %s", rec.Code, rec.Body.String())
	}
	calls := rp.refundCalls()
	if len(calls) != 1 {
		t.Fatalf("payment.relayx.refund calls = %d, want 1", len(calls))
	}
	op, _ := calls[0]["original_payments"].([]any)
	if len(op) != 1 || op[0].(map[string]any)["transaction_ref"] != saleRef {
		t.Fatalf("original_payments = %v, want reference %s", calls[0]["original_payments"], saleRef)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bindings) != 1 || bindings[0].Kind != paybroker.BindRefund || bindings[0].Provider != "relayx" ||
		bindings[0].PI != saleRef || bindings[0].MaxRefundMinor != 120 {
		t.Fatalf("refund binding = %+v, want one bound to %s for 120", bindings, saleRef)
	}
	if got := returnMethods(t, rig); len(got) != 1 || got[0] != "relayx" {
		t.Fatalf("return payment methods = %v, want [relayx]", got)
	}
	if n := countRows(t, dp, `SELECT COUNT(*) FROM payment_leg_journal WHERE request_id LIKE 'refund:%' AND state = 'settled'`); n != 1 {
		t.Fatalf("settled refund journal rows = %d, want 1", n)
	}
}

// Coordinator note 2026-12-23: a method that asks no provider (the built-in
// "card", or an entry whose plugin is gone) only records the refund. On a sale
// that was paid through a provider the screen says so when it is picked.
func TestRefundPage_RecordOnlyMethodOnProviderPaidSale_Warns(t *testing.T) {
	rig := newChoiceRig(t)
	rig.sell(t, `[{"method":"card","amount":120},{"method":"demopay","amount":120}]`)
	receipt := rig.receiptNo(t, 1)
	page := getRefundPage(t, rig, receipt)
	if m := formFromPage(t, page, receipt).Get("method"); m != "" {
		t.Fatalf("preselected method = %q, want none (two methods)", m)
	}
	var card, demo string
	for _, o := range pageOptions.FindAllString(page, -1) {
		switch {
		case strings.Contains(o, `value="card"`):
			card = o
		case strings.Contains(o, `value="demopay"`):
			demo = o
		}
	}
	if !strings.Contains(card, "data-record-only") {
		t.Fatalf("the built-in card option must be marked record-only: %q", card)
	}
	if demo == "" || strings.Contains(demo, "data-record-only") {
		t.Fatalf("the provider's option must not be marked record-only: %q", demo)
	}
	if tag := tagOf(t, page, recordOnlyMarker); !strings.Contains(tag, " hidden") {
		t.Fatalf("the record-only warning starts hidden (nothing picked yet): %s", tag)
	}
	if !strings.Contains(html2text(page), enText(t, "refund.warning.record_only")) {
		t.Fatal("record-only warning text not on the page")
	}
}

func TestRefundPage_ProviderGone_PreselectedMethodWarnsRecordOnly(t *testing.T) {
	rig := newChoiceRig(t)
	rig.sell(t, `[{"method":"demopay","amount":240}]`)
	receipt := rig.receiptNo(t, 1)
	if page := getRefundPage(t, rig, receipt); strings.Contains(page, recordOnlyMarker) {
		t.Fatal("while the provider is installed there is nothing record-only on a card sale")
	}
	rig.exec(t, `UPDATE plugin_entries SET is_active = 0 WHERE key = 'demopay'`)
	page := getRefundPage(t, rig, receipt)
	if m := formFromPage(t, page, receipt).Get("method"); m != "demopay" {
		t.Fatalf("preselected method = %q, want demopay", m)
	}
	if tag := tagOf(t, page, recordOnlyMarker); strings.Contains(tag, " hidden") {
		t.Fatalf("the preselected method asks no provider any more: the warning must show at once: %s", tag)
	}
}
