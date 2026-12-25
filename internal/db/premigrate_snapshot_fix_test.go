package db

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/diskspace"
)

// Fix round for ut-docs#8150 (independent review findings B1, B2, M1-M4,
// m3, m5, T1).

// openSnap is Open with the pre-migration snapshot, as the live boot path asks.
func openSnap(path string) (*DB, error) {
	return OpenWithOptions(path, Options{PreMigrationSnapshot: true})
}

func openRawLive(t *testing.T, path string) *DB {
	t.Helper()
	d, err := openRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func snapFileExists(t *testing.T, dbPath, name string) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(SnapshotsDir(dbPath), name))
	return err == nil
}

func insertSale(t *testing.T, d *DB, id string) {
	t.Helper()
	if _, err := d.Exec(`INSERT INTO sales (id, receipt_no, subtotal, total) VALUES (?,?,1,1)`, id, "R-"+id); err != nil {
		t.Fatal(err)
	}
}

// B1: a clock that went backwards must not make retention delete the record
// just taken.
func TestSnapshotRetention_ClockBackwardsKeepsNewRecord(t *testing.T) {
	stubSeams(t)
	path := newDBAtVersion(t, 3)
	live := openRawLive(t, path)
	base := time.Now().Add(-24 * time.Hour)
	for i := 0; i < 3; i++ {
		snapshotNow = func() time.Time { return base.Add(time.Duration(i) * time.Hour) }
		if _, err := TakePreMigrationSnapshot(live.DB, path, i+1, i+2); err != nil {
			t.Fatal(err)
		}
	}
	snapshotNow = func() time.Time { return base.Add(-72 * time.Hour) } // RTC reset
	rec, err := TakePreMigrationSnapshot(live.DB, path, 10, 11)
	if err != nil {
		t.Fatal(err)
	}
	if !snapFileExists(t, path, rec.File) {
		t.Fatalf("the snapshot just taken (%s) was pruned", rec.File)
	}
	recs, _ := ListSnapshots(path)
	if len(recs) != 3 || recs[0].File != rec.File {
		t.Errorf("records = %v, want the new one first of three", recs)
	}
}

// B2: two openers migrating the same old DB: both succeed, every indexed file
// exists, and only one copy is taken (the second sees the first's result).
func TestPreMigrationSnapshot_TwoOpenersSerialise(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	path := newDBAtVersion(t, embeddedAtOrBelow(t, top-1))
	snapshotStageHook = func(s, _ string) error {
		if s == "vacuumed" || s == "renamed" {
			time.Sleep(300 * time.Millisecond)
		}
		return nil
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, err := openSnap(path)
			if err == nil {
				d.Close()
			}
			errs[i] = err
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("opener %d: %v", i, err)
		}
	}
	recs, err := ListSnapshots(path)
	if err != nil || len(recs) != 1 {
		t.Fatalf("records = %v, %v; want exactly one (the peer must see the migrated ledger)", recs, err)
	}
	for _, r := range recs {
		if !snapFileExists(t, path, r.File) {
			t.Errorf("indexed file %s is missing", r.File)
		}
	}
	if got := ledgerMax(t, path); got != top {
		t.Errorf("ledger = %d, want %d", got, top)
	}
}

// B2: the sweeps never delete a final-named snapshot.
func TestPreMigrationSnapshot_SweepsKeepFinalNamedFiles(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	path := newDBAtVersion(t, embeddedAtOrBelow(t, top-1))
	dir := SnapshotsDir(path)
	_ = os.MkdirAll(dir, 0o755)
	peer := filepath.Join(dir, "premigrate-20260101-000000.000000000-v1-v2.db")
	_ = os.WriteFile(peer, []byte("renamed by a peer, not yet indexed"), 0o644)
	d, err := openSnap(path)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	if _, err := os.Stat(peer); err != nil {
		t.Errorf("an unindexed final-named file was deleted: %v", err)
	}
}

// M1: only the opt-in boot path snapshots.
func TestOpen_WithoutOptInTakesNoSnapshot(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	path := newDBAtVersion(t, embeddedAtOrBelow(t, top-1))
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	if _, err := os.Stat(SnapshotsDir(path)); !os.IsNotExist(err) {
		t.Errorf("plain Open created a snapshots dir (stat err = %v)", err)
	}
	if got := ledgerMax(t, path); got != top {
		t.Errorf("ledger = %d, want %d: plain Open must still migrate", got, top)
	}
}

// M1: importing an older-schema backup must not snapshot the upload.
func TestImportBackupFile_OlderSchemaCreatesNoSnapshots(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	oldPath := newDBAtVersion(t, embeddedAtOrBelow(t, top-1))
	raw, err := os.ReadFile(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	live := testDBPath(t)
	openTest(t, live).Close()
	got, err := ImportBackupFile(live, bytes.NewReader(raw), int64(len(raw)), "")
	if err != nil {
		t.Fatalf("import of an older-schema backup: %v", err)
	}
	if got.Name == "" {
		t.Fatal("no backup kept")
	}
	bdir, _ := BackupDir(live)
	for _, p := range []string{filepath.Join(bdir, snapshotsDirName), SnapshotsDir(live)} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s exists after an import (stat err = %v)", p, err)
		}
	}
}

// M2: a corrupt index is moved aside and the files it named are adopted as
// untrusted + pinned, never deleted, across consecutive runs.
func TestSnapshotIndex_CorruptIndexAdoptsFilesAcrossRuns(t *testing.T) {
	stubSeams(t)
	path := newDBAtVersion(t, 3)
	live := openRawLive(t, path)
	first, err := TakePreMigrationSnapshot(live.DB, path, 3, 4)
	if err != nil {
		t.Fatal(err)
	}
	if err := PinSnapshot(path, first.File, "quarantine-1"); err != nil {
		t.Fatal(err)
	}
	dir := SnapshotsDir(path)
	if err := os.WriteFile(filepath.Join(dir, snapshotIndexName), []byte("{garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i, from := range []int{4, 5} { // two consecutive runs
		if _, err := TakePreMigrationSnapshot(live.DB, path, from, from+1); err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if !snapFileExists(t, path, first.File) {
			t.Fatalf("run %d: the old snapshot was deleted", i)
		}
	}
	if m, _ := filepath.Glob(filepath.Join(dir, snapshotIndexName+".corrupt-*")); len(m) != 1 {
		t.Errorf("moved-aside index files = %v, want 1", m)
	} else if b, _ := os.ReadFile(m[0]); string(b) != "{garbage" {
		t.Errorf("moved-aside content = %q", b)
	}
	recs, err := ListSnapshots(path)
	if err != nil {
		t.Fatal(err)
	}
	var adopted *SnapshotRecord
	for i := range recs {
		if recs[i].File == first.File {
			adopted = &recs[i]
		}
	}
	if adopted == nil {
		t.Fatalf("old file not adopted: %v", recs)
	}
	if !adopted.Untrusted || adopted.SHA256 == "" || len(adopted.PinnedBy) != 1 || adopted.PinnedBy[0] != "index-lost" {
		t.Errorf("adopted = %+v, want untrusted, hashed, pinned_by index-lost", *adopted)
	}
	if _, p, err := LatestTrustedSnapshot(path, 3); err == nil {
		t.Errorf("an adopted file was trusted: %s", p)
	}
}

// M3: an index of another shape or version is unreadable: moved aside, not
// overwritten, nothing deleted.
func TestSnapshotIndex_WrongSchemaVersionIsUnreadable(t *testing.T) {
	cases := map[string]string{
		"empty object": `{}`,
		"null":         `null`,
		"empty file":   ``,
		"future":       `{"schema_version":2,"snapshots":[{"file":"premigrate-future.db"}]}`,
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			stubSeams(t)
			path := newDBAtVersion(t, 3)
			live := openRawLive(t, path)
			dir := SnapshotsDir(path)
			_ = os.MkdirAll(dir, 0o755)
			old := filepath.Join(dir, "premigrate-20260101-000000.000000000-v1-v2.db")
			_ = os.WriteFile(old, []byte("old"), 0o644)
			_ = os.WriteFile(filepath.Join(dir, snapshotIndexName), []byte(doc), 0o644)
			if _, err := readSnapshotIndex(dir); err == nil {
				t.Fatalf("readSnapshotIndex accepted %q", doc)
			}
			if _, err := TakePreMigrationSnapshot(live.DB, path, 3, 4); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(old); err != nil {
				t.Errorf("old file deleted: %v", err)
			}
			m, _ := filepath.Glob(filepath.Join(dir, snapshotIndexName+".corrupt-*"))
			if len(m) != 1 {
				t.Fatalf("moved-aside = %v", m)
			}
			if b, _ := os.ReadFile(m[0]); string(b) != doc {
				t.Errorf("original content not preserved: %q", b)
			}
		})
	}
}

// M4: retries of the same upgrade reuse the copy instead of taking more.
func TestPreMigrationSnapshot_RetriesReuseTheCopy(t *testing.T) {
	stubSeams(t)
	path := newDBAtVersion(t, 3)
	live := openRawLive(t, path)
	var first SnapshotRecord
	for i := 0; i < 3; i++ {
		r, err := TakePreMigrationSnapshot(live.DB, path, 3, 9)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = r
		} else if r.File != first.File {
			t.Errorf("retry %d took a new copy %s, want reuse of %s", i, r.File, first.File)
		}
	}
	if recs, _ := ListSnapshots(path); len(recs) != 1 || len(snapshotFiles(t, path)) != 1 {
		t.Errorf("records = %v files = %v, want one of each", recs, snapshotFiles(t, path))
	}
	// A changed ledger/data is not the same state: a fresh copy.
	insertSale(t, live, "later")
	r, err := TakePreMigrationSnapshot(live.DB, path, 3, 9)
	if err != nil {
		t.Fatal(err)
	}
	if r.File == first.File {
		t.Error("a copy older than the live data was reused")
	}
	// A reused copy is re-verified: a damaged one is not reused.
	r2, _ := TakePreMigrationSnapshot(live.DB, path, 3, 9)
	if r2.File != r.File {
		t.Fatal("expected reuse")
	}
	b, _ := os.ReadFile(filepath.Join(SnapshotsDir(path), r.File))
	b[len(b)-1] ^= 0xff
	_ = os.WriteFile(filepath.Join(SnapshotsDir(path), r.File), b, 0o644)
	r3, err := TakePreMigrationSnapshot(live.DB, path, 3, 9)
	if err != nil || r3.File == r.File {
		t.Errorf("damaged copy reused: %v %v", r3.File, err)
	}
}

// M4: retention keeps the newest record per distinct from_version, so many
// copies of a later state never evict the only copy of the oldest one.
func TestPruneSnapshots_KeepsOnlyCopyOfOldestFromVersion(t *testing.T) {
	stubSeams(t)
	path := newDBAtVersion(t, 3)
	live := openRawLive(t, path)
	oldest, err := TakePreMigrationSnapshot(live.DB, path, 1, 9)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		insertSale(t, live, "x"+string(rune('a'+i))) // data changes: not a reuse
		if _, err := TakePreMigrationSnapshot(live.DB, path, 5, 9); err != nil {
			t.Fatal(err)
		}
	}
	if !snapFileExists(t, path, oldest.File) {
		t.Errorf("the only copy for from_version 1 was evicted: %v", snapshotFiles(t, path))
	}
	if n := len(snapshotFiles(t, path)); n != 3 {
		t.Errorf("files = %d, want 3", n)
	}
}

// m3: prune only ever deletes premigrate-*.db names inside the snapshots dir.
func TestPruneSnapshots_OnlyDeletesPremigrateNames(t *testing.T) {
	stubSeams(t)
	path := newDBAtVersion(t, 3)
	live := openRawLive(t, path)
	dir := SnapshotsDir(path)
	_ = os.MkdirAll(dir, 0o755)
	keep := filepath.Join(dir, "keepme.txt")
	_ = os.WriteFile(keep, []byte("x"), 0o644)
	// A hand-edited index: the oldest records name a non-snapshot file and a
	// path with a directory part; three newer ones push them out of retention.
	idx := snapshotIndex{SchemaVersion: 1, Snapshots: []SnapshotRecord{
		{File: "keepme.txt", Seq: 1, FromVersion: 1},
		{File: "../outside.txt", Seq: 2, FromVersion: 2},
		{File: "premigrate-a.db", Seq: 3, FromVersion: 3},
		{File: "premigrate-b.db", Seq: 4, FromVersion: 4},
		{File: "premigrate-c.db", Seq: 5, FromVersion: 5},
	}}
	outside := filepath.Join(filepath.Dir(dir), "outside.txt")
	_ = os.WriteFile(outside, []byte("x"), 0o644)
	if err := writeSnapshotIndex(dir, idx); err != nil {
		t.Fatal(err)
	}
	_ = live
	if err := pruneSnapshots(path, ""); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{keep, outside} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s deleted by prune: %v", p, err)
		}
	}
}

// m5: the copy is taken BEFORE verifyAppliedMigrations (which may write).
func TestPreMigrationSnapshot_TakenBeforeVerifyAppliedMigrations(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	path := newDBAtVersion(t, embeddedAtOrBelow(t, top-1))
	var order []string
	snapshotStageHook = func(s, _ string) error { order = append(order, "snapshot:"+s); return nil }
	old := verifyAppliedHook
	verifyAppliedHook = func() { order = append(order, "verifyApplied") }
	t.Cleanup(func() { verifyAppliedHook = old })
	d, err := openSnap(path)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	want := []string{"snapshot:vacuumed", "snapshot:verified", "snapshot:renamed", "verifyApplied"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Errorf("order = %v, want %v", order, want)
	}
}

// T1: a flipped byte inside a text payload keeps integrity_check ok, so only
// the sha256 comparison can notice it.
func TestVerifySnapshot_Sha256CatchesPayloadBitFlip(t *testing.T) {
	stubSeams(t)
	path := newDBAtVersion(t, 3)
	live := openRawLive(t, path)
	marker := "SNAPSHOTPAYLOADMARKERSNAPSHOTPAYLOADMARKER"
	if _, err := live.Exec(`INSERT INTO items (id, name, base_price) VALUES ('i9', ?, 1)`, marker); err != nil {
		t.Fatal(err)
	}
	r, err := TakePreMigrationSnapshot(live.DB, path, 3, 4)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(SnapshotsDir(path), r.File)
	b, _ := os.ReadFile(p)
	i := bytes.Index(b, []byte(marker))
	if i < 0 {
		t.Fatal("marker not found in snapshot")
	}
	b[i] ^= 0x01
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifySnapshotFile(p, nil); err != nil {
		t.Fatalf("precondition: integrity_check must still pass: %v", err)
	}
	err = VerifySnapshot(path, r)
	if !errors.Is(err, ErrSnapshotUntrusted) || !strings.Contains(err.Error(), "sha256") {
		t.Errorf("VerifySnapshot = %v, want ErrSnapshotUntrusted (sha256 mismatch)", err)
	}
	recs, _ := ListSnapshots(path)
	if len(recs) != 1 || !recs[0].Untrusted {
		t.Errorf("record not marked untrusted: %v", recs)
	}
}

var _ = sql.ErrNoRows
var _ = diskspace.ErrUnsupported
