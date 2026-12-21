package plugins

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
)

// ut-docs#8091: WarmInstalled compiles every active uncompiled wasm module
// into the cache, outside any caller lock, so the Sync that follows is a hit.

func countCompiles(t *testing.T) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	BeforeCompileForTest = func(context.Context) { n.Add(1) }
	t.Cleanup(func() { BeforeCompileForTest = nil })
	return &n
}

func TestWarmInstalled_WarmsActiveRowSoSyncHitsCache(t *testing.T) {
	f := newCompileCacheFixture(t)
	f.install(t, "com.test.warm8091.a", "1.0.0", variant(f.guest, "a"))
	w := f.runtime(t)

	w.WarmInstalled(context.Background(), f.db)
	f.sync(t, w)

	// A warmed entry is attributed to the warm pass, never a cold compile.
	if got := lastLoad(w, "com.test.warm8091.a"); got != wasmLoadCompiledParallel && got != wasmLoadCacheHit {
		t.Fatalf("load after warm: %q, want a cache-backed outcome", got)
	}
}

func TestWarmInstalled_SkipsInactiveNonWasmAndLoaded(t *testing.T) {
	f := newCompileCacheFixture(t)
	f.install(t, "com.test.warm8091.loaded", "1.0.0", variant(f.guest, "l"))
	w := f.runtime(t)
	f.sync(t, w) // loaded now

	f.install(t, "com.test.warm8091.off", "1.0.0", variant(f.guest, "o"))
	if _, err := f.db.Exec(`UPDATE plugins SET is_active = 0 WHERE id = ?`, "com.test.warm8091.off"); err != nil {
		t.Fatal(err)
	}
	seedInstalledPlugin(t, f.db, "com.test.warm8091.native", "n", "1.0.0", "process", true)

	n := countCompiles(t)
	w.WarmInstalled(context.Background(), f.db)
	if n.Load() != 0 {
		t.Fatalf("%d compiles, want 0 (loaded, inactive and non-wasm rows are skipped)", n.Load())
	}
}

func TestWarmInstalled_BadModuleIsLoggedThenSyncMarksBroken(t *testing.T) {
	f := newCompileCacheFixture(t)
	f.install(t, "com.test.warm8091.bad", "1.0.0", []byte("\x00asm\x01\x00\x00\x00garbage"))
	w := f.runtime(t)

	w.WarmInstalled(context.Background(), f.db) // must not panic or surface anything
	f.sync(t, w)

	var state string
	if err := f.db.QueryRow(`SELECT install_state FROM plugins WHERE id = ?`, "com.test.warm8091.bad").Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "broken" {
		t.Fatalf("install_state %q, want broken", state)
	}
}

func TestWarmInstalled_NoCacheDoesNothing(t *testing.T) {
	f := newCompileCacheFixture(t)
	f.install(t, "com.test.warm8091.nc", "1.0.0", variant(f.guest, "nc"))
	saved := SharedCompileCacheForTest
	SharedCompileCacheForTest = nil
	t.Cleanup(func() { SharedCompileCacheForTest = saved })
	w := NewWasmRuntimeWithCache(f.base, "")
	t.Cleanup(func() { w.Close(context.Background()) })

	n := countCompiles(t)
	w.WarmInstalled(context.Background(), f.db)
	if n.Load() != 0 {
		t.Fatalf("%d compiles with no cache, want 0", n.Load())
	}
}

func TestWarmInstalled_NilRuntimeIsNoop(t *testing.T) {
	var w *WasmRuntime
	w.WarmInstalled(context.Background(), nil)
}

func TestWarmInstalled_ConcurrentCallsCompileColdModuleOnce(t *testing.T) {
	f := newCompileCacheFixture(t)
	f.install(t, "com.test.warm8091.c", "1.0.0", variant(f.guest, "c"))
	w := f.runtime(t)
	n := countCompiles(t)

	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); w.WarmInstalled(context.Background(), f.db) }()
	}
	wg.Wait()
	if got := n.Load(); got != 1 {
		t.Fatalf("compiles = %d, want 1 (second warm must hit the cache)", got)
	}
}
