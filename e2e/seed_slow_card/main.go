// Command seed_slow_card installs the slow_card_guest test payment plugin into
// a throwaway e2e till (ut-docs#8740): its entry declares
// authorize_wait_seconds 285 and approves after UT_E2E_CARD_WAIT_SECONDS
// (default 12). It writes the DB rows directly, like seed_card_readers. Run
// from the repo root with UT_DATA_DIR set, before the till starts.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/universaltill/universal-till/internal/db"
)

const (
	pluginID      = "com.example.e2e-slow-card"
	pluginName    = "Slow Card Machine"
	pluginVersion = "1.0.0"
	methodKey     = "e2eslow"
)

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(2)
}

func main() {
	dataDir := os.Getenv("UT_DATA_DIR")
	if dataDir == "" {
		fatalf("UT_DATA_DIR must be set")
	}
	wait := os.Getenv("UT_E2E_CARD_WAIT_SECONDS")
	if wait == "" {
		wait = "12"
	}
	if n, err := strconv.Atoi(wait); err != nil || n < 1 || n > 240 {
		fatalf("UT_E2E_CARD_WAIT_SECONDS must be 1..240, got %q", wait)
	}
	modDir := filepath.Join(dataDir, "plugins", pluginID, pluginVersion)
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		fatalf("mkdir %s: %v", modDir, err)
	}
	build := exec.Command("go", "build", "-ldflags", "-X main.waitSeconds="+wait,
		"-o", filepath.Join(modDir, "plugin.wasm"), "./internal/plugins/testdata/slow_card_guest")
	build.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if out, err := build.CombinedOutput(); err != nil {
		fatalf("build slow card guest: %v\n%s", err, out)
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
		pluginID, pluginVersion, pluginName, "", "", "", "wasm", "./plugin.wasm", "local-e2e-fixture",
		strings.Repeat("0", 64), "1.0.0", "1.0")
	execSQL(`INSERT OR IGNORE INTO plugins (id, name, version, entrypoint, runtime, is_active) VALUES (?,?,?,?,?,1)`,
		pluginID, pluginName, pluginVersion, "./plugin.wasm", "wasm")
	execSQL(`INSERT OR IGNORE INTO plugin_entries (id, plugin_id, type, key, label, trigger_event, config_json, is_active, sort_order)
		VALUES (?,?,?,?,?,?,?,1,0)`,
		"e2e-slow-card-entry", pluginID, "payment", methodKey, "Slow card", "payment."+methodKey+".requested",
		`{"authorize_wait_seconds":285}`)
	// The wait is granted only to a plugin that can reach a machine at all.
	for i, perm := range []string{"events:receive", "net:card.invalid"} {
		execSQL(`INSERT OR IGNORE INTO plugin_permissions (id, plugin_id, permission, granted) VALUES (?,?,?,1)`,
			fmt.Sprintf("e2e-slow-card-perm-%d", i), pluginID, perm)
	}
	execSQL(`INSERT OR IGNORE INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES (?,?,?,?,1)`,
		"e2e-slow-card-hook", pluginID, "payment."+methodKey+".authorize", "authorize")
	if err := tx.Commit(); err != nil {
		fatalf("commit: %v", err)
	}
	fmt.Println("Seeded slow card plugin for e2e")
}
