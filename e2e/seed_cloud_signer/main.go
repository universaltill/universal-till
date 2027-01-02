// Command seed_cloud_signer installs a test cloud signer (the WASM guest
// internal/plugins/testdata/cloud_signer_guest) into a throwaway e2e till, for
// fiscal-easy-connect.spec.ts. Run from the repo root with UT_DATA_DIR set,
// before the till starts. Generic names only.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/universaltill/universal-till/internal/db"
)

const (
	pluginID      = "com.example.e2e-cloud-signer"
	pluginVersion = "1.0.0"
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
	modDir := filepath.Join(dataDir, "plugins", pluginID, pluginVersion)
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		fatalf("mkdir %s: %v", modDir, err)
	}
	build := exec.Command("go", "build", "-o", filepath.Join(modDir, "plugin.wasm"), "./internal/plugins/testdata/cloud_signer_guest")
	build.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if out, err := build.CombinedOutput(); err != nil {
		fatalf("build signer guest: %v\n%s", err, out)
	}
	conn, err := db.Open(filepath.Join(dataDir, "unitill-pos.db"))
	if err != nil {
		fatalf("open db: %v", err)
	}
	defer conn.Close()
	execSQL := func(q string, args ...any) {
		if _, err := conn.Exec(q, args...); err != nil {
			fatalf("exec failed: %v -- %s", err, q)
		}
	}
	execSQL(`INSERT INTO plugin_catalog
		(id, version, name, description, author, website, runtime, entrypoint, package_url, sha256, min_pos_version, api_version, published_at)
		VALUES (?,?,?,'','','','wasm','./plugin.wasm','local-e2e-fixture',?,'1.0.0','1.0', datetime('now'))`,
		pluginID, pluginVersion, "Sample Signer", strings.Repeat("0", 64))
	execSQL(`INSERT INTO plugins (id, name, version, entrypoint, runtime, is_active) VALUES (?,?,?,'./plugin.wasm','wasm',1)`,
		pluginID, "Sample Signer", pluginVersion)
	execSQL(`INSERT INTO plugin_permissions (id, plugin_id, permission, granted) VALUES ('e2e-signer-recv',?,'events:receive',1)`, pluginID)
	for i, event := range []string{"fiscal.sign.ask", "fiscal.provider.status.ask"} {
		execSQL(`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES (?,?,?,'sign',1)`, fmt.Sprintf("e2e-signer-%d", i), pluginID, event)
	}
	fmt.Println("Seeded cloud signer for e2e")
}
