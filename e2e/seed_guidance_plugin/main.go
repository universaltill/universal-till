// Command seed_guidance_plugin installs a test plugin whose settings declare
// the S6 guidance (ADR-0121 amendment "plugin settings form v2", ut-docs#4667)
// into a throwaway e2e till, for plugin-settings-guidance-4667.spec.ts: a
// text field with a guide, a guide_url and paste, and a secret with paste.
// No code runs (runtime "none"): the settings page reads its form from
// manifest.json and the guide text from the plugin's own locales. Like
// seed_settings_plugin it writes the DB rows directly. Run from the repo root
// (worker-till.ts's extraSeeds) with UT_DATA_DIR set, before the till starts.
// Generic names only.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/universaltill/universal-till/internal/db"
)

// locale is the plugin's own bundle. The guide carries markup on purpose: it
// must show as text.
const locale = `{
  "e2e.guide.account.label": "Account number",
  "e2e.guide.account.text": "Open the provider's console, then <b>Settings</b> and Account.",
  "e2e.guide.token.label": "Access token"
}
`

const (
	pluginID      = "com.example.e2e-guidance"
	pluginName    = "Sample Guidance Plugin"
	pluginVersion = "1.0.0"
)

const manifest = `{
  "id": "com.example.e2e-guidance",
  "name": "Sample Guidance Plugin",
  "version": "1.0.0",
  "runtime": "none",
  "settings": [
    {"key": "account", "type": "text", "label": "e2e.guide.account.label",
     "guide": "e2e.guide.account.text", "guide_url": "https://console.example.com/account", "paste": true},
    {"key": "token", "type": "secret", "label": "e2e.guide.token.label", "paste": true}
  ]
}
`

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(2)
}

func main() {
	dataDir := os.Getenv("UT_DATA_DIR")
	if dataDir == "" {
		fatalf("UT_DATA_DIR must be set")
	}
	modDir := filepath.Join(dataDir, "plugins", pluginID, pluginVersion)
	if err := os.MkdirAll(filepath.Join(modDir, "locales"), 0o755); err != nil {
		fatalf("mkdir %s: %v", modDir, err)
	}
	if err := os.WriteFile(filepath.Join(modDir, "manifest.json"), []byte(manifest), 0o644); err != nil {
		fatalf("write manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(modDir, "locales", "en.json"), []byte(locale), 0o644); err != nil {
		fatalf("write locale: %v", err)
	}

	conn, err := db.Open(filepath.Join(dataDir, "unitill-pos.db"))
	if err != nil {
		fatalf("open db: %v", err)
	}
	defer conn.Close()
	tx, err := conn.Begin()
	if err != nil {
		fatalf("begin: %v", err)
	}
	execSQL := func(q string, args ...any) {
		if _, err := tx.Exec(q, args...); err != nil {
			_ = tx.Rollback()
			fatalf("exec failed: %v -- %s", err, q)
		}
	}
	execSQL(`INSERT OR IGNORE INTO plugin_catalog
		(id, version, name, description, author, website, runtime, entrypoint, package_url, sha256, min_pos_version, api_version, published_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?, datetime('now'))`,
		pluginID, pluginVersion, pluginName, "", "", "", "none", "", "local-e2e-fixture",
		strings.Repeat("0", 64), "1.0.0", "1.0")
	execSQL(`INSERT OR IGNORE INTO plugins (id, name, version, entrypoint, runtime, is_active) VALUES (?,?,?,?,?,1)`,
		pluginID, pluginName, pluginVersion, "", "none")
	for k, v := range map[string]string{"account": `"acct-1"`, "token": `""`} {
		execSQL(`INSERT OR IGNORE INTO plugin_settings (id, plugin_id, key, value_json, scope, updated_at) VALUES (?,?,?,?,'global', datetime('now'))`,
			"e2e-guidance-"+k, pluginID, k, v)
	}
	if err := tx.Commit(); err != nil {
		fatalf("commit: %v", err)
	}
	fmt.Println("Seeded guidance plugin for e2e")
}
