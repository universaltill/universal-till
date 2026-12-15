package plugins

import (
	"context"
	"errors"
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

	open := func(id string) *plugindb.Store {
		t.Helper()
		s, err := mgr.Open(ctx, id, plugindb.Options{NoMigrate: true})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// Checkpoint reports ErrClosed once the store is closed. It also marks
	// the store used, so probes are spaced well past idleMaxAge: each gap
	// leaves the sweeper a full idle window.
	isClosed := func(s *plugindb.Store) bool {
		return errors.Is(s.Checkpoint(ctx), plugindb.ErrClosed)
	}
	waitClosed := func(s *plugindb.Store) bool {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if isClosed(s) {
				return true
			}
			time.Sleep(200 * time.Millisecond)
		}
		return false
	}

	d := hostfnTestDB(t)
	w := NewWasmRuntime(t.TempDir())
	w.idleSweep = 10 * time.Millisecond
	w.idleMaxAge = 30 * time.Millisecond

	w.Sync(ctx, d) // the only Sync: no reload follows
	// Opened after Sync, so Sync's own CloseIdle cannot be what closes it.
	idle := open("com.t.idle")
	if isClosed(idle) {
		t.Fatal("store closed straight after open")
	}
	if !waitClosed(idle) {
		t.Fatal("idle store still open after the sweep interval, no reload needed")
	}

	// Bounded: a sweeper that ignores cancellation fails here, not by hanging.
	closeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	w.Close(closeCtx)
	// After Close the sweeper is gone: a store opened now stays open.
	after := open("com.t.after")
	time.Sleep(15 * w.idleSweep)
	if isClosed(after) {
		t.Fatal("sweeper still running after Close: the store was closed")
	}
}
