package plugins

import (
	"context"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/db/plugindb"
)

// ut-docs#7241: Sync's one-off CloseIdle never runs again on a till that does
// not reload plugins, so a store used once stayed open forever. A sweeper per
// Sync generation closes idle stores, and stops at Close.
func TestIdleSweepClosesIdleStoreWithoutReload_7241(t *testing.T) {
	ctx := context.Background()
	mgr := plugindb.NewManager(t.TempDir(), nil)
	restore := SetDataManagerForTest(mgr)
	defer func() { mgr.CloseAll(); restore() }()

	open := func(id string) {
		t.Helper()
		if _, err := mgr.Open(ctx, id, plugindb.Options{NoMigrate: true}); err != nil {
			t.Fatal(err)
		}
	}
	waitCount := func(want int) bool {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if mgr.OpenCount() == want {
				return true
			}
			time.Sleep(5 * time.Millisecond)
		}
		return false
	}

	d := hostfnTestDB(t)
	w := NewWasmRuntime(t.TempDir())
	w.idleSweep = 10 * time.Millisecond
	w.idleMaxAge = 30 * time.Millisecond

	w.Sync(ctx, d) // the only Sync: no reload follows
	// Opened after Sync, so Sync's own CloseIdle cannot be what closes it.
	open("com.t.idle")
	if n := mgr.OpenCount(); n != 1 {
		t.Fatalf("open stores = %d, want 1", n)
	}
	if !waitCount(0) {
		t.Fatalf("idle store still open %d after the sweep interval, no reload needed", mgr.OpenCount())
	}

	// After Close the sweeper is gone: a store opened now stays open.
	// Bounded: a sweeper that ignores cancellation fails here, not by hanging.
	closeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	w.Close(closeCtx)
	open("com.t.after")
	time.Sleep(15 * w.idleSweep)
	if n := mgr.OpenCount(); n != 1 {
		t.Fatalf("sweeper still running after Close: %d open, want 1", n)
	}
}
