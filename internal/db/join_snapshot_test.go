package db

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// countTills opens the SQLite file at dbPath on a fresh connection and
// returns (total rows, rows with a non-NULL bearer_hash) in tills.
func countTills(t *testing.T, dbPath string) (total, withHash int) {
	t.Helper()
	sd, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open %s: %v", dbPath, err)
	}
	defer sd.Close()
	if err := sd.QueryRow(`SELECT COUNT(*) FROM tills`).Scan(&total); err != nil {
		t.Fatalf("count tills in %s: %v", dbPath, err)
	}
	if err := sd.QueryRow(`SELECT COUNT(*) FROM tills WHERE bearer_hash IS NOT NULL`).Scan(&withHash); err != nil {
		t.Fatalf("count bearer_hash in %s: %v", dbPath, err)
	}
	return total, withHash
}

// countTillsViaEscapedURI is countTills' sibling for a dbPath that may
// itself contain '#'/'?' (ut-docs#2030's own test case): countTills' plain
// sql.Open("sqlite", dbPath) — with no "file:" prefix — hits the identical
// truncation this whole card is about, just via a different code path (the
// driver drops everything from the first unescaped '?' onward when the DSN
// isn't URI-form), which would make a test using such a path fail for the
// wrong reason. Opens through the same file:+escapeSQLiteURIPath(...) form
// production code now uses.
func countTillsViaEscapedURI(t *testing.T, dbPath string) (total, withHash int) {
	t.Helper()
	sd, err := sql.Open("sqlite", fmt.Sprintf("file:%s", escapeSQLiteURIPath(dbPath)))
	if err != nil {
		t.Fatalf("open %s: %v", dbPath, err)
	}
	defer sd.Close()
	if err := sd.QueryRow(`SELECT COUNT(*) FROM tills`).Scan(&total); err != nil {
		t.Fatalf("count tills in %s: %v", dbPath, err)
	}
	if err := sd.QueryRow(`SELECT COUNT(*) FROM tills WHERE bearer_hash IS NOT NULL`).Scan(&withHash); err != nil {
		t.Fatalf("count bearer_hash in %s: %v", dbPath, err)
	}
	return total, withHash
}

// ut-docs#426: the copy served to a joining replica must have every till's
// bearer_hash NULLed, while the REAL backup snapshot and the live DB keep
// the real secrets (they're genuine disaster-recovery artifacts).
func TestRedactedJoinSnapshot_NullsBearerHashOnCopyOnly(t *testing.T) {
	path := testDBPath(t)
	d := openTest(t, path)
	for _, row := range [][2]string{{"till-1", "hash-one"}, {"till-2", "hash-two"}} {
		if _, err := d.Exec(`INSERT INTO tills (id, name, bearer_hash) VALUES (?, ?, ?)`,
			row[0], "Till "+row[0], row[1]); err != nil {
			t.Fatalf("seed till: %v", err)
		}
	}

	// A real backup snapshot taken alongside — must stay pristine.
	realSnap, err := Snapshot(d.DB, path)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}

	copyPath, cleanup, err := RedactedJoinSnapshot(d.DB, path)
	if err != nil {
		t.Fatalf("RedactedJoinSnapshot: %v", err)
	}
	if copyPath == realSnap {
		t.Fatalf("redacted copy must be a NEW file, not the real snapshot %s", realSnap)
	}

	if total, withHash := countTills(t, copyPath); total != 2 || withHash != 0 {
		t.Errorf("redacted copy: got %d rows, %d with bearer_hash; want 2 rows, 0 with bearer_hash", total, withHash)
	}
	if total, withHash := countTills(t, realSnap); total != 2 || withHash != 2 {
		t.Errorf("REAL snapshot mutated: got %d rows, %d with bearer_hash; want 2 and 2", total, withHash)
	}
	var live int
	if err := d.QueryRow(`SELECT COUNT(*) FROM tills WHERE bearer_hash IS NOT NULL`).Scan(&live); err != nil {
		t.Fatalf("count live tills: %v", err)
	}
	if live != 2 {
		t.Errorf("LIVE DB mutated: %d rows with bearer_hash, want 2", live)
	}

	// The throwaway copy must be invisible to the settings-page backups list
	// (and un-restorable by name) — it is not a disaster-recovery artifact.
	list, err := ListBackups(path)
	if err != nil {
		t.Fatalf("list backups: %v", err)
	}
	for _, b := range list {
		if b.Name == filepath.Base(copyPath) {
			t.Errorf("redacted copy %s leaked into ListBackups", b.Name)
		}
	}
	if ValidBackupName(filepath.Base(copyPath)) {
		t.Errorf("redacted copy name %s passes ValidBackupName — it must not be restorable", filepath.Base(copyPath))
	}

	cleanup()
	if _, err := os.Stat(copyPath); !os.IsNotExist(err) {
		t.Fatalf("cleanup did not remove the copy: stat err = %v", err)
	}
}

// ut-docs#7097 review: the joining replica never learns the other tills'
// device ids (they are the input of a rename-takes-the-row attack).
func TestRedactedJoinSnapshot_NullsTillDeviceIDs(t *testing.T) {
	path := testDBPath(t)
	d := openTest(t, path)
	if _, err := d.Exec(`INSERT INTO tills (id, name, bearer_hash, device_id) VALUES ('till-1', 'Till 1', 'h', 'till-aaaa')`); err != nil {
		t.Fatalf("seed till: %v", err)
	}
	copyPath, cleanup, err := RedactedJoinSnapshot(d.DB, path)
	if err != nil {
		t.Fatalf("RedactedJoinSnapshot: %v", err)
	}
	defer cleanup()
	sd, err := sql.Open("sqlite", "file:"+escapeSQLiteURIPath(copyPath)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer sd.Close()
	var n int
	if err := sd.QueryRow(`SELECT COUNT(*) FROM tills WHERE device_id IS NOT NULL`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d tills in the join snapshot still carry a device_id", n)
	}
	var live string
	if err := d.QueryRow(`SELECT device_id FROM tills WHERE id = 'till-1'`).Scan(&live); err != nil || live != "till-aaaa" {
		t.Fatalf("the live row lost its device id: %q %v", live, err)
	}
}

// ut-docs#7098: register_devices is main-till-local (ADR-0086): device ids of
// the other tills never reach a joining replica in the join snapshot.
func TestRedactedJoinSnapshot_EmptiesRegisterDevices(t *testing.T) {
	path := testDBPath(t)
	d := openTest(t, path)
	for _, s := range []string{
		`INSERT INTO registers (id, name, is_active) VALUES ('r1','phone',1)`,
		`INSERT INTO register_devices (register_id, device_id, till_id) VALUES ('r1','dev-secret','t1')`,
	} {
		if _, err := d.Exec(s); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	copyPath, cleanup, err := RedactedJoinSnapshot(d.DB, path)
	if err != nil {
		t.Fatalf("RedactedJoinSnapshot: %v", err)
	}
	defer cleanup()
	raw, err := os.ReadFile(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("dev-secret")) {
		t.Fatal("a device id survives in the raw bytes of the join snapshot")
	}
	sd, err := sql.Open("sqlite", "file:"+escapeSQLiteURIPath(copyPath)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer sd.Close()
	var n int
	if err := sd.QueryRow(`SELECT COUNT(*) FROM register_devices`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("register_devices rows in the join snapshot = %d (%v), want 0", n, err)
	}
	var live int
	if err := d.QueryRow(`SELECT COUNT(*) FROM register_devices`).Scan(&live); err != nil || live != 1 {
		t.Fatalf("the live table lost its row: %d %v", live, err)
	}
}

// ut-docs#426 (review finding): SQL-level NULL is not enough. SQLite doesn't
// zero the bytes a shrunk record frees, so a plain `UPDATE ... SET
// bearer_hash = NULL` leaves the real hash strings physically present in the
// copy's page slack — recoverable with a raw byte scan even though every row
// reads back NULL over SQL (which is exactly why the SQL-level assertions in
// the other test here, and in sync_api_test.go, are blind to this class of
// leak on their own). This test reads the copy file's raw bytes, not SQL.
func TestRedactedJoinSnapshot_RealHashesNotRecoverableInRawBytes(t *testing.T) {
	path := testDBPath(t)
	d := openTest(t, path)
	hashes := []string{
		"7f8e9d0c1b2a3948576655443322110ffeeddccbbaa99887766554433221100",
		"1122334455667788990011223344556677889900112233445566778899aabb",
	}
	for i, h := range hashes {
		id := fmt.Sprintf("till-%d", i+1)
		if _, err := d.Exec(`INSERT INTO tills (id, name, bearer_hash) VALUES (?, ?, ?)`,
			id, "Till "+id, h); err != nil {
			t.Fatalf("seed till: %v", err)
		}
	}

	copyPath, cleanup, err := RedactedJoinSnapshot(d.DB, path)
	if err != nil {
		t.Fatalf("RedactedJoinSnapshot: %v", err)
	}
	defer cleanup()

	raw, err := os.ReadFile(copyPath)
	if err != nil {
		t.Fatalf("read copy: %v", err)
	}
	for _, h := range hashes {
		if bytes.Contains(raw, []byte(h)) {
			t.Errorf("real bearer_hash %q recoverable in the served file's raw bytes — a joining replica's copy still physically contains it (ut-docs#426)", h)
		}
	}
}

// ut-docs#2030 (review finding on the original fix): RedactedJoinSnapshot's
// own sql.Open call built its DSN the same unescaped way db.go's
// Open/OpenReadOnly did, and copyPath inherits the data dir verbatim via
// BackupDir — so a data dir containing '#'/'?'/'%' hit the identical
// truncation bug here too, with a more serious consequence than a wrong
// file: secure_delete(1) (the whole reason this function sets the pragma
// via the DSN instead of an Exec'd PRAGMA — see the comment above the
// sql.Open call) would silently never apply, leaving redacted bearer_hash
// values physically recoverable in the copy's page slack — the exact leak
// ut-docs#426 exists to close.
func TestRedactedJoinSnapshot_HandlesSpecialCharsInDataDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "hash#test", "q?mark")
	path := filepath.Join(dir, "unitill-pos.db")
	d := openTest(t, path)

	if _, err := d.Exec(`INSERT INTO tills (id, name, bearer_hash) VALUES ('till-1', 'Till 1', 'secret-hash')`); err != nil {
		t.Fatalf("seed till: %v", err)
	}

	copyPath, cleanup, err := RedactedJoinSnapshot(d.DB, path)
	if err != nil {
		t.Fatalf("RedactedJoinSnapshot on a data dir containing #/? must succeed, got: %v", err)
	}
	defer cleanup()

	if total, withHash := countTillsViaEscapedURI(t, copyPath); total != 1 || withHash != 0 {
		t.Fatalf("redacted copy at a special-char data dir: got %d rows, %d with bearer_hash; want 1 and 0 (wrong file opened, or the redaction UPDATE silently no-opped against a truncated DSN?)", total, withHash)
	}

	raw, err := os.ReadFile(copyPath)
	if err != nil {
		t.Fatalf("read copy: %v", err)
	}
	if bytes.Contains(raw, []byte("secret-hash")) {
		t.Errorf("real bearer_hash recoverable in raw bytes at a special-char data dir — secure_delete(1) was silently dropped by a truncated DSN")
	}
}

// An empty tills table (fresh install serving its first join) must not error.
func TestRedactedJoinSnapshot_EmptyTillsTableIsFine(t *testing.T) {
	path := testDBPath(t)
	d := openTest(t, path)

	copyPath, cleanup, err := RedactedJoinSnapshot(d.DB, path)
	if err != nil {
		t.Fatalf("RedactedJoinSnapshot on empty tills: %v", err)
	}
	defer cleanup()
	if total, withHash := countTills(t, copyPath); total != 0 || withHash != 0 {
		t.Errorf("expected an empty tills table in the copy, got %d/%d", total, withHash)
	}
}

// ut-docs#636: the join/enrolment snapshot (GET /api/sync/snapshot — a
// joining replica's starting DB) is built from Snapshot()'s whole-file copy,
// so a reset-archive batch (040_reset_archive.sql, ut-docs#187) must survive
// it the same way it survives a local backup — RedactedJoinSnapshot only
// UPDATEs tills.bearer_hash, it never drops or filters other tables. Pins
// this so a future rewrite of the copy step (e.g. away from a raw file copy
// toward a selective per-table export) can't silently drop archived data for
// a joining replica, the same "join-path gap class" already seen in
// ut-docs#368 (plugin binaries missing from a join).
func TestRedactedJoinSnapshot_PreservesResetArchiveBatch(t *testing.T) {
	path := testDBPath(t)
	d := openTest(t, path)
	if _, err := d.Exec(`INSERT INTO reset_batches (id, created_at, actor_id, sales_count) VALUES ('batch-1', '2026-08-16T00:00:00Z', 'user-1', 1)`); err != nil {
		t.Fatalf("seed reset_batches: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO sales_archive (
		id, receipt_no, status, sale_type, tender_type, offline, sync_status,
		sync_attempts, register_id, currency, subtotal, discount_total, tax_total,
		total, rounding, created_at, till_id, service_charge_amount, order_type,
		order_status, reset_batch_id
	) VALUES (
		'sale-1', 'R-1', 'completed', 'sale', 'cash', 0, 'synced',
		0, 'register-1', 'GBP', 1000, 0, 200,
		1200, 0, '2026-08-16T00:00:00Z', 'till-1', 0, 'counter',
		'completed', 'batch-1'
	)`); err != nil {
		t.Fatalf("seed sales_archive: %v", err)
	}

	copyPath, cleanup, err := RedactedJoinSnapshot(d.DB, path)
	if err != nil {
		t.Fatalf("RedactedJoinSnapshot: %v", err)
	}
	defer cleanup()

	sd, err := sql.Open("sqlite", copyPath)
	if err != nil {
		t.Fatalf("open copy: %v", err)
	}
	defer sd.Close()
	var batches, sales int
	if err := sd.QueryRow(`SELECT COUNT(*) FROM reset_batches WHERE id = 'batch-1'`).Scan(&batches); err != nil {
		t.Fatalf("count reset_batches in join snapshot: %v", err)
	}
	if err := sd.QueryRow(`SELECT COUNT(*) FROM sales_archive WHERE reset_batch_id = 'batch-1'`).Scan(&sales); err != nil {
		t.Fatalf("count sales_archive in join snapshot: %v", err)
	}
	if batches != 1 || sales != 1 {
		t.Errorf("join snapshot archive rows: batches=%d sales=%d, want 1 and 1 — reset-archive data did not survive the join/enrolment snapshot copy", batches, sales)
	}
}

// ut-docs#436: a join-snapshot-*.db left behind by a crash between
// os.CreateTemp and cleanup() (simulated here directly, not by an actual
// crash) must be reaped once it's old enough to no longer plausibly be
// mid-request.
func TestSweepOrphanedJoinSnapshots_RemovesStaleOrphan(t *testing.T) {
	path := testDBPath(t)
	dir, err := BackupDir(path)
	if err != nil {
		t.Fatalf("backup dir: %v", err)
	}

	orphan := filepath.Join(dir, "join-snapshot-stale123.db")
	if err := os.WriteFile(orphan, []byte("stale copy"), 0o644); err != nil {
		t.Fatalf("write orphan: %v", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.WriteFile(orphan+suffix, []byte("sidecar"), 0o644); err != nil {
			t.Fatalf("write sidecar %s: %v", suffix, err)
		}
	}
	old := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(orphan, old, old); err != nil {
		t.Fatalf("backdate orphan mtime: %v", err)
	}

	n, err := SweepOrphanedJoinSnapshots(path)
	if err != nil {
		t.Fatalf("SweepOrphanedJoinSnapshots: %v", err)
	}
	if n != 1 {
		t.Errorf("removed = %d, want 1", n)
	}
	for _, p := range []string{orphan, orphan + "-wal", orphan + "-shm"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s still exists after sweep (stat err = %v)", p, err)
		}
	}
}

// A join-snapshot-*.db created moments ago (simulating one genuinely
// mid-request) must survive the sweep — only genuinely stale copies are
// orphans.
func TestSweepOrphanedJoinSnapshots_LeavesFreshCopyAlone(t *testing.T) {
	path := testDBPath(t)
	dir, err := BackupDir(path)
	if err != nil {
		t.Fatalf("backup dir: %v", err)
	}

	fresh := filepath.Join(dir, "join-snapshot-fresh456.db")
	if err := os.WriteFile(fresh, []byte("in-flight copy"), 0o644); err != nil {
		t.Fatalf("write fresh copy: %v", err)
	}

	n, err := SweepOrphanedJoinSnapshots(path)
	if err != nil {
		t.Fatalf("SweepOrphanedJoinSnapshots: %v", err)
	}
	if n != 0 {
		t.Errorf("removed = %d, want 0 — a fresh in-flight copy must not be swept", n)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("fresh copy removed by sweep: stat err = %v", err)
	}
}

// Real backup files (unitill-pos-*.db) must never be touched by this sweep,
// no matter how old they are.
func TestSweepOrphanedJoinSnapshots_NeverTouchesRealBackups(t *testing.T) {
	path := testDBPath(t)
	d := openTest(t, path)

	realBackup, err := Snapshot(d.DB, path)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(realBackup, old, old); err != nil {
		t.Fatalf("backdate real backup mtime: %v", err)
	}

	if _, err := SweepOrphanedJoinSnapshots(path); err != nil {
		t.Fatalf("SweepOrphanedJoinSnapshots: %v", err)
	}
	if _, err := os.Stat(realBackup); err != nil {
		t.Errorf("real backup %s removed by join-snapshot sweep: stat err = %v", realBackup, err)
	}
}

// ut-docs#2730: the join snapshot must not carry the main till's cloud
// identity — above all its store token — to a joining replica. The rows
// are deleted on the COPY (and not physically recoverable from its bytes);
// the store-level marketplace keys (which store the shop is) still travel,
// and the live DB and the real backup keep everything.
func TestRedactedJoinSnapshot_StripsTillCloudIdentity(t *testing.T) {
	path := testDBPath(t)
	d := openTest(t, path)
	const token = "store-token-9f8e7d6c5b4a39281706f5e4d3c2b1a0"
	for k, v := range map[string]string{
		"marketplace.token":             token,
		"marketplace.device_id":         "till-main",
		"marketplace.device_registered": "till-main",
		"marketplace.enrolled_at":       "2026-09-03T17:16:22Z",
		"marketplace.store_id":          "store-shared",
	} {
		if _, err := d.Exec(`INSERT INTO settings (key, value) VALUES (?, ?)`, k, v); err != nil {
			t.Fatalf("seed %s: %v", k, err)
		}
	}

	copyPath, cleanup, err := RedactedJoinSnapshot(d.DB, path)
	if err != nil {
		t.Fatalf("RedactedJoinSnapshot: %v", err)
	}
	defer cleanup()

	cdb, err := sql.Open("sqlite", copyPath)
	if err != nil {
		t.Fatalf("open copy: %v", err)
	}
	defer cdb.Close()
	for _, k := range []string{"marketplace.token", "marketplace.device_id", "marketplace.device_registered", "marketplace.enrolled_at"} {
		var n int
		if err := cdb.QueryRow(`SELECT COUNT(*) FROM settings WHERE key = ?`, k).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s still in the join snapshot (rows=%d err=%v)", k, n, err)
		}
	}
	var store string
	if err := cdb.QueryRow(`SELECT value FROM settings WHERE key = 'marketplace.store_id'`).Scan(&store); err != nil || store != "store-shared" {
		t.Errorf("store_id = %q (err %v), want the shared store-shared", store, err)
	}
	raw, err := os.ReadFile(copyPath)
	if err != nil {
		t.Fatalf("read copy: %v", err)
	}
	if bytes.Contains(raw, []byte(token)) {
		t.Error("the store token is recoverable from the served file's raw bytes")
	}
	var live string
	if err := d.QueryRow(`SELECT value FROM settings WHERE key = 'marketplace.token'`).Scan(&live); err != nil || live != token {
		t.Errorf("LIVE DB token mutated: %q (err %v)", live, err)
	}
}

// ut-docs#3307 (review finding): till_identity.cloud_id is the id the cloud
// knows THIS till's device row by, kept when a joined till is promoted back
// to main. It is one till's cloud identity, the family TillCloudIdentityPrefixes
// exists for (ut-docs#2730): served to a joining replica it would make that
// replica report the main till's own id the moment its sync.till_id is
// blank, and the cloud would then retire or flag the main till's row. The
// join snapshot strips it; the live DB keeps it.
func TestRedactedJoinSnapshot_StripsTillIdentityCloudID(t *testing.T) {
	path := testDBPath(t)
	d := openTest(t, path)
	if _, err := d.Exec(`INSERT INTO settings (key, value) VALUES ('till_identity.cloud_id', 'main-kept-id')`); err != nil {
		t.Fatalf("seed: %v", err)
	}

	copyPath, cleanup, err := RedactedJoinSnapshot(d.DB, path)
	if err != nil {
		t.Fatalf("RedactedJoinSnapshot: %v", err)
	}
	defer cleanup()

	cdb, err := sql.Open("sqlite", copyPath)
	if err != nil {
		t.Fatalf("open copy: %v", err)
	}
	defer cdb.Close()
	var n int
	if err := cdb.QueryRow(`SELECT COUNT(*) FROM settings WHERE key = 'till_identity.cloud_id'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("till_identity.cloud_id still in the join snapshot (rows=%d err=%v)", n, err)
	}
	var live string
	if err := d.QueryRow(`SELECT value FROM settings WHERE key = 'till_identity.cloud_id'`).Scan(&live); err != nil || live != "main-kept-id" {
		t.Errorf("LIVE DB till_identity.cloud_id mutated: %q (err %v)", live, err)
	}
}

// ut-docs#3673 (ADR-0148 amendment §2): cloudsync.unpaid_checkin.* records
// THIS till's last answered unpaid check-in. Served to a joining replica,
// the main till's markers would make the replica skip its own first-run
// start-up check-in. The join snapshot strips them; the live DB keeps them.
func TestRedactedJoinSnapshot_StripsUnpaidCheckinMarkers(t *testing.T) {
	path := testDBPath(t)
	d := openTest(t, path)
	for _, k := range []string{"cloudsync.unpaid_checkin.version", "cloudsync.unpaid_checkin.date"} {
		if _, err := d.Exec(`INSERT INTO settings (key, value) VALUES (?, 'main')`, k); err != nil {
			t.Fatalf("seed %s: %v", k, err)
		}
	}

	copyPath, cleanup, err := RedactedJoinSnapshot(d.DB, path)
	if err != nil {
		t.Fatalf("RedactedJoinSnapshot: %v", err)
	}
	defer cleanup()

	cdb, err := sql.Open("sqlite", copyPath)
	if err != nil {
		t.Fatalf("open copy: %v", err)
	}
	defer cdb.Close()
	var n int
	if err := cdb.QueryRow(`SELECT COUNT(*) FROM settings WHERE key LIKE 'cloudsync.unpaid\_checkin.%' ESCAPE '\'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("unpaid check-in markers still in the join snapshot (rows=%d err=%v)", n, err)
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM settings WHERE key LIKE 'cloudsync.unpaid\_checkin.%' ESCAPE '\'`).Scan(&n); err != nil || n != 2 {
		t.Errorf("LIVE DB markers mutated: rows=%d (err %v), want 2", n, err)
	}
}

// ut-docs#5198: the previous bearer a till still accepts during a rotation's
// grace window is as secret as the current one -- the join copy must not
// carry it either, and the live DB keeps it.
func TestRedactedJoinSnapshot_NullsPrevBearerHash(t *testing.T) {
	path := testDBPath(t)
	d := openTest(t, path)
	if _, err := d.Exec(`INSERT INTO tills (id, name, bearer_hash, bearer_prev_hash) VALUES ('till-1', 'Till 1', 'hash-new', 'hash-old')`); err != nil {
		t.Fatalf("seed till: %v", err)
	}
	copyPath, cleanup, err := RedactedJoinSnapshot(d.DB, path)
	if err != nil {
		t.Fatalf("RedactedJoinSnapshot: %v", err)
	}
	defer cleanup()

	sd, err := sql.Open("sqlite", copyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer sd.Close()
	var prev sql.NullString
	if err := sd.QueryRow(`SELECT bearer_prev_hash FROM tills WHERE id = 'till-1'`).Scan(&prev); err != nil {
		t.Fatal(err)
	}
	if prev.Valid {
		t.Errorf("redacted copy still carries bearer_prev_hash %q", prev.String)
	}
	if raw, err := os.ReadFile(copyPath); err != nil || bytes.Contains(raw, []byte("hash-old")) {
		t.Errorf("previous bearer hash recoverable in the copy's raw bytes (read err %v)", err)
	}
	var live string
	if err := d.QueryRow(`SELECT bearer_prev_hash FROM tills WHERE id = 'till-1'`).Scan(&live); err != nil || live != "hash-old" {
		t.Errorf("LIVE DB bearer_prev_hash = %q (%v), want hash-old", live, err)
	}
}

// ut-docs#5074: the join snapshot never carries this till's sales-copy
// cursor, change log or other tills' acknowledgements; the copied rows
// themselves (data) stay, and the live DB is untouched.
func TestRedactedJoinSnapshot_ResetsSalesMirrorBookkeeping(t *testing.T) {
	path := testDBPath(t)
	d := openTest(t, path)
	for _, s := range []string{
		`INSERT INTO mirror_state (key, value) VALUES ('epoch', 'e1'), ('cursor', '42')`,
		`INSERT INTO sales_mirror_log (op, ref_id) VALUES ('sale', 's1')`,
		`INSERT INTO sales_mirror_acks (till_id, epoch, acked_seq, acked_at) VALUES ('t2', 'e1', 1, 'x')`,
		`INSERT INTO mirror_sale_arrivals (id, completed_at, local_date) VALUES ('a1', 'x', '2026-10-25')`,
		`INSERT INTO mirror_sales (id, src_seq, epoch, origin_till_id, receipt_no, status, sale_type, tender_type,
  currency, subtotal, discount_total, tax_total, total, rounding, service_charge_amount, service_charge_tax_basis_bp,
  voucher_issue_total, offline, created_at, local_date, received_at)
  VALUES ('m1', 1, 'e1', 't3', 'T3-1', 'completed', 'sale', 'cash', 'GBP', 1, 0, 0, 1, 0, 0, 0, 0, 0, 'x', '2026-10-25', 'x')`,
	} {
		if _, err := d.Exec(s); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	copyPath, cleanup, err := RedactedJoinSnapshot(d.DB, path)
	if err != nil {
		t.Fatalf("RedactedJoinSnapshot: %v", err)
	}
	defer cleanup()
	cdb, err := sql.Open("sqlite", copyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer cdb.Close()
	count := func(q *sql.DB, tb string) int {
		var n int
		if err := q.QueryRow(`SELECT COUNT(*) FROM ` + tb).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, tb := range []string{"mirror_state", "sales_mirror_log", "sales_mirror_acks", "mirror_sale_arrivals"} {
		if n := count(cdb, tb); n != 0 {
			t.Errorf("join snapshot %s has %d rows, want 0", tb, n)
		}
		if n := count(d.DB, tb); n == 0 {
			t.Errorf("LIVE %s was emptied", tb)
		}
	}
	if n := count(cdb, "mirror_sales"); n != 1 {
		t.Errorf("join snapshot mirror_sales = %d, want the copied row kept", n)
	}
}

// ut-docs#5808: a till that re-joins a promoted main till inherits, through
// the join snapshot, the recording time of the sales that main till adopted
// late (sales.recorded_at) and its Z-window floor, so a second promote still
// counts each such sale in exactly one Z. Neither may be redacted.
func TestRedactedJoinSnapshot_KeepsRecordedAtAndWindowFloor_5808(t *testing.T) {
	path := testDBPath(t)
	d := openTest(t, path)
	recorded := time.Now().UTC().Add(-90 * time.Second).Format(time.RFC3339)
	floor := time.Now().UTC().Add(-2 * time.Minute).Format("2006-01-02 15:04:05")
	for _, s := range []string{
		`INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at, completed_at, recorded_at)
  VALUES ('s1', 'R-1', 'completed', 'sale', 'GBP', 1, 0, 0, 1, '` + recorded + `', '` + recorded + `', '` + recorded + `')`,
		`INSERT INTO settings (key, value) VALUES ('reports.eod_window_floor', '` + floor + `')`,
	} {
		if _, err := d.Exec(s); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	copyPath, cleanup, err := RedactedJoinSnapshot(d.DB, path)
	if err != nil {
		t.Fatalf("RedactedJoinSnapshot: %v", err)
	}
	defer cleanup()
	cdb, err := sql.Open("sqlite", copyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer cdb.Close()
	var gotRec sql.NullString
	if err := cdb.QueryRow(`SELECT recorded_at FROM sales WHERE id = 's1'`).Scan(&gotRec); err != nil {
		t.Fatal(err)
	}
	if !gotRec.Valid || gotRec.String != recorded {
		t.Errorf("join snapshot sales.recorded_at = %v, want %q", gotRec, recorded)
	}
	var gotFloor string
	if err := cdb.QueryRow(`SELECT value FROM settings WHERE key = 'reports.eod_window_floor'`).Scan(&gotFloor); err != nil || gotFloor != floor {
		t.Errorf("join snapshot eod_window_floor = %q (%v), want %q", gotFloor, err, floor)
	}
}

func TestRedactedJoinSnapshot_StripsRestoreState(t *testing.T) {
	path := testDBPath(t)
	d := openTest(t, path)
	if _, err := d.Exec(`INSERT OR REPLACE INTO settings (key, value) VALUES ('restore.marker', '{}'), ('restore.receipt_floor', '9000'), ('store.name', 'Shop')`); err != nil {
		t.Fatal(err)
	}
	copyPath, cleanup, err := RedactedJoinSnapshot(d.DB, path)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	c := openTest(t, copyPath)
	var n int
	if err := c.QueryRow(`SELECT COUNT(*) FROM settings WHERE key LIKE 'restore.%'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("restore.* in the join snapshot: %d %v", n, err)
	}
	if err := c.QueryRow(`SELECT COUNT(*) FROM settings WHERE key = 'store.name'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("other settings must stay: %d %v", n, err)
	}
	var live int
	if err := d.QueryRow(`SELECT COUNT(*) FROM settings WHERE key LIKE 'restore.%'`).Scan(&live); err != nil || live != 2 {
		t.Fatalf("the live DB must keep its rows: %d %v", live, err)
	}
}

// ut-docs#7596: which sales a main till accepted is its own bookkeeping; a
// joining till starts with none (it marks the snapshot itself at join).
func TestRedactedJoinSnapshot_EmptiesSalesPushed(t *testing.T) {
	path := testDBPath(t)
	d := openTest(t, path)
	if _, err := d.Exec(`INSERT INTO sales_pushed (sale_id, pushed_at) VALUES ('s1','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	copyPath, cleanup, err := RedactedJoinSnapshot(d.DB, path)
	if err != nil {
		t.Fatalf("RedactedJoinSnapshot: %v", err)
	}
	defer cleanup()
	sd, err := sql.Open("sqlite", "file:"+escapeSQLiteURIPath(copyPath)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer sd.Close()
	var n int
	if err := sd.QueryRow(`SELECT COUNT(*) FROM sales_pushed`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("sales_pushed rows in the join snapshot = %d (%v), want 0", n, err)
	}
}

// ut-docs#8123, ADR-0254 §12: the settings history is the main till's own; a
// joining till's copy starts empty and the live history is untouched.
func TestRedactedJoinSnapshot_EmptiesSettingChangeLog(t *testing.T) {
	path := testDBPath(t)
	d := openTest(t, path)
	if _, err := d.Exec(`INSERT INTO setting_change_log (entry_id, at, group_id, scope, kind, key, source)
		VALUES ('e1', 'x', 'g1', 'shop', 'setting', 'sale.browsing_mode', 'user')`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	copyPath, cleanup, err := RedactedJoinSnapshot(d.DB, path)
	if err != nil {
		t.Fatalf("RedactedJoinSnapshot: %v", err)
	}
	defer cleanup()
	cdb, err := sql.Open("sqlite", copyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer cdb.Close()
	var n int
	if err := cdb.QueryRow(`SELECT COUNT(*) FROM setting_change_log`).Scan(&n); err != nil || n != 0 {
		t.Errorf("join snapshot setting_change_log = %d (err %v), want 0", n, err)
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM setting_change_log`).Scan(&n); err != nil || n != 1 {
		t.Errorf("LIVE setting_change_log = %d (err %v), want 1", n, err)
	}
}
