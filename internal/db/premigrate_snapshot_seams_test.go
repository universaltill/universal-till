package db

// Seams for later cards of epic ut-docs#8149 (ut-docs#8150): the migrate-on-copy
// card reads LatestTrustedSnapshot and the quarantine card pins snapshots. They
// live in a test file until that first caller lands (guard-deadcode-baseline.sh:
// no unreachable function ships), and the tests use them to prove the pinned_by
// retention rule and the trusted-record lookup the production code relies on.

import (
	"errors"
	"fmt"
	"path/filepath"
)

var ErrNoTrustedSnapshot = errors.New("no trusted pre-migration snapshot")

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
