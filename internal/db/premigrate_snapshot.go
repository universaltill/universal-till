// Pre-migration snapshots (ut-docs#8150, ADR-0257 decision 1, docs:
// architecture/local-backup.md). Before the first pending migration runs on an
// existing database, the till takes a verified copy of it into <data dir>/
// snapshots/. The copy is only trusted once it is listed in index.json with the
// sha256 of its final bytes; if it cannot be taken and verified, no migration
// runs and the live file is untouched (VACUUM INTO only reads it).
package db

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/diskspace"
	"github.com/universaltill/universal-till/internal/logging"
)

const (
	snapshotsDirName  = "snapshots"
	snapshotIndexName = "index.json"
	snapshotPrefix    = "premigrate-"
	// snapshotWIPPrefix2 names a copy that is not verified yet (the backup
	// path's own snapshotWIPPrefix is a different name).
	snapshotWIPPrefix2 = ".wip-premigrate-"
	snapshotKeep       = 3
	// Free space needed before the copy: 2.5x (db + wal), integer math.
	snapshotDiskFactorNum, snapshotDiskFactorDen = 5, 2
	snapshotTimeLayout                           = "20060102-150405.000000000"
)

var (
	ErrMigrationDiskLow  = errors.New("not enough free space to take a safe copy before updating the database; nothing was changed")
	ErrSnapshotFailed    = errors.New("pre-migration snapshot failed; no migration was run and the database is unchanged")
	ErrSnapshotUntrusted = errors.New("pre-migration snapshot failed verification and is not trusted")
	ErrNoTrustedSnapshot = errors.New("no trusted pre-migration snapshot")
)

// Test seams.
var (
	snapshotDiskProbe = diskspace.Probe
	// snapshotStageHook runs after the stages "vacuumed" (copy written and
	// delivery notes blanked), "verified" and "renamed"; path is the file as
	// it exists at that stage. An error aborts the snapshot.
	snapshotStageHook = func(stage, path string) error { return nil }
	snapshotNow       = time.Now
)

// anchorTables are counted on the live DB and on the copy (when present).
var anchorTables = []string{"schema_migrations", "sales", "sale_lines", "payments",
	"shifts", "audit_log", "items", "customers"}

// SnapshotRecord is one entry of snapshots/index.json.
type SnapshotRecord struct {
	File            string           `json:"file"`
	Seq             int64            `json:"seq"`
	CreatedAt       time.Time        `json:"created_at"`
	FromVersion     int              `json:"from_version"`
	ToVersion       int              `json:"to_version"`
	AppVersion      string           `json:"app_version"`
	SizeBytes       int64            `json:"size_bytes"`
	SHA256          string           `json:"sha256"`
	AnchorCounts    map[string]int64 `json:"anchor_counts"`
	PinnedBy        []string         `json:"pinned_by,omitempty"`
	Untrusted       bool             `json:"untrusted,omitempty"`
	UntrustedReason string           `json:"untrusted_reason,omitempty"`
}

type snapshotIndex struct {
	SchemaVersion int              `json:"schema_version"`
	Snapshots     []SnapshotRecord `json:"snapshots"`
}

// snapshotMu serialises index read-modify-write inside this process; other
// processes are kept out by the snapshots/.lock file (acquireSnapshotLock).
var snapshotMu sync.Mutex

// SnapshotsDir is the directory holding the pre-migration snapshots, next to
// (not inside) backups/ so backup listing, restore and pruning never see them.
func SnapshotsDir(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), snapshotsDirName)
}

// pendingTarget is the highest embedded version above current and within
// maxVersion (0 = no ceiling); current when nothing is pending.
func pendingTarget(migs []migration, current, maxVersion int) int {
	to := current
	for _, m := range migs {
		if m.Version > current && (maxVersion == 0 || m.Version <= maxVersion) && m.Version > to {
			to = m.Version
		}
	}
	return to
}

func snapshotFail(cause error) error {
	return fmt.Errorf("%w: %v", ErrSnapshotFailed, cause)
}

// snapshotLockName is the cross-process lock inside snapshots/ (ut-docs#8150
// review B2): the provision subcommand and the service both run Open without
// the data-dir lock, so the copy and the migrations after it are serialised
// by an OS lock on this file.
const snapshotLockName = ".lock"

// snapshotLockTimeout bounds the wait for a peer's snapshot + migration run.
var snapshotLockTimeout = 5 * time.Minute

// acquireSnapshotLock takes the exclusive OS lock on snapshots/.lock, waiting
// for a peer process (or a second Open in this one) to finish. The returned
// func releases it.
func acquireSnapshotLock(dbPath string) (func(), error) {
	dir := SnapshotsDir(dbPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, snapshotLockName), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(snapshotLockTimeout)
	for {
		err := tryLockExclusive(f)
		if err == nil {
			return func() { _ = f.Close() }, nil
		}
		if !errors.Is(err, errLockHeld) || time.Now().After(deadline) {
			_ = f.Close()
			if errors.Is(err, errLockHeld) {
				return nil, errors.New("another process is still updating the database")
			}
			return nil, err
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// safeSnapshotName reports whether name is a bare premigrate-*.db file name,
// the only kind of file this package ever deletes (review m3).
func safeSnapshotName(name string) bool {
	return name != "" && filepath.Base(name) == name &&
		strings.HasPrefix(name, snapshotPrefix) && strings.HasSuffix(name, ".db")
}

func countsEqual(a, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// reusableSnapshot returns the newest trusted record when it is a copy of
// this very upgrade of unchanged data (same from/to, same row counts) and
// still verifies: a Retry or reboot loop then keeps one copy instead of
// evicting the pre-upgrade one with copies of a half-migrated file (M4).
func reusableSnapshot(dbPath string, from, to int, want map[string]int64) (SnapshotRecord, bool) {
	recs, err := ListSnapshots(dbPath)
	if err != nil {
		return SnapshotRecord{}, false
	}
	for _, r := range recs {
		if r.Untrusted {
			continue
		}
		if r.FromVersion != from || r.ToVersion != to || !countsEqual(r.AnchorCounts, want) {
			return SnapshotRecord{}, false
		}
		if VerifySnapshot(dbPath, r) != nil {
			return SnapshotRecord{}, false
		}
		return r, true
	}
	return SnapshotRecord{}, false
}

// sweepSnapshotLeftovers removes the half-written files of a killed run: wip
// copies and index temp files. It never touches a final-named snapshot. The
// caller holds the snapshot lock, so no peer has one in flight.
func sweepSnapshotLeftovers(dir string) {
	for _, pat := range []string{snapshotWIPPrefix2 + "*", snapshotIndexName + ".tmp-*"} {
		m, _ := filepath.Glob(filepath.Join(dir, pat))
		for _, w := range m {
			_ = os.Remove(w)
		}
	}
}

// TakePreMigrationSnapshot copies the live database to snapshots/, verifies
// the copy and records it. See the file comment for the guarantees. The
// caller serialises against other processes (migrateUpTo holds the snapshot
// lock); the index is serialised in-process by snapshotMu.
func TakePreMigrationSnapshot(live *sql.DB, dbPath string, from, to int) (SnapshotRecord, error) {
	dir := SnapshotsDir(dbPath)

	want, err := anchorCounts(live)
	if err != nil {
		return SnapshotRecord{}, snapshotFail(fmt.Errorf("count live rows: %w", err))
	}
	if rec, ok := reusableSnapshot(dbPath, from, to, want); ok {
		logging.L().Infof("pre-migration snapshot v%d to v%d: reusing %s (data unchanged since)", from, to, rec.File)
		return rec, nil
	}

	// R6: room for the copy, before touching anything.
	var size uint64
	for _, p := range []string{dbPath, dbPath + "-wal"} {
		if fi, err := os.Stat(p); err == nil {
			size += uint64(fi.Size())
		}
	}
	u, perr := snapshotDiskProbe(filepath.Dir(dbPath))
	switch {
	case perr == nil:
		if u.Free*snapshotDiskFactorDen < size*snapshotDiskFactorNum {
			need := (size*snapshotDiskFactorNum + snapshotDiskFactorDen - 1) / snapshotDiskFactorDen
			return SnapshotRecord{}, fmt.Errorf("%w (free %d MB, need %d MB)", ErrMigrationDiskLow, u.Free>>20, need>>20)
		}
	case !errors.Is(perr, diskspace.ErrUnsupported):
		logging.L().Warnf("pre-migration snapshot: disk probe failed, continuing: %v", perr)
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return SnapshotRecord{}, snapshotFail(err)
	}
	sweepSnapshotLeftovers(dir)

	now := snapshotNow().UTC()
	var final, finalPath string
	for {
		final = fmt.Sprintf("%s%s-v%d-v%d.db", snapshotPrefix, now.Format(snapshotTimeLayout), from, to)
		finalPath = filepath.Join(dir, final)
		if _, err := os.Lstat(finalPath); os.IsNotExist(err) {
			break
		}
		now = now.Add(time.Nanosecond) // never rename over an existing snapshot
	}
	wip := filepath.Join(dir, snapshotWIPPrefix2+strconv.Itoa(os.Getpid())+"-"+final)
	renamed := false
	fail := func(err error) (SnapshotRecord, error) {
		_ = os.Remove(wip)
		if renamed {
			_ = os.Remove(finalPath)
		}
		return SnapshotRecord{}, snapshotFail(err)
	}

	if _, err := live.Exec(`VACUUM INTO ?`, wip); err != nil {
		return fail(fmt.Errorf("vacuum into: %w", err))
	}
	// ADR-0215 D9: a retained copy never carries a customer delivery note.
	if err := BlankDeliveryNotesInFile(wip, true); err != nil {
		return fail(fmt.Errorf("blank delivery notes: %w", err))
	}
	if err := snapshotStageHook("vacuumed", wip); err != nil {
		return fail(err)
	}
	if err := verifySnapshotFile(wip, want); err != nil {
		return fail(err)
	}
	if err := snapshotStageHook("verified", wip); err != nil {
		return fail(err)
	}
	sum, size64, err := hashAndSync(wip)
	if err != nil {
		return fail(err)
	}
	if err := os.Rename(wip, finalPath); err != nil {
		return fail(fmt.Errorf("name snapshot: %w", err))
	}
	renamed = true
	syncDir(dir)
	if err := snapshotStageHook("renamed", finalPath); err != nil {
		return fail(err)
	}

	rec := SnapshotRecord{
		File: final, CreatedAt: now, FromVersion: from, ToVersion: to,
		AppVersion: buildinfo.Version, SizeBytes: size64, SHA256: sum, AnchorCounts: want,
	}
	snapshotMu.Lock()
	idx, rerr := readSnapshotIndex(dir)
	if rerr != nil {
		// Unreadable (corrupt, or another shape/version): keep the evidence
		// and every file it may have named (M2/M3).
		logging.L().Errorf("pre-migration snapshot: index unreadable, moving it aside: %v", rerr)
		if err := moveIndexAside(dir); err != nil {
			snapshotMu.Unlock()
			return fail(fmt.Errorf("move unreadable index aside: %w", err))
		}
		idx = snapshotIndex{SchemaVersion: 1}
	}
	adoptUnindexed(dir, &idx, final, rerr != nil)
	rec.Seq = maxSeq(idx) + 1
	idx.Snapshots = append(idx.Snapshots, rec)
	werr := writeSnapshotIndex(dir, idx)
	snapshotMu.Unlock()
	if werr != nil {
		return fail(fmt.Errorf("write index: %w", werr))
	}
	if err := pruneSnapshots(dbPath, final); err != nil {
		logging.L().Warnf("pre-migration snapshot: prune: %v", err)
	}
	logging.L().Infof("pre-migration snapshot v%d to v%d taken: %s (%d bytes)", from, to, final, size64)
	return rec, nil
}

func maxSeq(idx snapshotIndex) int64 {
	var m int64
	for _, r := range idx.Snapshots {
		if r.Seq > m {
			m = r.Seq
		}
	}
	return m
}

// moveIndexAside renames an unreadable index to index.json.corrupt-<stamp>.
func moveIndexAside(dir string) error {
	src := filepath.Join(dir, snapshotIndexName)
	if _, err := os.Lstat(src); os.IsNotExist(err) {
		return nil
	}
	stamp := time.Now().UTC().Format(snapshotTimeLayout)
	return os.Rename(src, filepath.Join(dir, fmt.Sprintf("%s.corrupt-%s-%d", snapshotIndexName, stamp, os.Getpid())))
}

var snapshotNameVersions = regexp.MustCompile(`-v(\d+)-v(\d+)\.db$`)

// adoptUnindexed lists every final-named premigrate-*.db that idx does not
// name (an index lost, or a kill between rename and index) as an untrusted,
// pinned record, so retention never deletes it silently. skip is the file
// being indexed right now. lost marks the reason.
func adoptUnindexed(dir string, idx *snapshotIndex, skip string, lost bool) {
	named := map[string]bool{skip: true}
	for _, r := range idx.Snapshots {
		named[r.File] = true
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	seq := maxSeq(*idx)
	for _, e := range ents { // ReadDir is sorted by name = by timestamp
		n := e.Name()
		if e.IsDir() || !safeSnapshotName(n) || named[n] {
			continue
		}
		sum, size, err := hashAndSync(filepath.Join(dir, n))
		if err != nil {
			logging.L().Warnf("pre-migration snapshot: cannot adopt %s: %v", n, err)
			continue
		}
		rec := SnapshotRecord{
			File: n, SHA256: sum, SizeBytes: size, Untrusted: true,
			UntrustedReason: "found without an index entry; contents never verified against a recorded hash",
			PinnedBy:        []string{"index-lost"},
		}
		if m := snapshotNameVersions.FindStringSubmatch(n); m != nil {
			rec.FromVersion, _ = strconv.Atoi(m[1])
			rec.ToVersion, _ = strconv.Atoi(m[2])
		}
		if fi, err := e.Info(); err == nil {
			rec.CreatedAt = fi.ModTime().UTC()
		}
		seq++
		rec.Seq = seq
		idx.Snapshots = append(idx.Snapshots, rec)
	}
}

// anchorCounts counts rows of every anchor table present in db.
func anchorCounts(db *sql.DB) (map[string]int64, error) {
	out := map[string]int64{}
	for _, t := range anchorTables {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, t).Scan(&n); err != nil {
			return nil, err
		}
		if n == 0 {
			continue
		}
		var c int64
		if err := db.QueryRow(`SELECT COUNT(*) FROM "` + t + `"`).Scan(&c); err != nil {
			return nil, err
		}
		out[t] = c
	}
	return out, nil
}

// openSnapshotRO opens a snapshot file read-only and immutable: no -wal/-shm
// is needed whatever journal mode the copy's header says.
func openSnapshotRO(path string) (*sql.DB, error) {
	return sql.Open("sqlite", fmt.Sprintf("file:%s?mode=ro&immutable=1&_pragma=query_only(1)", escapeSQLiteURIPath(path)))
}

func integrityOK(c *sql.DB) error {
	rows, err := c.Query(`PRAGMA integrity_check`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var msgs []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return err
		}
		msgs = append(msgs, s)
		if len(msgs) >= 5 {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(msgs) != 1 || msgs[0] != "ok" {
		return fmt.Errorf("integrity_check: %s", strings.Join(msgs, "; "))
	}
	return nil
}

// verifySnapshotFile runs integrity_check and, when want is non-nil, compares
// anchor counts.
func verifySnapshotFile(path string, want map[string]int64) error {
	c, err := openSnapshotRO(path)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := integrityOK(c); err != nil {
		return err
	}
	if want == nil {
		return nil
	}
	got, err := anchorCounts(c)
	if err != nil {
		return fmt.Errorf("count copy rows: %w", err)
	}
	for _, t := range anchorTables {
		w, inLive := want[t]
		g, inCopy := got[t]
		if inLive != inCopy || w != g {
			return fmt.Errorf("row count mismatch in %s: live %d, copy %d", t, w, g)
		}
	}
	return nil
}

func hashAndSync(path string) (string, int64, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	if err := f.Sync(); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// syncDir is best effort: some platforms cannot fsync a directory.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

func readSnapshotIndex(dir string) (snapshotIndex, error) {
	b, err := os.ReadFile(filepath.Join(dir, snapshotIndexName))
	if os.IsNotExist(err) {
		return snapshotIndex{SchemaVersion: 1}, nil
	}
	if err != nil {
		return snapshotIndex{}, err
	}
	var idx snapshotIndex
	if err := json.Unmarshal(b, &idx); err != nil {
		return snapshotIndex{}, fmt.Errorf("parse %s: %w", snapshotIndexName, err)
	}
	// Another shape or version (a newer build's, `{}`, `null`) is as
	// unreadable as bad JSON: never read as "no snapshots" (M3).
	if idx.SchemaVersion != 1 {
		return snapshotIndex{}, fmt.Errorf("%s: unsupported schema_version %d", snapshotIndexName, idx.SchemaVersion)
	}
	return idx, nil
}

func writeSnapshotIndex(dir string, idx snapshotIndex) error {
	idx.SchemaVersion = 1
	b, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, snapshotIndexName+".tmp-*") // per-process unique (B2)
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, snapshotIndexName)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	syncDir(dir)
	return nil
}

func sortNewestFirst(s []SnapshotRecord) {
	sort.SliceStable(s, func(i, j int) bool {
		// Append order, not wall clock: a clock that went backwards (dead
		// RTC battery) must not make the newest record look oldest (B1).
		if s[i].Seq != s[j].Seq {
			return s[i].Seq > s[j].Seq
		}
		return s[i].File > s[j].File
	})
}

// ListSnapshots returns the indexed snapshots, newest first. A missing index
// is an empty list; an unreadable one is an error (nothing is trusted).
func ListSnapshots(dbPath string) ([]SnapshotRecord, error) {
	snapshotMu.Lock()
	defer snapshotMu.Unlock()
	idx, err := readSnapshotIndex(SnapshotsDir(dbPath))
	if err != nil {
		return nil, err
	}
	sortNewestFirst(idx.Snapshots)
	return idx.Snapshots, nil
}

// markUntrusted records why a snapshot can no longer be trusted. It never
// repairs or deletes the file.
func markUntrusted(dir, file, reason string) {
	snapshotMu.Lock()
	defer snapshotMu.Unlock()
	idx, err := readSnapshotIndex(dir)
	if err != nil {
		return
	}
	for i := range idx.Snapshots {
		if idx.Snapshots[i].File == file {
			idx.Snapshots[i].Untrusted = true
			idx.Snapshots[i].UntrustedReason = reason
		}
	}
	if err := writeSnapshotIndex(dir, idx); err != nil {
		logging.L().Errorf("pre-migration snapshot: mark %s untrusted: %v", file, err)
	}
}

// VerifySnapshot re-hashes the file and re-runs integrity_check. On any
// mismatch it marks the record untrusted in the index and returns
// ErrSnapshotUntrusted.
func VerifySnapshot(dbPath string, rec SnapshotRecord) error {
	dir := SnapshotsDir(dbPath)
	file := filepath.Base(rec.File)
	if rec.Untrusted {
		return fmt.Errorf("%w: %s", ErrSnapshotUntrusted, rec.UntrustedReason)
	}
	bad := func(reason string) error {
		markUntrusted(dir, file, reason)
		return fmt.Errorf("%w: %s", ErrSnapshotUntrusted, reason)
	}
	p := filepath.Join(dir, file)
	f, err := os.Open(p)
	if err != nil {
		return bad("file unreadable: " + err.Error())
	}
	h := sha256.New()
	_, err = io.Copy(h, f)
	_ = f.Close()
	if err != nil {
		return bad("read failed: " + err.Error())
	}
	if hex.EncodeToString(h.Sum(nil)) != rec.SHA256 {
		return bad("sha256 mismatch")
	}
	if err := verifySnapshotFile(p, nil); err != nil {
		return bad(err.Error())
	}
	return nil
}

// LatestTrustedSnapshot returns the newest indexed snapshot that verifies, and
// its absolute path. from > 0 only accepts a snapshot taken at that schema
// version; from <= 0 accepts any. Untrusted or unverifiable records are skipped.
func LatestTrustedSnapshot(dbPath string, from int) (SnapshotRecord, string, error) {
	recs, err := ListSnapshots(dbPath)
	if err != nil {
		return SnapshotRecord{}, "", err
	}
	for _, r := range recs {
		if r.Untrusted || (from > 0 && r.FromVersion != from) {
			continue
		}
		if VerifySnapshot(dbPath, r) != nil {
			continue
		}
		return r, filepath.Join(SnapshotsDir(dbPath), filepath.Base(r.File)), nil
	}
	return SnapshotRecord{}, "", ErrNoTrustedSnapshot
}

func updateRecord(dbPath, file string, f func(*SnapshotRecord)) error {
	dir := SnapshotsDir(dbPath)
	snapshotMu.Lock()
	defer snapshotMu.Unlock()
	idx, err := readSnapshotIndex(dir)
	if err != nil {
		return err
	}
	found := false
	for i := range idx.Snapshots {
		if idx.Snapshots[i].File == file {
			f(&idx.Snapshots[i])
			found = true
		}
	}
	if !found {
		return fmt.Errorf("snapshot %q is not indexed", file)
	}
	return writeSnapshotIndex(dir, idx)
}

// PinSnapshot keeps a snapshot out of retention pruning for ref (a quarantine
// reference, later cards).
func PinSnapshot(dbPath, file, ref string) error {
	return updateRecord(dbPath, file, func(r *SnapshotRecord) {
		for _, p := range r.PinnedBy {
			if p == ref {
				return
			}
		}
		r.PinnedBy = append(r.PinnedBy, ref)
	})
}

// UnpinSnapshot removes ref's pin.
func UnpinSnapshot(dbPath, file, ref string) error {
	return updateRecord(dbPath, file, func(r *SnapshotRecord) {
		var keep []string
		for _, p := range r.PinnedBy {
			if p != ref {
				keep = append(keep, p)
			}
		}
		r.PinnedBy = keep
	})
}

// pruneSnapshots keeps the newest record of each distinct from_version (up to
// snapshotKeep, newest first), tops up to snapshotKeep with the newest rest,
// and keeps every pinned record and the protect file (the one just taken). It
// deletes only bare premigrate-*.db names inside the snapshots dir and never
// an unindexed file. An unreadable index prunes nothing.
func pruneSnapshots(dbPath, protect string) error {
	dir := SnapshotsDir(dbPath)
	snapshotMu.Lock()
	defer snapshotMu.Unlock()
	idx, err := readSnapshotIndex(dir)
	if err != nil {
		return err
	}
	sortNewestFirst(idx.Snapshots)
	keep := map[int]bool{}
	seenFrom := map[int]bool{}
	for i, r := range idx.Snapshots {
		if len(keep) >= snapshotKeep {
			break
		}
		if !seenFrom[r.FromVersion] {
			seenFrom[r.FromVersion] = true
			keep[i] = true
		}
	}
	for i := range idx.Snapshots {
		if len(keep) >= snapshotKeep {
			break
		}
		keep[i] = true
	}
	var kept []SnapshotRecord
	for i, r := range idx.Snapshots {
		if keep[i] || len(r.PinnedBy) > 0 || (protect != "" && r.File == protect) {
			kept = append(kept, r)
			continue
		}
		if !safeSnapshotName(r.File) {
			logging.L().Warnf("pre-migration snapshot: not deleting %q: not a snapshot file name", r.File)
			kept = append(kept, r)
			continue
		}
		if err := os.Remove(filepath.Join(dir, r.File)); err != nil && !os.IsNotExist(err) {
			logging.L().Warnf("pre-migration snapshot: remove %s: %v", r.File, err)
			kept = append(kept, r) // still on disk: keep it indexed
		}
	}
	if len(kept) != len(idx.Snapshots) {
		idx.Snapshots = kept
		return writeSnapshotIndex(dir, idx)
	}
	return nil
}
