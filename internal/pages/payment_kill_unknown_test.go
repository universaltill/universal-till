package pages

import (
	"errors"
	"fmt"
	"testing"

	"github.com/universaltill/universal-till/internal/plugins"
)

// Review T1 (2026-12-17): a payment handler killed at the gate deadline is
// outcome unknown on the FIRST attempt and for refunds, never a decline.
func TestKilledPaymentHandlerIsOutcomeUnknown(t *testing.T) {
	killed := fmt.Errorf("wasm handler: %w", plugins.ErrHandlerKilled)
	if !authorizeOutcomeUnknown(killed, false) {
		t.Error("a killed authorize on a first attempt is unknown, not declined")
	}
	if authorizeOutcomeUnknown(errors.New("payment gate: plugin x is not loaded"), false) {
		t.Error("an unloaded plugin sent nothing: still a plain decline on a first attempt")
	}
	if !authorizeOutcomeUnknown(errors.New("some failure"), true) {
		t.Error("while locked on this tender only a real plugin decline settles it")
	}
	if got := refundDeclineKey(killed, true, false); got != "refund.error.outcome_unknown" {
		t.Errorf("a killed refund = %q, want refund.error.outcome_unknown (the cashier must not refund twice)", got)
	}
	if got := refundDeclineKey(errors.New("plain"), false, false); got != "refund.error.provider_declined" {
		t.Errorf("an error before any plugin was asked keeps the generic decline, got %q", got)
	}
}
