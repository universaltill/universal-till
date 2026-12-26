// Command seed_refund_ledger installs the refund_ledger_guest test card plugin
// into a throwaway e2e till (ut-docs#8587). Its provider is an HTTP ledger the
// spec runs at UT_E2E_REFUND_PROVIDER (http://127.0.0.1:<port>). It writes the
// DB rows directly, like seed_slow_card. Run from the repo root with UT_DATA_DIR
// set, before the till starts.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/universaltill/universal-till/internal/db"
)

const (
	pluginID      = "com.example.e2e-refund-ledger"
	pluginName    = "Ledger Card"
	pluginVersion = "1.0.0"
	methodKey     = "e2eledger"
)

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(2)
}

func main() {
	dataDir, provider := os.Getenv("UT_DATA_DIR"), os.Getenv("UT_E2E_REFUND_PROVIDER")
	if dataDir == "" || !regexp.MustCompile(`^http://127\.0\.0\.1:\d+$`).MatchString(provider) {
		fatalf("UT_DATA_DIR and UT_E2E_REFUND_PROVIDER (http://127.0.0.1:<port>) must be set")
	}
	modDir := filepath.Join(dataDir, "plugins", pluginID, pluginVersion)
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		fatalf("mkdir %s: %v", modDir, err)
	}
	build := exec.Command("go", "build", "-ldflags", "-X main.providerURL="+provider,
		"-o", filepath.Join(modDir, "plugin.wasm"), "./internal/plugins/testdata/refund_ledger_guest")
	build.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if out, err := build.CombinedOutput(); err != nil {
		fatalf("build refund ledger guest: %v\n%s", err, out)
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
	execSQL(`INSERT OR IGNORE INTO plugin_entries (id, plugin_id, type, key, label, trigger_event, is_active, sort_order)
		VALUES (?,?,?,?,?,?,1,0)`,
		"e2e-refund-ledger-entry", pluginID, "payment", methodKey, pluginName, "payment."+methodKey+".requested")
	for i, perm := range []string{"events:receive", "net:127.0.0.1"} {
		execSQL(`INSERT OR IGNORE INTO plugin_permissions (id, plugin_id, permission, granted) VALUES (?,?,?,1)`,
			fmt.Sprintf("e2e-refund-ledger-perm-%d", i), pluginID, perm)
	}
	for _, hook := range []string{"authorize", "refund"} {
		execSQL(`INSERT OR IGNORE INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES (?,?,?,?,1)`,
			"e2e-refund-ledger-"+hook, pluginID, "payment."+methodKey+"."+hook, hook)
	}
	if err := tx.Commit(); err != nil {
		fatalf("commit: %v", err)
	}
	fmt.Println("Seeded refund ledger plugin for e2e")
}
