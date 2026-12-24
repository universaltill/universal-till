package db

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/diskspace"
)

// ut-docs#8150 (ADR-0257 decision 1): a verified copy of the database is taken
// before any pending migration runs.

// latestEmbeddedVersion is the highest migration the binary carries.
func latestEmbeddedVersion(t *testing.T) int {
	t.Helper()
	migs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	return migs[len(migs)-1].Version
}

// versionBefore is the embedded version just below v: the numbers may have
// gaps (another open change can own the ones between).
func versionBefore(t *testing.T, v int) int {
	t.Helper()
	migs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	prev := 0
	for _, m := range migs {
		if m.Version < v {
			prev = max(prev, m.Version)
		}
	}
	return prev
}

// newDBAtVersion builds a file DB migrated up to v through the real runner,
// seeds a few anchor rows, closes it and returns its path.
func newDBAtVersion(t *testing.T, v int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "unitill-pos.db")
	d := openMigratedTo(t, path, v)
	for _, s := range []string{
		`INSERT INTO sales (id, receipt_no, subtotal, total) VALUES ('s1','R1',100,100),('s2','R2',200,200)`,
		`INSERT INTO items (id, name, base_price) VALUES ('i1','Tea',150)`,
		`INSERT INTO customers (id, name) VALUES ('c1','Ann')`,
	} {
		if _, err := d.DB.Exec(s); err != nil {
			t.Fatalf("seed %.40s: %v", s, err)
		}
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func ledgerMax(t *testing.T, path string) int {
	t.Helper()
	d, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var n int
	if err := d.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func snapshotFiles(t *testing.T, dbPath string) []string {
	t.Helper()
	ents, err := os.ReadDir(SnapshotsDir(dbPath))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), snapshotPrefix) || strings.HasPrefix(e.Name(), snapshotWIPPrefix2) {
			out = append(out, e.Name())
		}
	}
	return out
}

func stubSeams(t *testing.T) {
	t.Helper()
	p, h, n := snapshotDiskProbe, snapshotStageHook, snapshotNow
	t.Cleanup(func() { snapshotDiskProbe, snapshotStageHook, snapshotNow = p, h, n })
}

func TestPreMigrationSnapshot_TakenBeforePendingMigrations(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	path := newDBAtVersion(t, versionBefore(t, top))
	d, err := openSnap(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	d.Close()
	recs, err := ListSnapshots(path)
	if err != nil || len(recs) != 1 {
		t.Fatalf("ListSnapshots = %v, %v; want one record", recs, err)
	}
	r := recs[0]
	if r.FromVersion != versionBefore(t, top) || r.ToVersion != top {
		t.Errorf("from/to = %d/%d, want %d/%d", r.FromVersion, r.ToVersion, versionBefore(t, top), top)
	}
	if r.AnchorCounts["sales"] != 2 || r.AnchorCounts["items"] != 1 {
		t.Errorf("anchor counts = %v", r.AnchorCounts)
	}
	if err := VerifySnapshot(path, r); err != nil {
		t.Errorf("fresh snapshot does not verify: %v", err)
	}
	if got := ledgerMax(t, filepath.Join(SnapshotsDir(path), r.File)); got != versionBefore(t, top) {
		t.Errorf("snapshot ledger = %d, want %d (it must be the PRE-migration state)", got, versionBefore(t, top))
	}
	if got := ledgerMax(t, path); got != top {
		t.Errorf("live ledger = %d, want %d", got, top)
	}
}

func TestPreMigrationSnapshot_SkippedOnFreshInstallMemoryAndUpToDate(t *testing.T) {
	stubSeams(t)
	path := filepath.Join(t.TempDir(), "fresh.db")
	d, err := openSnap(path)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	if _, err := os.Stat(SnapshotsDir(path)); !os.IsNotExist(err) {
		t.Errorf("fresh install created a snapshots dir (stat err = %v)", err)
	}
	d, err = openSnap(path) // up to date now
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	if _, err := os.Stat(SnapshotsDir(path)); !os.IsNotExist(err) {
		t.Errorf("up-to-date Open created a snapshots dir (stat err = %v)", err)
	}
	m, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	m.Close()
}

func TestPreMigrationSnapshot_InjectedFailureLeavesNoTrustedFile(t *testing.T) {
	for _, stage := range []string{"vacuumed", "verified", "renamed"} {
		t.Run(stage, func(t *testing.T) {
			stubSeams(t)
			top := latestEmbeddedVersion(t)
			path := newDBAtVersion(t, versionBefore(t, top))
			snapshotStageHook = func(s, _ string) error {
				if s == stage {
					return errors.New("injected")
				}
				return nil
			}
			if d, err := openSnap(path); !errors.Is(err, ErrSnapshotFailed) {
				if d != nil {
					d.Close()
				}
				t.Fatalf("Open err = %v, want ErrSnapshotFailed", err)
			}
			if got := ledgerMax(t, path); got != versionBefore(t, top) {
				t.Errorf("ledger = %d, want %d: a migration ran without a snapshot", got, versionBefore(t, top))
			}
			if f := snapshotFiles(t, path); len(f) != 0 {
				t.Errorf("files left behind: %v", f)
			}
			if recs, _ := ListSnapshots(path); len(recs) != 0 {
				t.Errorf("index has records: %v", recs)
			}
		})
	}
}

func TestPreMigrationSnapshot_DiskLowRefusesMigration(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	path := newDBAtVersion(t, versionBefore(t, top))
	// plant an old snapshot and a backup that must survive the refusal
	dir := SnapshotsDir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	planted := filepath.Join(dir, "premigrate-old.db")
	if err := os.WriteFile(planted, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	bdir, _ := BackupDir(path)
	backup := filepath.Join(bdir, "unitill-pos-20200101-000000.db")
	if err := os.WriteFile(backup, []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(path)
	snapshotDiskProbe = func(string) (diskspace.Usage, error) {
		return diskspace.Usage{Free: uint64(fi.Size())*5/2 - 1, Total: 1 << 40}, nil
	}
	d, err := openSnap(path)
	if !errors.Is(err, ErrMigrationDiskLow) {
		if d != nil {
			d.Close()
		}
		t.Fatalf("Open err = %v, want ErrMigrationDiskLow", err)
	}
	if got := ledgerMax(t, path); got != versionBefore(t, top) {
		t.Errorf("ledger = %d, want %d", got, versionBefore(t, top))
	}
	for _, p := range []string{planted, backup} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s was touched: %v", p, err)
		}
	}
	if f := snapshotFiles(t, path); len(f) != 1 {
		t.Errorf("snapshot files = %v, want only the planted one", f)
	}
}

func TestPreMigrationSnapshot_DiskProbeUnsupportedProceeds(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	path := newDBAtVersion(t, versionBefore(t, top))
	snapshotDiskProbe = func(string) (diskspace.Usage, error) { return diskspace.Usage{}, diskspace.ErrUnsupported }
	d, err := openSnap(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	d.Close()
	if recs, _ := ListSnapshots(path); len(recs) != 1 {
		t.Errorf("records = %d, want 1", len(recs))
	}
}

func TestPreMigrationSnapshot_DiskExactlyEnoughProceeds(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	path := newDBAtVersion(t, versionBefore(t, top))
	var need uint64
	for _, p := range []string{path, path + "-wal"} {
		if fi, err := os.Stat(p); err == nil {
			need += uint64(fi.Size())
		}
	}
	snapshotDiskProbe = func(string) (diskspace.Usage, error) {
		return diskspace.Usage{Free: (need*5 + 1) / 2, Total: 1 << 40}, nil // ceil(2.5x)
	}
	d, err := openSnap(path)
	if err != nil {
		t.Fatalf("Open at exactly 2.5x: %v", err)
	}
	d.Close()
}

func TestVerifySnapshot_CorruptBytesDetectedAndUntrusted(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	path := newDBAtVersion(t, versionBefore(t, top))
	live, err := openRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	snapshotNow = func() time.Time { return time.Now().Add(-time.Hour) }
	good, err := TakePreMigrationSnapshot(live.DB, path, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	snapshotNow = time.Now
	bad, err := TakePreMigrationSnapshot(live.DB, path, 2, 3)
	if err != nil {
		t.Fatal(err)
	}
	badPath := filepath.Join(SnapshotsDir(path), bad.File)
	b, _ := os.ReadFile(badPath)
	b[len(b)/2] ^= 0xFF
	if err := os.WriteFile(badPath, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := VerifySnapshot(path, bad); !errors.Is(err, ErrSnapshotUntrusted) {
		t.Fatalf("VerifySnapshot err = %v, want ErrSnapshotUntrusted", err)
	}
	recs, _ := ListSnapshots(path)
	var marked bool
	for _, r := range recs {
		if r.File == bad.File {
			marked = r.Untrusted && r.UntrustedReason != ""
		}
	}
	if !marked {
		t.Errorf("bad record not marked untrusted with a reason: %+v", recs)
	}
	got, p, err := LatestTrustedSnapshot(path, 0)
	if err != nil || got.File != good.File || filepath.Base(p) != good.File {
		t.Errorf("LatestTrustedSnapshot = %v %q %v, want the older good one", got.File, p, err)
	}
	if err := VerifySnapshot(path, good); err != nil {
		t.Errorf("good snapshot: %v", err)
	}
}

func TestTakeSnapshot_IntegrityFailureRefusesMigration(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	path := newDBAtVersion(t, versionBefore(t, top))
	snapshotStageHook = func(s, wip string) error {
		if s != "vacuumed" {
			return nil
		}
		b, err := os.ReadFile(wip)
		if err != nil {
			return err
		}
		for i := 4096; i < len(b); i++ {
			b[i] = byte(i*31 + 7)
		}
		return os.WriteFile(wip, b, 0o644)
	}
	d, err := openSnap(path)
	if !errors.Is(err, ErrSnapshotFailed) {
		if d != nil {
			d.Close()
		}
		t.Fatalf("err = %v, want ErrSnapshotFailed", err)
	}
	if got := ledgerMax(t, path); got != versionBefore(t, top) {
		t.Errorf("ledger = %d, want %d", got, versionBefore(t, top))
	}
	if f := snapshotFiles(t, path); len(f) != 0 {
		t.Errorf("files left: %v", f)
	}
}

func TestTakeSnapshot_AnchorCountMismatchRefuses(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	path := newDBAtVersion(t, versionBefore(t, top))
	snapshotStageHook = func(s, wip string) error {
		if s != "vacuumed" {
			return nil
		}
		c, err := sql.Open("sqlite", "file:"+escapeSQLiteURIPath(wip))
		if err != nil {
			return err
		}
		defer c.Close()
		_, err = c.Exec(`DELETE FROM sales WHERE id = 's1'`)
		return err
	}
	d, err := openSnap(path)
	if !errors.Is(err, ErrSnapshotFailed) || !strings.Contains(fmt.Sprint(err), "sales") {
		if d != nil {
			d.Close()
		}
		t.Fatalf("err = %v, want ErrSnapshotFailed naming sales", err)
	}
	if got := ledgerMax(t, path); got != versionBefore(t, top) {
		t.Errorf("ledger = %d", got)
	}
}

func TestPruneSnapshots_KeepsNewestThreePlusPinned(t *testing.T) {
	stubSeams(t)
	path := newDBAtVersion(t, 3)
	live, err := openRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	base := time.Now().Add(-10 * time.Hour)
	var files []string
	for i := 0; i < 5; i++ {
		snapshotNow = func() time.Time { return base.Add(time.Duration(i) * time.Hour) }
		r, err := TakePreMigrationSnapshot(live.DB, path, i, i+1)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, r.File)
		if i == 0 {
			if err := PinSnapshot(path, r.File, "quarantine-1"); err != nil {
				t.Fatal(err)
			}
		}
	}
	dir := SnapshotsDir(path)
	unrelated := filepath.Join(dir, "notes.txt")
	_ = os.WriteFile(unrelated, []byte("keep"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "premigrate-x.db"), []byte("orphan"), 0o644)
	if err := pruneSnapshots(path, ""); err != nil {
		t.Fatal(err)
	}
	got := snapshotFiles(t, path)
	if len(got) != 5 { // newest 3 + pinned + the unindexed file, which is never deleted
		t.Fatalf("files = %v, want newest 3 + pinned + unindexed", got)
	}
	if _, err := os.Stat(filepath.Join(dir, files[0])); err != nil {
		t.Errorf("pinned snapshot deleted: %v", err)
	}
	for _, f := range files[1:2] {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Errorf("%s should be pruned", f)
		}
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Errorf("unrelated file removed: %v", err)
	}
	// unpin makes it prunable
	if err := UnpinSnapshot(path, files[0], "quarantine-1"); err != nil {
		t.Fatal(err)
	}
	if err := pruneSnapshots(path, ""); err != nil {
		t.Fatal(err)
	}
	if len(snapshotFiles(t, path)) != 4 {
		t.Errorf("after unpin: %v, want 4", snapshotFiles(t, path))
	}
}

func TestSnapshotIndex_CorruptJSONFailsTowardKeeping(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	path := newDBAtVersion(t, versionBefore(t, top))
	dir := SnapshotsDir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "premigrate-old.db")
	_ = os.WriteFile(old, []byte("old"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, snapshotIndexName), []byte("{not json"), 0o644)
	d, err := openSnap(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	d.Close()
	if _, err := os.Stat(old); err != nil {
		t.Errorf("old file deleted on a corrupt index: %v", err)
	}
	recs, err := ListSnapshots(path)
	if err != nil || len(recs) != 2 {
		t.Fatalf("records = %v, %v; want the new one + the adopted old file", recs, err)
	}
	if _, p, err := LatestTrustedSnapshot(path, 0); err != nil || strings.HasSuffix(p, "premigrate-old.db") {
		t.Errorf("new snapshot should be the trusted one: %v %v", p, err)
	}
}

func TestPreMigrationSnapshot_WALSourceVerifiesReadOnly(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	path := newDBAtVersion(t, versionBefore(t, top))
	live, err := openRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	if _, err := live.Exec(`PRAGMA wal_autocheckpoint = 0`); err != nil {
		t.Fatal(err)
	}
	if _, err := live.Exec(`INSERT INTO sales (id, receipt_no, subtotal, total) VALUES ('w1','RW',1,1)`); err != nil {
		t.Fatal(err)
	}
	r, err := TakePreMigrationSnapshot(live.DB, path, versionBefore(t, top), top)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if r.AnchorCounts["sales"] != 3 {
		t.Errorf("sales count = %d, want 3 (WAL frames included)", r.AnchorCounts["sales"])
	}
	if err := VerifySnapshot(path, r); err != nil {
		t.Errorf("verify: %v", err)
	}
}

func TestLatestTrustedSnapshot_NoneIsError(t *testing.T) {
	if _, _, err := LatestTrustedSnapshot(filepath.Join(t.TempDir(), "x.db"), 0); err == nil {
		t.Error("want an error when there is no snapshot")
	}
}

// Real kill: the child dies with exit 137 mid-snapshot; the live DB must be
// untouched and the next Open must recover and migrate.
func TestPreMigrationSnapshot_KillDuringSnapshot_LiveUntouched(t *testing.T) {
	for _, stage := range []string{"vacuumed", "verified"} {
		t.Run(stage, func(t *testing.T) {
			stubSeams(t)
			top := latestEmbeddedVersion(t)
			path := newDBAtVersion(t, versionBefore(t, top))
			cmd := exec.Command(os.Args[0], "-test.run=^TestHelperSnapshotKill$")
			cmd.Env = append(os.Environ(), "UT_SNAPSHOT_KILL_STAGE="+stage, "UT_SNAPSHOT_KILL_DB="+path)
			err := cmd.Run()
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.ExitCode() != 137 {
				t.Fatalf("child err = %v, want exit 137", err)
			}
			if got := ledgerMax(t, path); got != versionBefore(t, top) {
				t.Fatalf("ledger = %d, want %d", got, versionBefore(t, top))
			}
			ro, err := OpenReadOnly(path)
			if err != nil {
				t.Fatal(err)
			}
			var res string
			_ = ro.QueryRow(`PRAGMA integrity_check`).Scan(&res)
			var n int
			_ = ro.QueryRow(`SELECT COUNT(*) FROM sales`).Scan(&n)
			ro.Close()
			if res != "ok" || n != 2 {
				t.Errorf("integrity=%q sales=%d", res, n)
			}
			if recs, _ := ListSnapshots(path); len(recs) != 0 {
				t.Errorf("killed run left a trusted record: %v", recs)
			}
			d, err := openSnap(path)
			if err != nil {
				t.Fatalf("recovery Open: %v", err)
			}
			d.Close()
			if f := snapshotFiles(t, path); len(f) != 1 || strings.HasPrefix(f[0], snapshotWIPPrefix2) {
				t.Errorf("after recovery files = %v, want exactly one final snapshot", f)
			}
			if got := ledgerMax(t, path); got != top {
				t.Errorf("ledger = %d, want %d", got, top)
			}
		})
	}
}

func TestHelperSnapshotKill(t *testing.T) {
	stage := os.Getenv("UT_SNAPSHOT_KILL_STAGE")
	if stage == "" {
		t.Skip("helper for the kill test")
	}
	snapshotStageHook = func(s, _ string) error {
		if s == stage {
			os.Exit(137)
		}
		return nil
	}
	_, _ = openSnap(os.Getenv("UT_SNAPSHOT_KILL_DB"))
	os.Exit(0)
}
