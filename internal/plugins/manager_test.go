package plugins

import (
	"bytes"
	"context"
	"database/sql"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/paths"
)

// managerTestDB opens a real migrated DB (appdb.Open) — the Manager reads the
// real schema, not a hand-rolled one.
func managerTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db := openMarketplaceInstallerDB(t)
	t.Cleanup(func() { db.Close() })
	return db
}

func seedCatalogRow(t *testing.T, db *sql.DB, id, name, version, tagsJSON string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO plugin_catalog (id, version, name, description, author, website, runtime, entrypoint, package_url, sha256, min_pos_version, api_version, tags_json, published_at)
		VALUES (?, ?, ?, 'demo', 'me', 'https://x', 'none', './run', 'https://x/p.tgz', 'abc', '0.0.1', '1.0', ?, datetime('now'))`, id, version, name, tagsJSON); err != nil {
		t.Fatalf("seed catalog %s: %v", id, err)
	}
}

func seedInstalledPlugin(t *testing.T, db *sql.DB, id, name, version, runtime string, active bool) {
	t.Helper()
	// plugins(id,version) FKs plugin_catalog(id,version) in the real schema.
	seedCatalogRow(t, db, id, name, version, "")
	activeInt := 0
	if active {
		activeInt = 1
	}
	if _, err := db.Exec(`INSERT INTO plugins (id, name, version, entrypoint, runtime, is_active, trust_level, installed_from_url, installed_sha256)
		VALUES (?, ?, ?, './run', ?, ?, 'trusted', 'file://x', 'x')`, id, name, version, runtime, activeInt); err != nil {
		t.Fatalf("seed plugin %s: %v", id, err)
	}
}

func seedMenuEntry(t *testing.T, db *sql.DB, pluginID, key, label string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO plugin_entries (id, plugin_id, type, key, label, menu_group, route)
		VALUES (?, ?, 'page', ?, ?, 'main', '/x/'||?)`, pluginID+"-"+key, pluginID, key, label, key); err != nil {
		t.Fatalf("seed entry %s: %v", key, err)
	}
}

func TestManagerInitAndReload(t *testing.T) {
	db := managerTestDB(t)
	ctx := context.Background()

	seedInstalledPlugin(t, db, "com.test.a", "Plugin A", "1.0.0", "none", true)
	seedInstalledPlugin(t, db, "com.test.b", "Plugin B", "2.0.0", "none", true)
	// Menu entry for a plugin with NO declared permissions → allowed.
	seedMenuEntry(t, db, "com.test.a", "page-a", "Page A")

	// A catalog-only plugin (not installed): plugin_catalog is only the
	// FK parent of plugins(id,version), never a source of installed plugins
	// (ut-docs#2238).
	seedCatalogRow(t, db, "com.test.c", "Plugin C", "1.0.0", "")

	m, err := Init(ctx, &config.Config{Env: "test"}, db)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { m.Close(context.Background()) })

	if got := m.InstalledIDs(); len(got) != 2 || got[0] != "com.test.a" || got[1] != "com.test.b" {
		t.Fatalf("InstalledIDs = %v", got)
	}
	if _, ok := m.MenuPlugins["page-a"]; !ok {
		t.Fatalf("menu entry for permissionless plugin missing: %+v", m.MenuPlugins)
	}

	// Uninstall B, Reload must drop it.
	if err := UninstallPlugin(ctx, db, "com.test.b"); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	if err := m.Reload(ctx); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if got := m.InstalledIDs(); len(got) != 1 || got[0] != "com.test.a" {
		t.Fatalf("after reload InstalledIDs = %v", got)
	}
}

// ut-docs#3982: a page entry's content slot (config_json "content_slot")
// reaches its MenuPlugin, so /menu can gate the tile by the slot's host
// screen; a plain page entry carries none.
func TestLoadMenuEntriesCarriesSlot(t *testing.T) {
	db := managerTestDB(t)
	ctx := context.Background()

	seedInstalledPlugin(t, db, "com.test.slot", "Slot Plugin", "1.0.0", "none", true)
	seedMenuEntry(t, db, "com.test.slot", "panel", "Panel")
	seedMenuEntry(t, db, "com.test.slot", "plain", "Plain")
	if _, err := db.Exec(`UPDATE plugin_entries SET config_json = '{"view":"v","content_slot":"reports.panels"}' WHERE key = 'panel'`); err != nil {
		t.Fatalf("set slot: %v", err)
	}

	m, err := Init(ctx, &config.Config{Env: "test"}, db)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { m.Close(context.Background()) })
	if got := m.MenuPlugins["panel"].Slot; got != "reports.panels" {
		t.Fatalf("panel Slot = %q, want reports.panels", got)
	}
	if got := m.MenuPlugins["plain"].Slot; got != "" {
		t.Fatalf("plain Slot = %q, want empty", got)
	}
}

// A "docs" page entry (ADR-0037) is a Docs-button target, not a navigation
// destination — it must not surface as a /menu tile, unlike any other
// page-entry key.
func TestLoadMenuEntriesExcludesDocsEntry(t *testing.T) {
	db := managerTestDB(t)
	ctx := context.Background()

	seedInstalledPlugin(t, db, "com.test.docs", "Docs Plugin", "1.0.0", "none", true)
	seedMenuEntry(t, db, "com.test.docs", DocsEntryKey, "How this plugin works")
	seedMenuEntry(t, db, "com.test.docs", "settings-page", "Settings")

	m, err := Init(ctx, &config.Config{Env: "test"}, db)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { m.Close(context.Background()) })
	if _, ok := m.MenuPlugins[DocsEntryKey]; ok {
		t.Fatalf("docs entry surfaced as a menu tile: %+v", m.MenuPlugins)
	}
	if _, ok := m.MenuPlugins["settings-page"]; !ok {
		t.Fatalf("non-docs page entry wrongly excluded: %+v", m.MenuPlugins)
	}
}

// ut-docs#5475: a plugin_entries page row with NULL route/menu_group (raw
// insert, restored DB) used to fail ListMenuEntries and so Init — the till
// refused to boot. Init must succeed and the row load with empty route/group.
func TestLoadMenuEntries_ToleratesNullRouteAndGroup(t *testing.T) {
	db := managerTestDB(t)
	ctx := context.Background()

	seedInstalledPlugin(t, db, "com.test.nulls", "Nulls", "1.0.0", "none", true)
	if _, err := db.Exec(`INSERT INTO plugin_entries(id,plugin_id,type,key,route,label,menu_group,sort_order,is_active) VALUES('pe-null','com.test.nulls','page','null-page',NULL,'Null Page',NULL,1,1)`); err != nil {
		t.Fatalf("seed null entry: %v", err)
	}

	m, err := Init(ctx, &config.Config{Env: "test"}, db)
	if err != nil {
		t.Fatalf("Init must survive a NULL route/menu_group entry, got: %v", err)
	}
	t.Cleanup(func() { m.Close(context.Background()) })
	mp, ok := m.MenuPlugins["null-page"]
	if !ok {
		t.Fatalf("NULL-route entry not loaded: %+v", m.MenuPlugins)
	}
	if mp.Route != "" || mp.Menu != "" || mp.Label != "Null Page" {
		t.Fatalf("NULL columns should read as empty: %+v", mp)
	}
}

// A page-key collision predating validatePageEntryKeys (ut-docs#472) — two
// installed plugins whose type:"page" entries already share a key, seeded
// directly like a till that had this before the install-time guard existed
// — must not silently drop one entry with no signal: loadMenuEntries logs
// which plugin got shadowed (review finding on ut-docs#472, same class as
// warnPaymentMethodAnomalies for payment entries).
func TestLoadMenuEntries_LogsShadowedPageKeyCollision(t *testing.T) {
	db := managerTestDB(t)
	ctx := context.Background()

	seedInstalledPlugin(t, db, "com.test.first", "First", "1.0.0", "none", true)
	seedInstalledPlugin(t, db, "com.test.second", "Second", "1.0.0", "none", true)
	seedMenuEntry(t, db, "com.test.first", "clash", "First's Page")
	seedMenuEntry(t, db, "com.test.second", "clash", "Second's Page")

	var logBuf bytes.Buffer
	oldOut := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(oldOut) })

	m, err := Init(ctx, &config.Config{Env: "test"}, db)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { m.Close(context.Background()) })
	if _, ok := m.MenuPlugins["clash"]; !ok {
		t.Fatalf("colliding key vanished entirely instead of one entry winning: %+v", m.MenuPlugins)
	}
	logged := logBuf.String()
	if !strings.Contains(logged, "com.test.first") || !strings.Contains(logged, "com.test.second") || !strings.Contains(logged, `"clash"`) {
		t.Fatalf("shadowed collision must name both plugins and the key, got log: %s", logged)
	}
}

func TestLoadMenuEntriesPermissionGating(t *testing.T) {
	db := managerTestDB(t)
	ctx := context.Background()

	// granted: declares a permission and it is granted → entry shows.
	seedInstalledPlugin(t, db, "com.test.granted", "Granted", "1.0.0", "none", true)
	seedMenuEntry(t, db, "com.test.granted", "page-granted", "Granted Page")
	if _, err := db.Exec(`INSERT INTO plugin_permissions (id, plugin_id, permission, granted) VALUES ('p1', 'com.test.granted', 'storage', 1)`); err != nil {
		t.Fatalf("seed permission: %v", err)
	}

	// denied: declares a permission, NOT granted → entry hidden.
	seedInstalledPlugin(t, db, "com.test.denied", "Denied", "1.0.0", "none", true)
	seedMenuEntry(t, db, "com.test.denied", "page-denied", "Denied Page")
	if _, err := db.Exec(`INSERT INTO plugin_permissions (id, plugin_id, permission, granted) VALUES ('p2', 'com.test.denied', 'storage', 0)`); err != nil {
		t.Fatalf("seed permission: %v", err)
	}

	m, err := Init(ctx, &config.Config{Env: "test"}, db)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { m.Close(context.Background()) })
	if _, ok := m.MenuPlugins["page-granted"]; !ok {
		t.Fatalf("granted plugin's entry hidden")
	}
	if _, ok := m.MenuPlugins["page-denied"]; ok {
		t.Fatalf("ungranted plugin's entry shown")
	}
}

type captureLocalizer struct {
	overlays map[string]map[string]string // the third-party layer
	layers   config.PluginLocales
	calls    int
}

func (c *captureLocalizer) SetPluginLocales(pl config.PluginLocales) {
	c.layers = pl
	c.overlays = pl.ThirdParty
	c.calls++
}

func TestSetLocalizerSyncsPluginLocales(t *testing.T) {
	// syncLocales reads locale files from paths.Plugins()/<id>/<version>/locales.
	dataDir := t.TempDir()
	prev := paths.DataDir()
	paths.Init(dataDir)
	t.Cleanup(func() { paths.Init(prev) })

	db := managerTestDB(t)
	ctx := context.Background()
	seedInstalledPlugin(t, db, "com.test.lang", "Lang Pack", "1.0.0", "none", true)
	seedInstalledPlugin(t, db, "com.test.nolocales", "No Locales", "1.0.0", "none", true)

	localeDir := filepath.Join(dataDir, "plugins", "com.test.lang", "1.0.0", "locales")
	if err := os.MkdirAll(localeDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(localeDir, "de.json"), []byte(`{"greeting":"Hallo"}`), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	// A bad locale file must be skipped, not break the sync.
	if err := os.WriteFile(filepath.Join(localeDir, "fr.json"), []byte(`{broken`), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	// Non-json and directory entries are skipped.
	if err := os.WriteFile(filepath.Join(localeDir, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.Mkdir(filepath.Join(localeDir, "sub.json"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	m, err := Init(ctx, &config.Config{Env: "test"}, db)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { m.Close(context.Background()) })

	loc := &captureLocalizer{}
	m.SetLocalizer(loc)
	if loc.calls != 1 {
		t.Fatalf("SetLocalizer did not sync immediately (calls=%d)", loc.calls)
	}
	if got := loc.overlays["de"]["greeting"]; got != "Hallo" {
		t.Fatalf("overlay missing: %+v", loc.overlays)
	}
	if _, ok := loc.overlays["fr"]; ok {
		t.Fatalf("broken locale file produced an overlay")
	}

	// Reload re-syncs into the same localizer.
	if err := m.Reload(ctx); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if loc.calls != 2 {
		t.Fatalf("Reload did not re-sync locales (calls=%d)", loc.calls)
	}
}

// ut-docs#1881: two different active plugins that ship the same overlay key
// for the same locale used to clobber each other silently and
// non-deterministically (m.Installed is a Go map, so iteration order isn't
// stable across runs) — same class of silent-drop as
// TestLoadMenuEntries_LogsShadowedPageKeyCollision above, applied to locale
// overlays instead of menu entries. Both must now be true: the winner is
// deterministic (stable sorted-by-plugin-id order, later wins — mirroring
// loadMenuEntries' own tie-break), and the collision is logged naming both
// plugin IDs, the locale, and the key.
func TestSyncLocales_LogsShadowedKeyCollisionDeterministically(t *testing.T) {
	dataDir := t.TempDir()
	prev := paths.DataDir()
	paths.Init(dataDir)
	t.Cleanup(func() { paths.Init(prev) })

	db := managerTestDB(t)
	ctx := context.Background()
	// Seeded out of alphabetical order on purpose: if syncLocales ever
	// regresses to iterating the bare m.Installed map, this ordering
	// wouldn't matter (map iteration is unordered either way) — seeding it
	// out of order just documents that the fix doesn't depend on insertion
	// order, only on the plugin id sort.
	seedInstalledPlugin(t, db, "com.test.zzz", "Zzz", "1.0.0", "none", true)
	seedInstalledPlugin(t, db, "com.test.aaa", "Aaa", "1.0.0", "none", true)

	for _, id := range []string{"com.test.zzz", "com.test.aaa"} {
		dir := filepath.Join(dataDir, "plugins", id, "1.0.0", "locales")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "de.json"), []byte(`{"greeting":"`+id+`"}`), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	var logBuf bytes.Buffer
	oldOut := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(oldOut) })

	m, err := Init(ctx, &config.Config{Env: "test"}, db)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { m.Close(context.Background()) })
	loc := &captureLocalizer{}
	m.SetLocalizer(loc)

	// Sorted-by-id order (InstalledIDs) processes com.test.aaa then
	// com.test.zzz, so the later plugin — com.test.zzz — wins deterministically.
	if got := loc.overlays["de"]["greeting"]; got != "com.test.zzz" {
		t.Fatalf("winner not deterministic: got %q, want the alphabetically-last plugin id to win", got)
	}

	logged := logBuf.String()
	if !strings.Contains(logged, "com.test.aaa") || !strings.Contains(logged, "com.test.zzz") ||
		!strings.Contains(logged, `"greeting"`) || !strings.Contains(logged, `"de"`) {
		t.Fatalf("shadowed locale-key collision must name both plugins, the locale and the key, got log: %s", logged)
	}
}

// ut-docs#16: an orphan-owned payment_methods row (plugin_id pointing at a
// plugin that isn't installed) must produce a startup warning, not fail
// Init — this is a log-only surface, not a hard error.
func TestManagerInit_ToleratesOrphanedPaymentMethod(t *testing.T) {
	db := managerTestDB(t)
	ctx := context.Background()

	if _, err := db.Exec(`INSERT INTO payment_methods (id, name, type, is_active, sort_order, plugin_id)
		VALUES ('orphaned', 'Orphaned Tender', 'card', 1, 100, 'com.gone.forever')`); err != nil {
		t.Fatalf("seed orphaned payment method: %v", err)
	}

	m, err := Init(ctx, &config.Config{Env: "test"}, db)
	if err != nil {
		t.Fatalf("Init must tolerate an orphaned payment method (log-only warning), got: %v", err)
	}
	t.Cleanup(func() { m.Close(context.Background()) })
}

// ut-docs#170: the orphan warning's old wording told the operator to
// "reassign/rename the tender" — no such affordance exists anywhere in
// web/ui/ (confirmed by grep at grooming time), so that instruction was
// never actionable. It also read as an alarm on every boot even for a
// legitimately-uninstalled plugin, whose tender row ADR-0031 deliberately
// retains for sales history. The message must stop pointing at the
// nonexistent surface and say plainly that a deliberate uninstall is
// expected, not an error.
func TestOrphanPaymentMethodWarning_DoesNotClaimNonexistentRenameAffordance(t *testing.T) {
	msg := orphanPaymentMethodWarning(data.OrphanedPaymentMethod{
		ID:       "orphaned",
		Name:     "Orphaned Tender",
		PluginID: "com.gone.forever",
	})

	lowerMsg := strings.ToLower(msg)
	for _, forbidden := range []string{"reassign", "rename"} {
		if strings.Contains(lowerMsg, forbidden) {
			t.Fatalf("warning still points at the nonexistent rename/reassign UI surface (contains %q): %s", forbidden, msg)
		}
	}
	for _, want := range []string{"orphaned", "Orphaned Tender", "com.gone.forever", "reinstall", "expected"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("warning missing expected content %q: %s", want, msg)
		}
	}
}

// TestSuppressedPaymentLabelWarning_DoesNotClaimNonexistentRenameAffordance
// is the sibling of the orphan-warning test above (ut-docs#382): the second
// warning loop in warnPaymentMethodAnomalies told the operator to "rename
// the conflicting tender" — the exact same nonexistent affordance
// ut-docs#170 already removed from the sibling message, just left in scope
// out of that ticket's own text quote. Dropped here; the only real remedy
// left is picking a distinct label for the plugin's own entry.
func TestSuppressedPaymentLabelWarning_DoesNotClaimNonexistentRenameAffordance(t *testing.T) {
	msg := suppressedPaymentLabelWarning(data.SuppressedPaymentNameEntry{
		PluginID:   "com.example.tips",
		Key:        "tips-cash",
		Label:      "Cash",
		BlockingID: "cash",
	})

	lowerMsg := strings.ToLower(msg)
	for _, forbidden := range []string{"reassign", "rename"} {
		if strings.Contains(lowerMsg, forbidden) {
			t.Fatalf("warning still points at the nonexistent rename/reassign UI surface (contains %q): %s", forbidden, msg)
		}
	}
	for _, want := range []string{"com.example.tips", "tips-cash", "Cash", "cash", "distinct label"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("warning missing expected content %q: %s", want, msg)
		}
	}
}

// ut-docs#7487: an overlay_only page entry gets no menu tile (and so no
// /ext dispatch or admin-tree listing); a sibling normal page keeps its tile.
func TestLoadMenuEntriesExcludesOverlayOnlyEntry_7487(t *testing.T) {
	db := managerTestDB(t)
	ctx := context.Background()

	seedInstalledPlugin(t, db, "com.test.oo", "OO Plugin", "1.0.0", "none", true)
	seedMenuEntry(t, db, "com.test.oo", "pick", "Pick")
	seedMenuEntry(t, db, "com.test.oo", "control", "Control")
	if _, err := db.Exec(`UPDATE plugin_entries SET config_json = '{"view":"oo.pick","overlay_only":true}' WHERE key = 'pick'`); err != nil {
		t.Fatalf("set overlay_only: %v", err)
	}

	m, err := Init(ctx, &config.Config{Env: "test"}, db)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { m.Close(context.Background()) })
	if _, ok := m.MenuPlugins["pick"]; ok {
		t.Fatalf("overlay-only entry surfaced as a menu tile: %+v", m.MenuPlugins)
	}
	if _, ok := m.MenuPlugins["control"]; !ok {
		t.Fatalf("sibling page entry wrongly excluded: %+v", m.MenuPlugins)
	}
}
