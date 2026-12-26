package pages

import (
	"net/http"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// bookedOf is original_payments[0].refunded_amount of refund call n; nil: absent.
func bookedOf(t *testing.T, rig *refCardRig, n int) any {
	t.Helper()
	calls := rig.refunds()
	if len(calls) <= n {
		t.Fatalf("refund calls = %d, want more than %d", len(calls), n)
	}
	return calls[n]["original_payments"].([]any)[0].(map[string]any)["refunded_amount"]
}

// ut-docs#8595: the plugin is told what this till has booked as refunded on the
// payment, so it can tell a refund the till never booked from a second one.
func TestRefund_TellsThePluginWhatIsBookedOnThePayment(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	rig := newRefCardRig(t, func(int) string { return `"pi_1"` }, "")
	rig.sell(t, `[{"method":"demopay","amount":240}]`)
	receipt := rig.receiptNo(t, 1)
	for i, want := range []float64{0, 120} {
		if rec := rig.postRefundQty(t, receipt, 1); rec.Code != http.StatusOK {
			t.Fatalf("refund %d = %d %s", i, rec.Code, rec.Body.String())
		}
		if got := bookedOf(t, rig, i); got != want {
			t.Errorf("refund %d: refunded_amount = %v, want %v", i, got, want)
		}
	}
}

// With several payments the till says it only when it knows it per payment, and
// a repeat of an open refund keeps its id whatever the field says.
func TestRefund_BookedAmountPerPaymentOrNotAtAll(t *testing.T) {
	rig := newChoiceRig(t)
	rig.sell(t, `[{"method":"demopay","amount":120},{"method":"demopay","amount":120}]`)
	receipt := rig.receiptNo(t, 1)
	ids := legPaymentIDs(t, rig, receipt)
	if rec := rig.postRefundForm(t, receipt, "att-1", 1, ids[0], "demopay"); rec.Code != http.StatusOK {
		t.Fatalf("first refund = %d %s", rec.Code, rec.Body.String())
	}
	rig.setRefundError(refundCode("outcome_unknown"))
	rig.postRefundForm(t, receipt, "att-2", 1, ids[1], "demopay")
	if got := bookedOf(t, rig, 1); got != float64(0) {
		t.Errorf("second payment: refunded_amount = %v, want 0: the earlier refund was on the first", got)
	}
	rig.exec(t, `DELETE FROM refund_leg_refunds`) // as if refunded before the till kept it per payment
	rig.postRefundForm(t, receipt, "att-2", 1, ids[1], "demopay")
	if got := bookedOf(t, rig, 2); got != nil {
		t.Errorf("not known per payment: refunded_amount = %v, want it left out", got)
	}
	if legs := rig.refundLegs(t, data.LegUnknown); len(legs) != 1 {
		t.Errorf("open refunds = %d, want 1: the repeat must keep its id", len(legs))
	}
}
