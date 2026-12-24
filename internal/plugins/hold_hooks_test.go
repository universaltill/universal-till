package plugins

import "testing"

// ut-docs#8590: a hold's capture and release are payment gate calls: core
// waits for the answer, they get the payment deadline, and an exit answer
// (an error code) is kept.
func TestHoldHooksArePaymentGateCalls(t *testing.T) {
	for ev, want := range map[string]bool{
		"payment.card_x.capture": true, "payment.card_x.release": true,
		"payment.card_x.authorize": true, "payment.card_x.refund": true,
		"order.capture": false, "tables.release": false, "payment.card_x.requested": false,
	} {
		if got := isPaymentGateClassEvent(ev); got != want {
			t.Errorf("gate class %s = %v, want %v", ev, got, want)
		}
		if got := isBlockingHookEvent(ev); got != want {
			t.Errorf("blocking %s = %v, want %v", ev, got, want)
		}
	}
	for _, ev := range []string{"x.ask", "payment.k.readers"} {
		if !isBlockingHookEvent(ev) {
			t.Errorf("%s no longer blocking", ev)
		}
	}
}
