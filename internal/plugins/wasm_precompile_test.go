package plugins

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// ut-docs#8087: Precompile warms the shared compile cache for an installed
// module while holding neither the runtime's lock nor the caller's.

func modulePath(f *compileCacheFixture, id, version string) string {
	return filepath.Join(f.base, id, version, "plugin.wasm")
}

func TestWasmLoaded(t *testing.T) {
	var nilRT *WasmRuntime
	if nilRT.Loaded("x", "1") {
		t.Fatal("nil runtime has nothing loaded")
	}
	f := newCompileCacheFixture(t)
	const id = "com.test.loaded"
	f.install(t, id, "1.0.0", variant(f.guest, id))
	w := f.runtime(t)
	if w.Loaded(id, "1.0.0") {
		t.Fatal("not loaded before Sync")
	}
	f.sync(t, w)
	if !w.Loaded(id, "1.0.0") {
		t.Fatal("loaded after Sync")
	}
	if w.Loaded(id, "2.0.0") {
		t.Fatal("another version is not loaded")
	}
}

func TestWasmPrecompile_ThenLoadHitsCache(t *testing.T) {
	f := newCompileCacheFixture(t)
	const id = "com.test.precompile"
	f.install(t, id, "1.0.0", variant(f.guest, id))
	w := f.runtime(t)

	warmed, err := w.Precompile(context.Background(), id, "1.0.0", modulePath(f, id, "1.0.0"))
	if err != nil || !warmed {
		t.Fatalf("Precompile: warmed=%v err=%v", warmed, err)
	}
	if got := cacheEntries(t, w); len(got) != 1 {
		t.Fatalf("one cache entry expected after Precompile, got %v", got)
	}
	if _, ok := w.cache.index[id]; !ok {
		t.Fatalf("the entry must be indexed for %s", id)
	}
	if ents, _ := os.ReadDir(filepath.Join(f.cacheDir, compileStagingDir)); len(ents) != 0 {
		t.Fatalf("staging must be empty, got %v", ents)
	}
	f.sync(t, w)
	if got := lastLoad(w, id); got != wasmLoadCompiledParallel && got != wasmLoadCacheHit {
		t.Fatalf("the load after Precompile must read the cache, got %q", got)
	}
	// Already loaded: nothing to do.
	if warmed, err := w.Precompile(context.Background(), id, "1.0.0", modulePath(f, id, "1.0.0")); err != nil || !warmed {
		t.Fatalf("Precompile of a loaded module: warmed=%v err=%v", warmed, err)
	}
}

func TestWasmPrecompile_HoldsNoRuntimeLock(t *testing.T) {
	f := newCompileCacheFixture(t)
	const id = "com.test.precompile.lock"
	f.install(t, id, "1.0.0", variant(f.guest, id))
	w := f.runtime(t)

	release, entered := make(chan struct{}), make(chan struct{})
	var once sync.Once
	BeforeCompileForTest = func(context.Context) {
		once.Do(func() { close(entered) })
		<-release
	}
	t.Cleanup(func() { BeforeCompileForTest = nil })
	var relOnce sync.Once
	rel := func() { relOnce.Do(func() { close(release) }) }
	t.Cleanup(rel)

	done := make(chan error, 1)
	go func() {
		_, err := w.Precompile(context.Background(), id, "1.0.0", modulePath(f, id, "1.0.0"))
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the compile never started")
	}
	loaded := make(chan bool, 1)
	go func() { loaded <- w.Loaded(id, "1.0.0") }()
	select {
	case <-loaded:
	case <-time.After(time.Second):
		t.Fatal("w.mu is held while Precompile compiles")
	}
	rel()
	if err := <-done; err != nil {
		t.Fatalf("Precompile: %v", err)
	}
}

func TestWasmPrecompile_CtxAbandonReturnsPromptly(t *testing.T) {
	f := newCompileCacheFixture(t)
	const id = "com.test.precompile.abandon"
	f.install(t, id, "1.0.0", variant(f.guest, id))
	w := f.runtime(t)

	release := make(chan struct{})
	BeforeCompileForTest = func(context.Context) { <-release }
	t.Cleanup(func() { BeforeCompileForTest = nil })
	var relOnce sync.Once
	rel := func() { relOnce.Do(func() { close(release) }) }
	t.Cleanup(rel)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	begin := time.Now()
	warmed, err := w.Precompile(ctx, id, "1.0.0", modulePath(f, id, "1.0.0"))
	if !errors.Is(err, context.DeadlineExceeded) || warmed {
		t.Fatalf("want a deadline error, got warmed=%v err=%v", warmed, err)
	}
	if took := time.Since(begin); took > 2*time.Second {
		t.Fatalf("an abandoned Precompile took %s", took)
	}
	rel()
	// The goroutine cleans staging; nothing is committed.
	deadline := time.Now().Add(3 * time.Minute)
	for {
		ents, _ := os.ReadDir(filepath.Join(f.cacheDir, compileStagingDir))
		if len(ents) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("staging not cleaned after an abandoned compile: %v", ents)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got := cacheEntries(t, w); len(got) != 0 {
		t.Fatalf("an abandoned compile must commit nothing, got %v", got)
	}
	if _, ok := w.cache.index[id]; ok {
		t.Fatal("an abandoned compile must not be indexed")
	}
}

func TestWasmPrecompile_NoCacheIsNotWarmed(t *testing.T) {
	f := newCompileCacheFixture(t)
	const id = "com.test.precompile.nocache"
	f.install(t, id, "1.0.0", variant(f.guest, id))
	w := NewWasmRuntime(f.base) // no cache dir, no shared test cache
	t.Cleanup(func() { w.Close(context.Background()) })
	warmed, err := w.Precompile(context.Background(), id, "1.0.0", modulePath(f, id, "1.0.0"))
	if err != nil || warmed {
		t.Fatalf("no cache: want (false, nil), got warmed=%v err=%v", warmed, err)
	}
	if nilW := (*WasmRuntime)(nil); true {
		if warmed, err := nilW.Precompile(context.Background(), id, "1.0.0", "x"); warmed || err != nil {
			t.Fatalf("nil runtime: warmed=%v err=%v", warmed, err)
		}
	}
}

func TestWasmModulePath(t *testing.T) {
	w := NewWasmRuntime("/base")
	t.Cleanup(func() { w.Close(context.Background()) })
	if got, want := w.ModulePath("a.b", "1.0.0", "./plugin.wasm"), filepath.Join("/base", "a.b", "1.0.0", "plugin.wasm"); got != want {
		t.Fatalf("ModulePath = %q, want %q", got, want)
	}
}
