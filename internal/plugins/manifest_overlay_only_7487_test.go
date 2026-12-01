package plugins

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ut-docs#7487: a page entry's config.overlay_only:true makes it reachable
// only through its opens_view button (no menu tile, no direct route).

const (
	ooPage   = `{"type":"page","key":"pick","label":"Pick","route":"/plugin/t/pick","view":"t.pick","config":{"overlay_only":true}}`
	ooButton = `{"type":"button","key":"open","label":"Open","opens_view":"t.pick"}`
)

func ooEntries(items ...string) string { return `,"entries":[` + strings.Join(items, ",") + `]` }

func TestParseManifest_OverlayOnly_7487(t *testing.T) {
	for name, entries := range map[string]string{
		"true with a matching button": ooEntries(ooButton, ooPage),
		"false is the same as absent": ooEntries(`{"type":"page","key":"pick","label":"Pick","route":"/plugin/t/pick","view":"t.pick","config":{"overlay_only":false}}`),
	} {
		if _, err := ParseManifest(strings.NewReader(manifestWith(entries))); err != nil {
			t.Errorf("%s: refused: %v", name, err)
		}
	}

	bad := map[string]string{
		"no button":             ooEntries(ooPage),
		"button for other view": ooEntries(`{"type":"button","key":"open","label":"Open","opens_view":"t.other"}`, `{"type":"page","key":"other","label":"O","route":"/plugin/t/other","view":"t.other"}`, ooPage),
		"slot set":              ooEntries(ooButton, `{"type":"page","key":"pick","label":"Pick","route":"/plugin/t/pick","view":"t.pick","slot":"reports.panels","config":{"overlay_only":true}}`),
		"route outside /plugin": ooEntries(ooButton, `{"type":"page","key":"pick","label":"Pick","route":"/t-pick","view":"t.pick","config":{"overlay_only":true}}`),
		"no view":               ooEntries(ooButton, `{"type":"page","key":"pick","label":"Pick","route":"/plugin/t/pick","config":{"overlay_only":true}}`),
		"docs key":              ooEntries(ooButton, `{"type":"page","key":"docs","label":"Docs","route":"/plugin/t/docs","view":"t.pick","config":{"overlay_only":true}}`),
		"on a button entry":     ooEntries(`{"type":"button","key":"open","label":"Open","config":{"overlay_only":true}}`),
		"string yes":            ooEntries(ooButton, `{"type":"page","key":"pick","label":"Pick","route":"/plugin/t/pick","view":"t.pick","config":{"overlay_only":"yes"}}`),
		"number 1":              ooEntries(ooButton, `{"type":"page","key":"pick","label":"Pick","route":"/plugin/t/pick","view":"t.pick","config":{"overlay_only":1}}`),
	}
	for name, entries := range bad {
		_, err := ParseManifest(strings.NewReader(manifestWith(entries)))
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if !strings.Contains(err.Error(), "overlay_only") {
			t.Errorf("%s: error %q does not name overlay_only", name, err)
		}
	}
}

func ooManifest(id, key string, overlayOnly any, withButton bool) *Manifest {
	m := pageIconManifest(id, key, "")
	m.Entries[0].View = key + ".pick"
	m.Entries[0].Config = map[string]interface{}{"overlay_only": overlayOnly}
	if withButton {
		m.Entries = append(m.Entries, ManifestEntry{Type: "button", Key: "open", Label: "Open", OpensView: key + ".pick"})
	}
	return m
}

func TestPersistManifest_OverlayOnly_7487(t *testing.T) {
	d := openRealDB(t)
	ctx := context.Background()

	if err := PersistManifest(ctx, d.DB, ooManifest("com.oo.nobtn", "oonb", true, false), InstallOptions{}); err == nil || !strings.Contains(err.Error(), "overlay_only") {
		t.Fatalf("no button: err = %v, want a refusal naming overlay_only", err)
	}
	if err := PersistManifest(ctx, d.DB, ooManifest("com.oo.str", "oostr", "yes", true), InstallOptions{}); err == nil || !strings.Contains(err.Error(), "overlay_only") {
		t.Fatalf("string value: err = %v", err)
	}
	if err := PersistManifest(ctx, d.DB, ooManifest("com.oo.good", "oogood", true, true), InstallOptions{}); err != nil {
		t.Fatalf("good manifest refused: %v", err)
	}
	var cfg string
	if err := d.DB.QueryRow(`SELECT config_json FROM plugin_entries WHERE plugin_id = 'com.oo.good' AND key = 'oogood'`).Scan(&cfg); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cfg, `"overlay_only":true`) {
		t.Fatalf("config_json = %s, want overlay_only kept", cfg)
	}
}

func TestRollback_RejectsOverlayOnlyWithoutButton_7487(t *testing.T) {
	d := openRealDB(t)
	ctx := context.Background()
	base := t.TempDir()

	v2 := pageIconManifest("com.rb.oo", "rboo", "")
	v2.Version = "2.0.0"
	if err := PersistManifest(ctx, d.DB, v2, InstallOptions{}); err != nil {
		t.Fatalf("install v2: %v", err)
	}
	mustExecSQL(t, d, `INSERT INTO plugin_catalog (id, version, name, runtime, entrypoint, package_url, sha256, min_pos_version, api_version, published_at)
VALUES ('com.rb.oo', '1.0.0', 'RB OO', 'wasm', './main.wasm', 'https://example.invalid', 'deadbeef', '0.0.1', '1', '2026-07-30T00:00:00Z')`)
	dir := filepath.Join(base, "com.rb.oo", "versions", "1.0.0")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"id":"com.rb.oo","name":"RB OO","version":"1.0.0","entrypoint":"./main.wasm","runtime":"wasm",
"entries":[{"type":"page","key":"rboo","label":"P","route":"/plugin/rboo","view":"rboo.pick","config":{"overlay_only":true}}]}`
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	err := NewRollbackManager(d.DB, base).Rollback(ctx, "com.rb.oo", "1.0.0", "tester")
	if err == nil || !strings.Contains(err.Error(), "overlay_only") {
		t.Fatalf("rollback err = %v, want a refusal naming overlay_only", err)
	}
}
