package pages

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/db/plugindb"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Generic uninstall dialog (#70): the manager payload says, per plugin, whether
// it has saved data and whether it offers an export, so the dialog shows the
// "export first" link and the "delete saved data now" tick only when they apply.

func TestPluginsPage_UninstallDialogFlags_70(t *testing.T) {
	initTestPaths(t)
	d := pluginsManagerTestDeps(t)
	seedTestPlugin(t, d.Db, "com.x.plain", "Plain", "1.0.0")
	seedTestPlugin(t, d.Db, "com.x.saved", "Saved", "1.0.0")
	seedTestPlugin(t, d.Db, "com.x.exporter", "Exporter", "1.0.0")
	if _, err := d.Db.Exec(`INSERT INTO plugin_entries(id,plugin_id,type,key,label,is_active) VALUES('ex1','com.x.exporter','export','csv','CSV',1)`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := plugins.DataManager().Open(ctx, "com.x.saved", plugindb.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Exec(ctx, `CREATE TABLE t(v)`); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	registerPluginsPage(mux, d)
	items := pluginsManagerJSON(t, mux)

	cases := []struct {
		id              string
		hasData, hasExp bool
	}{
		{"com.x.plain", false, false},
		{"com.x.saved", true, false},
		{"com.x.exporter", false, true},
	}
	for _, c := range cases {
		it, ok := items[c.id]
		if !ok {
			t.Fatalf("%s missing", c.id)
		}
		if it.HasData != c.hasData || it.HasExports != c.hasExp {
			t.Errorf("%s: hasData=%v hasExports=%v, want %v/%v", c.id, it.HasData, it.HasExports, c.hasData, c.hasExp)
		}
	}
}

func TestPluginsPage_UninstallDialogMarkup_70(t *testing.T) {
	d := pluginsManagerTestDeps(t)
	seedTestPlugin(t, d.Db, "com.x.plain", "Plain", "1.0.0")
	mux := http.NewServeMux()
	registerPluginsPage(mux, d)
	body := getPluginsPageBody(t, mux)
	for _, want := range []string{
		`id="plugin-uninstall-dialog"`,
		`data-testid="plugin-uninstall-dialog"`,
		`Uninstall this plugin?`,
		`Export its data first`,
		`Delete its saved data now. This cannot be undone.`,
		`/settings#settings-data`,
		// The warning's day count must be the real recovery period (ut-docs#70 legal wording).
		fmt.Sprintf("kept for %d days", plugindb.SoftDeleteDays),
		`/data/delete`,
		`data-testid="plugin-uninstall-delete-data"`,
		`data-testid="plugin-uninstall-retained"`,
		// A retained plugin's after-uninstall note is its legal-keep reason, never the recovery-period text.
		`p.retained ? p.retainedReason : KEPT_NOTE`,
		`e.key === 'Escape' && openerEl`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	// The delete tick must start unticked: an accidental uninstall stays recoverable.
	i := strings.Index(body, `data-testid="plugin-uninstall-delete-data"`)
	if i < 0 {
		t.Fatal("checkbox missing")
	}
	start := strings.LastIndex(body[:i], "<input")
	end := i + strings.Index(body[i:], ">")
	if tag := body[start:end]; strings.Contains(tag, "checked") {
		t.Errorf("delete checkbox must not be pre-checked: %s", tag)
	}
}

// The delete tick is never shown for a plugin whose data a legal keep period
// protects (data/delete would answer 409): the page says why instead.
func TestPluginsPage_UninstallDialogRetainedHidesDelete_70(t *testing.T) {
	initTestPaths(t)
	d := pluginsManagerTestDeps(t)
	seedTestPlugin(t, d.Db, "com.x.kept", "Kept", "1.0.0")
	seedTestPlugin(t, d.Db, "com.x.free", "Free", "1.0.0")
	// Every installed plugin has a readable manifest in its tree; one that
	// declares no retention is "free" (an unreadable tree is held, ut-docs#7240).
	for id, mf := range map[string]string{"com.x.kept": `{"id":"com.x.kept","retention":{"keep_years":6}}`, "com.x.free": `{"id":"com.x.free"}`} {
		dir := filepath.Join(paths.Plugins(), id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(mf), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	for _, id := range []string{"com.x.kept", "com.x.free"} {
		st, err := plugins.DataManager().Open(ctx, id, plugindb.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Exec(ctx, `CREATE TABLE t(v)`); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	registerPluginsPage(mux, d)
	items := pluginsManagerJSON(t, mux)
	kept, free := items["com.x.kept"], items["com.x.free"]
	if !kept.Retained || kept.RetainedReason == "" {
		t.Errorf("kept: retained=%v reason=%q, want true + reason", kept.Retained, kept.RetainedReason)
	}
	if free.Retained || free.RetainedReason != "" {
		t.Errorf("free: retained=%v reason=%q, want false", free.Retained, free.RetainedReason)
	}
}
