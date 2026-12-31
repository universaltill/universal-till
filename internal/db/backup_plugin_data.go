package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/db/plugindb"
	"github.com/universaltill/universal-till/internal/diskspace"
)

// Plugin data in backups (ut-docs#3157, ADR-0121). Every plugin's SQLite
// file and blobs live under <data>/plugin-data/<id>/ and nowhere in the main
// database, so a DB-only snapshot restored onto a fresh device lost them. A
// backup now carries them inside the same .db file, in a table that exists
// only in snapshots (like ut_backup_assets). Unlike photos there is NO size
// skip: plugin data is the plugin's only copy. Rows are 1 MiB chunks so a
// large blob is never read whole.
//
// Each plugin.db is copied with plugindb.SnapshotFile (VACUUM INTO), never a
// raw file copy: a live WAL database can have committed pages only in -wal.
//
// Since ut-docs#7236 the same table also carries what an uninstall or a
// rollback kept: the retained trees <root>/.removed/<id>-YYYYMMDD[.N]/ (their
// removed.json marker, which holds the retention clock, plugin.db, blobs) and
// the rolled-back copies <tree>/.pre-upgrade/rolled-back-<n>.db, each the
// only copy of its rows. Version copies (.pre-upgrade/<version>.db) stay out:
// they duplicate data the backup already has. Same table, same columns, no
// format version: a till without this change refuses the unknown paths and
// restores the rest.

const (
	backupPluginDataTable = "ut_backup_plugin_data"
	pluginDataChunk       = 1 << 20
	pluginDBName          = "plugin.db"
	pluginBlobsDir        = "blobs"
	pluginRemovedDir      = ".removed"
	pluginRemovedMarker   = "removed.json"
	pluginPreUpgradeDir   = ".pre-upgrade"
	// pluginMarkerMaxBytes bounds a removed.json taken into or out of a
	// backup (the real one is under 300 bytes).
	pluginMarkerMaxBytes = 4096
)

const (
	// pluginDataBackupDeadline bounds the whole plugin-data part of one
	// backup; pluginSnapshotDeadline bounds one plugin's VACUUM INTO. Both
	// also bound how long a snapshot reader pins the WAL, so a plugin writing
	// meanwhile cannot grow plugin.db-wal without limit (ut-docs#3157
	// performance MUST-FIX 4).
	pluginDataBackupDeadline = 20 * time.Minute
	pluginSnapshotDeadline   = 5 * time.Minute
)

// ErrBackupNoSpace: a plugin database was not snapshotted because the disk
// does not have room for the copy.
var ErrBackupNoSpace = diskspace.NewError("backup: not enough free disk space for the plugin database copy")

// pluginFreeBytes reports the free bytes on the disk holding dir; ok is false
// when unknown (then the guard does not refuse). A var so tests can pin it.
var pluginFreeBytes = func(dir string) (uint64, bool) {
	u, err := diskspace.Probe(dir)
	return u.Free, err == nil
}

// checkSnapshotRoom refuses a snapshot when free space is under twice the
// database size: VACUUM INTO writes one full copy to the temp dir, and
// embedding it writes a second into the backup file before the temp copy is
// removed. A full disk would take the till's own database down with it.
func checkSnapshotRoom(tmpDir string, dbSize int64) error {
	free, ok := pluginFreeBytes(tmpDir)
	if ok && dbSize > 0 && free < 2*uint64(dbSize) {
		return fmt.Errorf("%w (need about %d bytes, %d free)", ErrBackupNoSpace, 2*dbSize, free)
	}
	return nil
}

var (
	backupPluginIDPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
	backupPluginBlobPattern = regexp.MustCompile(`^[a-z0-9._-]{1,128}$`)
	// backupRemovedDirPattern is a retained tree's directory name:
	// <id>-YYYYMMDD, or <id>-YYYYMMDD.N for a later uninstall on the same day.
	backupRemovedDirPattern = regexp.MustCompile(`^([a-z0-9][a-z0-9._-]{0,127})-([0-9]{8})(\.[0-9]{1,4})?$`)
	// backupRolledBackPattern is a rolled-back database copy in .pre-upgrade.
	backupRolledBackPattern = regexp.MustCompile(`^rolled-back-[0-9]{1,20}\.db$`)
)

// backupWinReserved mirrors the Windows device-name and trailing-dot rule
// the plugin id and blob name validators apply.
func backupWinReserved(seg string) bool {
	if strings.HasSuffix(seg, ".") {
		return true
	}
	base := seg
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	switch base {
	case "con", "prn", "aux", "nul":
		return true
	}
	return len(base) == 4 && (strings.HasPrefix(base, "com") || strings.HasPrefix(base, "lpt")) && base[3] >= '0' && base[3] <= '9'
}

func backupPluginIDOK(id string) bool {
	return backupPluginIDPattern.MatchString(id) && !strings.Contains(id, "..") && !backupWinReserved(id)
}

func backupPluginBlobOK(name string) bool {
	return backupPluginBlobPattern.MatchString(name) && !strings.Contains(name, "..") && !backupWinReserved(name)
}

// backupRemovedDirOK validates a retained tree's directory name and returns
// the plugin id it belongs to. The id passes the live id rule ("..", a
// trailing dot and Windows device names are refused there) and the date must
// be a real calendar date.
func backupRemovedDirOK(dir string) (id string, ok bool) {
	m := backupRemovedDirPattern.FindStringSubmatch(dir)
	if m == nil || !backupPluginIDOK(m[1]) {
		return "", false
	}
	if _, err := time.Parse("20060102", m[2]); err != nil {
		return "", false
	}
	return m[1], true
}

// backupMarkerOK reports whether raw is a removed.json for plugin id.
func backupMarkerOK(raw []byte, id string) bool {
	if len(raw) == 0 || len(raw) > pluginMarkerMaxBytes {
		return false
	}
	var mk struct {
		PluginID string `json:"plugin_id"`
	}
	return json.Unmarshal(raw, &mk) == nil && mk.PluginID == id
}

// pluginDataRootFor derives <data>/plugin-data from the photo root
// (<data>/public/assets), so SnapshotWithAssets keeps its signature.
func pluginDataRootFor(assetsRoot string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(assetsRoot)), "plugin-data")
}

// backupTreeTail validates the part of an entry path below a plugin tree
// (live or retained): plugin.db, blobs/<name> or
// .pre-upgrade/rolled-back-<digits>.db.
func backupTreeTail(tail []string) bool {
	switch {
	case len(tail) == 1 && tail[0] == pluginDBName:
		return true
	case len(tail) == 2 && tail[0] == pluginBlobsDir && backupPluginBlobOK(tail[1]):
		return true
	case len(tail) == 2 && tail[0] == pluginPreUpgradeDir && backupRolledBackPattern.MatchString(tail[1]):
		return true
	}
	return false
}

// backupPluginPath validates a stored entry path and returns its segments.
// The accepted shapes are the whole confinement (no Clean, no prefix test):
//
//	<id>/plugin.db
//	<id>/blobs/<name>
//	<id>/.pre-upgrade/rolled-back-<digits>.db
//	.removed/<dir>/removed.json
//	.removed/<dir>/plugin.db
//	.removed/<dir>/blobs/<name>
//	.removed/<dir>/.pre-upgrade/rolled-back-<digits>.db
//
// A live id starts with [a-z0-9], so it can never be ".removed".
func backupPluginPath(rel string) (segs []string, ok bool) {
	if rel == "" || strings.ContainsAny(rel, "\\:") || strings.HasPrefix(rel, "/") {
		return nil, false
	}
	for _, r := range rel {
		if r < 0x20 || r == 0x7f {
			return nil, false
		}
	}
	parts := strings.Split(rel, "/")
	if len(parts) < 2 {
		return nil, false
	}
	if parts[0] == pluginRemovedDir {
		if len(parts) < 3 {
			return nil, false
		}
		if _, ok := backupRemovedDirOK(parts[1]); !ok {
			return nil, false
		}
		if len(parts) == 3 && parts[2] == pluginRemovedMarker {
			return parts, true
		}
		return parts, backupTreeTail(parts[2:])
	}
	if !backupPluginIDOK(parts[0]) || !backupTreeTail(parts[1:]) {
		return nil, false
	}
	return parts, true
}

// EmbedBackupPluginData adds every plugin's database, blobs and rolled-back
// copies under pluginDataRoot to the snapshot file, then every retained tree
// under .removed. A missing root is nothing. Trees are independent: one
// failing or skipped is reported (joined) after the others are added, and
// the snapshot is kept.
func EmbedBackupPluginData(ctx context.Context, snapshot, pluginDataRoot string) error {
	sd, err := openBackupFile(snapshot)
	if err != nil {
		return err
	}
	defer sd.Close()
	sd.SetMaxOpenConns(1)
	if _, err := sd.Exec(`DROP TABLE IF EXISTS ` + backupPluginDataTable); err != nil {
		return err
	}
	if _, err := sd.Exec(`CREATE TABLE ` + backupPluginDataTable + ` (
		path  TEXT NOT NULL,
		chunk INTEGER NOT NULL,
		mod   INTEGER NOT NULL DEFAULT 0,
		data  BLOB NOT NULL,
		PRIMARY KEY (path, chunk)
	) WITHOUT ROWID`); err != nil {
		return err
	}
	entries, err := os.ReadDir(pluginDataRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(snapshot), ".plugin-data-snap-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	em := &pluginEmbedder{sd: sd, tmp: tmp}
	var errs []error
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(errs, fmt.Errorf("plugin data backup stopped: %w", err))...)
		}
		id := e.Name()
		if !e.IsDir() || !backupPluginIDOK(id) { // symlinks, .removed, junk
			continue
		}
		if err := em.embedPluginTree(ctx, filepath.Join(pluginDataRoot, id), id, false); err != nil {
			errs = append(errs, fmt.Errorf("plugin %s: %w", id, err))
		}
	}
	// Retained trees (ut-docs#7236). .removed must be a real directory.
	removed := filepath.Join(pluginDataRoot, pluginRemovedDir)
	if fi, err := os.Lstat(removed); err != nil || !fi.IsDir() {
		return errors.Join(errs...)
	}
	kept, err := os.ReadDir(removed)
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("retained plugin data: %w", err))...)
	}
	for _, e := range kept {
		if err := ctx.Err(); err != nil {
			errs = append(errs, fmt.Errorf("plugin data backup stopped: %w", err))
			break
		}
		name := e.Name()
		dir := filepath.Join(removed, name)
		if err := retainedTreeOK(dir, name, e); err != nil {
			errs = append(errs, fmt.Errorf("retained plugin data %q not backed up: %w", name, err))
			continue
		}
		if err := em.embedPluginTree(ctx, dir, pluginRemovedDir+"/"+name, true); err != nil {
			errs = append(errs, fmt.Errorf("retained plugin data %q: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// retainedTreeOK checks one entry of .removed before it is backed up: a real
// directory with a valid name whose marker is a small regular file naming
// the same plugin. Anything else could not be restored (restore applies the
// same rule), so it is skipped and reported.
func retainedTreeOK(dir, name string, e os.DirEntry) error {
	if !e.IsDir() { // DirEntry reports a symlink as non-dir
		return errors.New("not a real directory")
	}
	id, ok := backupRemovedDirOK(name)
	if !ok {
		return errors.New("not a <plugin id>-YYYYMMDD name")
	}
	mp := filepath.Join(dir, pluginRemovedMarker)
	fi, err := os.Lstat(mp)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > pluginMarkerMaxBytes {
		return errors.New("no usable " + pluginRemovedMarker + " marker")
	}
	raw, err := os.ReadFile(mp)
	if err != nil || !backupMarkerOK(raw, id) {
		return errors.New(pluginRemovedMarker + " does not name plugin " + id)
	}
	return nil
}

// pluginEmbedder carries what every tree of one backup shares. seq numbers
// the temp snapshot files so no two databases share a name.
type pluginEmbedder struct {
	sd  *sql.DB
	tmp string
	seq int
}

// embedDB snapshots one database file (free-space check, then VACUUM INTO,
// never a raw copy) and stores it as rel. soft is a failure of this file
// only (no room, snapshot failed); hard means the transaction is unusable.
func (em *pluginEmbedder) embedDB(ctx context.Context, tx *sql.Tx, src, rel string, fi os.FileInfo) (soft, hard error) {
	em.seq++
	snap := filepath.Join(em.tmp, fmt.Sprintf("%d.db", em.seq))
	sctx, cancel := context.WithTimeout(ctx, pluginSnapshotDeadline)
	err := checkSnapshotRoom(em.tmp, fi.Size())
	if err == nil {
		err = plugindb.SnapshotFile(sctx, src, snap)
	}
	cancel()
	if err != nil {
		return fmt.Errorf("%s: %w", rel, err), nil
	}
	err = embedFile(tx, rel, snap, fi.ModTime())
	_ = os.Remove(snap)
	return nil, err
}

// embedPluginTree embeds one plugin tree (live <root>/<id>, or a retained
// <root>/.removed/<dir> when marker is true) in one transaction: the marker,
// plugin.db, blobs/* and .pre-upgrade/rolled-back-*.db. relPrefix is the
// tree's path inside the archive.
func (em *pluginEmbedder) embedPluginTree(ctx context.Context, dir, relPrefix string, marker bool) error {
	tx, err := em.sd.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var errs []error
	if marker {
		mp := filepath.Join(dir, pluginRemovedMarker)
		fi, err := os.Lstat(mp)
		if err != nil || !fi.Mode().IsRegular() {
			return errors.New("no " + pluginRemovedMarker + " marker")
		}
		if err := embedFile(tx, relPrefix+"/"+pluginRemovedMarker, mp, fi.ModTime()); err != nil {
			return err
		}
	}
	if fi, err := os.Lstat(filepath.Join(dir, pluginDBName)); err == nil && fi.Mode().IsRegular() {
		soft, hard := em.embedDB(ctx, tx, filepath.Join(dir, pluginDBName), relPrefix+"/"+pluginDBName, fi)
		if hard != nil {
			return hard
		}
		if soft != nil {
			errs = append(errs, soft)
		}
	}
	blobs := filepath.Join(dir, pluginBlobsDir)
	if bi, err := os.Lstat(blobs); err == nil && bi.IsDir() {
		files, err := os.ReadDir(blobs)
		if err != nil {
			return err
		}
		for _, f := range files {
			if !backupPluginBlobOK(f.Name()) {
				continue // in-flight temp files, junk
			}
			info, err := f.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue // symlinks and non-files are never followed
			}
			if err := embedFile(tx, relPrefix+"/"+pluginBlobsDir+"/"+f.Name(), filepath.Join(blobs, f.Name()), info.ModTime()); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue // removed while we walked
				}
				return err
			}
		}
	}
	// Rolled-back copies only; version copies (<version>.db) stay out.
	pre := filepath.Join(dir, pluginPreUpgradeDir)
	if pi, err := os.Lstat(pre); err == nil && pi.IsDir() {
		files, err := os.ReadDir(pre)
		if err != nil {
			return err
		}
		for _, f := range files {
			if !backupRolledBackPattern.MatchString(f.Name()) {
				continue
			}
			info, err := f.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue // symlinks and non-files are never followed
			}
			if err := ctx.Err(); err != nil {
				errs = append(errs, err)
				break
			}
			soft, hard := em.embedDB(ctx, tx, filepath.Join(pre, f.Name()), relPrefix+"/"+pluginPreUpgradeDir+"/"+f.Name(), info)
			if hard != nil {
				return hard
			}
			if soft != nil {
				errs = append(errs, soft)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return errors.Join(errs...)
}

func embedFile(tx *sql.Tx, rel, src string, mod time.Time) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, pluginDataChunk)
	for chunk := 0; ; chunk++ {
		n, err := io.ReadFull(f, buf)
		if n > 0 || chunk == 0 { // an empty file still gets one row
			if _, e := tx.Exec(`INSERT INTO `+backupPluginDataTable+` (path, chunk, mod, data) VALUES (?, ?, ?, ?)`,
				rel, chunk, mod.Unix(), buf[:n]); e != nil {
				return e
			}
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// RestoreBackupPluginData writes the plugin databases and blobs a restored
// backup carries back under pluginDataRoot, then drops the table. Call at
// boot after ApplyPendingRestore and BEFORE plugins load (no plugin has a
// database open yet). A cheap no-op without the table.
//
// Only entries in the archive are written: another plugin's files are never
// touched. An entry must have one of backupPluginPath's shapes; anything
// else, and any entry with a directory or target that is a symlink, is
// skipped and reported. A retained tree (.removed/<dir>/…) is written only
// when the archive also holds its removed.json naming the same plugin:
// without the marker the tree could never be restored by a reinstall nor
// purged. Retained entries go under .removed only, never to the live
// directory. A restored database replaces the old file and its stale
// -wal/-shm. The table is dropped after one attempt (the error is returned
// for the log).
func RestoreBackupPluginData(dbPath, pluginDataRoot string) (int, error) {
	if _, err := os.Stat(dbPath); err != nil {
		return 0, nil
	}
	sd, err := openBackupFile(dbPath)
	if err != nil {
		return 0, err
	}
	defer sd.Close()
	sd.SetMaxOpenConns(1)
	var n int
	if err := sd.QueryRow(`SELECT COUNT(*) FROM sqlite_schema WHERE type = 'table' AND name = ?`, backupPluginDataTable).Scan(&n); err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, nil
	}
	var rels []string
	rows, err := sd.Query(`SELECT DISTINCT path FROM ` + backupPluginDataTable + ` ORDER BY path`)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			_ = rows.Close()
			return 0, err
		}
		rels = append(rels, p)
	}
	readErr := rows.Err()
	_ = rows.Close()
	written := 0
	var errs []error
	// Pass 1: which retained trees carry a valid marker.
	type entry struct {
		rel  string
		segs []string
	}
	var accepted []entry
	marked := map[string]bool{}
	for _, rel := range rels {
		segs, ok := backupPluginPath(rel)
		if !ok {
			errs = append(errs, fmt.Errorf("refused backup entry %q", rel))
			continue
		}
		accepted = append(accepted, entry{rel, segs})
		if segs[0] == pluginRemovedDir && len(segs) == 3 && segs[2] == pluginRemovedMarker {
			id, _ := backupRemovedDirOK(segs[1])
			ok, err := archivedMarkerOK(sd, rel, id)
			if err != nil {
				errs = append(errs, fmt.Errorf("read %s: %w", rel, err))
			}
			marked[segs[1]] = ok
		}
	}
	for _, e := range accepted {
		if e.segs[0] == pluginRemovedDir && !marked[e.segs[1]] {
			errs = append(errs, fmt.Errorf("refused backup entry %q: retained tree without its valid %s marker", e.rel, pluginRemovedMarker))
			continue
		}
		if err := restorePluginFile(sd, pluginDataRoot, e.segs, e.rel); err != nil {
			errs = append(errs, fmt.Errorf("restore %s: %w", e.rel, err))
			continue
		}
		written++
	}
	if _, err := sd.Exec(`DROP TABLE ` + backupPluginDataTable); err != nil {
		errs = append(errs, err)
	}
	if readErr != nil {
		errs = append(errs, readErr)
	}
	return written, errors.Join(errs...)
}

// archivedMarkerOK checks a removed.json entry inside the archive: exactly
// one chunk of at most pluginMarkerMaxBytes, valid JSON, naming plugin id.
func archivedMarkerOK(sd *sql.DB, rel, id string) (bool, error) {
	var chunks int
	var size sql.NullInt64
	if err := sd.QueryRow(`SELECT COUNT(*), SUM(LENGTH(data)) FROM `+backupPluginDataTable+` WHERE path = ?`, rel).Scan(&chunks, &size); err != nil {
		return false, err
	}
	if chunks != 1 || size.Int64 <= 0 || size.Int64 > pluginMarkerMaxBytes {
		return false, nil
	}
	var raw []byte
	if err := sd.QueryRow(`SELECT data FROM `+backupPluginDataTable+` WHERE path = ?`, rel).Scan(&raw); err != nil {
		return false, err
	}
	return backupMarkerOK(raw, id), nil
}

func errSymlinkEntry(p string) error { return fmt.Errorf("%s is a symlink or not a plain file/dir", p) }

// plainDirOrMissing: Lstat says real directory, or nothing there yet.
func plainDirOrMissing(p string) (bool, error) {
	fi, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !fi.IsDir() { // Lstat reports a symlink as non-dir
		return false, errSymlinkEntry(p)
	}
	return true, nil
}

// restorePluginFile writes one validated entry (segs from backupPluginPath)
// under root.
func restorePluginFile(sd *sql.DB, root string, segs []string, rel string) error {
	// The root itself may be a symlink to another drive (resolve once); every
	// directory below it must be a real directory.
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	// Every parent (.removed, the tree, blobs, .pre-upgrade) is checked and
	// created one level at a time: a real directory, never a link.
	cur := resolved
	for _, seg := range segs[:len(segs)-1] {
		cur = filepath.Join(cur, seg)
		exists, err := plainDirOrMissing(cur)
		if err != nil {
			return err
		}
		if !exists {
			if err := os.Mkdir(cur, 0o700); err != nil {
				return err
			}
		}
	}
	last := segs[len(segs)-1]
	target := filepath.Join(cur, last)
	if fi, err := os.Lstat(target); err == nil {
		if !fi.Mode().IsRegular() {
			return errSymlinkEntry(target)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tmp := target + ".restore-tmp"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	var mod int64
	crows, err := sd.Query(`SELECT mod, data FROM `+backupPluginDataTable+` WHERE path = ? ORDER BY chunk`, rel)
	if err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	for crows.Next() {
		var b []byte
		if err := crows.Scan(&mod, &b); err != nil {
			err = errors.Join(err, crows.Close(), f.Close())
			_ = os.Remove(tmp)
			return err
		}
		if _, err := f.Write(b); err != nil {
			err = errors.Join(err, crows.Close(), f.Close())
			_ = os.Remove(tmp)
			return err
		}
	}
	err = errors.Join(crows.Err(), crows.Close(), f.Close())
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if last == pluginDBName || backupRolledBackPattern.MatchString(last) {
		// Stale WAL/SHM of the replaced file must not be replayed onto it.
		_ = os.Remove(target + "-wal")
		_ = os.Remove(target + "-shm")
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if mod > 0 {
		t := time.Unix(mod, 0)
		_ = os.Chtimes(target, t, t)
	}
	return nil
}
