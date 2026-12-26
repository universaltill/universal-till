package db

// Migrate on a copy (ut-docs#8152, #8153; ADR-0257 decision 2 and 3): on the
// live boot path the live database file is never changed by code that has not
// already proven its result on a copy.
//
//	1. snapshot (premigrate_snapshot.go, #8150)
//	2. CANDIDATE = a copy of the live file; run the migrations on it
//	3. VERIFY the candidate: integrity_check, foreign_key_check, a complete
//	   ledger, and for the sales/tax tables the same row counts and sums
//	   (overall and per day) as the live file
//	4. swap the candidate in; the old live file is kept in quarantine/
//	5. if 2 or 3 fails: REPAIR, a fresh database built by this build's
//	   migrations on empty data into which every table of the live file is
//	   copied by column name (sales and tax rows unchanged), verified the same
//	   way, then swapped in
//	6. if the repair fails too: nothing changes, the error reaches the
//	   recovery page, the live file is as it was
//
// Ledger drift (a migration recorded under another name or checksum, the
// DevKit 149 case) and a database that predates the schema reset take path 5
// directly; neither asks anyone to delete data.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
)

const (
	quarantineDirName = "quarantine"
	repairDirName     = "repair"
	swapJournalSuffix = ".swap-journal"
)

// QuarantineDir is where a replaced live file is kept (never auto-deleted).
func QuarantineDir(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), quarantineDirName)
}

// migrateStageHook is a test seam for fault injection. Stages:
// candidate_copied, candidate_migrated, repair_copied, swapped.
var migrateStageHook = func(stage, path string) error { return nil }

// immutableTables hold sales and tax evidence: a repair copies them verbatim
// and a candidate must carry the same counts and sums. Derived from the
// reimport manifest (reimport_manifest.go), the one list.
var immutableTables = manifestNames(classImmutable)

// keptFromBuild are tables the fresh database of a repair keeps as built.
var keptFromBuild = keptFromBuildSet()

// perDay lists (table, day column, summed columns) checked per business day.
var perDay = []struct {
	table, day string
	sums       []string
}{
	{"sales", "created_at", []string{"total", "tax_total", "subtotal"}},
	{"payments", "paid_at", []string{"amount"}},
}

func readCurrentVersion(db *sql.DB) (int, error) {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='schema_migrations'`).Scan(&n); err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, nil
	}
	var cur int
	if err := db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&cur); err != nil {
		return 0, err
	}
	return cur, nil
}

// ledgerProblem is verifyAppliedMigrations without a single write: the first
// reason the ledger does not match this build's files, or nil. A released
// prior variant (acceptedPriorChecksums) is not a problem.
func ledgerProblem(db *sql.DB, migs []migration, current int) error {
	loaded := make(map[int]bool, len(migs))
	for _, m := range migs {
		loaded[m.Version] = true
		if m.Version > current {
			continue
		}
		var name, checksum string
		err := db.QueryRow(`SELECT name, checksum FROM schema_migrations WHERE version = ?`, m.Version).Scan(&name, &checksum)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("migration %d is below the watermark but not in the ledger", m.Version)
		}
		if err != nil {
			return err
		}
		if name == m.Name && checksum == MigrationChecksum(m.SQL) {
			continue
		}
		if _, ok := acceptedPriorChecksums[m.Version][checksum]; ok && name == m.Name {
			continue
		}
		if idempotentRerunVersions[m.Version] {
			continue
		}
		if name == m.Name {
			// same file name, other content: the names alone would read as equal
			return fmt.Errorf("migration %d (%s) is recorded with checksum %s, this build's file has %s",
				m.Version, name, checksumPrefix(checksum), checksumPrefix(MigrationChecksum(m.SQL)))
		}
		return fmt.Errorf("migration %d is recorded as %q, this build has %q", m.Version, name, m.Name)
	}
	rows, err := db.Query(`SELECT version FROM schema_migrations WHERE version <= ?`, current)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return err
		}
		if !loaded[v] {
			return fmt.Errorf("ledger version %d has no file in this build", v)
		}
	}
	return rows.Err()
}

// migrateLive is migrate() for the live boot path (Options.PreMigrationSnapshot).
func (db *DB) migrateLive() error {
	migs, err := loadMigrations()
	if err != nil {
		return err
	}
	current, err := readCurrentVersion(db.DB)
	if err != nil {
		return fmt.Errorf("read current schema version: %w", err)
	}
	if current == 0 { // a fresh install or an empty file: nothing to protect
		return db.migrate()
	}
	if err := checkNotAheadOfBinary(migs, current); err != nil {
		return err // a newer build's data: never touched by this one
	}
	drift := db.checkSchemaLineage()
	if drift == nil {
		drift = ledgerProblem(db.DB, migs, current)
	}
	if drift == nil && pendingTarget(migs, current, 0) == current {
		return db.migrate() // up to date and matching: the quiet path
	}

	release, err := acquireSnapshotLock(db.path)
	if err != nil {
		return snapshotFail(fmt.Errorf("wait for the snapshot lock: %w", err))
	}
	defer release()
	// a peer process may have finished the work while we waited
	if current, err = readCurrentVersion(db.DB); err != nil {
		return fmt.Errorf("read current schema version: %w", err)
	}
	drift = db.checkSchemaLineage()
	if drift == nil {
		drift = ledgerProblem(db.DB, migs, current)
	}
	to := pendingTarget(migs, current, 0)
	if drift == nil && to == current {
		return db.migrate()
	}
	if _, err := TakePreMigrationSnapshot(db.DB, db.path, current, to); err != nil {
		return err
	}

	work := filepath.Join(filepath.Dir(db.path), repairDirName)
	if err := os.MkdirAll(work, 0o755); err != nil {
		return snapshotFail(err)
	}
	ts := snapshotNow().UTC().Format("20060102T150405.000000000Z")
	src := filepath.Join(work, "source-"+ts+".db")
	defer removeDBFiles(src)
	// A faithful copy of the live file (the retained snapshot blanks delivery
	// notes, ADR-0215 D9, so it is not a source for a repair).
	if _, err := db.DB.Exec(`VACUUM INTO ?`, src); err != nil {
		return snapshotFail(fmt.Errorf("copy the live database: %w", err))
	}

	var candErr error
	if drift == nil {
		if candErr = db.candidateSwap(src, work, ts, verTag(current, to)); candErr == nil {
			return nil
		}
		logging.L().Warnf("migrate on copy: the candidate was refused (%v); repairing from a fresh database (ADR-0257)", candErr)
	} else {
		candErr = drift
		logging.L().Warnf("migrate on copy: the ledger does not match this build (%v); repairing from a fresh database (ADR-0257)", drift)
	}
	if err := db.repairSwap(src, work, ts, verTag(current, to), candErr); err != nil {
		return fmt.Errorf("the database could not be migrated or repaired, and was left untouched: %w", err)
	}
	return nil
}

func verTag(current, to int) string { return fmt.Sprintf("v%d-v%d", current, to) }

func removeDBFiles(p string) {
	for _, s := range []string{"", "-wal", "-shm", "-journal"} {
		_ = os.Remove(p + s)
	}
}

func copyFile(srcPath, dstPath string) error {
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// candidateSwap migrates a copy of src, verifies it against src and swaps it in.
func (db *DB) candidateSwap(src, work, ts, tag string) error {
	cand := filepath.Join(work, "candidate-"+ts+".db")
	defer removeDBFiles(cand)
	if err := copyFile(src, cand); err != nil {
		return fmt.Errorf("make the candidate: %w", err)
	}
	if err := migrateStageHook("candidate_copied", cand); err != nil {
		return err
	}
	c, err := openRaw(cand)
	if err != nil {
		return fmt.Errorf("open the candidate: %w", err)
	}
	c.progress = db.progress
	if err := c.migrate(); err != nil {
		c.Close()
		return fmt.Errorf("migrate the candidate: %w", err)
	}
	if err := migrateStageHook("candidate_migrated", cand); err != nil {
		c.Close()
		return err
	}
	if err := verifyAgainst(c.DB, src); err != nil {
		c.Close()
		return fmt.Errorf("verify the candidate: %w", err)
	}
	if err := finishFile(c); err != nil {
		return err
	}
	return db.swapIn(cand, tag, "migrated", nil)
}

// repairSwap builds a fresh database by this build's migrations on empty data,
// copies every table of src into it by column name, verifies and swaps it in.
func (db *DB) repairSwap(src, work, ts, tag string, cause error) error {
	fresh := filepath.Join(work, "repair-"+ts+".db")
	defer removeDBFiles(fresh)
	c, err := openRaw(fresh)
	if err != nil {
		return fmt.Errorf("open the fresh database: %w", err)
	}
	c.progress = db.progress
	if err := c.migrate(); err != nil {
		c.Close()
		return fmt.Errorf("build the fresh database: %w", err)
	}
	if err := reimport(c.DB, src); err != nil {
		c.Close()
		return fmt.Errorf("re-import: %w", err)
	}
	if err := migrateStageHook("repair_copied", fresh); err != nil {
		c.Close()
		return err
	}
	if err := verifyAgainst(c.DB, src); err != nil {
		c.Close()
		return fmt.Errorf("verify the repaired database: %w", err)
	}
	if err := finishFile(c); err != nil {
		return err
	}
	return db.swapIn(fresh, tag, "repaired", cause)
}

// finishFile checkpoints and closes a staged database so one file holds it all.
func finishFile(c *DB) error {
	if _, err := c.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		c.Close()
		return fmt.Errorf("checkpoint: %w", err)
	}
	return c.Close()
}

type swapJournal struct {
	Candidate  string `json:"candidate"`
	Quarantine string `json:"quarantine"`
}

func writeSwapJournal(dbPath string, j swapJournal) error {
	b, _ := json.Marshal(j)
	f, err := os.OpenFile(dbPath+swapJournalSuffix, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// swapIn replaces the live file by the verified staged file. The old live file
// moves to quarantine/ (never deleted). A two-rename swap with a journal, so a
// crash between the renames is finished or undone by recoverInterruptedSwap.
func (db *DB) swapIn(staged, tag, outcome string, cause error) error {
	qdir := QuarantineDir(db.path)
	if err := os.MkdirAll(qdir, 0o755); err != nil {
		return fmt.Errorf("make quarantine: %w", err)
	}
	stamp := snapshotNow().UTC().Format("20060102T150405.000000000Z")
	qpath := filepath.Join(qdir, "pre-migrate-"+stamp+"-"+tag+".db")
	if _, err := db.DB.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return fmt.Errorf("checkpoint the live file: %w", err)
	}
	if err := migrateStageHook("swapped", staged); err != nil {
		return err
	}
	if err := writeSwapJournal(db.path, swapJournal{Candidate: staged, Quarantine: qpath}); err != nil {
		return fmt.Errorf("write the swap journal: %w", err)
	}
	if err := db.DB.Close(); err != nil {
		_ = os.Remove(db.path + swapJournalSuffix)
		return fmt.Errorf("close the live database: %w", err)
	}
	reopen := func() error {
		nd, err := openRaw(db.path)
		if err != nil {
			return err
		}
		db.DB = nd.DB
		return nil
	}
	if err := os.Rename(db.path, qpath); err != nil {
		_ = os.Remove(db.path + swapJournalSuffix)
		if rerr := reopen(); rerr != nil {
			return fmt.Errorf("move the live file aside: %v (and could not reopen it: %v)", err, rerr)
		}
		return fmt.Errorf("move the live file aside: %w", err)
	}
	for _, s := range []string{"-wal", "-shm"} { // empty after the checkpoint
		_ = os.Remove(db.path + s)
	}
	if err := os.Rename(staged, db.path); err != nil {
		if rerr := os.Rename(qpath, db.path); rerr != nil {
			return fmt.Errorf("put the verified file in place: %v (and could not restore the old one: %v)", err, rerr)
		}
		_ = os.Remove(db.path + swapJournalSuffix)
		if rerr := reopen(); rerr != nil {
			return fmt.Errorf("put the verified file in place: %v (and could not reopen the old one: %v)", err, rerr)
		}
		return fmt.Errorf("put the verified file in place: %w", err)
	}
	for _, s := range []string{"-wal", "-shm"} {
		_ = os.Remove(staged + s)
	}
	_ = os.Remove(db.path + swapJournalSuffix)
	syncDir(filepath.Dir(db.path))
	if err := reopen(); err != nil {
		return fmt.Errorf("open the swapped-in database: %w", err)
	}
	note := map[string]any{"outcome": outcome, "at": snapshotNow().UTC().Format(time.RFC3339), "versions": tag}
	if cause != nil {
		note["cause"] = cause.Error() // names and versions only, never row data
	}
	if b, err := json.Marshal(note); err == nil {
		_ = os.WriteFile(strings.TrimSuffix(qpath, ".db")+".json", b, 0o644)
	}
	logging.L().Infof("migrate on copy: %s; the previous file is kept in quarantine as %s", outcome, filepath.Base(qpath))
	return nil
}

// recoverInterruptedSwap finishes or undoes a swap a crash cut in half. It
// runs before the database is opened, because opening a missing path would
// create an empty database there.
func recoverInterruptedSwap(dbPath string) {
	jp := dbPath + swapJournalSuffix
	raw, err := os.ReadFile(jp)
	if err != nil {
		return
	}
	var j swapJournal
	if json.Unmarshal(raw, &j) != nil {
		return
	}
	live, lerr := os.Stat(dbPath)
	liveOK := lerr == nil && live.Size() > 0
	_, cerr := os.Stat(j.Candidate)
	_, qerr := os.Stat(j.Quarantine)
	switch {
	case cerr == nil && qerr == nil:
		// The old file is in quarantine and the verified file is still staged:
		// the crash fell between the two renames, whatever sits at the live
		// path now. A file there was created by an opener that ran before this
		// recovery (openRaw creates a missing file); it is a stray, kept aside
		// and never trusted over the verified file.
		if lerr == nil {
			if live.Size() > 0 {
				stray := filepath.Join(filepath.Dir(j.Quarantine), "stray-"+filepath.Base(j.Quarantine))
				if err := os.Rename(dbPath, stray); err != nil {
					logging.L().Errorf("swap recovery: could not move the stray file aside: %v", err)
					return
				}
				logging.L().Warnf("swap recovery: a stray file at the live path was kept aside as %s", filepath.Base(stray))
			} else if err := os.Remove(dbPath); err != nil {
				logging.L().Errorf("swap recovery: could not clear the empty live path: %v", err)
				return
			}
		}
		for _, s := range []string{"-wal", "-shm", "-journal"} { // never pair a stray's side files with the verified file
			_ = os.Remove(dbPath + s)
		}
		if err := os.Rename(j.Candidate, dbPath); err != nil {
			logging.L().Errorf("swap recovery: could not finish the swap: %v", err)
			return
		}
		syncDir(filepath.Dir(dbPath))
		logging.L().Warnf("swap recovery: finished an interrupted swap")
	case liveOK:
		// the swap finished (or never started): nothing to undo
	case cerr == nil:
		if err := os.Rename(j.Candidate, dbPath); err != nil {
			logging.L().Errorf("swap recovery: could not finish the swap: %v", err)
			return
		}
		logging.L().Warnf("swap recovery: finished an interrupted swap")
	case qerr == nil:
		if err := os.Rename(j.Quarantine, dbPath); err != nil {
			logging.L().Errorf("swap recovery: could not restore the previous file: %v", err)
			return
		}
		logging.L().Warnf("swap recovery: restored the previous file of an interrupted swap")
	default:
		return // nothing left to recover from: leave the journal as evidence
	}
	_ = os.Remove(jp)
}

// ---- verification and reimport (read through ATTACH) -----------------------

func attachOld(ctx context.Context, d *sql.DB, oldPath string) (*sql.Conn, error) {
	conn, err := d.Conn(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, `ATTACH DATABASE ? AS old`, "file:"+escapeSQLiteURIPath(oldPath)+"?mode=ro"); err != nil {
		conn.Close()
		return nil, fmt.Errorf("attach the source: %w", err)
	}
	return conn, nil
}

// detachAndClose frees the pooled connection with nothing attached to it.
func detachAndClose(ctx context.Context, conn *sql.Conn) {
	_, _ = conn.ExecContext(ctx, `DETACH DATABASE old`)
	_ = conn.Close()
}

func attachedTables(ctx context.Context, conn *sql.Conn, schema string) (map[string]bool, error) {
	rows, err := conn.QueryContext(ctx, `SELECT name FROM `+schema+`.sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out[n] = true
	}
	return out, rows.Err()
}

type colInfo struct{ name, typ string }

func tableCols(ctx context.Context, conn *sql.Conn, schema, table string) ([]colInfo, error) {
	rows, err := conn.QueryContext(ctx, `SELECT name, type FROM pragma_table_info(?, ?)`, table, schema)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []colInfo
	for rows.Next() {
		var c colInfo
		if err := rows.Scan(&c.name, &c.typ); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func commonCols(ctx context.Context, conn *sql.Conn, table string) (common []colInfo, err error) {
	newCols, err := tableCols(ctx, conn, "main", table)
	if err != nil {
		return nil, err
	}
	oldCols, err := tableCols(ctx, conn, "old", table)
	if err != nil {
		return nil, err
	}
	have := map[string]bool{}
	for _, c := range oldCols {
		have[c.name] = true
	}
	for _, c := range newCols {
		if have[c.name] {
			common = append(common, c)
		}
	}
	return common, nil
}

func q(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

func isNumeric(typ string) bool {
	t := strings.ToUpper(typ)
	return strings.Contains(t, "INT") || strings.Contains(t, "REAL") || strings.Contains(t, "NUM") ||
		strings.Contains(t, "FLOA") || strings.Contains(t, "DOUB")
}

// reimport copies every table of oldPath into d (a freshly migrated database)
// by column name. Immutable tables replace what the build seeded, verbatim;
// the others are merged with the old rows winning, so rows this build's
// migrations seeded and the old file lacks are kept. Triggers are suspended
// during the copy so no copy writes a change-tracking row of its own.
func reimport(d *sql.DB, oldPath string) error {
	ctx := context.Background()
	conn, err := attachOld(ctx, d, oldPath)
	if err != nil {
		return err
	}
	defer detachAndClose(ctx, conn)
	if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	defer conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`)

	type trig struct{ name, sql string }
	var trigs []trig
	tr, err := conn.QueryContext(ctx, `SELECT name, sql FROM main.sqlite_master WHERE type='trigger' AND sql IS NOT NULL`)
	if err != nil {
		return err
	}
	for tr.Next() {
		var t trig
		if err := tr.Scan(&t.name, &t.sql); err != nil {
			tr.Close()
			return err
		}
		trigs = append(trigs, t)
	}
	tr.Close()

	newTables, err := attachedTables(ctx, conn, "main")
	if err != nil {
		return err
	}
	oldTables, err := attachedTables(ctx, conn, "old")
	if err != nil {
		return err
	}
	imm := map[string]bool{}
	for _, t := range immutableTables {
		imm[t] = true
	}
	// Manifest order (parents first), then any table of both files the manifest
	// lacks, alphabetically, as before: the CI completeness test keeps that
	// second group empty in a release.
	var names []string
	listed := map[string]bool{}
	for _, e := range reimportManifest {
		listed[e.name] = true
		if newTables[e.name] && oldTables[e.name] && !keptFromBuild[e.name] {
			names = append(names, e.name)
		}
	}
	var unknown []string
	for n := range newTables {
		if !listed[n] && oldTables[n] && !keptFromBuild[n] {
			unknown = append(unknown, n)
		}
	}
	sort.Strings(unknown)
	names = append(names, unknown...)

	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, t := range trigs {
		if _, err := tx.ExecContext(ctx, `DROP TRIGGER `+q(t.name)); err != nil {
			return fmt.Errorf("suspend trigger: %w", err)
		}
	}
	for _, n := range names {
		cols, err := commonCols(ctx, conn, n)
		if err != nil {
			return err
		}
		if len(cols) == 0 {
			continue
		}
		var list []string
		for _, c := range cols {
			list = append(list, q(c.name))
		}
		cl := strings.Join(list, ", ")
		verb := `INSERT OR REPLACE`
		if imm[n] {
			// Sales and tax evidence is copied whole or not at all (ADR-0257
			// decision 2): a column of the old file with no place in this
			// build's table stops the repair, it is never dropped.
			oldCols, err := tableCols(ctx, conn, "old", n)
			if err != nil {
				return err
			}
			kept := map[string]bool{}
			for _, c := range cols {
				kept[c.name] = true
			}
			for _, c := range oldCols {
				if !kept[c.name] {
					return fmt.Errorf("table %s: column %s of the old file has no place in this build; nothing was changed", n, c.name)
				}
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM main.`+q(n)); err != nil {
				return fmt.Errorf("clear %s: %w", n, err)
			}
			verb = `INSERT`
		}
		if _, err := tx.ExecContext(ctx, verb+` INTO main.`+q(n)+` (`+cl+`) SELECT `+cl+` FROM old.`+q(n)); err != nil {
			return fmt.Errorf("copy %s: %w", n, err)
		}
	}
	// AUTOINCREMENT counters: never below the old file's.
	{
		var n int
		_ = conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM old.sqlite_master WHERE name='sqlite_sequence'`).Scan(&n)
		if n > 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE main.sqlite_sequence SET seq = MAX(seq, COALESCE((SELECT o.seq FROM old.sqlite_sequence o WHERE o.name = main.sqlite_sequence.name), 0))`); err != nil {
				return fmt.Errorf("copy sequences: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO main.sqlite_sequence (name, seq) SELECT o.name, o.seq FROM old.sqlite_sequence o WHERE o.name NOT IN (SELECT name FROM main.sqlite_sequence)`); err != nil {
				return fmt.Errorf("copy sequences: %w", err)
			}
		}
	}
	for _, t := range trigs {
		if _, err := tx.ExecContext(ctx, t.sql); err != nil {
			return fmt.Errorf("restore trigger: %w", err)
		}
	}
	return tx.Commit()
}

// verifyAgainst checks the staged database d against the source file oldPath:
// integrity, foreign keys, a complete ledger and, for the immutable tables,
// the same row counts and sums (per table and per day).
func verifyAgainst(d *sql.DB, oldPath string) error {
	if err := integrityOK(d); err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := attachOld(ctx, d, oldPath)
	if err != nil {
		return err
	}
	defer detachAndClose(ctx, conn)

	countFK := func(schema string) (int, error) {
		rows, err := conn.QueryContext(ctx, `PRAGMA `+schema+`.foreign_key_check`)
		if err != nil {
			return 0, err
		}
		defer rows.Close()
		n := 0
		for rows.Next() {
			n++
		}
		return n, rows.Err()
	}
	nf, err := countFK("main")
	if err != nil {
		return err
	}
	of, err := countFK("old")
	if err != nil {
		return err
	}
	if nf > of {
		return fmt.Errorf("foreign_key_check: %d violations, source had %d", nf, of)
	}

	migs, err := loadMigrations()
	if err != nil {
		return err
	}
	if err := ledgerProblemConn(ctx, conn, migs); err != nil {
		return fmt.Errorf("ledger: %w", err)
	}

	newTables, err := attachedTables(ctx, conn, "main")
	if err != nil {
		return err
	}
	oldTables, err := attachedTables(ctx, conn, "old")
	if err != nil {
		return err
	}
	for _, t := range immutableTables {
		if !oldTables[t] {
			continue
		}
		if !newTables[t] {
			return fmt.Errorf("table %s is missing", t)
		}
		var a, b int64
		if err := conn.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM main.`+q(t)+`), (SELECT COUNT(*) FROM old.`+q(t)+`)`).Scan(&a, &b); err != nil {
			return err
		}
		if a != b {
			return fmt.Errorf("row count of %s differs: %d, source %d", t, a, b)
		}
		cols, err := commonCols(ctx, conn, t)
		if err != nil {
			return err
		}
		for _, c := range cols {
			if !isNumeric(c.typ) {
				continue
			}
			var x, y sql.NullFloat64
			var tx, ty int64
			// the sum and the count of non-integer storage must both match
			if err := conn.QueryRowContext(ctx, `SELECT (SELECT SUM(`+q(c.name)+`) FROM main.`+q(t)+`), (SELECT SUM(`+q(c.name)+`) FROM old.`+q(t)+`)`).Scan(&x, &y); err != nil {
				return err
			}
			if x != y {
				return fmt.Errorf("sum of %s.%s differs", t, c.name)
			}
			if err := conn.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM main.`+q(t)+` WHERE typeof(`+q(c.name)+`)<>'integer' AND typeof(`+q(c.name)+`)<>'null'), (SELECT COUNT(*) FROM old.`+q(t)+` WHERE typeof(`+q(c.name)+`)<>'integer' AND typeof(`+q(c.name)+`)<>'null')`).Scan(&tx, &ty); err != nil {
				return err
			}
			if tx != ty {
				return fmt.Errorf("storage class of %s.%s changed", t, c.name)
			}
		}
	}
	for _, p := range perDay {
		if !oldTables[p.table] || !newTables[p.table] {
			continue
		}
		cols, err := commonCols(ctx, conn, p.table)
		if err != nil {
			return err
		}
		have := map[string]bool{}
		for _, c := range cols {
			have[c.name] = true
		}
		if !have[p.day] {
			continue
		}
		var parts []string
		for _, s := range p.sums {
			if have[s] {
				parts = append(parts, `SUM(`+q(s)+`)`)
			}
		}
		if len(parts) == 0 {
			continue
		}
		sel := func(schema string) string {
			return `SELECT substr(` + q(p.day) + `,1,10), ` + strings.Join(parts, ", ") + ` FROM ` + schema + `.` + q(p.table) + ` GROUP BY 1`
		}
		var diff int
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM (`+sel("main")+` EXCEPT `+sel("old")+` UNION ALL `+sel("old")+` EXCEPT `+sel("main")+`)`).Scan(&diff); err != nil {
			return err
		}
		if diff != 0 {
			return fmt.Errorf("per-day sums of %s differ on %d day(s)", p.table, diff)
		}
	}
	// receipt / Z number series never move backwards
	if oldTables["number_series"] && newTables["number_series"] {
		var bad int
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM old.number_series o LEFT JOIN main.number_series n ON n.kind=o.kind AND n.series=o.series WHERE n.kind IS NULL OR n.last < o.last`).Scan(&bad); err != nil {
			return err
		}
		if bad != 0 {
			return fmt.Errorf("number series moved backwards or vanished (%d)", bad)
		}
	}
	return nil
}

// ledgerProblemConn checks the staged file's ledger against this build's files
// through the attached connection (main schema).
func ledgerProblemConn(ctx context.Context, conn *sql.Conn, migs []migration) error {
	have := map[int][2]string{}
	rows, err := conn.QueryContext(ctx, `SELECT version, name, checksum FROM main.schema_migrations`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var v int
		var n, c string
		if err := rows.Scan(&v, &n, &c); err != nil {
			return err
		}
		have[v] = [2]string{n, c}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, m := range migs {
		got, ok := have[m.Version]
		if !ok {
			return fmt.Errorf("migration %d missing", m.Version)
		}
		if got[0] != m.Name || got[1] != MigrationChecksum(m.SQL) {
			return fmt.Errorf("migration %d differs", m.Version)
		}
		delete(have, m.Version)
	}
	if len(have) != 0 {
		return fmt.Errorf("%d ledger rows have no file", len(have))
	}
	return nil
}
