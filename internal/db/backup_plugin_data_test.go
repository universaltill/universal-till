package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/db/plugindb"
)

// pdFixture is a data dir with plugin-data/<id>/plugin.db (WAL) and a snapshot DB.
func pdOpenPlugin(t *testing.T, root, id string) *sql.DB {
	t.Helper()
	dir := filepath.Join(root, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	d, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "plugin.db")+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	if _, err := d.Exec(`CREATE TABLE IF NOT EXISTS t (n INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatal(err)
	}
	return d
}

func pdRows(t *testing.T, path string) string {
	t.Helper()
	d, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	r, err := d.Query(`SELECT n, v FROM t ORDER BY n`)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var out string
	for r.Next() {
		var n int
		var v string
		if err := r.Scan(&n, &v); err != nil {
			t.Fatal(err)
		}
		out += fmt.Sprintf("%d=%s;", n, v)
	}
	return out
}

func pdSnapshotFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "snap.db")
	d, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(`CREATE TABLE x (a)`); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBackupPluginDataWhileWriterActiveRestoresIdenticalRows(t *testing.T) {
	root := filepath.Join(t.TempDir(), "plugin-data")
	w := pdOpenPlugin(t, root, "shop-a")
	for i := 0; i < 200; i++ {
		if _, err := w.Exec(`INSERT INTO t (v) VALUES (?)`, fmt.Sprint("row", i)); err != nil {
			t.Fatal(err)
		}
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // writer stays active during the backup
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				_, _ = w.Exec(`INSERT INTO t (v) VALUES (?)`, "live")
			}
		}
	}()
	snap := pdSnapshotFile(t)
	err := EmbedBackupPluginData(context.Background(), snap, root)
	close(stop)
	wg.Wait()
	if err != nil {
		t.Fatal(err)
	}
	// Restore onto a fresh data dir.
	fresh := filepath.Join(t.TempDir(), "plugin-data")
	n, err := RestoreBackupPluginData(snap, fresh)
	if err != nil || n != 1 {
		t.Fatalf("restore n=%d err=%v", n, err)
	}
	got := pdRows(t, filepath.Join(fresh, "shop-a", "plugin.db"))
	var want string
	for i := 1; i <= 200; i++ {
		want += fmt.Sprintf("%d=row%d;", i, i-1)
	}
	if len(got) < len(want) || got[:len(want)] != want {
		t.Fatalf("the 200 committed rows must be identical after restore; got %.80s...", got)
	}
	// Integrity of the restored file.
	d, _ := sql.Open("sqlite", "file:"+filepath.Join(fresh, "shop-a", "plugin.db")+"?mode=ro")
	defer d.Close()
	var ic string
	if err := d.QueryRow(`PRAGMA integrity_check`).Scan(&ic); err != nil || ic != "ok" {
		t.Fatalf("integrity %q %v", ic, err)
	}
	// Table dropped: a second boot is a no-op.
	if n, err := RestoreBackupPluginData(snap, fresh); n != 0 || err != nil {
		t.Fatalf("second restore n=%d err=%v", n, err)
	}
}

func TestBackupPluginDataCarriesBigBlobsWithNoSizeSkip(t *testing.T) {
	root := filepath.Join(t.TempDir(), "plugin-data")
	blobs := filepath.Join(root, "p1", "blobs")
	if err := os.MkdirAll(blobs, 0o700); err != nil {
		t.Fatal(err)
	}
	big := bytes.Repeat([]byte("abcdefgh"), (backupAssetMaxBytes+3<<20)/8) // > 13 MiB, spans chunks
	if err := os.WriteFile(filepath.Join(blobs, "big.bin"), big, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(blobs, "empty.bin"), nil, 0o600)
	_ = os.WriteFile(filepath.Join(blobs, "Bad Name"), []byte("x"), 0o600)
	snap := pdSnapshotFile(t)
	if err := EmbedBackupPluginData(context.Background(), snap, root); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(t.TempDir(), "plugin-data")
	if n, err := RestoreBackupPluginData(snap, fresh); err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	got, err := os.ReadFile(filepath.Join(fresh, "p1", "blobs", "big.bin"))
	if err != nil || !bytes.Equal(got, big) {
		t.Fatalf("big blob differs (err %v, len %d want %d)", err, len(got), len(big))
	}
	if fi, err := os.Stat(filepath.Join(fresh, "p1", "blobs", "empty.bin")); err != nil || fi.Size() != 0 {
		t.Fatalf("empty blob lost: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fresh, "p1", "blobs", "Bad Name")); err == nil {
		t.Fatal("invalid blob name must not be backed up")
	}
}

func TestBackupPluginDataSkipsSymlinksAndOddRemovedDirs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	root := filepath.Join(t.TempDir(), "plugin-data")
	pdOpenPlugin(t, root, "p1")
	secret := filepath.Join(t.TempDir(), "secret")
	_ = os.WriteFile(secret, []byte("top"), 0o600)
	_ = os.MkdirAll(filepath.Join(root, "p1", "blobs"), 0o700)
	_ = os.Symlink(secret, filepath.Join(root, "p1", "blobs", "link"))
	_ = os.MkdirAll(filepath.Join(root, ".removed", "old"), 0o700)
	_ = os.WriteFile(filepath.Join(root, ".removed", "old", "plugin.db"), []byte("x"), 0o600)
	_ = os.Symlink(t.TempDir(), filepath.Join(root, "linkplugin"))
	snap := pdSnapshotFile(t)
	// The odd .removed/old tree is skipped and named in the (non-fatal)
	// error since ut-docs#7236; everything else is silent as before.
	if err := EmbedBackupPluginData(context.Background(), snap, root); err == nil || !strings.Contains(err.Error(), `"old"`) {
		t.Fatalf("err = %v; want only the odd .removed/old tree reported", err)
	}
	if got := strings.Join(pdArchivePaths(t, snap), ","); got != "p1/plugin.db" {
		t.Fatalf("archive entries = %q, want only p1/plugin.db", got)
	}
}

// hostile writes raw rows into a snapshot's plugin-data table.
func pdHostile(t *testing.T, rels ...string) string {
	t.Helper()
	snap := pdSnapshotFile(t)
	d, _ := sql.Open("sqlite", snap)
	defer d.Close()
	if _, err := d.Exec(`CREATE TABLE ` + backupPluginDataTable + ` (path TEXT NOT NULL, chunk INTEGER NOT NULL, mod INTEGER NOT NULL DEFAULT 0, data BLOB NOT NULL, PRIMARY KEY (path, chunk))`); err != nil {
		t.Fatal(err)
	}
	for _, r := range rels {
		if _, err := d.Exec(`INSERT INTO `+backupPluginDataTable+` (path, chunk, data) VALUES (?, 0, 'evil')`, r); err != nil {
			t.Fatal(err)
		}
	}
	return snap
}

func TestRestorePluginDataRefusesTraversalAndOddEntries(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "data", "plugin-data")
	snap := pdHostile(t,
		"../evil/plugin.db", "p1/../../x/plugin.db", "/abs/plugin.db", `p1\..\x`, "C:/x/plugin.db",
		"p1/blobs/../../escape", "p1/blobs/sub/a", "p1/other.txt", ".removed/x/plugin.db",
		"p1/.pre-upgrade/1.0.0.db", "CON/plugin.db", "p1/blobs/nul", "p1/blobs/.", "../p1/blobs/a")
	n, err := RestoreBackupPluginData(snap, root)
	if n != 0 {
		t.Fatalf("no hostile entry may be written, wrote %d", n)
	}
	if err == nil {
		t.Fatal("refusals must be reported")
	}
	var found []string
	_ = filepath.WalkDir(base, func(p string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			found = append(found, p)
		}
		return nil
	})
	for _, f := range found {
		if filepath.Base(f) != "snap.db" && !bytes.Contains([]byte(f), []byte("snap.db")) {
			t.Fatalf("file written outside the archive rules: %s", f)
		}
	}
}

func TestRestorePluginDataRefusesSymlinkedTargets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	outside := t.TempDir()
	root := filepath.Join(t.TempDir(), "plugin-data")
	_ = os.MkdirAll(root, 0o700)
	// plugin dir is a symlink out of the root
	_ = os.Symlink(outside, filepath.Join(root, "linked"))
	// blobs dir is a symlink out
	_ = os.MkdirAll(filepath.Join(root, "p2"), 0o700)
	_ = os.Symlink(outside, filepath.Join(root, "p2", "blobs"))
	// the target file itself is a symlink
	_ = os.MkdirAll(filepath.Join(root, "p3"), 0o700)
	victim := filepath.Join(outside, "victim")
	_ = os.WriteFile(victim, []byte("orig"), 0o600)
	_ = os.Symlink(victim, filepath.Join(root, "p3", "plugin.db"))
	snap := pdHostile(t, "linked/plugin.db", "p2/blobs/a", "p3/plugin.db")
	n, err := RestoreBackupPluginData(snap, root)
	if n != 0 || err == nil {
		t.Fatalf("n=%d err=%v; every symlinked target must be refused", n, err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "orig" {
		t.Fatal("a symlink carried the restore outside plugin-data")
	}
	ents, _ := os.ReadDir(outside)
	if len(ents) != 1 {
		t.Fatalf("outside dir gained files: %v", ents)
	}
}

func TestRestorePluginDataNeverTouchesPluginsNotInTheArchive(t *testing.T) {
	src := filepath.Join(t.TempDir(), "plugin-data")
	a := pdOpenPlugin(t, src, "plug-a")
	_, _ = a.Exec(`INSERT INTO t (v) VALUES ('from-backup')`)
	snap := pdSnapshotFile(t)
	if err := EmbedBackupPluginData(context.Background(), snap, src); err != nil {
		t.Fatal(err)
	}
	// Live device: A has older/other data, B has its own data; archive has only A.
	live := filepath.Join(t.TempDir(), "plugin-data")
	bdb := pdOpenPlugin(t, live, "plug-b")
	_, _ = bdb.Exec(`INSERT INTO t (v) VALUES ('b-data')`)
	_ = bdb.Close()
	bPath := filepath.Join(live, "plug-b", "plugin.db")
	before, _ := os.ReadFile(bPath)
	// stale -wal beside A's old file must go away on replace
	_ = os.MkdirAll(filepath.Join(live, "plug-a"), 0o700)
	_ = os.WriteFile(filepath.Join(live, "plug-a", "plugin.db"), []byte("old"), 0o600)
	_ = os.WriteFile(filepath.Join(live, "plug-a", "plugin.db-wal"), []byte("stale"), 0o600)
	if n, err := RestoreBackupPluginData(snap, live); err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	after, _ := os.ReadFile(bPath)
	if !bytes.Equal(before, after) {
		t.Fatal("plugin B's database changed though it is not in the archive")
	}
	if _, err := os.Stat(filepath.Join(live, "plug-a", "plugin.db-wal")); err == nil {
		t.Fatal("stale WAL of the replaced database must be removed")
	}
	if got := pdRows(t, filepath.Join(live, "plug-a", "plugin.db")); got != "1=from-backup;" {
		t.Fatalf("A rows = %q", got)
	}
	// permissions
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(filepath.Join(live, "plug-a", "plugin.db"))
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", fi.Mode())
		}
	}
	_ = context.Background()
}

func TestSnapshotWithAssetsCarriesPluginData(t *testing.T) {
	data := t.TempDir()
	assets := filepath.Join(data, "public", "assets")
	_ = os.MkdirAll(assets, 0o755)
	w := pdOpenPlugin(t, filepath.Join(data, "plugin-data"), "p1")
	_, _ = w.Exec(`INSERT INTO t (v) VALUES ('kept')`)
	dbPath := filepath.Join(data, "till.db")
	database, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	snap, err := SnapshotWithAssets(database.DB, dbPath, assets)
	if err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(t.TempDir(), "plugin-data")
	if n, err := RestoreBackupPluginData(snap, fresh); err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if got := pdRows(t, filepath.Join(fresh, "p1", "plugin.db")); got != "1=kept;" {
		t.Fatalf("rows %q", got)
	}
}

// ---- ut-docs#7236: retained plugin data in backups ----

// pdArchivePaths lists the distinct entry paths of a snapshot, sorted.
func pdArchivePaths(t *testing.T, snap string) []string {
	t.Helper()
	d, err := sql.Open("sqlite", snap)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	rows, err := d.Query(`SELECT DISTINCT path FROM ` + backupPluginDataTable + ` ORDER BY path`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// pdSeed creates plugin id under root with n rows and closes the writer.
func pdSeed(t *testing.T, root, id string, n int) {
	t.Helper()
	d := pdOpenPlugin(t, root, id)
	for i := 0; i < n; i++ {
		if _, err := d.Exec(`INSERT INTO t (v) VALUES (?)`, fmt.Sprint("r", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
}

func pdCount(t *testing.T, path string) int {
	t.Helper()
	d, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM t`).Scan(&n); err != nil {
		t.Fatalf("count rows of %s: %v", path, err)
	}
	return n
}

// pdRetain soft-deletes plugin id (keep 10 years) and returns the retained
// directory's base name (<id>-YYYYMMDD[.N]).
func pdRetain(t *testing.T, root, id string) string {
	t.Helper()
	dst, err := plugindb.NewManager(root, nil).UninstallRetained(id, 10, "k")
	if err != nil || dst == "" {
		t.Fatalf("UninstallRetained(%s) = %q, %v", id, dst, err)
	}
	return filepath.Base(dst)
}

// pdBackupWipeRestore backs root up, deletes it and restores it; it returns
// the number of files the restore wrote.
func pdBackupWipeRestore(t *testing.T, root string) int {
	t.Helper()
	snap := pdSnapshotFile(t)
	if err := EmbedBackupPluginData(context.Background(), snap, root); err != nil {
		t.Fatalf("backup: %v", err)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	n, err := RestoreBackupPluginData(snap, root)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	return n
}

func pdMissing(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s must not exist (lstat err = %v)", p, err)
	}
}

func TestBackupRestoreKeepsRetainedTree_7236(t *testing.T) {
	root := filepath.Join(t.TempDir(), "plugin-data")
	pdSeed(t, root, "p1", 3)
	dir := pdRetain(t, root, "p1")
	pdBackupWipeRestore(t, root)
	const wantRows = 3
	if got := pdCount(t, filepath.Join(root, ".removed", dir, "plugin.db")); got != wantRows {
		t.Fatalf("retained plugin.db rows after restore = %d, want %d", got, wantRows)
	}
	// A retained tree goes back under .removed, never to the live directory.
	pdMissing(t, filepath.Join(root, "p1"))
}

func TestBackupRestoreKeepsRetainedMarkerAndClock_7236(t *testing.T) {
	root := filepath.Join(t.TempDir(), "plugin-data")
	pdSeed(t, root, "p1", 3)
	dir := pdRetain(t, root, "p1")
	markerPath := filepath.Join(root, ".removed", dir, "removed.json")
	wantMarker, err := os.ReadFile(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	before, err := plugindb.NewManager(root, nil).RemovedInfo("p1")
	if err != nil {
		t.Fatal(err)
	}
	pdBackupWipeRestore(t, root)
	gotMarker, err := os.ReadFile(markerPath)
	if err != nil || !bytes.Equal(gotMarker, wantMarker) {
		t.Fatalf("removed.json after restore = %q (err %v), want the original bytes %q", gotMarker, err, wantMarker)
	}
	after, err := plugindb.NewManager(root, nil).RemovedInfo("p1")
	if err != nil {
		t.Fatalf("RemovedInfo after restore: %v", err)
	}
	if !after.RetainUntil.Equal(before.RetainUntil) || before.RetainUntil.IsZero() {
		t.Fatalf("RetainUntil after restore = %v, want unchanged %v", after.RetainUntil, before.RetainUntil)
	}
	if !after.PurgeAfter.Equal(before.PurgeAfter) {
		t.Fatalf("PurgeAfter after restore = %v, want unchanged %v", after.PurgeAfter, before.PurgeAfter)
	}
	const wantRetained = true
	if after.Retained != wantRetained {
		t.Fatalf("Retained after restore = %v, want %v", after.Retained, wantRetained)
	}
}

func TestBackupRestoreKeepsRetainedBlob_7236(t *testing.T) {
	root := filepath.Join(t.TempDir(), "plugin-data")
	pdSeed(t, root, "p1", 1)
	blobs := filepath.Join(root, "p1", "blobs")
	if err := os.MkdirAll(blobs, 0o700); err != nil {
		t.Fatal(err)
	}
	big := bytes.Repeat([]byte("0123456789abcdef"), (2<<20)/16) // 2 MiB: spans chunks
	if err := os.WriteFile(filepath.Join(blobs, "photo.bin"), big, 0o600); err != nil {
		t.Fatal(err)
	}
	wantSum := sha256.Sum256(big)
	dir := pdRetain(t, root, "p1")
	pdBackupWipeRestore(t, root)
	got, err := os.ReadFile(filepath.Join(root, ".removed", dir, "blobs", "photo.bin"))
	if err != nil {
		t.Fatalf("retained blob after restore: %v", err)
	}
	if gotSum := sha256.Sum256(got); gotSum != wantSum {
		t.Fatalf("retained blob SHA-256 = %x, want %x", gotSum, wantSum)
	}
}

// pdRolledBack writes a real SQLite file with n rows as
// <treeDir>/.pre-upgrade/<name>.
func pdRolledBack(t *testing.T, treeDir, name string, n int) {
	t.Helper()
	pre := filepath.Join(treeDir, ".pre-upgrade")
	if err := os.MkdirAll(pre, 0o700); err != nil {
		t.Fatal(err)
	}
	d, err := sql.Open("sqlite", "file:"+filepath.Join(pre, name))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Exec(`CREATE TABLE t (n INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if _, err := d.Exec(`INSERT INTO t (v) VALUES ('rb')`); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBackupRestoreKeepsRolledBackCopy_7236(t *testing.T) {
	root := filepath.Join(t.TempDir(), "plugin-data")
	pdSeed(t, root, "p1", 1)
	pdRolledBack(t, filepath.Join(root, "p1"), "rolled-back-1.db", 2)
	pdRolledBack(t, filepath.Join(root, "p1"), "1.0.0.db", 4) // a version copy: stays out
	snap := pdSnapshotFile(t)
	if err := EmbedBackupPluginData(context.Background(), snap, root); err != nil {
		t.Fatal(err)
	}
	const wantEntries = "p1/.pre-upgrade/rolled-back-1.db,p1/plugin.db"
	if got := strings.Join(pdArchivePaths(t, snap), ","); got != wantEntries {
		t.Fatalf("archive entries = %q, want %q (the version copy 1.0.0.db is not backed up)", got, wantEntries)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if n, err := RestoreBackupPluginData(snap, root); err != nil || n != 2 {
		t.Fatalf("restore wrote %d files (err %v), want 2", n, err)
	}
	const wantRows = 2
	if got := pdCount(t, filepath.Join(root, "p1", ".pre-upgrade", "rolled-back-1.db")); got != wantRows {
		t.Fatalf("rolled-back copy rows = %d, want %d", got, wantRows)
	}
	pdMissing(t, filepath.Join(root, "p1", ".pre-upgrade", "1.0.0.db"))
}

func TestBackupRetainedTreeWithRolledBackCopy_7236(t *testing.T) {
	root := filepath.Join(t.TempDir(), "plugin-data")
	pdSeed(t, root, "p1", 1)
	pdRolledBack(t, filepath.Join(root, "p1"), "rolled-back-1.db", 2)
	dir := pdRetain(t, root, "p1")
	pdBackupWipeRestore(t, root)
	const wantRows = 2
	if got := pdCount(t, filepath.Join(root, ".removed", dir, ".pre-upgrade", "rolled-back-1.db")); got != wantRows {
		t.Fatalf("retained rolled-back copy rows = %d, want %d", got, wantRows)
	}
}

func TestBackupTwoRetainedTreesOfOnePlugin_7236(t *testing.T) {
	root := filepath.Join(t.TempDir(), "plugin-data")
	pdSeed(t, root, "p1", 1)
	first := pdRetain(t, root, "p1")
	pdSeed(t, root, "p1", 2)
	second := pdRetain(t, root, "p1")
	if second != first+".2" {
		t.Fatalf("second retained dir = %q, want %q", second, first+".2")
	}
	pdBackupWipeRestore(t, root)
	if got := pdCount(t, filepath.Join(root, ".removed", first, "plugin.db")); got != 1 {
		t.Fatalf("first retained tree rows = %d, want 1", got)
	}
	if got := pdCount(t, filepath.Join(root, ".removed", second, "plugin.db")); got != 2 {
		t.Fatalf("second retained tree rows = %d, want 2", got)
	}
}

func TestReinstallAfterRestoreBringsKeptDataBack_7236(t *testing.T) {
	root := filepath.Join(t.TempDir(), "plugin-data")
	pdSeed(t, root, "p1", 3)
	pdRetain(t, root, "p1")
	pdBackupWipeRestore(t, root)
	if err := plugindb.NewManager(root, nil).Restore("p1"); err != nil {
		t.Fatalf("Manager.Restore after a backup restore = %v, want nil", err)
	}
	const wantRows = 3
	if got := pdCount(t, filepath.Join(root, "p1", "plugin.db")); got != wantRows {
		t.Fatalf("live rows after reinstall = %d, want %d", got, wantRows)
	}
}

func TestRetainedDatabaseIsSnapshottedNotRawCopied_7236(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("moves a directory holding an open database")
	}
	root := filepath.Join(t.TempDir(), "plugin-data")
	w := pdOpenPlugin(t, root, "p1")
	w.SetMaxOpenConns(1)
	if _, err := w.Exec(`PRAGMA wal_autocheckpoint=0`); err != nil {
		t.Fatal(err)
	}
	const wantRows = 5
	for i := 0; i < wantRows; i++ {
		if _, err := w.Exec(`INSERT INTO t (v) VALUES ('wal-only')`); err != nil {
			t.Fatal(err)
		}
	}
	// The writer stays open: the rows are committed but live only in -wal.
	if fi, err := os.Stat(filepath.Join(root, "p1", "plugin.db-wal")); err != nil || fi.Size() == 0 {
		t.Fatalf("fixture: expected a non-empty -wal (err %v)", err)
	}
	dir := "p1-" + time.Now().UTC().Format("20060102")
	if err := os.WriteFile(filepath.Join(root, "p1", "removed.json"), []byte(`{"plugin_id":"p1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".removed"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "p1"), filepath.Join(root, ".removed", dir)); err != nil {
		t.Fatal(err)
	}
	snap := pdSnapshotFile(t)
	if err := EmbedBackupPluginData(context.Background(), snap, root); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(t.TempDir(), "plugin-data")
	if _, err := RestoreBackupPluginData(snap, fresh); err != nil {
		t.Fatal(err)
	}
	if got := pdCount(t, filepath.Join(fresh, ".removed", dir, "plugin.db")); got != wantRows {
		t.Fatalf("restored retained rows = %d, want %d (rows that lived only in -wal)", got, wantRows)
	}
	pdMissing(t, filepath.Join(fresh, ".removed", dir, "plugin.db-wal"))
}

func TestBackupRetainedFreeSpaceCheck_7236(t *testing.T) {
	root := filepath.Join(t.TempDir(), "plugin-data")
	pdSeed(t, root, "p1", 3)
	dir := pdRetain(t, root, "p1")
	blobs := filepath.Join(root, "live", "blobs")
	if err := os.MkdirAll(blobs, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blobs, "a.bin"), []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	prev := pluginFreeBytes
	pluginFreeBytes = func(string) (uint64, bool) { return 1, true }
	t.Cleanup(func() { pluginFreeBytes = prev })
	snap := pdSnapshotFile(t)
	err := EmbedBackupPluginData(context.Background(), snap, root)
	if !errors.Is(err, ErrBackupNoSpace) {
		t.Fatalf("err = %v, want ErrBackupNoSpace for the retained database", err)
	}
	// The marker and the live blob are plain files: still embedded.
	want := ".removed/" + dir + "/removed.json,live/blobs/a.bin"
	if got := strings.Join(pdArchivePaths(t, snap), ","); got != want {
		t.Fatalf("archive entries = %q, want %q (no retained plugin.db)", got, want)
	}
}

// pdArchive writes a snapshot whose plugin-data table holds exactly the
// given path -> bytes entries (one chunk each).
func pdArchive(t *testing.T, entries map[string]string) string {
	t.Helper()
	snap := pdHostile(t)
	d, err := sql.Open("sqlite", snap)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for rel, body := range entries {
		if _, err := d.Exec(`INSERT INTO `+backupPluginDataTable+` (path, chunk, data) VALUES (?, 0, ?)`, rel, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	return snap
}

// pdFilesUnder lists every non-directory under dir, relative, slash-separated.
func pdFilesUnder(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out
}

func TestRestoreRefusesHostileRetainedEntries_7236(t *testing.T) {
	hostile := []string{
		".removed/../x/plugin.db",
		"/.removed/p-20260101/plugin.db",
		".removed/con-20260101/plugin.db",
		".removed/p-2026010/plugin.db",
		".removed/p-20261345/plugin.db",
		".removed/p-20260101/evil.sh",
		".removed/p-20260101/a/b/plugin.db",
		".removed/p-20260101/blobs/../../x",
		".removed/p-20260101/.pre-upgrade/1.0.0.db",
		".removed/p-20260101.12345/plugin.db",
		".removed/p-20260101/removed.json/x",
		"p/.pre-upgrade/1.0.0.db",
		"p/.pre-upgrade/rolled-back-x.db",
		"p/.pre-upgrade/rolled-back-1.db/x",
		"p/.pre-upgrade/../../x.db",
	}
	t.Run("no marker", func(t *testing.T) {
		base := t.TempDir()
		root := filepath.Join(base, "data", "plugin-data")
		entries := map[string]string{"ok/blobs/a.bin": "fine"}
		for _, h := range hostile {
			entries[h] = "evil"
		}
		n, err := RestoreBackupPluginData(pdArchive(t, entries), root)
		const wantWritten = 1
		if n != wantWritten {
			t.Fatalf("written = %d, want %d (only the valid live entry)", n, wantWritten)
		}
		for _, h := range hostile {
			if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", h)) {
				t.Errorf("hostile entry %q is not named in the error: %v", h, err)
			}
		}
		if got := strings.Join(pdFilesUnder(t, base), ","); got != "data/plugin-data/ok/blobs/a.bin" {
			t.Fatalf("files on disk = %q, want only the valid live entry", got)
		}
	})
	// The same shapes are refused on their own merit when the tree's marker
	// is valid (so it is the shape whitelist that refuses them, not only the
	// missing marker).
	t.Run("with a valid marker", func(t *testing.T) {
		base := t.TempDir()
		root := filepath.Join(base, "data", "plugin-data")
		entries := map[string]string{
			"ok/blobs/a.bin":                   "fine",
			".removed/p-20260101/removed.json": `{"plugin_id":"p"}`,
		}
		for _, h := range hostile {
			entries[h] = "evil"
		}
		n, err := RestoreBackupPluginData(pdArchive(t, entries), root)
		const wantWritten = 2
		if n != wantWritten || err == nil {
			t.Fatalf("written = %d (err %v), want %d: the live entry and the marker", n, err, wantWritten)
		}
		const wantFiles = "data/plugin-data/.removed/p-20260101/removed.json,data/plugin-data/ok/blobs/a.bin"
		if got := strings.Join(pdFilesUnder(t, base), ","); got != wantFiles {
			t.Fatalf("files on disk = %q, want %q", got, wantFiles)
		}
	})
}

func TestRestoreRefusesRetainedTreeWithoutMarker_7236(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "plugin-data")
	n, err := RestoreBackupPluginData(pdArchive(t, map[string]string{
		".removed/p-20260101/plugin.db":   "db",
		".removed/p-20260101/blobs/a.bin": "blob",
	}), root)
	if n != 0 || err == nil || !strings.Contains(err.Error(), "marker") {
		t.Fatalf("written = %d, err = %v; want 0 files and a marker refusal", n, err)
	}
	if got := pdFilesUnder(t, base); len(got) != 0 {
		t.Fatalf("files on disk = %v, want none", got)
	}
}

func TestRestoreRefusesRetainedMarkerForOtherPlugin_7236(t *testing.T) {
	for name, marker := range map[string]string{
		"other plugin": `{"plugin_id":"other"}`,
		"not json":     `evil`,
		"too big":      `{"plugin_id":"p","reason_key":"` + strings.Repeat("x", 5000) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			root := filepath.Join(base, "plugin-data")
			n, err := RestoreBackupPluginData(pdArchive(t, map[string]string{
				".removed/p-20260101/removed.json": marker,
				".removed/p-20260101/plugin.db":    "db",
			}), root)
			if n != 0 || err == nil {
				t.Fatalf("written = %d, err = %v; want the whole tree refused (0 files)", n, err)
			}
			if got := pdFilesUnder(t, base); len(got) != 0 {
				t.Fatalf("files on disk = %v, want none", got)
			}
		})
	}
}

func TestRestoreRefusesSymlinkedRemovedDir_7236(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	entries := map[string]string{
		".removed/p-20260101/removed.json": `{"plugin_id":"p"}`,
		".removed/p-20260101/plugin.db":    "db",
		".removed/p-20260101/blobs/a.bin":  "blob",
	}
	t.Run(".removed is a symlink", func(t *testing.T) {
		outside := t.TempDir()
		root := filepath.Join(t.TempDir(), "plugin-data")
		_ = os.MkdirAll(root, 0o700)
		if err := os.Symlink(outside, filepath.Join(root, ".removed")); err != nil {
			t.Fatal(err)
		}
		n, err := RestoreBackupPluginData(pdArchive(t, entries), root)
		if n != 0 || err == nil {
			t.Fatalf("written = %d, err = %v; want 0 and a refusal", n, err)
		}
		if got := pdFilesUnder(t, outside); len(got) != 0 {
			t.Fatalf("the symlink target gained %v, want nothing", got)
		}
	})
	t.Run("the retained dir is a symlink", func(t *testing.T) {
		outside := t.TempDir()
		root := filepath.Join(t.TempDir(), "plugin-data")
		_ = os.MkdirAll(filepath.Join(root, ".removed"), 0o700)
		if err := os.Symlink(outside, filepath.Join(root, ".removed", "p-20260101")); err != nil {
			t.Fatal(err)
		}
		n, err := RestoreBackupPluginData(pdArchive(t, entries), root)
		if n != 0 || err == nil {
			t.Fatalf("written = %d, err = %v; want 0 and a refusal", n, err)
		}
		if got := pdFilesUnder(t, outside); len(got) != 0 {
			t.Fatalf("the symlink target gained %v, want nothing", got)
		}
	})
	t.Run("blobs and .pre-upgrade are symlinks", func(t *testing.T) {
		outside := t.TempDir()
		root := filepath.Join(t.TempDir(), "plugin-data")
		tree := filepath.Join(root, ".removed", "p-20260101")
		_ = os.MkdirAll(tree, 0o700)
		_ = os.MkdirAll(filepath.Join(root, "q"), 0o700)
		if err := os.Symlink(outside, filepath.Join(tree, "blobs")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(root, "q", ".pre-upgrade")); err != nil {
			t.Fatal(err)
		}
		n, err := RestoreBackupPluginData(pdArchive(t, map[string]string{
			".removed/p-20260101/removed.json": `{"plugin_id":"p"}`,
			".removed/p-20260101/blobs/a.bin":  "blob",
			"q/.pre-upgrade/rolled-back-1.db":  "db",
		}), root)
		if n != 1 || err == nil {
			t.Fatalf("written = %d, err = %v; want 1 (the marker) and two refusals", n, err)
		}
		if got := pdFilesUnder(t, outside); len(got) != 0 {
			t.Fatalf("the symlink target gained %v, want nothing", got)
		}
	})
}

func TestOldBackupWithoutRetainedEntriesRestoresAsBefore_7236(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "plugin-data")
	n, err := RestoreBackupPluginData(pdArchive(t, map[string]string{
		"p1/plugin.db":   "db-bytes",
		"p1/blobs/a.bin": "blob-bytes",
	}), root)
	const wantWritten = 2
	if err != nil || n != wantWritten {
		t.Fatalf("written = %d, err = %v; want %d and no error", n, err, wantWritten)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "p1", "plugin.db")); string(b) != "db-bytes" {
		t.Fatalf("p1/plugin.db = %q, want %q", b, "db-bytes")
	}
	if b, _ := os.ReadFile(filepath.Join(root, "p1", "blobs", "a.bin")); string(b) != "blob-bytes" {
		t.Fatalf("p1/blobs/a.bin = %q, want %q", b, "blob-bytes")
	}
	pdMissing(t, filepath.Join(root, ".removed"))
}

func TestBackupSkipsUnmarkedOrOddRemovedDirs_7236(t *testing.T) {
	root := filepath.Join(t.TempDir(), "plugin-data")
	pdSeed(t, root, "p1", 1)
	for _, d := range []string{"old", "p-20260101", "q-20260101", "r-20261345"} {
		dir := filepath.Join(root, ".removed", d)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "plugin.db"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// q's marker names another plugin; r has a valid marker but a wrong date.
	_ = os.WriteFile(filepath.Join(root, ".removed", "q-20260101", "removed.json"), []byte(`{"plugin_id":"z"}`), 0o600)
	_ = os.WriteFile(filepath.Join(root, ".removed", "r-20261345", "removed.json"), []byte(`{"plugin_id":"r"}`), 0o600)
	snap := pdSnapshotFile(t)
	err := EmbedBackupPluginData(context.Background(), snap, root)
	for _, d := range []string{"old", "p-20260101", "q-20260101", "r-20261345"} {
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q", d)) {
			t.Errorf("skipped retained dir %q is not reported: %v", d, err)
		}
	}
	if got := strings.Join(pdArchivePaths(t, snap), ","); got != "p1/plugin.db" {
		t.Fatalf("archive entries = %q, want only the live p1/plugin.db", got)
	}
}

func TestBackupPluginPathShapes_7236(t *testing.T) {
	for rel, wantSegs := range map[string]int{
		"p/plugin.db":   2,
		"p/blobs/a.bin": 3,
		"p/.pre-upgrade/rolled-back-1764460800000000000.db": 3,
		".removed/p-20260101/removed.json":                  3,
		".removed/p-20260101/plugin.db":                     3,
		".removed/p-20260101.2/blobs/a.bin":                 4,
		".removed/p-20260101/.pre-upgrade/rolled-back-1.db": 4,
	} {
		segs, ok := backupPluginPath(rel)
		if !ok || len(segs) != wantSegs {
			t.Errorf("backupPluginPath(%q) = %v, %v; want %d segments, accepted", rel, segs, ok, wantSegs)
		}
	}
}
