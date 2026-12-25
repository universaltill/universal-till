package pages

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ADR-0136 D9.8: the provider did not confirm a refund. A manager who checked
// there says what happened; the till never asks the provider again.

func unknownRefundRig(t *testing.T) (rig *refCardRig, receipt string, leg data.LegEntry) {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	rig = newRefCardRig(t, func(int) string { return `"pi_1"` }, "")
	registerLegAttention(rig.mux, rig.dp)
	seedOperatorWithPIN(t, rig.dp.AuthSvc)
	receipt = rig.sellOne(t)
	rig.setRefundError(refundCode("outcome_unknown"))
	rig.postRefund(t, receipt, "att-1")
	refundErrOverrides.Delete(rig.dp.Db)
	return rig, receipt, rig.refundLegs(t, data.LegUnknown)[0]
}

// decide answers with the manager's PIN. "refunded" and "not_refunded" are what a
// manager says who reads the matching total at the provider: what is booked, with
// or without this refund. A refund the provider confirmed needs no total.
func (r *refCardRig) decide(t *testing.T, id, decision string) *httptest.ResponseRecorder {
	t.Helper()
	post := func(form url.Values) *httptest.ResponseRecorder {
		form.Set("request_id", id)
		req := httptest.NewRequest(http.MethodPost, "/api/pay/legs/resolve", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		r.mux.ServeHTTP(rec, req)
		return rec
	}
	facts, err := data.NewPaymentLegJournalRepo(r.dp.Db).RefundFacts(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if facts.Confirmed || (decision != "refunded" && decision != "not_refunded") {
		return post(url.Values{"decision": {decision}, "override_pin": {"2468"}})
	}
	leg := r.lastLeg(t, id)
	sale, _ := data.RefundLegOriginalSale(id)
	var total int64
	if err := r.dp.Db.QueryRow(`SELECT COALESCE(SUM(p.amount), 0) FROM sale_links k JOIN sales s ON s.id = k.sale_id JOIN payments p ON p.sale_id = s.id
		WHERE k.original_sale_id = ? AND s.sale_type = 'return' AND s.status = 'completed' AND p.method_id = ?`, sale, leg.MethodID).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if decision == "refunded" {
		total += leg.AmountMinor
	}
	typed := strings.TrimSpace(minorToDecimal(total, saleCurrencyDecimals(leg.Currency)))
	dialog := post(url.Values{"decision": {"total"}, "provider_total": {typed}})
	seen := regexp.MustCompile(`name="total_seen" value="([^"]+)"`).FindStringSubmatch(html.UnescapeString(dialog.Body.String()))
	if seen == nil {
		return dialog
	}
	return post(url.Values{"decision": {"total"}, "provider_total": {typed}, "total_seen": {seen[1]}, "override_pin": {"2468"}})
}

func (r *refCardRig) returns(t *testing.T) int {
	t.Helper()
	var n int
	if err := r.dp.Db.QueryRow(`SELECT COUNT(*) FROM sales WHERE sale_type = 'return' AND status = 'completed'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (r *refCardRig) lastLeg(t *testing.T, id string) data.LegEntry {
	t.Helper()
	e, _, err := data.NewPaymentLegJournalRepo(r.dp.Db).Latest(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (r *refCardRig) stock(t *testing.T) float64 {
	t.Helper()
	var q float64
	if err := r.dp.Db.QueryRow(`SELECT quantity FROM inventory WHERE id = 'inv1'`).Scan(&q); err != nil {
		t.Fatal(err)
	}
	return q
}

func TestRefundDecision_RefundedBooksTheReturnWithoutTheProvider(t *testing.T) {
	rig, receipt, leg := unknownRefundRig(t)
	before := rig.stock(t)
	rec := rig.decide(t, leg.RequestID, "refunded")
	if rec.Code != http.StatusOK || rig.returns(t) != 1 {
		t.Fatalf("decide = %d, returns = %d: %s", rec.Code, rig.returns(t), bodyText(rec))
	}
	if n := len(rig.refunds()); n != 1 {
		t.Errorf("provider calls = %d, want only the first one", n)
	}
	if got := rig.stock(t); got != before+1 {
		t.Errorf("stock = %v, want %v", got, before+1)
	}
	if got := rig.lastLeg(t, leg.RequestID); got.State != data.LegSettled || got.Reason != data.LegReasonManagerRefunded || got.SaleID == "" {
		t.Errorf("leg = %s/%s sale %q", got.State, got.Reason, got.SaleID)
	}
	// A second click and the old form book nothing more.
	if rec := rig.decide(t, leg.RequestID, "refunded"); rec.Code != http.StatusConflict {
		t.Errorf("second decision = %d", rec.Code)
	}
	if rec := rig.postRefund(t, receipt, "att-1"); rec.Code != http.StatusConflict {
		t.Errorf("old form = %d", rec.Code)
	}
	if n, calls := rig.returns(t), len(rig.refunds()); n != 1 || calls != 1 {
		t.Errorf("returns = %d, provider calls = %d, want 1 and 1", n, calls)
	}
}

func TestRefundDecision_NotRefundedFreesTheSaleAndTellsThePlugin(t *testing.T) {
	rig, receipt, leg := unknownRefundRig(t)
	if rec := rig.decide(t, leg.RequestID, "not_refunded"); rec.Code != http.StatusOK || rig.returns(t) != 0 {
		t.Fatalf("decide = %d, returns = %d: %s", rec.Code, rig.returns(t), bodyText(rec))
	}
	if got := rig.lastLeg(t, leg.RequestID); got.State != data.LegResolved || got.Reason != data.LegReasonManagerNotRefunded {
		t.Fatalf("leg = %s/%s", got.State, got.Reason)
	}
	if rec := rig.postRefund(t, receipt, "att-2"); rec.Code >= 400 {
		t.Fatalf("a new refund = %d %s", rec.Code, bodyText(rec))
	}
	calls := rig.refunds()
	first, second := calls[0], calls[1]
	if _, there := first["closed_refunds"]; there {
		t.Errorf("nothing was closed yet: %v", first["closed_refunds"])
	}
	closed, _ := second["closed_refunds"].([]any)
	if len(closed) != 1 {
		t.Fatalf("closed_refunds = %v, want the one refund", second["closed_refunds"])
	}
	if c := closed[0].(map[string]any); c["refund_id"] != first["_event_id"] || c["decision"] != "not_refunded" {
		t.Errorf("closed refund = %v, want id %v", c, first["_event_id"])
	}
}

// A repeat of an open refund keeps its id, whatever was closed in between.
func TestRefundDecision_ClosedRefundsStayOutOfTheID(t *testing.T) {
	rig, receipt, leg := unknownRefundRig(t)
	rig.decide(t, leg.RequestID, "not_refunded")
	rig.setRefundError(refundCode("outcome_unknown"))
	rig.postRefund(t, receipt, "att-2")
	rig.exec(t, `DELETE FROM payment_leg_journal WHERE request_id = '`+leg.RequestID+`'`)
	rig.postRefund(t, receipt, "att-2")
	calls := rig.refunds()
	if len(calls) != 3 || calls[1]["_event_id"] != calls[2]["_event_id"] {
		t.Fatalf("the repeat changed its id: %v", calls)
	}
}

func TestRefundDecision_MustBeChosen(t *testing.T) {
	rig, _, leg := unknownRefundRig(t)
	for _, d := range []string{"", "charged_refund_at_provider", "nonsense"} {
		if rec := rig.decide(t, leg.RequestID, d); rec.Code < 400 {
			t.Errorf("decision %q = %d, want refused", d, rec.Code)
		}
	}
	if got := rig.lastLeg(t, leg.RequestID); got.State != data.LegUnknown || rig.returns(t) != 0 {
		t.Errorf("leg = %s, returns = %d", got.State, rig.returns(t))
	}
}

// After a restart the leg is warned; the same two answers apply.
func TestRefundDecision_AfterARestart(t *testing.T) {
	for _, d := range []string{"refunded", "not_refunded"} {
		rig, _, leg := unknownRefundRig(t)
		leg.State, leg.Reason = data.LegWarned, data.LegReasonRestart
		if err := data.NewPaymentLegJournalRepo(rig.dp.Db).Append(t.Context(), leg); err != nil {
			t.Fatal(err)
		}
		want := map[string]int{"refunded": 1, "not_refunded": 0}[d]
		if rec := rig.decide(t, leg.RequestID, d); rec.Code != http.StatusOK || rig.returns(t) != want {
			t.Errorf("%s = %d, returns = %d, want %d: %s", d, rec.Code, rig.returns(t), want, bodyText(rec))
		}
	}
}

// The sale changed (a return came in from another till), so the till cannot
// book the same return any more: it says so and keeps the refund listed.
func TestRefundDecision_ChangedSaleIsNotBooked(t *testing.T) {
	rig, _, leg := unknownRefundRig(t)
	rig.exec(t, `UPDATE refund_leg_choices SET qty_json = '{}'`)
	rec := rig.decide(t, leg.RequestID, "refunded")
	if rec.Code < 400 || rig.returns(t) != 0 || rig.lastLeg(t, leg.RequestID).State != data.LegUnknown {
		t.Fatalf("decide = %d, returns = %d, leg = %s", rec.Code, rig.returns(t), rig.lastLeg(t, leg.RequestID).State)
	}
	if !strings.Contains(bodyText(rec), `value="refunded_unrecorded"`) {
		t.Fatalf("no way out: %s", bodyText(rec))
	}
	if rec = rig.decide(t, leg.RequestID, "refunded_unrecorded"); rec.Code != http.StatusOK || rig.lastLeg(t, leg.RequestID).State != data.LegResolved {
		t.Fatalf("the way out = %d %s", rec.Code, bodyText(rec))
	}
}
