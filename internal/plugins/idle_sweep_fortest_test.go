package plugins

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ut-docs#8065: with the seam set, NewWasmRuntime leaves idleSweep at 0, so
// startIdleSweep (which returns on every <= 0) starts no goroutine.
func TestDisableIdleSweepForTest_NoSweeper_8065(t *testing.T) {
	if w := NewWasmRuntime(t.TempDir()); w.idleSweep != pluginDBIdleSweep {
		t.Fatalf("without the seam idleSweep = %v, want %v", w.idleSweep, pluginDBIdleSweep)
	}
	DisableIdleSweepForTest = true
	t.Cleanup(func() { DisableIdleSweepForTest = false })
	w := NewWasmRuntime(t.TempDir())
	if w.idleSweep != 0 {
		t.Fatalf("with the seam idleSweep = %v, want 0", w.idleSweep)
	}
	// A live sweeper holds w.wg until its ctx ends; none means Wait returns now.
	w.startIdleSweep(context.Background())
	done := make(chan struct{})
	go func() { w.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("startIdleSweep started a sweeper despite idleSweep == 0")
	}
}

// DisableIdleSweepForTest is exported from a non-_test file only because a
// TestMain in another package sets it; outside its declaring file and wasm_runtime.go (NewWasmRuntime reads it),
// only *_test.go files may name it.
func TestDisableIdleSweepForTest_OnlySetFromTests(t *testing.T) {
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".claude", "node_modules", "vendor":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") ||
			filepath.Base(p) == "idle_sweep_fortest.go" || filepath.Base(p) == "wasm_runtime.go" {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "DisableIdleSweepForTest") {
			t.Errorf("%s names DisableIdleSweepForTest outside a _test.go file", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
