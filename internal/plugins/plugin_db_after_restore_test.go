package plugins

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/db/plugindb"
	"github.com/universaltill/universal-till/internal/paths"
)

// ut-docs#7238: after a backup restore each installed plugin's own database
// is brought to the schema of the installed plugin version, at boot, and a
// plugin that cannot be migrated is held (not loaded, data untouched) while
// the till starts.

type arFixture struct {
	t      *testing.T
	root   string
	db     *sql.DB
	marker string
}

func newARFixture(t *testing.T) *arFixture {
	t.Helper()
	root := t.TempDir()
	prev := paths.DataDir()
	paths.Init(root)
	resetRestoreHolds()
	t.Cleanup(func() {
		DataManager().CloseAll()
		resetRestoreHolds()
		paths.Init(prev)
	})
	return &arFixture{t: t, root: root, db: hostfnTestDB(t), marker: filepath.Join(root, "restore-plugin-migrate.pending")}
}

func resetRestoreHolds() {
	restoreHolds.mu.Lock()
	restoreHolds.held = map[string]string{}
	restoreHolds.markerPath = ""
	restoreHolds.mu.Unlock()
}

// arSQL is the text of the fixture's migration v (the same text seeds a
// database and ships in a code tree, so the checksums agree).
func arSQL(v int) string {
	return fmt.Sprintf("CREATE TABLE t%d(id INTEGER PRIMARY KEY, body TEXT);", v)
}

func arMigs(n int) []plugindb.Migration {
	var out []plugindb.Migration
	for v := 1; v <= n; v++ {
		out = append(out, plugindb.Migration{Version: v, Name: fmt.Sprintf("m%d", v), SQL: arSQL(v)})
	}
	return out
}

// row inserts the plugins row (wasm) for id at version.
func (f *arFixture) row(id, version string, active bool) {
	f.t.Helper()
	if _, err := f.db.Exec(`INSERT INTO plugin_catalog (id, version, name, runtime, entrypoint, package_url, sha256, min_pos_version, api_version, published_at)
		VALUES (?, ?, 'test', 'wasm', './plugin.wasm', 'file://x', 'x', '0.0.1', '1.0', datetime('now'))`, id, version); err != nil {
		f.t.Fatalf("seed catalog: %v", err)
	}
	if _, err := f.db.Exec(`INSERT INTO plugins (id, name, version, entrypoint, runtime, is_active)
		VALUES (?, 'test', ?, './plugin.wasm', 'wasm', ?)`, id, version, active); err != nil {
		f.t.Fatalf("seed plugin: %v", err)
	}
}

// code writes the installed code tree of id at version: a manifest (with a
// db block when shipped > 0) and migrations 1..shipped. badAt > 0 replaces
// that migration with invalid SQL.
func (f *arFixture) code(id, version string, shipped, badAt int) string {
	f.t.Helper()
	dir := paths.Plugins(id, version)
	dbBlock := ""
	if shipped > 0 {
		dbBlock = `,"db":{"migrations":"db/migrations"}`
	}
	manifest := fmt.Sprintf(`{"id":%q,"name":"t","version":%q,"entrypoint":"./plugin.wasm","runtime":"wasm"%s}`, id, version, dbBlock)
	if err := writeFileWithParents(filepath.Join(dir, "manifest.json"), []byte(manifest)); err != nil {
		f.t.Fatal(err)
	}
	for v := 1; v <= shipped; v++ {
		body := arSQL(v)
		if v == badAt {
			body = "THIS IS NOT SQL;"
		}
		if err := writeFileWithParents(filepath.Join(dir, "db", "migrations", fmt.Sprintf("%04d_m%d.sql", v, v)), []byte(body)); err != nil {
			f.t.Fatal(err)
		}
	}
	return dir
}

// plugin = row + code.
func (f *arFixture) plugin(id string, shipped int) {
	f.t.Helper()
	f.row(id, "1.0.0", true)
	f.code(id, "1.0.0", shipped, 0)
}

func (f *arFixture) dbPath(id string) string {
	return filepath.Join(f.root, "plugin-data", id, plugindb.DBFileName)
}

// restoredDB puts a plugin database at migration n on disk, as a restored
// backup would, with one data row in t1.
func (f *arFixture) restoredDB(id string, n int) {
	f.t.Helper()
	m := plugindb.NewManager(filepath.Join(f.root, "plugin-data"), nil)
	st, err := m.Open(context.Background(), id, plugindb.Options{Migrations: arMigs(n)})
	if err != nil {
		f.t.Fatalf("seed %s at migration %d: %v", id, n, err)
	}
	if _, err := st.Exec(context.Background(), `INSERT INTO t1(body) VALUES ('kept')`); err != nil {
		f.t.Fatalf("seed row: %v", err)
	}
	if err := m.Close(id); err != nil {
		f.t.Fatal(err)
	}
}

func (f *arFixture) pending(content string) {
	f.t.Helper()
	if err := os.WriteFile(f.marker, []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *arFixture) run() int {
	f.t.Helper()
	return migrateDataAfterRestore(context.Background(), f.db, DataManager(), f.marker)
}

// arLedger is the number of applied migrations in a plugin database file.
func arLedger(t *testing.T, path string) int {
	t.Helper()
	d, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM _ut_migrations`).Scan(&n); err != nil {
		t.Fatalf("read ledger of %s: %v", path, err)
	}
	return n
}

func arSum(t *testing.T, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

func arGone(t *testing.T, p, what string) {
	t.Helper()
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s: %s must not exist (lstat err = %v)", what, p, err)
	}
}

func arMarker(t *testing.T, path string) restoreMarker {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("marker must still be there: %v", err)
	}
	var mk restoreMarker
	if err := json.Unmarshal(raw, &mk); err != nil {
		t.Fatalf("marker %q: %v", raw, err)
	}
	return mk
}

func (f *arFixture) installState(id string) string {
	f.t.Helper()
	var s string
	if err := f.db.QueryRow(`SELECT install_state FROM plugins WHERE id = ?`, id).Scan(&s); err != nil {
		f.t.Fatal(err)
	}
	return s
}

const arID = "com.test.restored"

func TestAfterRestoreMigratesOlderDatabase_7238(t *testing.T) {
	f := newARFixture(t)
	f.plugin(arID, 3)
	f.restoredDB(arID, 1)
	f.pending(`{"v":1}`)
	f.run()
	const wantLedger = 3
	if got := arLedger(t, f.dbPath(arID)); got != wantLedger {
		t.Fatalf("ledger after the step = %d, want %d", got, wantLedger)
	}
	copyPath := filepath.Join(f.root, "plugin-data", arID, ".pre-upgrade", "restored.db")
	const wantCopyLedger = 1
	if got := arLedger(t, copyPath); got != wantCopyLedger {
		t.Fatalf("ledger of the pre-upgrade copy = %d, want %d (the file as restored)", got, wantCopyLedger)
	}
	arGone(t, f.marker, "marker after a clean pass")
	if reason, held := restoreHeld(arID); held {
		t.Fatalf("a migrated plugin must not be held (reason %q)", reason)
	}
	// The row written before the restore is still there.
	if got := queryPluginRows(t, arID, `SELECT body FROM t1`); got != `[{"body":"kept"}]` {
		t.Fatalf("rows after migration = %s, want the kept row", got)
	}
}

func queryPluginRows(t *testing.T, id, q string) string {
	t.Helper()
	st, err := DataManager().Open(context.Background(), id, plugindb.Options{NoMigrate: true})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	b, err := st.Query(context.Background(), q)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	return string(b)
}

func TestAfterRestoreUpToDateWritesNoCopy_7238(t *testing.T) {
	f := newARFixture(t)
	f.plugin(arID, 3)
	f.restoredDB(arID, 3)
	before := arSum(t, f.dbPath(arID))
	f.pending(`{"v":1}`)
	f.run()
	arGone(t, filepath.Join(f.root, "plugin-data", arID, ".pre-upgrade"), "no pre-upgrade copy for an up-to-date database")
	arGone(t, f.marker, "marker after a clean pass")
	if after := arSum(t, f.dbPath(arID)); after != before {
		t.Fatal("an up-to-date database was changed")
	}
}

func TestAfterRestoreNewerDatabaseIsHeldAndUntouched_7238(t *testing.T) {
	f := newARFixture(t)
	f.plugin(arID, 2)
	// A real module, so that only the hold keeps it from loading.
	guest, err := os.ReadFile(buildBlobGuest(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFileWithParents(paths.Plugins(arID, "1.0.0", "plugin.wasm"), guest); err != nil {
		t.Fatal(err)
	}
	f.restoredDB(arID, 3)
	before := arSum(t, f.dbPath(arID))
	f.pending(`{"v":1}`)
	f.run()

	if after := arSum(t, f.dbPath(arID)); after != before {
		t.Fatal("a newer database must be left byte-for-byte as restored")
	}
	arGone(t, filepath.Join(f.root, "plugin-data", arID, ".pre-upgrade"), "nothing is copied for a held plugin")
	const wantReason = "newer"
	if reason, held := restoreHeld(arID); !held || reason != wantReason {
		t.Fatalf("restoreHeld = %q, %v; want %q, true", reason, held, wantReason)
	}
	mk := arMarker(t, f.marker)
	if !mk.PassDone || mk.Held[arID] != wantReason || len(mk.Held) != 1 {
		t.Fatalf("marker = %+v; want pass_done true and held {%s: %s}", mk, arID, wantReason)
	}

	ctx := context.Background()
	w := NewWasmRuntime(paths.Plugins())
	t.Cleanup(func() { w.Close(ctx) })
	w.Sync(ctx, f.db)
	const wantState = "broken"
	if got := f.installState(arID); got != wantState {
		t.Fatalf("install_state of the held plugin = %q, want %q", got, wantState)
	}
	if _, err := w.HandleEvent(ctx, arID, Event{ID: "e", Type: "x.y", Timestamp: time.Now()}); !errors.Is(err, ErrModuleNotLoaded) {
		t.Fatalf("HandleEvent on the held plugin err = %v, want ErrModuleNotLoaded", err)
	}
	if after := arSum(t, f.dbPath(arID)); after != before {
		t.Fatal("Sync changed the held plugin's database")
	}

	// Control: with the hold gone the same module loads and the row heals.
	clearRestoreHold(arID)
	w.Sync(ctx, f.db)
	if got := f.installState(arID); got != "installed" {
		t.Fatalf("install_state after the hold is cleared = %q, want installed", got)
	}
	arGone(t, f.marker, "marker once the last hold is gone")
}

func TestAfterRestoreFailedMigrationKeepsDataAndOtherPluginsMigrate_7238(t *testing.T) {
	f := newARFixture(t)
	const a, b = "com.test.a-fails", "com.test.b-fine"
	f.row(a, "1.0.0", true)
	f.code(a, "1.0.0", 3, 2) // migration 2 is invalid SQL
	f.plugin(b, 3)
	f.restoredDB(a, 1)
	f.restoredDB(b, 1)
	before := arSum(t, f.dbPath(a))
	f.pending(`{"v":1}`)
	const wantProcessed = 2
	if got := f.run(); got != wantProcessed { // returning at all = no panic
		t.Fatalf("processed = %d, want %d", got, wantProcessed)
	}
	if after := arSum(t, f.dbPath(a)); after != before {
		t.Fatal("a failed migration must leave the restored database byte-for-byte unchanged")
	}
	const wantLedgerA = 1
	if got := arLedger(t, f.dbPath(a)); got != wantLedgerA {
		t.Fatalf("ledger of the failed plugin = %d, want %d", got, wantLedgerA)
	}
	const wantReason = "failed"
	if reason, held := restoreHeld(a); !held || reason != wantReason {
		t.Fatalf("restoreHeld(a) = %q, %v; want %q, true", reason, held, wantReason)
	}
	const wantLedgerB = 3
	if got := arLedger(t, f.dbPath(b)); got != wantLedgerB {
		t.Fatalf("ledger of the healthy plugin = %d, want %d", got, wantLedgerB)
	}
	if _, held := restoreHeld(b); held {
		t.Fatal("the healthy plugin must not be held")
	}
	if mk := arMarker(t, f.marker); !mk.PassDone || len(mk.Held) != 1 || mk.Held[a] != wantReason {
		t.Fatalf("marker = %+v; want pass_done and only %s held", mk, a)
	}
}

func TestAfterRestoreUnreadableMigrationsHold_7238(t *testing.T) {
	f := newARFixture(t)
	f.row(arID, "1.0.0", true)
	dir := f.code(arID, "1.0.0", 2, 0)
	// A stray file makes the migration set unreadable (LoadMigrations refuses it).
	if err := os.WriteFile(filepath.Join(dir, "db", "migrations", "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.restoredDB(arID, 1)
	before := arSum(t, f.dbPath(arID))
	f.pending(`{"v":1}`)
	f.run()
	const wantReason = "unreadable"
	if reason, held := restoreHeld(arID); !held || reason != wantReason {
		t.Fatalf("restoreHeld = %q, %v; want %q, true", reason, held, wantReason)
	}
	if after := arSum(t, f.dbPath(arID)); after != before {
		t.Fatal("the database of a plugin with unreadable migrations was changed")
	}
}

func TestAfterRestoreNoCodeOnDiskIsSkipped_7238(t *testing.T) {
	f := newARFixture(t)
	f.row(arID, "1.0.0", true) // a row from the restored database, no code tree
	f.pending(`{"v":1}`)
	f.run()
	if reason, held := restoreHeld(arID); held {
		t.Fatalf("a plugin with no code on this till is not held (reason %q)", reason)
	}
	arGone(t, filepath.Join(f.root, "plugin-data", arID), "nothing is created for a plugin with no code")
	arGone(t, f.marker, "marker after the pass")
}

func TestAfterRestoreNoDBBlockCreatesNothing_7238(t *testing.T) {
	f := newARFixture(t)
	f.plugin(arID, 0) // manifest without a db block
	f.pending(`{"v":1}`)
	f.run()
	arGone(t, filepath.Join(f.root, "plugin-data", arID), "a plugin without a db block gets no data directory")
	arGone(t, f.marker, "marker after the pass")
}

func TestAfterRestoreRunsOncePerRestore_7238(t *testing.T) {
	f := newARFixture(t)
	f.plugin(arID, 3)
	f.restoredDB(arID, 1)
	f.pending(`{"v":1}`)
	if got := f.run(); got != 1 {
		t.Fatalf("first boot processed %d plugins, want 1", got)
	}
	copyPath := filepath.Join(f.root, "plugin-data", arID, ".pre-upgrade", "restored.db")
	fi, err := os.Stat(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	dbBefore := arSum(t, f.dbPath(arID))
	// Second boot: no marker, zero work.
	const wantProcessed = 0
	if got := f.run(); got != wantProcessed {
		t.Fatalf("second boot processed %d plugins, want %d", got, wantProcessed)
	}
	fi2, err := os.Stat(copyPath)
	if err != nil || !fi2.ModTime().Equal(fi.ModTime()) {
		t.Fatalf("the pre-upgrade copy was rewritten on the second boot (err %v)", err)
	}
	if arSum(t, f.dbPath(arID)) != dbBefore {
		t.Fatal("the database changed on the second boot")
	}
}

func TestAfterRestoreInterruptedPassRunsAgain_7238(t *testing.T) {
	f := newARFixture(t)
	const a, b = "com.test.a-done", "com.test.b-owed"
	f.plugin(a, 3)
	f.plugin(b, 3)
	f.restoredDB(a, 3) // already migrated before the power cut
	f.restoredDB(b, 1)
	f.pending(`{"v":1}`) // the marker survived as it was
	f.run()
	const wantLedger = 3
	if got := arLedger(t, f.dbPath(b)); got != wantLedger {
		t.Fatalf("ledger of the plugin still owed = %d, want %d", got, wantLedger)
	}
	arGone(t, filepath.Join(f.root, "plugin-data", a, ".pre-upgrade"), "the already migrated plugin gets no new copy")
	arGone(t, f.marker, "marker after the completed pass")
}

func TestAfterRestoreEmptyMarkerMeansFullPass_7238(t *testing.T) {
	for name, content := range map[string]string{"zero bytes": "", "garbage": "\x00\x00{"} {
		t.Run(name, func(t *testing.T) {
			f := newARFixture(t)
			f.plugin(arID, 2)
			f.restoredDB(arID, 1)
			f.pending(content)
			f.run()
			const wantLedger = 2
			if got := arLedger(t, f.dbPath(arID)); got != wantLedger {
				t.Fatalf("ledger = %d, want %d (a full pass)", got, wantLedger)
			}
			arGone(t, f.marker, "marker after the pass")
		})
	}
}

func TestAfterRestoreBringsKeptDataBackWhenLiveIsMissing_7238(t *testing.T) {
	f := newARFixture(t)
	f.plugin(arID, 2)
	// The plugin was uninstalled after the backup: its data is a retained tree.
	m := plugindb.NewManager(filepath.Join(f.root, "plugin-data"), nil)
	st, err := m.Open(context.Background(), arID, plugindb.Options{Migrations: arMigs(1)})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := st.Exec(context.Background(), `INSERT INTO t1(body) VALUES ('kept')`); err != nil {
			t.Fatal(err)
		}
	}
	if dst, err := m.UninstallRetained(arID, 0, ""); err != nil || dst == "" {
		t.Fatalf("UninstallRetained = %q, %v", dst, err)
	}
	arGone(t, f.dbPath(arID), "fixture: live database")
	f.pending(`{"v":1}`)
	f.run()
	const wantRows = `[{"n":3}]`
	if got := queryPluginRows(t, arID, `SELECT count(*) AS n FROM t1`); got != wantRows {
		t.Fatalf("live rows after the step = %s, want %s", got, wantRows)
	}
	DataManager().CloseAll()
	const wantLedger = 2
	if got := arLedger(t, f.dbPath(arID)); got != wantLedger {
		t.Fatalf("ledger = %d, want %d (newest migration)", got, wantLedger)
	}
}

func TestAfterRestoreLiveDataIsNeverReplacedByKeptData_7238(t *testing.T) {
	f := newARFixture(t)
	f.plugin(arID, 1)
	m := plugindb.NewManager(filepath.Join(f.root, "plugin-data"), nil)
	if _, err := m.Open(context.Background(), arID, plugindb.Options{Migrations: arMigs(1)}); err != nil {
		t.Fatal(err)
	}
	dst, err := m.UninstallRetained(arID, 0, "")
	if err != nil || dst == "" {
		t.Fatalf("UninstallRetained = %q, %v", dst, err)
	}
	f.restoredDB(arID, 1) // the restore wrote a live database: one 'kept' row
	f.pending(`{"v":1}`)
	f.run()
	if _, err := os.Stat(dst); err != nil {
		t.Fatalf("the retained tree must stay where it is next to live data: %v", err)
	}
	if got := queryPluginRows(t, arID, `SELECT body FROM t1`); got != `[{"body":"kept"}]` {
		t.Fatalf("live rows = %s, want the restored live row (nothing merged)", got)
	}
}

func TestAfterRestoreHoldClearsOnSuccessfulInstall_7238(t *testing.T) {
	f := newARFixture(t)
	f.plugin(arID, 2)
	f.restoredDB(arID, 3)
	f.pending(`{"v":1}`)
	f.run()
	if _, held := restoreHeld(arID); !held {
		t.Fatal("fixture: the plugin must be held")
	}
	// The shop installs a version whose migrations cover the database.
	codeDir := f.code(arID, "1.1.0", 3, 0)
	m := &Manifest{ID: arID, Version: "1.1.0", DB: &ManifestDB{Migrations: "db/migrations"}}
	up, err := migrateDataWith(context.Background(), DataManager(), m, codeDir, "1.0.0")
	if err != nil {
		t.Fatalf("install of the covering version: %v", err)
	}
	if reason, held := restoreHeld(arID); held {
		t.Fatalf("restoreHeld after a successful install = %q, true; want released", reason)
	}
	arGone(t, f.marker, "marker once the last hold is released")

	// A later install step fails and the migration is undone: the plugin
	// still runs the old code against the newer database, so the hold is back.
	undoDataMigration(up, arID)
	const wantReason = "newer"
	if reason, held := restoreHeld(arID); !held || reason != wantReason {
		t.Fatalf("restoreHeld after the install was undone = %q, %v; want %q, true", reason, held, wantReason)
	}
	if mk := arMarker(t, f.marker); !mk.PassDone || mk.Held[arID] != wantReason {
		t.Fatalf("marker after the undo = %+v; want the hold back", mk)
	}
}

func TestAfterRestoreHeldPluginIsRecheckedNextBoot_7238(t *testing.T) {
	f := newARFixture(t)
	const held, other = "com.test.held", "com.test.other"
	f.plugin(held, 2)
	f.plugin(other, 2)
	f.restoredDB(held, 3)
	f.restoredDB(other, 2)
	f.pending(`{"v":1}`)
	f.run()
	// Next boot: a fresh process has no holds in memory, only the marker.
	resetRestoreHolds()
	const wantProcessed = 1 // only the held id, not every plugin again
	if got := f.run(); got != wantProcessed {
		t.Fatalf("boot after a held pass processed %d plugins, want %d", got, wantProcessed)
	}
	if reason, ok := restoreHeld(held); !ok || reason != "newer" {
		t.Fatalf("restoreHeld on the next boot = %q, %v; want newer, true", reason, ok)
	}
	// The code now covers the database (an update arrived): the hold ends.
	f.code(held, "1.0.0", 3, 0)
	resetRestoreHolds()
	f.run()
	if _, ok := restoreHeld(held); ok {
		t.Fatal("the hold must end once the installed code covers the database")
	}
	arGone(t, f.marker, "marker once no plugin is held")
}

func TestAfterRestoreDisabledPluginIsMigratedToo_7238(t *testing.T) {
	f := newARFixture(t)
	f.row(arID, "1.0.0", false) // is_active = 0
	f.code(arID, "1.0.0", 2, 0)
	f.restoredDB(arID, 1)
	f.pending(`{"v":1}`)
	f.run()
	const wantLedger = 2
	if got := arLedger(t, f.dbPath(arID)); got != wantLedger {
		t.Fatalf("ledger of the disabled plugin = %d, want %d", got, wantLedger)
	}
}

func TestAfterRestoreRefusesSymlinkedMigrationsDir_7238(t *testing.T) {
	f := newARFixture(t)
	f.row(arID, "1.0.0", true)
	dir := f.code(arID, "1.0.0", 2, 0)
	real := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Rename(filepath.Join(dir, "db", "migrations"), real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(dir, "db", "migrations")); err != nil {
		t.Skip("symlinks not available")
	}
	f.restoredDB(arID, 1)
	f.pending(`{"v":1}`)
	f.run()
	if reason, held := restoreHeld(arID); !held || reason != "unreadable" {
		t.Fatalf("restoreHeld = %q, %v; want unreadable, true (migrations path is a symlink)", reason, held)
	}
	if got := arLedger(t, f.dbPath(arID)); got != 1 {
		t.Fatalf("ledger = %d, want 1 (nothing run from a symlinked directory)", got)
	}
}

func TestAfterRestorePublicEntryNeverPanics_7238(t *testing.T) {
	f := newARFixture(t)
	f.pending(`{"v":1}`)
	// A nil database handle would panic inside the pass; boot must go on and
	// the marker must stay so the pass is owed again.
	MigrateDataAfterRestore(context.Background(), nil, f.marker)
	if _, err := os.Stat(f.marker); err != nil {
		t.Fatalf("the marker must survive a pass that did not finish: %v", err)
	}
	if !strings.HasSuffix(f.marker, "restore-plugin-migrate.pending") {
		t.Fatal("fixture marker name drifted from db.PluginDataMigratePendingPath")
	}
}

func TestRestoreHeldNewer(t *testing.T) {
	resetRestoreHolds()
	t.Cleanup(resetRestoreHolds)
	setRestoreHold("p.newer", restoreHoldNewer)
	setRestoreHold("p.failed", restoreHoldFailed)
	if !RestoreHeldNewer("p.newer") {
		t.Error("a plugin held as newer must report true")
	}
	if RestoreHeldNewer("p.failed") || RestoreHeldNewer("p.free") {
		t.Error("only a 'newer' hold reports true (failed holds retry at boot; free plugins are not held)")
	}
}
