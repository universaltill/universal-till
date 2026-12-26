package plugins

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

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

// Through the real runtime: a module whose _start is one "unreachable".
func TestRuntime_CrashedPaymentHandlerIsMarked(t *testing.T) {
	trap := []byte{0, 'a', 's', 'm', 1, 0, 0, 0,
		1, 4, 1, 0x60, 0, 0, // type: func()
		3, 2, 1, 0, // one function
		7, 10, 1, 6, '_', 's', 't', 'a', 'r', 't', 0, 0, // export _start
		10, 5, 1, 3, 0, 0, 0x0b} // body: unreachable, end
	path := filepath.Join(t.TempDir(), "trap.wasm")
	if err := os.WriteFile(path, trap, 0o600); err != nil {
		t.Fatal(err)
	}
	const id = "com.test.trap"
	d := hostfnTestDB(t)
	seedPlugin(t, d, id)
	w := NewWasmRuntime(t.TempDir())
	if err := w.load(context.Background(), id, "1.0.0", path); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.db = d
	w.mu.Unlock()
	for event, crashed := range map[string]bool{"payment.x.authorize": true, "payment.x.refund": true, "sale.completed": false} {
		_, err := w.HandleEvent(context.Background(), id, Event{ID: "e1", Type: event, Timestamp: time.Now(), Payload: []byte(`{}`)})
		if err == nil || errors.Is(err, ErrHandlerCrashed) != crashed {
			t.Errorf("%s: err = %v, want crashed %v", event, err, crashed)
		}
	}
}

// A payment status call stopped at the runtime's own limit answers to
// context.DeadlineExceeded; core tells a slow connection from a plugin that
// gives no answer by it.
func TestRuntime_StatusCallOutOfTimeIsDeadlineExceeded(t *testing.T) {
	spin := []byte{0, 'a', 's', 'm', 1, 0, 0, 0,
		1, 4, 1, 0x60, 0, 0, // type: func()
		3, 2, 1, 0, // one function
		7, 10, 1, 6, '_', 's', 't', 'a', 'r', 't', 0, 0, // export _start
		10, 9, 1, 7, 0, 3, 0x40, 0x0c, 0, 0x0b, 0x0b} // body: loop, br 0, end
	path := filepath.Join(t.TempDir(), "spin.wasm")
	if err := os.WriteFile(path, spin, 0o600); err != nil {
		t.Fatal(err)
	}
	const id = "com.test.spin"
	d := hostfnTestDB(t)
	seedPlugin(t, d, id)
	w := NewWasmRuntime(t.TempDir())
	if err := w.load(context.Background(), id, "1.0.0", path); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.db, w.timeout = d, 100*time.Millisecond
	w.mu.Unlock()
	_, err := w.HandleEvent(context.Background(), id, Event{ID: "e1", Type: "payment.x.status", Timestamp: time.Now(), Payload: []byte(`{}`)})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}
