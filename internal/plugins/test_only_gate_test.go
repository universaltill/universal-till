package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/paths"
)

// ADR-0215 amendment item 10 (ut-docs#6988, T1): a release till refuses to
// install or load a `test_only` plugin. The key is read from the verified
// manifest; the Ed25519 path is untouched. Channel plugins run in the cloud
// host, so this is only the till's store install path.

const testOnlyTillManifest = `{"id":"com.test.fake-platform","name":"Fake","version":"1.0.0","runtime":"none","test_only":true}`

func TestRefuseOnTill_RefusesTestOnly(t *testing.T) {
	m, err := ParseManifest(strings.NewReader(testOnlyTillManifest))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.RefuseOnTill(); !errors.Is(err, ErrTestOnlyPlugin) {
		t.Fatalf("a release till must refuse a test_only plugin, got %v", err)
	}
	plain, _ := ParseManifest(strings.NewReader(strings.Replace(testOnlyTillManifest, `,"test_only":true`, "", 1)))
	if err := plain.RefuseOnTill(); err != nil {
		t.Fatalf("a normal manifest is not refused: %v", err)
	}
	off, _ := ParseManifest(strings.NewReader(strings.Replace(testOnlyTillManifest, `true`, "false", 1)))
	if err := off.RefuseOnTill(); err != nil {
		t.Fatalf("test_only:false is not refused: %v", err)
	}
}

func TestPersistManifest_RefusesTestOnlyPlugin(t *testing.T) {
	d := openRealDB(t)
	m, _ := ParseManifest(strings.NewReader(testOnlyTillManifest))
	err := PersistManifest(context.Background(), d.DB, m, InstallOptions{})
	if !errors.Is(err, ErrTestOnlyPlugin) {
		t.Fatalf("PersistManifest must refuse a test_only plugin, got %v", err)
	}
	var n int
	if err := d.DB.QueryRow(`SELECT COUNT(*) FROM plugins WHERE id = ?`, m.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("no plugins row may be written (n=%d, err=%v)", n, err)
	}
}

func TestClassifyInstallError_TestOnlyIsPermanent(t *testing.T) {
	f := ClassifyInstallError(errors.Join(errors.New("install"), ErrTestOnlyPlugin), true)
	if f.Retryable || f.MessageKey != "plugins.install.error.incompatible" {
		t.Fatalf("a test_only plugin can never install on a release till: %+v", f)
	}
}

// A test_only row that is already active (restored backup, hand-copied
// directory) is never loaded, and is not marked broken.
func TestWasmRuntimeSync_SkipsTestOnlyPlugin(t *testing.T) {
	ctx := context.Background()
	raw := evGuestBytes(t)
	const id = "com.test.sync-test-only"
	root := t.TempDir()
	prev := paths.DataDir()
	paths.Init(root)
	t.Cleanup(func() { paths.Init(prev) })
	if err := writeFileWithParents(paths.Plugins(id, "1.0.0", "plugin.wasm"), raw); err != nil {
		t.Fatal(err)
	}
	man, _ := json.Marshal(map[string]any{"id": id, "name": "n", "version": "1.0.0", "entrypoint": "./plugin.wasm", "runtime": "wasm", "test_only": true})
	if err := writeFileWithParents(filepath.Join(paths.Plugins(id, "1.0.0"), "manifest.json"), man); err != nil {
		t.Fatal(err)
	}
	d := streamDB(t, id, "events:receive")

	w := NewWasmRuntime(paths.Plugins())
	t.Cleanup(func() { w.Close(ctx) })
	w.Sync(ctx, d)

	w.mu.Lock()
	_, loaded := w.modules[id]
	w.mu.Unlock()
	if loaded {
		t.Fatal("a test_only plugin must never be loaded on a release till")
	}
	var state string
	if err := d.QueryRow(`SELECT install_state FROM plugins WHERE id = ?`, id).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state == "broken" {
		t.Fatal("a skipped test_only plugin is not broken")
	}
}
