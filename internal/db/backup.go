// Local backup & restore (docs: architecture/local-backup.md). Snapshot =
// VACUUM INTO (SQLite's safe online copy); restore = staged file applied by
// ApplyPendingRestore BEFORE the DB is opened — the live file is never
// swapped under a running connection.
package db

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/restoredsecrets"
)

const (
	backupDirName      = "backups"
	restorePendingName = "restore-pending.db"
	backupPrefix       = "unitill-pos-"
	preRestorePrefix   = "pre-restore-"
	// backupTimeLayout is the UTC timestamp in snapshot and pre-restore
	// file names.
	backupTimeLayout = "20060102-150405"
)

// BackupDir returns (and creates) the backup directory next to the DB file.
func BackupDir(dbPath string) (string, error) {
	dir := filepath.Join(filepath.Dir(dbPath), backupDirName)
	if err := privateDir(dir); err != nil {
		return "", fmt.Errorf("backup dir: %w", err)
	}
	return dir, nil
}

// Snapshot writes a compact online copy of the live DB and returns its path.
func Snapshot(db *sql.DB, dbPath string) (string, error) {
	dir, err := BackupDir(dbPath)
	if err != nil {
		return "", err
	}
	name := backupPrefix + time.Now().UTC().Format(backupTimeLayout) + ".db"
	dest := filepath.Join(dir, name)
	if _, err := os.Stat(dest); err == nil {
		// Same-second snapshot (tests, double-click): VACUUM INTO refuses to
		// overwrite, so reuse the existing file.
		return dest, nil
	}
	// The copy is written under a work-in-progress name and renamed once its
	// delivery notes are blanked, so a crash in between never leaves a file
	// with notes under a backup name (SweepOrphanedJoinSnapshots removes a
	// stale wip file at start-up).
	wip := filepath.Join(dir, snapshotWIPPrefix+name)
	_ = os.Remove(wip)
	// Load-bearing for ut-docs#636: VACUUM INTO rebuilds the entire logical
	// database (every table in sqlite_schema), never a subset. Retained
	// fiscal data (reset-archive tables, 040_reset_archive.sql) depends on
	// that — a future rewrite of this copy toward a selective/per-table
	// export must not silently drop them.
	if _, err := db.Exec(`VACUUM INTO ?`, wip); err != nil {
		_ = os.Remove(wip)
		return "", fmt.Errorf("vacuum into: %w", err)
	}
	// ut-docs#6988 T2 / #7308: a backup never carries a customer's delivery
	// note (ADR-0215 Decision 9); the live database erases on its own clock.
	if err := BlankDeliveryNotesInFile(wip, true); err != nil {
		_ = os.Remove(wip)
		return "", fmt.Errorf("blank delivery notes in the backup: %w", err)
	}
	ownerOnly(wip, filepath.Dir(dbPath))
	if err := os.Rename(wip, dest); err != nil {
		_ = os.Remove(wip)
		return "", fmt.Errorf("name backup: %w", err)
	}
	return dest, nil
}

// snapshotWIPPrefix names a snapshot copy whose delivery notes are not blanked
// yet. Not a backup name (ValidBackupName refuses it).
const snapshotWIPPrefix = "snapshot-wip-"

// BlankDeliveryNotesInFile erases every delivery order note and line note in
// the SQLite file at path, which must not be open as the live database (a
// backup copy, or a staged restore). It runs over its own connection with
// secure_delete, so the text's bytes are zeroed, not just unlinked; the
// order's audit gets note_erased_by = "backup" where it had none. A file from
// before the delivery columns existed has nothing to blank. scratch: the file
// is a throwaway copy, so the rollback journal stays in memory and the
// original note pages are never written to a journal file on disk.
func BlankDeliveryNotesInFile(path string, scratch bool) error {
	dsn := fmt.Sprintf("file:%s?_pragma=secure_delete(1)&_pragma=temp_store(2)&_pragma=busy_timeout(5000)", escapeSQLiteURIPath(path))
	if scratch {
		dsn += "&_pragma=journal_mode(MEMORY)"
	}
	cdb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	defer cdb.Close()
	cols := map[string]bool{}
	rows, err := cdb.Query(`SELECT name FROM pragma_table_info('channel_orders')`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		cols[n] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if !cols["note"] {
		return nil // older than the delivery columns: no note can be in it
	}
	tx, err := cdb.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	const hasNote = `(note <> '' OR EXISTS (SELECT 1 FROM channel_order_lines l WHERE l.order_id = channel_orders.id AND l.note <> ''))`
	if cols["note_erased_at"] {
		stamp := time.Now().UTC().Format(time.RFC3339)
		if _, err := tx.Exec(`UPDATE channel_orders SET note_erased_at = ?, note_erased_by = 'backup' WHERE note_erased_at = '' AND `+hasNote, stamp); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE channel_orders SET note = '' WHERE note <> ''`); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE channel_order_lines SET note = '' WHERE note <> ''`); err != nil {
		return err
	}
	return tx.Commit()
}

// backupClockSkew is how far past now a file's mtime may sit and still be
// trusted (ordinary clock skew, a NAS share a few minutes ahead).
const backupClockSkew = 5 * time.Minute

// BackupInfo describes one snapshot for the settings UI. ModTime is the raw
// file mtime; EffectiveTime is what ages and orders the file (ut-docs#5523):
// zero when AgeKnown is false.
type BackupInfo struct {
	Name          string
	Size          int64
	ModTime       time.Time
	EffectiveTime time.Time
	AgeKnown      bool
}

// effectiveTime is the time a backup file counts as made. An mtime no more
// than backupClockSkew past now is trusted; a later one (the clock was ahead
// when it was written or copied) falls back to the UTC stamp in the name if
// that is not in the future either; otherwise the age is unknown.
func effectiveTime(name string, mtime, now time.Time) (time.Time, bool) {
	limit := now.Add(backupClockSkew)
	if !mtime.After(limit) {
		return mtime, true
	}
	stamp := strings.TrimSuffix(strings.TrimPrefix(name, backupPrefix), ".db")
	if IsUploadedBackupName(name) {
		stamp = stamp[:strings.LastIndex(stamp, "-file")]
	}
	if t, err := time.Parse(backupTimeLayout, stamp); err == nil && !t.After(limit) {
		return t, true
	}
	return time.Time{}, false
}

// ListBackups returns snapshots newest-first by effective time (see
// ListBackupsAt).
func ListBackups(dbPath string) ([]BackupInfo, error) {
	return ListBackupsAt(dbPath, time.Now())
}

// ListBackupsAt returns snapshots newest-first judged against now: files
// with a known age first by EffectiveTime descending, then unknown-age files;
// ties (and all unknown-age files) by Name descending so "newest" is stable.
func ListBackupsAt(dbPath string, now time.Time) ([]BackupInfo, error) {
	dir, err := BackupDir(dbPath)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []BackupInfo
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), backupPrefix) || !strings.HasSuffix(e.Name(), ".db") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		eff, known := effectiveTime(e.Name(), info.ModTime(), now)
		out = append(out, BackupInfo{Name: e.Name(), Size: info.Size(), ModTime: info.ModTime(), EffectiveTime: eff, AgeKnown: known})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].AgeKnown != out[j].AgeKnown {
			return out[i].AgeKnown
		}
		if out[i].AgeKnown && !out[i].EffectiveTime.Equal(out[j].EffectiveTime) {
			return out[i].EffectiveTime.After(out[j].EffectiveTime)
		}
		return out[i].Name > out[j].Name
	})
	return out, nil
}

// NewestOwnBackup is the till's newest snapshot of its OWN data: the first
// known-age entry of list (newest-first) that is not a file a manager
// uploaded (IsUploadedBackupName). An upload is renamed into place with
// mtime = now, so it sorts first and must not take the "never delete the
// newest" rule over from the real snapshot (ut-docs#3092). When only
// unknown-age own files exist the first of them is returned, so the last
// backup is still never deleted (ut-docs#5523). Returns "" for none.
func NewestOwnBackup(list []BackupInfo) string {
	for _, b := range list {
		if b.AgeKnown && !IsUploadedBackupName(b.Name) {
			return b.Name
		}
	}
	for _, b := range list {
		if !b.AgeKnown && !IsUploadedBackupName(b.Name) {
			return b.Name
		}
	}
	return ""
}

// backupMu serialises the list-then-remove steps of DeleteBackup and the age
// prune, so two concurrent deletes cannot each see the other file as the
// protected newest one.
var backupMu sync.Mutex

// ValidBackupName guards path traversal on user-supplied backup names.
func ValidBackupName(name string) bool {
	return name == filepath.Base(name) &&
		strings.HasPrefix(name, backupPrefix) && strings.HasSuffix(name, ".db")
}

// PruneBackups keeps at most keep snapshots (the first keep of the
// newest-first list), removing the rest. The newest own snapshot
// (NewestOwnBackup) is always kept, whatever its age or position: when it
// would fall in the removed tail it takes the place of the last kept entry,
// so uploaded files and unknown-age ordering never displace the till's own
// last backup (ut-docs#5523).
func PruneBackups(dbPath string, keep int) error {
	if keep < 1 {
		keep = 1
	}
	backupMu.Lock()
	defer backupMu.Unlock()
	list, err := ListBackups(dbPath)
	if err != nil {
		return err
	}
	dir, err := BackupDir(dbPath)
	if err != nil {
		return err
	}
	protect := NewestOwnBackup(list)
	n := min(keep, len(list))
	inHead := false
	for _, b := range list[:n] {
		inHead = inHead || b.Name == protect
	}
	if protect != "" && !inHead {
		n-- // make room: the protected file replaces the last kept entry
	}
	for i, b := range list {
		if b.Name == protect || i < n {
			continue
		}
		_ = os.Remove(filepath.Join(dir, b.Name))
	}
	return nil
}

// Errors DeleteBackup returns so the handler can answer precisely.
var (
	ErrInvalidBackupName = errors.New("invalid backup name")
	ErrBackupNotFound    = errors.New("backup not found")
	// ErrNewestBackup: the newest snapshot is the shop's last line of
	// defence and is never deleted.
	ErrNewestBackup = errors.New("the newest backup is never deleted")
)

// PruneBackupsOlderThan removes the unitill-pos-* snapshots older than days
// days (at least one), always keeping the newest one whatever its age. A
// file a manager uploaded (IsUploadedBackupName) is not this till's rolling
// snapshot and is left for its owner to delete; pre-restore-* copies are
// not snapshots and belong to PrunePreRestore (ADR-0040, ut-docs#3365).
// keepNames are also kept (the restore source just staged). Returns how many
// files were removed.
func PruneBackupsOlderThan(dbPath string, days int, now time.Time, keepNames ...string) (int, error) {
	if days < 1 {
		days = 1
	}
	backupMu.Lock()
	defer backupMu.Unlock()
	list, err := ListBackupsAt(dbPath, now)
	if err != nil {
		return 0, err
	}
	dir, err := BackupDir(dbPath)
	if err != nil {
		return 0, err
	}
	limit := time.Duration(days) * 24 * time.Hour
	protect := map[string]bool{NewestOwnBackup(list): true}
	for _, n := range keepNames {
		protect[n] = true
	}
	removed := 0
	for _, b := range list {
		// Unknown age is retained (fails toward keeping); it ages out
		// once real time passes its stamp.
		if protect[b.Name] || IsUploadedBackupName(b.Name) || !b.AgeKnown || now.Sub(b.EffectiveTime) <= limit {
			continue
		}
		if os.Remove(filepath.Join(dir, b.Name)) == nil {
			removed++
		}
	}
	return removed, nil
}

// DeleteBackup removes one snapshot by name (the Delete button on
// Settings → Backups). It refuses a name that is not a snapshot, a missing
// file and the newest snapshot.
func DeleteBackup(dbPath, name string) error {
	if !ValidBackupName(name) {
		return ErrInvalidBackupName
	}
	backupMu.Lock()
	defer backupMu.Unlock()
	list, err := ListBackups(dbPath)
	if err != nil {
		return err
	}
	if name == NewestOwnBackup(list) {
		return ErrNewestBackup
	}
	found := false
	for _, b := range list {
		found = found || b.Name == name
	}
	if !found {
		return ErrBackupNotFound
	}
	dir, err := BackupDir(dbPath)
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, name)); err != nil {
		if os.IsNotExist(err) {
			return ErrBackupNotFound
		}
		return err
	}
	return nil
}

// PrunePreRestore removes the pre-restore-<ts>.db copies ApplyPendingRestore
// sets aside, keeping at most the newest keep and none older than maxAge
// (whichever removes more), aged by the restore time in the file name. Each copy is a full database, and before
// ut-docs#3092 nothing ever removed them.
//
// Because each copy holds every sale, payment, invoice, Z report and audit
// row that was live at restore time, a copy no older than minRetain -- the
// shop's statutory archive floor (ADR-0040, ut-docs#3365) -- is always kept,
// whatever keep and maxAge say; the caller resolves the floor. It never
// touches real snapshots (unitill-pos-*) or any other file. Returns the
// files removed and the bytes freed; a file that can't be removed is skipped.
func PrunePreRestore(dbPath string, keep int, maxAge time.Duration, now time.Time, minRetain time.Duration) (int, int64, error) {
	dir, err := BackupDir(dbPath)
	if err != nil {
		return 0, 0, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0, err
	}
	var list []BackupInfo
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), preRestorePrefix) || !strings.HasSuffix(e.Name(), ".db") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		// os.Rename keeps the old database's mtime, so a till idle for a
		// month would make a copy set aside a minute ago look a month old.
		// Age it by the restore time in its name; fall back to the mtime.
		at := info.ModTime()
		ts := strings.TrimSuffix(strings.TrimPrefix(e.Name(), preRestorePrefix), ".db")
		if parsed, err := time.Parse(backupTimeLayout, ts); err == nil {
			at = parsed
		}
		list = append(list, BackupInfo{Name: e.Name(), Size: info.Size(), ModTime: at})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ModTime.After(list[j].ModTime) })
	removed, freed := 0, int64(0)
	for i, b := range list {
		if (i < keep && now.Sub(b.ModTime) <= maxAge) || now.Sub(b.ModTime) <= minRetain {
			continue
		}
		if os.Remove(filepath.Join(dir, b.Name)) == nil {
			removed++
			freed += b.Size
		}
	}
	return removed, freed, nil
}

// StageRestore marks a snapshot to become the live DB on next start.
func StageRestore(dbPath, backupName string) error {
	if !ValidBackupName(backupName) {
		return fmt.Errorf("invalid backup name")
	}
	dir, err := BackupDir(dbPath)
	if err != nil {
		return err
	}
	src := filepath.Join(dir, backupName)
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("backup not found: %w", err)
	}
	// Streamed, not read into memory: a snapshot now carries the shop's
	// photos too (ut-docs#2724) and can be hundreds of MB on a small till.
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	clearRestoreRefused(dbPath)
	pending := filepath.Join(filepath.Dir(dbPath), restorePendingName)
	out, err := os.OpenFile(pending, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(pending)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(pending)
		return err
	}
	return nil
}

// PendingRestore reports whether a staged restore is waiting for a restart.
func PendingRestore(dbPath string) bool {
	_, err := os.Stat(filepath.Join(filepath.Dir(dbPath), restorePendingName))
	return err == nil
}

// ApplyPendingRestore swaps a staged restore into place. Call BEFORE Open.
// The replaced DB is kept as pre-restore-<ts>.db in the backup dir.
// Returns whether a restore was applied.
//
// A backup restore (no replica identity staged) keeps THIS till's cloud
// identity (ut-docs#5069, keepLiveCloudIdentity): a file taken on another
// device — a dead till being replaced — must never bring back that device's
// credential. A staged file that cannot be made safe that way is removed
// (it is a copy of a file still in the backups folder), the live DB stays,
// RestoreRefused turns true for Settings → Backups to say so, and boot goes
// on (false, nil) rather than swap in an unchecked file.
func ApplyPendingRestore(dbPath string) (bool, error) {
	if done, err := RecoverInterruptedRestore(dbPath); err != nil {
		return false, err
	} else if done {
		return true, nil
	}
	pending := filepath.Join(filepath.Dir(dbPath), restorePendingName)
	if _, err := os.Stat(pending); err != nil {
		return false, nil
	}
	dir, err := BackupDir(dbPath)
	if err != nil {
		return false, err
	}
	// A LAN join stages the main till's snapshot through the same file;
	// ApplyReplicaIdentity gives that DB its own identity after Open, and
	// the shop's store link must travel with it, so it is left alone here.
	if _, err := os.Stat(ReplicaIdentityPath(dbPath)); err != nil {
		if kerr := keepLiveCloudIdentity(dbPath, pending); kerr != nil {
			if rerr := os.Remove(pending); rerr != nil && !os.IsNotExist(rerr) {
				return false, fmt.Errorf("withdraw a restore that could not be checked (%v): %w", kerr, rerr)
			}
			_ = os.Remove(pending + "-journal")
			_ = os.Remove(pending + "-wal")
			_ = os.Remove(pending + "-shm")
			markRestoreRefused(dbPath)
			logging.L().Errorf("restore refused, the current data is kept: %v", kerr)
			return false, nil
		}
	}
	// A backup restore (not a LAN join) lacks the receipts and Zs the lost
	// till issued after the backup. Owe the number jump BEFORE the swap, so
	// a crash between the swap and the jump still jumps on the next boot
	// (ut-docs#5068).
	if _, err := os.Stat(ReplicaIdentityPath(dbPath)); err != nil {
		if err := writeNumberJumpPending(dbPath); err != nil {
			return false, fmt.Errorf("record the owed number jump: %w", err)
		}
	}
	aside := ""
	if _, err := os.Stat(dbPath); err == nil {
		aside = filepath.Join(dir, preRestorePrefix+time.Now().UTC().Format(backupTimeLayout)+".db")
		// Journal the swap before the first rename: a crash between the two
		// renames leaves no db file, and RecoverInterruptedRestore finishes
		// (or undoes) it at the next boot instead of opening an empty DB.
		if err := writeRestoreSwap(dbPath, filepath.Base(aside)); err != nil {
			ClearNumberJumpPending(dbPath) // nothing moved yet: no jump owed
			return false, fmt.Errorf("journal restore swap: %w", err)
		}
		if err := os.Rename(dbPath, aside); err != nil {
			clearRestoreSwap(dbPath)
			ClearNumberJumpPending(dbPath) // nothing was swapped: no jump owed
			return false, fmt.Errorf("set aside current db: %w", err)
		}
		// SQLite sidecar files from the old DB must not pollute the restored one.
		_ = os.Remove(dbPath + "-wal")
		_ = os.Remove(dbPath + "-shm")
	}
	// ut-docs#6988 T2 / #7308: a backup taken before this release may still
	// hold customer notes; they are blanked before the file goes live (the
	// erasure job then runs at start-up as always). A failure is logged and the
	// restore goes on: the start-up erasure still applies the deadlines.
	if err := BlankDeliveryNotesInFile(pending, false); err != nil {
		logging.L().Errorf("restore: blanking delivery notes in the restored file failed: %v", err)
	}
	if err := os.Rename(pending, dbPath); err != nil {
		// The marker stays: with the live DB set aside, the journal makes
		// RecoverInterruptedRestore finish this restore on the next attempt,
		// and that restore owes its jump (or undoes it and drops the marker).
		return false, fmt.Errorf("apply restore: %w", err)
	}
	clearRestoreSwap(dbPath)
	blankPreRestoreCopy(aside)
	noteRestoredSecrets(dbPath)
	notePluginDataMigrate(dbPath)
	return true, nil
}

// blankPreRestoreCopy erases the delivery notes the set-aside live database
// still holds (ut-docs#6988 review I1): PrunePreRestore keeps that copy for
// the retention floor, far past a note's 72 h bound, and no erasure job ever
// opens it. Runs once the swap is final; a failure is logged, the restore
// stands. path "" (no live database was set aside) does nothing.
func blankPreRestoreCopy(path string) {
	if path == "" {
		return
	}
	if err := BlankDeliveryNotesInFile(path, false); err != nil {
		logging.L().Errorf("restore: blanking delivery notes in the pre-restore copy failed: %v", err)
	}
}

// noteRestoredSecrets owes the "these plugin secrets must be entered again"
// scan (design-B S7): the sealing key file is never in a snapshot, so every
// sealed plugin secret of a restored or joined DB reads "not configured".
// Best effort: a marker that cannot be written only loses the owner's hint.
func noteRestoredSecrets(dbPath string) {
	if err := restoredsecrets.MarkPending(dbPath); err != nil {
		logging.L().Warnf("restore: could not record the restored-secrets scan: %v", err)
	}
}

// restoreSwapName is the journal ApplyPendingRestore leaves next to the DB
// while the two renames of a restore are in flight (ut-docs#5089). It holds
// the base name of the pre-restore copy the live DB is being moved to.
const restoreSwapName = "restore-swap"

func writeRestoreSwap(dbPath, asideBase string) error {
	f, err := os.OpenFile(filepath.Join(filepath.Dir(dbPath), restoreSwapName), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(asideBase + "\n"); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// RestoreSwapPending reports whether a restore swap journal is waiting for
// RecoverInterruptedRestore; nothing may create or copy in a DB file then.
func RestoreSwapPending(dbPath string) bool {
	_, err := os.Stat(filepath.Join(filepath.Dir(dbPath), restoreSwapName))
	return err == nil
}

func clearRestoreSwap(dbPath string) {
	_ = os.Remove(filepath.Join(filepath.Dir(dbPath), restoreSwapName))
}

// RecoverInterruptedRestore repairs a restore swap a crash cut between its
// two renames (ut-docs#5089). Call it first thing at boot, before anything
// opens the DB (opening a missing file would create an empty one). It acts
// only when the journal exists AND the DB file is missing:
//   - the staged file is still there: it already carries the kept cloud
//     identity, so it is moved into place as is (the restore completes);
//   - otherwise the pre-restore copy is moved back (the restore is undone).
//
// A journal with the DB file present means the crash came before the first
// rename (or the swap finished): the journal is dropped and the normal
// apply path runs. Returns whether the DB file was put back by completing
// the staged restore.
func RecoverInterruptedRestore(dbPath string) (bool, error) {
	dir := filepath.Dir(dbPath)
	raw, err := os.ReadFile(filepath.Join(dir, restoreSwapName))
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read restore journal %s: %w", restoreSwapName, err)
	}
	if _, err := os.Stat(dbPath); err == nil {
		clearRestoreSwap(dbPath)
		return false, nil
	}
	pending := filepath.Join(dir, restorePendingName)
	if _, err := os.Stat(pending); err == nil {
		// The old DB's sidecars must not be replayed into the restored file.
		_ = os.Remove(dbPath + "-wal")
		_ = os.Remove(dbPath + "-shm")
		// A backup restore (not a LAN join) owes its number jump. The marker
		// is normally there already; re-owe it before the move in case power
		// loss lost it (ut-docs#5068).
		if _, err := os.Stat(ReplicaIdentityPath(dbPath)); err != nil && !NumberJumpPending(dbPath) {
			if err := writeNumberJumpPending(dbPath); err != nil {
				return false, fmt.Errorf("record the owed number jump: %w", err)
			}
		}
		if err := os.Rename(pending, dbPath); err != nil {
			return false, fmt.Errorf("finish interrupted restore: %w", err)
		}
		clearRestoreSwap(dbPath)
		if name := strings.TrimSpace(string(raw)); name == filepath.Base(name) && strings.HasPrefix(name, preRestorePrefix) && strings.HasSuffix(name, ".db") {
			if bdir, err := BackupDir(dbPath); err == nil {
				blankPreRestoreCopy(filepath.Join(bdir, name))
			}
		}
		noteRestoredSecrets(dbPath)
		notePluginDataMigrate(dbPath)
		logging.L().Warnf("restore: finished a restore interrupted between its two file moves")
		return true, nil
	}
	aside := strings.TrimSpace(string(raw))
	if aside != filepath.Base(aside) || !strings.HasPrefix(aside, preRestorePrefix) || !strings.HasSuffix(aside, ".db") {
		return false, fmt.Errorf("restore journal names an unexpected file %q", aside)
	}
	bdir, err := BackupDir(dbPath)
	if err != nil {
		return false, err
	}
	if err := os.Rename(filepath.Join(bdir, aside), dbPath); err != nil {
		return false, fmt.Errorf("undo interrupted restore (journal %s, previous data expected at %s): %w", restoreSwapName, filepath.Join(bdir, aside), err)
	}
	clearRestoreSwap(dbPath)
	// The restore never happened: the marker written before the swap owes a
	// number jump for nothing (ut-docs#5068).
	ClearNumberJumpPending(dbPath)
	logging.L().Warnf("restore: undid a restore interrupted between its two file moves; the previous data is back")
	return false, nil
}

// numberJumpPendingName is the marker file ApplyPendingRestore leaves next to
// the DB when a backup restore was applied, or OweNumberJump when a restore was
// detected at boot (ut-docs#6294): receipt and Z numbers still owe
// their jump (data.POSRepo.JumpNumbersAfterRestore). The file, not the
// in-memory restoreApplied flag, is what survives a crash after the swap.
const numberJumpPendingName = "restore-numbers-pending"

func numberJumpPendingPath(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), numberJumpPendingName)
}

// NumberJumpPending reports whether a restored backup still owes its
// receipt/Z number jump.
func NumberJumpPending(dbPath string) bool {
	_, err := os.Stat(numberJumpPendingPath(dbPath))
	return err == nil
}

// NumberJumpToken is the marker file's content: a unique id of this restore
// (written as a timestamp). data.POSRepo.JumpNumbersAfterRestore stores it
// with the jump so one restore never jumps twice.
//
// A marker left empty (power loss after the create, before the data hit the
// disk) still names one restore: its modification time, stable across boots.
func NumberJumpToken(dbPath string) string {
	path := numberJumpPendingPath(dbPath)
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if tok := strings.TrimSpace(string(raw)); tok != "" {
		return tok
	}
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return "mtime-" + fi.ModTime().UTC().Format(time.RFC3339Nano)
}

// writeNumberJumpMarker writes token to the marker file, synced to disk like
// the swap journal so the renames that follow cannot outlive it. flag is
// os.O_TRUNC (a staged restore: always a fresh token) or os.O_EXCL (keep a
// marker that is already there).
func writeNumberJumpMarker(dbPath, token string, flag int) error {
	f, err := os.OpenFile(numberJumpPendingPath(dbPath), os.O_CREATE|os.O_WRONLY|flag, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(token + "\n"); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// writeNumberJumpPending records the owed jump with a fresh token.
func writeNumberJumpPending(dbPath string) error {
	return writeNumberJumpMarker(dbPath, time.Now().UTC().Format(time.RFC3339Nano), os.O_TRUNC)
}

// OweNumberJump records that this DB owes the receipt/Z number jump under
// token: a data folder restored onto a new install (ut-docs#6294). A marker
// already there is kept with its token, since it names the same or an earlier
// restore that has not jumped yet and one jump covers both. The exception is a
// spent marker: applied reports whether a token is the one the DB already
// jumped under (nil: never), and a marker carrying such a token (the original
// till's clear failed or a snapshot caught the window, and the folder was
// restored with it) is replaced by token, since keeping it would make the jump
// a no-op. A failed write removes the partial file: an empty marker would fall
// back to an unstable mtime token.
func OweNumberJump(dbPath, token string, applied func(token string) bool) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return errors.New("owe number jump: empty token")
	}
	err := writeNumberJumpMarker(dbPath, token, os.O_EXCL)
	if errors.Is(err, fs.ErrExist) {
		if applied != nil && applied(NumberJumpToken(dbPath)) {
			return replaceNumberJumpMarker(dbPath, token)
		}
		return nil
	}
	if err != nil {
		_ = os.Remove(numberJumpPendingPath(dbPath))
		return err
	}
	return nil
}

// replaceNumberJumpMarker atomically swaps the marker's content: a synced temp
// file in the same directory, renamed over it, so a crash leaves the old or the
// new marker whole.
func replaceNumberJumpMarker(dbPath, token string) error {
	path := numberJumpPendingPath(dbPath)
	f, err := os.CreateTemp(filepath.Dir(path), numberJumpPendingName+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	fail := func(err error) error {
		f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if _, err := f.WriteString(token + "\n"); err != nil {
		return fail(err)
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ClearNumberJumpPending drops the marker once the jump is recorded.
func ClearNumberJumpPending(dbPath string) {
	if err := os.Remove(numberJumpPendingPath(dbPath)); err != nil && !os.IsNotExist(err) {
		logging.L().Warnf("restore: clear the number-jump marker: %v", err)
	}
}

// restoreRefusedName is the marker ApplyPendingRestore leaves next to the DB
// when it refused a staged file; staging a new restore clears it.
const restoreRefusedName = "restore-refused"

func markRestoreRefused(dbPath string) {
	p := filepath.Join(filepath.Dir(dbPath), restoreRefusedName)
	if err := os.WriteFile(p, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644); err != nil {
		logging.L().Warnf("restore: record the refused restore: %v", err)
	}
}

// RestoreRefused reports whether the last staged restore was refused at
// boot (the file was not a usable till database) and no restore has been
// staged since. Settings → Backups shows it so the manager is not left
// wondering why the data did not change.
func RestoreRefused(dbPath string) bool {
	_, err := os.Stat(filepath.Join(filepath.Dir(dbPath), restoreRefusedName))
	return err == nil
}

// clearRestoreRefused drops the marker; every staging path calls it.
func clearRestoreRefused(dbPath string) {
	_ = os.Remove(filepath.Join(filepath.Dir(dbPath), restoreRefusedName))
}

// RestoreKeepsLivePrefixes are the settings a backup restore takes from the
// running till instead of the backup (ut-docs#5069): the till's cloud
// identity (TillCloudIdentityPrefixes: device id, credential, enrolment and
// terms markers, unpaid check-in) plus what is only valid together with
// that credential — the store and merchant it authenticates for, the
// pinned marketplace key, and the entitlement and cloud-link tier the cloud
// answered it — and this device's own support session (diagnostics.*,
// dropped on a LAN join for the same reason, ut-docs#2950). Taken from a
// dead till's backup, these made a replacement till log in as the
// tombstoned till ("Replaced").
//
// The catalogue pull state (cloudsync.catalog.*) is NOT here: it describes
// the rows in the restored file (the generation each row is stamped with),
// so it stays the backup's.
var RestoreKeepsLivePrefixes = append(append([]string(nil), TillCloudIdentityPrefixes...),
	"marketplace.store_id", "marketplace.merchant_id", "marketplace.public_key", "entitlement.", "cloud.link_", "diagnostics.")

// RestoreDropKeys are the hashes of what a till last pushed to the cloud.
// A restore drops them (neither the backup's nor the live till's apply to
// the restored data), so the next sync pushes the restored state: with the
// backup's, a replacement whose cloud copy was overwritten since could
// skip the push as "unchanged".
//
// The backup-copy reminder (ut-docs#5071, data.BackupCopiedAtSettingsKey and
// data.BackupCopySinceSettingsKey) is dropped too: an old backup's dates
// would show "no backup copied" right after a restore; the reminder starts
// again from the first check after it.
//
// The sales copy's epoch (ut-docs#5074) is dropped too: the restored change
// log's seqs may go backwards from what the additional tills already hold,
// so the main till mints a new epoch on its next feed request or
// maintenance tick and every additional till re-syncs by state.
//
// ut-docs#7598 (ADR-0239): the main till's journal epoch and cut
// (data.JournalEpochKey, data.JournalEpochCutKey, spelled out: this package
// cannot import data) are dropped; the boot number jump writes new ones.
// data.JournalEpochEnabledKey is not: it stays the backup's value.
var RestoreDropKeys = []string{"cloudsync.snapshot_hash", "cloudsync.order_tracking_hash",
	"backup.last_copied_at", "backup.copy_reminder_since", "sales_mirror.epoch",
	"sync.journal_epoch", "sync.journal_epoch_cut",
	// ut-docs#5066: the off-site backup's per-till state (data.OffsiteBackup*
	// keys, spelled out: this package cannot import data). Dropped like the
	// copy reminder: an old backup's dates and a pending upload id mean
	// nothing on the restored till.
	"backup.offsite.last_success_at", "backup.offsite.last_snapshot", "backup.offsite.last_error",
	"backup.offsite.last_error_at", "backup.offsite.failing_since", "backup.offsite.next_attempt_at",
	"backup.offsite.attempts", "backup.offsite.refused_reason", "backup.offsite.pending_id",
	"backup.offsite.pending_file", "backup.offsite.pending_meta",
	"backup.offsite.key_in_cloud", "backup.offsite.escrow_blocked", "backup.offsite.key_exported_at",
	"backup.offsite.link_copy", "backup.offsite.copy_held", "backup.offsite.store_id"}

// keepLiveCloudIdentity rewrites the staged restore so its
// RestoreKeepsLivePrefixes rows are exactly the live DB's: the backup's are
// deleted (secure_delete, so the other till's token bytes are zeroed) and
// the live till's copied in. No live DB (or one without a settings table)
// leaves none: the till mints and pairs a fresh identity, never the
// backup's.
//
// A live DB that exists but cannot be read is the corrupt-database case a
// restore is the cure for, almost always with this till's own backup: the
// backup's identity is then kept as it is (the pre-#5069 behaviour), so the
// recovered till stays paired instead of having to pair again. An error
// means the staged file itself is not a usable till database.
//
// The restore number floors are the exception to "the live till's rows
// win" (ut-docs#6293): they are max-merged (mergeRestoreFloors), never
// replaced. The jump at boot sees only the restored file, so a second
// restore would otherwise forget the floors and the numbers this till issued
// since the first one, and issue them again. The live floors and the live
// DB's real maxima are folded into the staged floors, raising them only.
// restore.marker and restore.jump_token stay the staged file's.
func keepLiveCloudIdentity(dbPath, pending string) error {
	keep, readable, err := liveIdentityRows(dbPath)
	if err != nil {
		logging.L().Warnf("restore: the current database could not be read (%v); the backup's own cloud identity is kept", err)
	}
	pd, err := sql.Open("sqlite", fmt.Sprintf("file:%s?_pragma=secure_delete(1)&_pragma=temp_store(2)&_pragma=busy_timeout(5000)", escapeSQLiteURIPath(pending)))
	if err != nil {
		return fmt.Errorf("open staged restore: %w", err)
	}
	var carried [][2]string
	werr := func() error {
		// A trigger the file brought along must not act on the rewrite
		// (ut-docs#5070 review: one could re-insert the backup's token).
		if err := checkSettingsTriggers(pd, filepath.Join(filepath.Dir(pending), backupDirName)); err != nil {
			return err
		}
		tx, err := pd.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		wasConnected, err := hasSetting(tx, "marketplace.store_id", "marketplace.token", restoredAtKey)
		if err != nil {
			return err
		}
		if readable {
			if err := deleteSettingsPrefixes(tx, RestoreKeepsLivePrefixes); err != nil {
				return err
			}
			for _, kv := range keep {
				if kv[0] == receiptPrefixKey {
					if _, err := tx.Exec(`DELETE FROM settings WHERE key = ?`, receiptPrefixKey); err != nil {
						return fmt.Errorf("clear %s: %w", receiptPrefixKey, err)
					}
				}
			}
			for _, kv := range keep {
				if _, err := tx.Exec(`INSERT INTO settings (key, value) VALUES (?, ?)`, kv[0], kv[1]); err != nil {
					return fmt.Errorf("keep %s: %w", kv[0], err)
				}
			}
		}
		if wasConnected {
			if err := markToConnectAgain(tx); err != nil {
				return err
			}
		}
		for _, k := range RestoreDropKeys {
			if _, err := tx.Exec(`DELETE FROM settings WHERE key = ?`, k); err != nil {
				return fmt.Errorf("clear %s: %w", k, err)
			}
		}
		if readable {
			// Floors are max-merged, not replaced (ut-docs#6293): the
			// jump at boot starts from what this till already issued.
			var e string // the receipt prefix the restored till will use
			if err := tx.QueryRow(`SELECT value FROM settings WHERE key = ?`, receiptPrefixKey).Scan(&e); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("read %s: %w", receiptPrefixKey, err)
			}
			ln, maxErr, lerr := readLiveNumbers(dbPath, e)
			if lerr != nil {
				logging.L().Warnf("restore: the current database's number floors could not be read (%v); the backup's are kept", lerr)
			} else {
				if maxErr != nil {
					logging.L().Warnf("restore: the current database's highest numbers could not be read (%v); only its floors are carried", maxErr)
				}
				if carried, err = mergeRestoreFloors(tx, ln, e); err != nil {
					return err
				}
			}
		}
		return tx.Commit()
	}()
	if cerr := pd.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return fmt.Errorf("keep this till's cloud identity: %w", werr)
	}
	if readable {
		logging.L().Infof("restore: kept this till's own cloud identity (%d setting(s)); the backup's was dropped", len(keep))
	}
	if len(carried) > 0 {
		logging.L().Infof("restore: carried this till's number floors so no number is issued twice: %v", carried)
	}
	return nil
}

// restoredAtKey mirrors internal/enroll's keyRestoredAt: set, the till says it
// must be connected to the shop again and does not register itself as new.
const restoredAtKey = "till_identity.restored_at"

// hasSetting reports whether any of keys has a value.
func hasSetting(tx *sql.Tx, keys ...string) (bool, error) {
	for _, k := range keys {
		var v string
		err := tx.QueryRow(`SELECT value FROM settings WHERE key = ?`, k).Scan(&v)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, fmt.Errorf("read %s: %w", k, err)
		}
		if strings.TrimSpace(v) != "" {
			return true, nil
		}
	}
	return false, nil
}

// markToConnectAgain records that a connected shop's data now sits on a till
// without a cloud connection. A till that kept its own connection, or a joined
// till (its main till is told to join it again), needs no mark.
func markToConnectAgain(tx *sql.Tx) error {
	still, err := hasSetting(tx, "marketplace.token", "marketplace.device_registered", "sync.primary_url")
	if err != nil || still {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`,
		restoredAtKey, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return fmt.Errorf("mark the restored till: %w", err)
	}
	return nil
}

// liveIdentityRows reads the live DB's RestoreKeepsLivePrefixes rows.
// readable is false only when a live DB exists and could not be read (err
// says why); no live DB, or one without a settings table, is readable with
// no rows.
func liveIdentityRows(dbPath string) (rows [][2]string, readable bool, err error) {
	if _, err := os.Stat(dbPath); err != nil {
		return nil, true, nil
	}
	ld, err := openBackupFile(dbPath)
	if err != nil {
		return nil, false, err
	}
	defer ld.Close()
	var n int
	if err := ld.QueryRow(`SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = 'settings'`).Scan(&n); err != nil {
		return nil, false, err
	}
	if n == 0 {
		return nil, true, nil
	}
	q, err := ld.Query(`SELECT key, value FROM settings`)
	if err != nil {
		return nil, false, err
	}
	defer q.Close()
	for q.Next() {
		var k, v string
		if err := q.Scan(&k, &v); err != nil {
			return nil, false, err
		}
		for _, p := range RestoreKeepsLivePrefixes {
			if strings.HasPrefix(k, p) {
				rows = append(rows, [2]string{k, v})
				break
			}
		}
		if k == receiptPrefixKey && isReplacementMainTillPrefix(v) {
			rows = append(rows, [2]string{k, v})
		}
	}
	if err := q.Err(); err != nil {
		return nil, false, err
	}
	return rows, true, nil
}

// receiptPrefixKey is the till's receipt/invoice series prefix. A
// replacement main till's own prefix (ut-docs#5058 T4) is kept across a
// restore: the old till's backup carries none, and restoring it must not put
// the replacement back on the numbers the dead till already issued.
const receiptPrefixKey = "sync.receipt_prefix"

var replacementMainTillPrefixRe = regexp.MustCompile(`^(M[0-9a-f]{8}|[A-HJ-LNPQSU-Z]{1,3})-$`)

// isReplacementMainTillPrefix mirrors data.IsReplacementMainTillPrefix (db
// cannot import data); TestReplacementPrefixMatcherMirrorsData pins them.
func isReplacementMainTillPrefix(p string) bool { return replacementMainTillPrefixRe.MatchString(p) }
