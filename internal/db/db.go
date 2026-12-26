package db

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/universaltill/universal-till/internal/logging"
	_ "modernc.org/sqlite" // pure Go SQLite driver
)

type DB struct {
	*sql.DB
	// path is the database file for a file-backed DB opened by openRaw (empty
	// for :memory: and for a DB wrapped from a bare *sql.DB); the
	// pre-migration snapshot needs it (ut-docs#8150).
	path string
	// snapshot is set by OpenWithOptions{PreMigrationSnapshot: true} only.
	snapshot bool
	// progress is Options.Progress.
	progress func(done, total int)
}

// sqliteURIPathEscaper percent-encodes the three characters that are
// significant to SQLite's own "file:" URI filename parsing (ut-docs#2030):
// '#', '?' and '%' itself. Both Open and OpenReadOnly build their DSN as
// "file:" + this path + "?" + query params — SQLite's URI-mode open (used
// here via SQLITE_OPEN_URI, not this package's own DSN splitting) treats an
// unescaped '#' or '?' inside the path as ending the path component, so a
// data directory containing one — plausible on Windows/macOS profile folder
// names, or a synced/container mount naming scheme — silently truncates the
// path AND drops every _pragma param that follows it, with no error:
// verified experimentally (`file:/tmp/hashtest#123/db.sqlite` actually
// opens `/tmp/hashtest`, a different file, with the rest of the path and
// every pragma gone). '%' must be escaped too, since it is the escape
// character itself: left unescaped, a literal '%' followed by two hex
// digits is silently decoded as part of the path (e.g. "...%41hex" opens
// as "...Ahex", the wrong file, no error); a literal '%' followed by
// non-hex digits usually stays literal in SQLite's own parse, but can
// still break the *Go driver's* separate _pragma query-string parsing
// if an earlier unescaped '?' in the path drags it into that parser's
// view of the query remainder (surfaces as "invalid URL escape"). Either
// way, escaping every raw '%' up front removes the ambiguity regardless of
// which layer would have mishandled it. strings.Replacer performs one pass
// over the input without rescanning its own output, so this cannot
// double-encode a '%' this function itself introduces.
var sqliteURIPathEscaper = strings.NewReplacer("%", "%25", "#", "%23", "?", "%3f")

func escapeSQLiteURIPath(path string) string {
	return sqliteURIPathEscaper.Replace(path)
}

func Open(path string) (*DB, error) {
	return OpenWithOptions(path, Options{})
}

// Options tune OpenWithOptions.
type Options struct {
	// PreMigrationSnapshot takes the verified pre-migration copy of the live
	// database (ut-docs#8150). Only the live boot path asks for it: an upload
	// being checked, a test or a tool must not fill the data directory.
	PreMigrationSnapshot bool
	// Progress, if set, hears how many pending migrations have run
	// (0 of n first, n of n last) in the goroutine of the open. A copy that is
	// migrated or rebuilt reports too, so it can start again at 0. Nothing is
	// reported when no migration is pending (ut-docs#8855).
	Progress func(done, total int)
}

// OpenWithOptions is Open with options.
func OpenWithOptions(path string, o Options) (*DB, error) {
	if o.PreMigrationSnapshot && !strings.Contains(path, ":memory:") {
		// A crash between the two renames of a swap (migrate_on_copy.go) is
		// finished or undone BEFORE the open: opening a missing path would
		// create an empty database there.
		recoverInterruptedSwap(path)
	}
	db, err := openRaw(path)
	if err != nil {
		return nil, err
	}
	db.snapshot = o.PreMigrationSnapshot
	db.progress = o.Progress
	migrate := db.migrate
	if o.PreMigrationSnapshot && db.path != "" {
		// The live boot path (ut-docs#8152, ADR-0257): the live file is never
		// changed by code that has not first proven its result on a copy.
		migrate = db.migrateLive
	}
	if err := migrate(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("run migrations: %w", err)
	}
	return db, nil
}

// openRaw does everything Open does EXCEPT run the migrations: the data
// directory, the DSN pragmas, the belt-and-braces foreign_keys ON and the
// ping. Split out (ut-docs#2399) so an internal/db test can build a
// database at an EARLIER schema version through the real runner
// (migrateUpTo) and then prove the next migration upgrades it — the only
// way to test a rebuild migration against the pre-rebuild shape a real
// installed till actually carries, rather than against a fresh, already-
// migrated file. Production code calls Open, never this.
func openRaw(path string) (*DB, error) {
	// A fresh install extracts to a folder with no data/ directory, so the
	// default ./data/unitill-pos.db path can't be opened (SQLite CANTOPEN,
	// reported as "out of memory (14)"). Create the parent directory first.
	// Skip in-memory DBs used by tests (":memory:", "file::memory:...").
	if !strings.Contains(path, ":memory:") {
		if dir := filepath.Dir(path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create data dir %q: %w", dir, err)
			}
		}
		// ut-docs#5049: create the file ourselves and open with mode=rw below,
		// so the pool can never create a database. Without mode=rw, every NEW
		// pooled connection opened after the data folder was deleted from
		// outside (uninstaller, a tester) silently created an empty, table-
		// less database — a flood of "no such table". SQLite treats a 0-byte
		// file as a new empty database, so the first connection still works.
		// Owner only: the file holds customers and PIN hashes.
		// SQLite gives -wal and -shm the same mode.
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			return nil, fmt.Errorf("create database file %q: %w", path, err)
		}
		_ = f.Close()
		ownerOnly(path, filepath.Dir(path))
		// Left by a crash: only when the database itself is the till's alone.
		if fi, err := os.Stat(path); err == nil && fi.Mode().Perm()&0o077 == 0 {
			ownerOnly(path+"-wal", filepath.Dir(path))
			ownerOnly(path+"-shm", filepath.Dir(path))
		}
	}
	// _pragma= is how modernc.org/sqlite applies a pragma to EVERY pooled
	// connection — an Exec'd PRAGMA reaches only the one connection that
	// ran it (the old `_foreign_keys=on` was mattn syntax and silently
	// ignored, so FK enforcement was missing on pooled connections). The
	// busy timeout keeps a concurrent writer (e.g. the sync pull's apply
	// transaction) from surfacing SQLITE_BUSY to a sale mid-checkout.
	//
	// _txlock=immediate closes a lock-contention gap (ut-docs#311): in the
	// default rollback-journal mode with deferred BEGINs, a transaction
	// that reads first and then writes (the check-then-insert shape most
	// write paths here use) fails INSTANTLY with SQLITE_BUSY when another
	// connection already holds the write lock — SQLite's deadlock-avoidance
	// skips the busy handler on the SHARED→RESERVED promotion, so
	// busy_timeout never applies. _txlock=immediate makes every
	// database/sql Begin/BeginTx run BEGIN IMMEDIATE, taking the write lock
	// at BEGIN — a code path where the busy handler DOES run — so a
	// concurrent writer now waits up to busy_timeout instead of failing
	// instantly. This alone is the fix; it's not WAL-dependent (in WAL mode
	// the same read-then-write upgrade fails as SQLITE_BUSY_SNAPSHOT
	// instead, which the busy handler equally doesn't retry). (Every
	// BeginTx in internal/data is a write transaction, so applying
	// _txlock=immediate DSN-wide costs no read concurrency.)
	//
	// journal_mode(WAL) is a separate, complementary win added alongside
	// it: WAL's MVCC means readers no longer block on the writer at all.
	// Requesting WAL is safe for the ":memory:" DSNs tests use — SQLite
	// reports journal_mode=memory there instead of erroring.
	//
	// temp_store(2) = MEMORY (ut-docs#1239): CREATE TEMP TABLE is otherwise
	// backed by a file in the system temp directory, and an unrooted
	// Android app has none it can write (TMPDIR unset, /tmp absent) — the
	// first real-device boot died with SQLITE_IOERR_GETTEMPPATH (6410) in
	// migration 036, the first migration to use a temp table. In-memory
	// temp storage removes the dependency on a temp dir for every platform.
	//
	// secure_delete(1) (ut-docs#6988 T2, #7308): SQLite zeroes the bytes of
	// deleted content, so a blanked delivery note (and anything else deleted)
	// does not stay readable in the page slack of the live file. Limit, stated
	// in the help: pages freed before this release and old WAL frames are not
	// rewritten (the note erasure checkpoints the WAL with TRUNCATE after each
	// run; a full VACUUM is a maintenance job).
	dsn := fmt.Sprintf("file:%s?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=temp_store(2)&_pragma=secure_delete(1)&_txlock=immediate", escapeSQLiteURIPath(path))
	if !strings.Contains(path, ":memory:") {
		dsn += "&mode=rw" // never create a file from the pool (ut-docs#5049)
	}
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Close the pool on every error path below (ut-docs#1094 review): every
	// prior return here handed back nil on failure without closing sqlDB,
	// leaking its pooled connections/file descriptors for the rest of the
	// process's life. Harmless-ish for a single failed Open, but
	// internal/app's openWithRetry (ut-docs#1094) now calls Open up to 8x in
	// a row while a fresh install's own migration race settles — each
	// failed attempt would otherwise leak its own pool of connections
	// against the very database the retry is waiting on, working against
	// the thing it's retrying for.
	closeOnError := true
	defer func() {
		if closeOnError {
			_ = sqlDB.Close()
		}
	}()
	// Belt-and-braces for the first connection.
	if _, err := sqlDB.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		return nil, fmt.Errorf("enable foreign_keys pragma: %w", err)
	}
	if err := sqlDB.Ping(); err != nil {
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	closeOnError = false
	d := &DB{DB: sqlDB}
	if !strings.Contains(path, ":memory:") {
		d.path = path
	}
	return d, nil
}

// OpenReadOnly opens an existing SQLite database WITHOUT running migrate() —
// the boot-failure recovery screen's safe mode (ut-docs#1436, ADR-0075)
// uses this to serve today's sales read-only when a migration failed
// partway through: each migration commits in its own transaction
// (applyMigration), so the on-disk file is exactly whatever committed
// migrations left it at, a clean state to query even though the LATEST
// migration never finished. Deliberately does not call migrate() at all —
// re-attempting (and re-failing) the same broken migration on every safe-
// mode page load would defeat the point of a read-only fallback. This also
// means it never checks schema_lineage (ADR-0074) either — a pre-reset
// database still carries every table the squashed baseline does (the reset
// consolidated migration FILES, not the resulting schema), so
// internal/recovery's own probeSafeMode is what actually decides whether
// this connection is usable, regardless of lineage.
//
// mode=ro is SQLite's own genuine read-only open (distinct from this
// package's write path, which uses _txlock=immediate — irrelevant here,
// there are no writes to lock for): a write attempt against this connection
// fails at the SQLite layer, not merely by this package's convention.
// Fails on a database that does not exist yet (mode=ro never creates one) —
// safe mode has nothing to serve without prior successful boots, and must
// not be confused with a fresh-install first boot.
func OpenReadOnly(path string) (*DB, error) {
	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(5000)", escapeSQLiteURIPath(path))
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite (read-only): %w", err)
	}
	if err := sqlDB.Ping(); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping sqlite (read-only): %w", err)
	}
	return &DB{DB: sqlDB}, nil
}

// OpenAuditReadOnly opens an existing database for an audit that must never
// write (ut-docs#7098, cmd/register-audit): mode=ro as OpenReadOnly, plus
// query_only(1) so even a statement that slipped through is refused at the
// SQLite layer. It runs no migration and creates nothing; a missing file is an
// error.
func OpenAuditReadOnly(path string) (*DB, error) {
	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)", escapeSQLiteURIPath(path))
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite (audit, read-only): %w", err)
	}
	if err := sqlDB.Ping(); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping sqlite (audit, read-only): %w", err)
	}
	return &DB{DB: sqlDB}, nil
}

// ErrDatabasePredatesReset is returned (wrapped) by Open when the database
// carries schema_migrations rows but no schema_lineage marker: it was
// created by the pre-2026-09 78-migration ledger, and there is no supported
// path from that schema to the squashed baseline (ADR-0074 Decision 3). The
// message is deliberately plain and actionable — it is what the operator
// sees.
var ErrDatabasePredatesReset = errors.New("database predates the schema reset — it needs a repair, not a manual delete (ADR-0257)")

// ErrDatabaseNewerThanApp is returned (wrapped) by Open when the ledger
// records a migration above the highest one this binary embeds: a newer
// build already ran on this data and this one is older (ut-docs#6958). The
// data is intact; the fix is installing that version or a newer one, never
// deleting anything.
var ErrDatabaseNewerThanApp = errors.New("this data was written by a newer version of Universal Till than this one — install that version or a newer one; the data is intact")

// checkNotAheadOfBinary returns ErrDatabaseNewerThanApp (wrapped, naming both
// numbers) when the ledger watermark is above every embedded migration. An
// empty migration set is never "behind" (nothing to compare).
func checkNotAheadOfBinary(migs []migration, current int) error {
	maxEmbedded := 0
	for _, m := range migs {
		if m.Version > maxEmbedded {
			maxEmbedded = m.Version
		}
	}
	if maxEmbedded == 0 || current <= maxEmbedded {
		return nil
	}
	return fmt.Errorf("%w (data at migration %d, this app has up to %d)", ErrDatabaseNewerThanApp, current, maxEmbedded)
}

// idempotentRerunVersions lists migration versions that may be re-applied
// in place when their on-disk name/checksum no longer matches what the
// ledger recorded, instead of hard-failing boot. ADR-0074 Decision 3 leaves
// that per-file determination to the build sub-card (ut-docs#1425); none is
// currently known to need it, so this starts — and should stay — empty
// unless a specific file is proven idempotent and reviewed as such. A
// listed version's SQL re-runs through execMigrationStatements against the
// live schema, so it must be safe to execute twice.
var idempotentRerunVersions = map[int]bool{}

// acceptedPriorChecksums maps a migration version to ledger checksums that
// a tagged release recorded for it before the file was restored to what
// earlier releases had shipped (ADR-0100 Decision 3). A ledger row carrying
// one of these is not drift: the install ran a known, released variant of
// the file, and boot re-stamps the row to the current checksum WITHOUT
// re-running any SQL — a later, idempotent migration is what makes both
// variants converge on the same schema and seed rows.
//
// This is a record of accidents, not a mechanism for planned edits: an
// entry is only ever added for a checksum that a tagged release has
// already written into real ledgers, and never as a substitute for
// appending a new migration. Every file under migrations/ is frozen the
// moment it merges (shipped_migrations_test.go enforces it in CI).
var acceptedPriorChecksums = map[int]map[string]string{
	1: {
		"13898ca67f47c37411eb3b76a8265c1bc30a465e631fe006fcc806b0bc794d42": "v0.19.0–v0.19.2 applied a 001_init.sql that already carried ut-docs#2312's catalog_management rows (ut-docs#2395); 033_catalog_management_permission.sql makes both variants converge",
	},
}

// MigrationChecksum is the value recorded beside each applied migration's
// version and name, and compared against the on-disk file on every boot.
// Computed over the comment-stripped text with trailing whitespace and
// blank lines removed (stripLineComments leaves a bare newline where each
// comment was), so adding, editing or removing a `--` comment in an
// already-applied file is not drift; changing a statement is.
func MigrationChecksum(sqlText string) string {
	var b strings.Builder
	for _, line := range strings.Split(stripLineComments(sqlText), "\n") {
		if line = strings.TrimRight(line, " \t\r"); line != "" {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// verifyAppliedHook is a test seam: it runs when verifyAppliedMigrations
// starts, so a test can pin that the snapshot comes first.
var verifyAppliedHook = func() {}

func (db *DB) migrate() error {
	return db.migrateUpTo(0)
}

// migrateUpTo is migrate with a ceiling: every on-disk migration whose
// version is above the ledger watermark AND at most maxVersion is applied;
// 0 means no ceiling (what Open always passes). The ceiling exists for the
// internal/db upgrade tests described on openRaw — a real till never runs
// with one.
func (db *DB) migrateUpTo(maxVersion int) error {
	// ensure schema_migrations table exists. name + checksum (ut-docs#1425,
	// ADR-0074 Decision 3) let verifyAppliedMigrations catch a file renamed
	// or edited under an already-applied version number. No ALTER TABLE
	// back-compat path is needed for the two newer columns: every database
	// created before they existed is rejected by checkSchemaLineage below
	// before anything reads them.
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    INTEGER PRIMARY KEY,
			applied_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
			name       TEXT NOT NULL DEFAULT '',
			checksum   TEXT NOT NULL DEFAULT ''
		)
	`); err != nil {
		return fmt.Errorf("ensure schema_migrations: %w", err)
	}

	// find current max version
	var current int
	row := db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`)
	if err := row.Scan(&current); err != nil {
		return fmt.Errorf("read current schema version: %w", err)
	}

	// A ledger with versions but no lineage marker is a pre-reset database.
	// The only remaining migration is version 1, which would otherwise be
	// silently skipped (1 <= any old watermark) — exactly the misread
	// ADR-0074 exists to prevent. Refuse before touching anything.
	if current > 0 {
		if err := db.checkSchemaLineage(); err != nil {
			return err
		}
	}

	migs, err := loadMigrations()
	if err != nil {
		return err
	}

	// A ledger above every embedded migration is a newer build's data, not a
	// renumber: say so before verifyAppliedMigrations' ADR-0074 advice.
	if err := checkNotAheadOfBinary(migs, current); err != nil {
		return err
	}

	// ut-docs#8150 (ADR-0257 decision 1): a verified copy before anything
	// below can write — verifyAppliedMigrations may re-stamp or re-apply, and
	// every migration changes the file. No copy, no migration. Only the live
	// boot path (Options.PreMigrationSnapshot) takes one; a fresh install
	// (current == 0), a :memory: DB and an up-to-date DB take none.
	//
	// The provision subcommand and the service both open the DB without the
	// data-dir lock, so the copy AND the migration loop below run under an OS
	// lock on snapshots/.lock; once it is held, current is re-read and a peer
	// that already migrated leaves nothing to copy.
	if db.snapshot && db.path != "" && current > 0 && pendingTarget(migs, current, maxVersion) > current {
		release, err := acquireSnapshotLock(db.path)
		if err != nil {
			return snapshotFail(fmt.Errorf("wait for the snapshot lock: %w", err))
		}
		defer release()
		if err := db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&current); err != nil {
			return fmt.Errorf("read current schema version: %w", err)
		}
		if err := checkNotAheadOfBinary(migs, current); err != nil {
			return err
		}
		if to := pendingTarget(migs, current, maxVersion); to > current {
			if _, err := TakePreMigrationSnapshot(db.DB, db.path, current, to); err != nil {
				return err
			}
		}
	}

	if err := db.verifyAppliedMigrations(migs, current); err != nil {
		return err
	}

	var pending []migration
	for _, m := range migs {
		if m.Version > current && (maxVersion == 0 || m.Version <= maxVersion) {
			pending = append(pending, m)
		}
	}
	for i, m := range pending {
		db.reportProgress(i, len(pending))
		if err := db.applyMigration(m); err != nil {
			return err
		}
	}
	if len(pending) > 0 {
		db.reportProgress(len(pending), len(pending))
	}

	return nil
}

func (db *DB) reportProgress(done, total int) {
	if db.progress != nil {
		db.progress(done, total)
	}
}

// checkSchemaLineage returns ErrDatabasePredatesReset unless the
// schema_lineage marker row written by 001_init.sql is present.
func (db *DB) checkSchemaLineage() error {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_lineage'`).Scan(&n); err != nil {
		return fmt.Errorf("check schema lineage: %w", err)
	}
	if n == 0 {
		return ErrDatabasePredatesReset
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_lineage`).Scan(&n); err != nil {
		return fmt.Errorf("check schema lineage: %w", err)
	}
	if n == 0 {
		return ErrDatabasePredatesReset
	}
	return nil
}

// verifyAppliedMigrations compares every on-disk migration at or below the
// ledger watermark against what the ledger recorded when it was applied
// (ut-docs#1412 found a real device whose ledger had drifted from the file
// sequence; ADR-0074 Decision 3). A version the ledger says is applied must
// still be on disk under the same name with the same statements; a file
// renumbered under an already-applied version (so it never ran, and never
// will — the watermark skips it) has no ledger row at all. Either way boot
// fails loudly rather than silently skipping a step — unless the version is
// in idempotentRerunVersions, in which case the file is re-applied in place.
//
// This runs both directions (ut-docs#1425 review finding F2): the loop below
// catches a file present on disk with no ledger row (downward renumbering —
// a version slips below an existing watermark). The mirror case — a ledger
// row exists but no on-disk file has that version anymore, because a file
// was renumbered UPWARD out from under an applied version — is invisible to
// a files-first loop: the renumbered file's new version is simply above the
// watermark and gets silently applied as "new", while the orphaned ledger
// row is never inspected. loadedVersions + the second loop below closes that
// gap by walking the ledger itself for every row <= current.
func (db *DB) verifyAppliedMigrations(migs []migration, current int) error {
	verifyAppliedHook()
	loadedVersions := make(map[int]bool, len(migs))
	for _, m := range migs {
		loadedVersions[m.Version] = true
		if m.Version > current {
			continue
		}
		var name, checksum string
		err := db.QueryRow(`SELECT name, checksum FROM schema_migrations WHERE version = ?`, m.Version).Scan(&name, &checksum)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("migration %d (%s) is below the applied watermark %d but was never recorded as applied — a migration file was renumbered under an already-applied version; the till repairs this itself from its verified copy (ADR-0257), never by deleting data", m.Version, m.Name, current)
		}
		if err != nil {
			return fmt.Errorf("read ledger row for migration %d: %w", m.Version, err)
		}
		want := MigrationChecksum(m.SQL)
		if name == m.Name && checksum == want {
			continue
		}
		if reason, ok := acceptedPriorChecksums[m.Version][checksum]; ok && name == m.Name {
			logging.L().Warnf("migration %d: ledger checksum %s… is a released prior variant of %q — %s; re-stamping the ledger row to the current checksum %s… without re-running it (ADR-0100)", m.Version, checksumPrefix(checksum), m.Name, reason, checksumPrefix(want))
			if _, err := db.Exec(`UPDATE schema_migrations SET checksum = ? WHERE version = ?`, want, m.Version); err != nil {
				return fmt.Errorf("re-stamp ledger row for migration %d: %w", m.Version, err)
			}
			continue
		}
		if !idempotentRerunVersions[m.Version] {
			return fmt.Errorf("migration %d: recorded as %q (checksum %s) but on-disk file is %q (checksum %s) — a migration file was renamed or edited after being applied; the till repairs this itself from its verified copy (ADR-0257), never by deleting data", m.Version, name, checksum, m.Name, want)
		}
		logging.L().Warnf("migration %d: recorded as %q (checksum %s…) but on-disk file is %q (checksum %s…); version is allowlisted as idempotent, re-applying in place (ADR-0074)", m.Version, name, checksumPrefix(checksum), m.Name, checksumPrefix(want))
		if err := db.reapplyMigration(m); err != nil {
			return err
		}
	}

	rows, err := db.Query(`SELECT version, name FROM schema_migrations WHERE version <= ?`, current)
	if err != nil {
		return fmt.Errorf("read ledger versions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var version int
		var name string
		if err := rows.Scan(&version, &name); err != nil {
			return fmt.Errorf("scan ledger version: %w", err)
		}
		if !loadedVersions[version] {
			return fmt.Errorf("migration %d (%s) is recorded as applied but no on-disk file carries that version anymore — it was likely renumbered to a different version; the till repairs this itself from its verified copy (ADR-0257), never by deleting data", version, name)
		}
	}
	return rows.Err()
}

func (db *DB) applyMigration(m migration) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin migration %d: %w", m.Version, err)
	}
	defer tx.Rollback()

	if err := execMigrationStatements(tx, m); err != nil {
		return err
	}

	// ut-docs#2247: runs inside this same transaction so a failure rolls
	// back the backfill's own UPDATE along with the ledger insert below —
	// see verifyMigration028BackfillTx's doc comment for why post-commit
	// was the wrong place for this.
	if m.Version == backfillCodelessVariantSkusMigrationVersion {
		if err := postApplyMigration028Check(tx); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(`INSERT INTO schema_migrations (version, name, checksum) VALUES (?, ?, ?)`, m.Version, m.Name, MigrationChecksum(m.SQL)); err != nil {
		return fmt.Errorf("record migration %d: %w", m.Version, err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration %d: %w", m.Version, err)
	}

	return nil
}

// reapplyMigration re-runs an already-recorded, allowlisted migration's
// statements in place and refreshes its ledger name/checksum, all in one
// transaction.
func (db *DB) reapplyMigration(m migration) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin re-apply migration %d: %w", m.Version, err)
	}
	defer tx.Rollback()

	if err := execMigrationStatements(tx, m); err != nil {
		return err
	}

	// Same post-condition guard as applyMigration above, for the (currently
	// unused for 028 — it's not in idempotentRerunVersions) case where 028
	// is ever allowlisted for re-apply in place.
	if m.Version == backfillCodelessVariantSkusMigrationVersion {
		if err := postApplyMigration028Check(tx); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(`UPDATE schema_migrations SET name = ?, checksum = ? WHERE version = ?`, m.Name, MigrationChecksum(m.SQL), m.Version); err != nil {
		return fmt.Errorf("re-record migration %d: %w", m.Version, err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit re-apply migration %d: %w", m.Version, err)
	}

	return nil
}

// addColumnStmt recognises one `ALTER TABLE [schema.]<t> ADD [COLUMN] <c> …`
// statement. It is matched against a literal-masked statement (see
// splitStatements), so text inside a quoted string can never match.
var addColumnStmt = regexp.MustCompile("(?is)^\\s*ALTER\\s+TABLE\\s+(?:[\"`]?\\w+[\"`]?\\.)?[\"`]?(\\w+)[\"`]?\\s+ADD\\s+(?:COLUMN\\s+)?[\"`]?(\\w+)[\"`]?\\b")

// onSkippedAddColumn is a test seam: called for every ADD COLUMN the runner
// skips, so a test can assert a fresh install skips nothing.
var onSkippedAddColumn func(version int, table, column string)

// execMigrationStatements runs one migration statement by statement, all
// inside the migration's transaction, and makes ADD COLUMN idempotent
// (ut-docs#1412). SQLite has CREATE TABLE/INDEX IF NOT EXISTS but no ADD
// COLUMN IF NOT EXISTS, so an additive migration that re-runs against a
// database which already carries its column dies with "duplicate column
// name" — which is what happened when a till had run a pre-merge build
// whose migration was later renumbered (078 on v0.9.0: the Android shell
// showed a white screen). 077's header states the convention that every
// migration must be re-runnable; this supplies the missing half.
//
// Each ADD COLUMN is checked against pragma_table_info immediately before
// it would execute — never up front — so a migration that rebuilds a table
// (CREATE x_new … DROP TABLE x … RENAME TO x, as 030 does) and then adds a
// column sees the rebuilt table, not the old one (independent review,
// finding 3). Everything that is not an ADD COLUMN whose column already
// exists runs unchanged; an ADD COLUMN against a table that does not exist
// still fails loudly. Statement splitting and matching are both blind to
// the contents of single-quoted literals, and `--` comments are removed
// before splitting, so neither a semicolon nor DDL-shaped text inside a
// string can confuse the runner (review findings 1, 2, 4, 5).
func execMigrationStatements(tx *sql.Tx, m migration) error {
	for _, st := range splitStatements(stripLineComments(m.SQL)) {
		if sm := addColumnStmt.FindStringSubmatch(st.masked); sm != nil {
			table, column := sm[1], sm[2]
			var n int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&n); err != nil {
				return fmt.Errorf("inspect migration %d (%s): check column %s.%s: %w", m.Version, m.Name, table, column, err)
			}
			if n > 0 {
				logging.L().Warnf("migration %d (%s): column %s.%s already exists, skipping its ADD COLUMN (ut-docs#1412)", m.Version, m.Name, table, column)
				if onSkippedAddColumn != nil {
					onSkippedAddColumn(m.Version, table, column)
				}
				continue
			}
		}
		if _, err := tx.Exec(st.text); err != nil {
			return fmt.Errorf("exec migration %d (%s): %w", m.Version, m.Name, err)
		}
	}
	return nil
}

// statement is one SQL statement of a migration: text is what executes,
// masked is the same bytes with every character inside a single-quoted
// literal replaced by a space (same length, same offsets) for matching.
type statement struct {
	text, masked string
}

// splitStatements splits comment-free SQL on semicolons outside
// single-quoted literals (” inside a literal is two toggles and stays
// balanced). A final statement without a trailing semicolon is kept.
// Blank statements are dropped.
//
// CREATE TRIGGER … BEGIN … END; is the one construct whose body carries
// semicolons of its own: a semicolon inside such a block does not end the
// statement until the block's closing END has been seen (ut-docs#1368,
// migration 022 — the first migration to ship a trigger; migration 007's
// header records why none could before). triggerBlockOpen decides, on the
// masked text so literals can't confuse it.
func splitStatements(s string) []statement {
	var out []statement
	var text, masked strings.Builder
	inQuote := false
	flush := func() {
		if strings.TrimSpace(text.String()) != "" {
			out = append(out, statement{text: text.String(), masked: masked.String()})
		}
		text.Reset()
		masked.Reset()
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'':
			inQuote = !inQuote
			text.WriteByte(c)
			masked.WriteByte(c)
		case inQuote:
			text.WriteByte(c)
			masked.WriteByte(' ')
		case c == ';':
			text.WriteByte(c)
			masked.WriteByte(c)
			if !triggerBlockOpen(masked.String()) {
				flush()
			}
		default:
			text.WriteByte(c)
			masked.WriteByte(c)
		}
	}
	flush()
	return out
}

// createTriggerStmt matches the head of a CREATE [TEMP|TEMPORARY] TRIGGER
// statement in masked (literal-free) text.
var createTriggerStmt = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:TEMP(?:ORARY)?\s+)?TRIGGER\b`)

// sqlWord tokenises masked SQL into bare keywords/identifiers — enough to
// track BEGIN/CASE/END nesting; punctuation and literals never matter here.
var sqlWord = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)

// triggerBlockOpen reports whether masked (the statement accumulated so
// far, ending in the semicolon just read) is a CREATE TRIGGER whose
// BEGIN … END block has not closed yet. Nesting is tracked by keyword:
// BEGIN opens the block, CASE opens an expression that closes with its own
// END (so `SET n = CASE WHEN … END;` inside a body does not end the
// trigger), and the END that brings the depth back to zero closes the
// trigger. Before the body's BEGIN (the header's WHEN clause), a semicolon
// can't legally occur, so depth 0 there is treated as still-open only once
// BEGIN has been seen — a malformed trigger without BEGIN degrades to the
// old one-semicolon-per-statement split and fails loudly in SQLite as it
// always did.
func triggerBlockOpen(masked string) bool {
	if !createTriggerStmt.MatchString(masked) {
		return false
	}
	depth, begun := 0, false
	for _, w := range sqlWord.FindAllString(masked, -1) {
		switch strings.ToUpper(w) {
		case "BEGIN":
			if !begun {
				begun = true
				depth++
			}
		case "CASE":
			if begun {
				depth++
			}
		case "END":
			if begun {
				depth--
			}
		}
	}
	return begun && depth > 0
}

// stripLineComments removes `-- …` comments outside single-quoted strings.
// (No shipped migration carries `--` inside a literal today; the quote
// tracking is there so one safely can.)
func stripLineComments(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inQuote := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'':
			inQuote = !inQuote
			b.WriteByte(c)
		case !inQuote && c == '-' && i+1 < len(s) && s[i+1] == '-':
			for i < len(s) && s[i] != '\n' {
				i++
			}
			if i < len(s) {
				b.WriteByte('\n')
			}
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// checksumPrefix shortens a migration checksum for a log line: a
// full 64-hex checksum reads as a token to logging.Redact and would arrive
// as [REDACTED] on every sink (ut-docs#3145), while 12 hex characters still
// tell a released variant apart.
func checksumPrefix(sum string) string {
	if len(sum) > 12 {
		return sum[:12]
	}
	return sum
}
