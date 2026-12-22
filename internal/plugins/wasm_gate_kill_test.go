package plugins

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// Review T1 (2026-12-17): a payment gate handler killed at its deadline did not
// answer, so the money outcome is unknown. The error must say so.
func TestGateKillIsMarkedForPaymentEventsOnly(t *testing.T) {
	run := errors.New("module closed with context deadline exceeded")
	for _, ev := range []string{"payment.x.authorize", "payment.x.refund"} {
		if err := markGateKill(ev, context.DeadlineExceeded, run); !errors.Is(err, ErrHandlerKilled) {
			t.Errorf("%s killed at its deadline = %v, want ErrHandlerKilled", ev, err)
		}
	}
	if err := markGateKill("payment.x.authorize", nil, run); errors.Is(err, ErrHandlerKilled) {
		t.Error("a handler that failed on its own (deadline not passed) is not a kill")
	}
	if err := markGateKill("sale.completed", context.DeadlineExceeded, run); errors.Is(err, ErrHandlerKilled) {
		t.Error("only payment gate events carry the kill marker")
	}
	err := markGateKill("payment.x.authorize", context.Canceled, run)
	if !errors.Is(err, ErrHandlerKilled) || !errors.Is(err, run) {
		t.Errorf("a cancelled gate is a kill and keeps its cause, got %v", err)
	}
	var wrapped = fmt.Errorf("bus: %w", markGateKill("payment.x.refund", context.DeadlineExceeded, run))
	if !errors.Is(wrapped, ErrHandlerKilled) {
		t.Error("the marker survives wrapping")
	}
}
