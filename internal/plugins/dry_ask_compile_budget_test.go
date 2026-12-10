package plugins

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// ut-docs#7682: the first-load check's compile must honour the caller's ctx.
// wazero's serial compile ignores ctx, so DryAskWasm stops WAITING for it; the
// compile finishes on its own goroutine and cleans up after itself.
func TestDryAskWasm_ReturnsWhenCompileOutlivesCtx(t *testing.T) {
	guest := buildExportGuest(t)
	dir := t.TempDir()
	wasmPath := filepath.Join(dir, "plugin.wasm")
	raw, err := os.ReadFile(guest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wasmPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	finished := make(chan struct{})
	BeforeCompileForTest = func(context.Context) {
		started <- struct{}{}
		<-release
		close(finished)
	}
	released := false
	releaseOnce := func() {
		if !released {
			released = true
			close(release)
		}
	}
	t.Cleanup(func() { releaseOnce(); BeforeCompileForTest = nil })

	// The budget (200ms) starts once the compile is under way, so a slow
	// runtime build under -race cannot eat it.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	database := hostfnTestDB(t)
	done := make(chan error, 1)
	go func() {
		_, err := DryAskWasm(ctx, database, "com.test.slowcompile", "1.0.0", wasmPath, "tax.rate.ask", map[string]any{})
		done <- err
	}()

	select {
	case <-started:
	case <-time.After(30 * time.Second):
		t.Fatal("compile never started")
	}
	begin := time.Now()
	time.AfterFunc(200*time.Millisecond, cancel)
	select {
	case err := <-done:
		if el := time.Since(begin); el > time.Second {
			t.Fatalf("DryAskWasm took %s to give up on a 200ms budget", el)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want it to wrap context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("DryAskWasm still blocked on the compile 10s after its ctx expired")
	}

	// Let the abandoned compile finish: it must close its own module and the
	// runtime without panicking (-race covers the close/compile overlap).
	releaseOnce()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("abandoned compile never resumed")
	}
	time.Sleep(500 * time.Millisecond)
}

// AC5: WasmRuntime.Sync never aborts a compile because of its own ctx, or a
// cancelled/expired Sync would mark a healthy plugin broken.
func TestWasmSync_CompileIgnoresSyncCtx(t *testing.T) {
	guest := buildExportGuest(t)
	db := managerTestDB(t)
	base := t.TempDir()
	w := NewWasmRuntime(base)
	t.Cleanup(func() { w.Close(context.Background()) })

	const pluginID = "com.test.synctx"
	seedInstalledPlugin(t, db, pluginID, "SyncCtx", "1.0.0", "wasm", true)
	if _, err := db.Exec(`UPDATE plugins SET entrypoint = './plugin.wasm' WHERE id = ?`, pluginID); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(guest)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFileWithParents(filepath.Join(base, pluginID, "1.0.0", "plugin.wasm"), raw); err != nil {
		t.Fatal(err)
	}

	var sawDone <-chan struct{}
	called := false
	BeforeCompileForTest = func(ctx context.Context) { called = true; sawDone = ctx.Done() }
	t.Cleanup(func() { BeforeCompileForTest = nil })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Sync(ctx, db)
	if !called {
		t.Fatal("Sync never compiled the module")
	}
	if sawDone != nil {
		t.Fatal("Sync handed its cancellable ctx to the compile; a cancelled Sync would mark the plugin broken")
	}
	w.mu.Lock()
	_, loaded := w.modules[pluginID]
	w.mu.Unlock()
	if !loaded {
		t.Fatal("module not loaded by Sync")
	}
}

// Review M1 (ut-docs#7682): a panic in the off-goroutine compile must still
// answer the caller. On the retry path the ctx never ends, so a lost answer
// would wedge the base-plugin retry loop until shutdown.
func TestDryAskWasm_CompilePanicStillAnswers(t *testing.T) {
	guest := buildExportGuest(t)
	dir := t.TempDir()
	wasmPath := filepath.Join(dir, "plugin.wasm")
	raw, err := os.ReadFile(guest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wasmPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	BeforeCompileForTest = func(context.Context) { panic("boom in compile") }
	t.Cleanup(func() { BeforeCompileForTest = nil })

	// A ctx that can end (so the goroutine path is taken) but never does.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	database := hostfnTestDB(t)
	done := make(chan error, 1)
	go func() {
		_, err := DryAskWasm(ctx, database, "com.test.panicompile", "1.0.0", wasmPath, "tax.rate.ask", map[string]any{})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("DryAskWasm succeeded although the compile panicked")
		}
		if errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want a compile failure, not a ctx error", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("DryAskWasm never answered after the compile panicked")
	}
}
