package plugins

import (
	"errors"
	"testing"

	"github.com/tetratelabs/wazero/sys"
)

// A payment handler that trapped or panicked decided nothing: its money outcome
// is unknown. A silent exit with another code stays the plain refusal plugins
// have always been allowed to give.
func TestMarkGateCrash(t *testing.T) {
	trap := errors.New("wasm error: unreachable")
	for _, c := range []struct {
		name, event string
		err         error
		answered    bool
		crashed     bool
	}{
		{"trap in authorize", "payment.x.authorize", trap, false, true},
		{"trap in refund", "payment.x.refund", trap, true, true},
		{"Go panic", "payment.x.refund", sys.NewExitError(2), false, true},
		{"decline with an answer", "payment.x.authorize", sys.NewExitError(2), true, false},
		{"silent exit 1", "payment.x.authorize", sys.NewExitError(1), false, false},
		{"another event", "ui.view.ask", trap, false, false},
		{"killed is already unknown", "payment.x.refund", errors.Join(ErrHandlerKilled, trap), false, false},
	} {
		if got := errors.Is(markGateCrash(c.event, c.err, c.answered), ErrHandlerCrashed); got != c.crashed {
			t.Errorf("%s: crashed = %v, want %v", c.name, got, c.crashed)
		}
	}
}
