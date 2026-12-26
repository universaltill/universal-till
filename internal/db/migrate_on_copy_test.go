package db

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ut-docs#8152 / #8153 (ADR-0257): the live database is never changed by
// unverified code. Migrations run on a copy, the copy is verified, and only
// then swapped in; if the copy cannot be verified the till repairs by
// re-importing into a fresh database, sales and tax rows unchanged.

func stubMigrateHook(t *testing.T) {
	t.Helper()
	h := migrateStageHook
	t.Cleanup(func() { migrateStageHook = h })
}

func sumOf(t *testing.T, path, query string) int64 {
	t.Helper()
	d, err := OpenReadOnly(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var n sql.NullInt64
	if err := d.QueryRow(query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n.Int64
}

func quarantined(t *testing.T, dbPath string) []string {
	t.Helper()
	ents, err := os.ReadDir(QuarantineDir(dbPath))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func seedSalesWithTax(t *testing.T, path string) {
	t.Helper()
	d := openRawLive(t, path)
	for _, s := range []string{
		`INSERT INTO sales (id, receipt_no, subtotal, tax_total, total, created_at) VALUES ('s3','R3',1000,200,1200,'2026-12-01T10:00:00Z'),('s4','R4',500,100,600,'2026-12-02T10:00:00Z')`,
		`INSERT INTO sale_lines (id, sale_id, line_no, item_id, name_snapshot, quantity, unit_price, tax_rate_bp, tax_amount, total_before_tax, total_after_tax) VALUES ('l1','s3',1,'i1','Tea',2,500,2000,200,1000,1200)`,
	} {
		if _, err := d.DB.Exec(s); err != nil {
			t.Fatalf("seed %.50s: %v", s, err)
		}
	}
}

func TestMigrateOnCopy_PendingMigrationsRunOnACopyAndSwapIn(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	path := newDBAtVersion(t, embeddedAtOrBelow(t, top-1))
	wantTotal := sumOf(t, path, `SELECT SUM(total) FROM sales`)
	d, err := openSnap(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	d.Close()
	if got := ledgerMax(t, path); got != top {
		t.Fatalf("live ledger = %d, want %d", got, top)
	}
	if got := sumOf(t, path, `SELECT SUM(total) FROM sales`); got != wantTotal {
		t.Fatalf("sales total = %d, want %d", got, wantTotal)
	}
	q := quarantined(t, path)
	if len(q) == 0 {
		t.Fatal("the pre-migration live file was not kept in quarantine")
	}
	var old string
	for _, n := range q {
		if strings.HasSuffix(n, ".db") {
			old = filepath.Join(QuarantineDir(path), n)
		}
	}
	if old == "" || ledgerMax(t, old) != embeddedAtOrBelow(t, top-1) {
		t.Fatalf("quarantined file %q is not the pre-migration state", old)
	}
}

// A candidate that fails verification never reaches the live file: the repair
// (re-import into a fresh database) runs, and the live data is intact.
func TestMigrateOnCopy_FailedVerificationFallsBackToRepair(t *testing.T) {
	stubSeams(t)
	stubMigrateHook(t)
	top := latestEmbeddedVersion(t)
	path := newDBAtVersion(t, embeddedAtOrBelow(t, top-1))
	seedSalesWithTax(t, path)
	migrateStageHook = func(stage, _ string) error {
		if stage == "candidate_migrated" {
			return errors.New("injected: candidate does not verify")
		}
		return nil
	}
	d, err := openSnap(path)
	if err != nil {
		t.Fatalf("Open after a failed candidate must repair, got: %v", err)
	}
	d.Close()
	if got := ledgerMax(t, path); got != top {
		t.Fatalf("ledger = %d, want %d", got, top)
	}
	if n := sumOf(t, path, `SELECT COUNT(*) FROM sales`); n != 4 {
		t.Fatalf("sales = %d, want 4", n)
	}
	if got := sumOf(t, path, `SELECT SUM(total) FROM sales`); got != 100+200+1200+600 {
		t.Fatalf("sales total = %d", got)
	}
	if got := sumOf(t, path, `SELECT SUM(tax_amount) FROM sale_lines`); got != 200 {
		t.Fatalf("tax = %d", got)
	}
}

// If the repair cannot be verified either, nothing changes: the live file is
// byte-identical and the boot returns an error (recovery page), never a
// half-migrated or emptied database.
func TestMigrateOnCopy_BothFailLeavesTheLiveFileUntouched(t *testing.T) {
	stubSeams(t)
	stubMigrateHook(t)
	top := latestEmbeddedVersion(t)
	path := newDBAtVersion(t, embeddedAtOrBelow(t, top-1))
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	migrateStageHook = func(stage, _ string) error {
		if stage == "candidate_migrated" || stage == "repair_copied" {
			return errors.New("injected: " + stage)
		}
		return nil
	}
	if d, err := openSnap(path); err == nil {
		d.Close()
		t.Fatal("Open must fail when neither the candidate nor the repair verifies")
	}
	if got := ledgerMax(t, path); got != embeddedAtOrBelow(t, top-1) {
		t.Fatalf("live ledger = %d, want it untouched at %d", got, embeddedAtOrBelow(t, top-1))
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(before) {
		t.Fatal("the live database file changed")
	}
	if n := sumOf(t, path, `SELECT COUNT(*) FROM sales`); n != 2 {
		t.Fatalf("sales = %d", n)
	}
}

// The DevKit case (ut-docs#8149): a build recorded migration 149 under another
// name and checksum than main's. It must boot after the repair, data intact.
func TestMigrateOnCopy_DevKitLedgerDriftBootsAfterRepairWithDataIntact(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	if top < 149 {
		t.Skip("migration 149 not embedded")
	}
	path := newDBAtVersion(t, top)
	seedSalesWithTax(t, path)
	d := openRawLive(t, path)
	if _, err := d.DB.Exec(`UPDATE schema_migrations SET name='149_setting_change_log.sql', checksum='0123456789abcdef' WHERE version=149`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	d.Close()

	// today's runner refuses it
	if plain, err := Open(path); err == nil {
		plain.Close()
		t.Fatal("precondition: the plain runner must refuse a ledger drift")
	} else if strings.Contains(strings.ToLower(err.Error()), "delete the data") {
		t.Fatalf("error advises deleting data: %v", err)
	}

	r, err := openSnap(path)
	if err != nil {
		t.Fatalf("the till must repair itself and boot: %v", err)
	}
	var name string
	if err := r.QueryRow(`SELECT name FROM schema_migrations WHERE version=149`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	r.Close()
	if name != "149_worker_allocations_archive_cashier_idx.sql" {
		t.Fatalf("ledger 149 = %q, want main's file", name)
	}
	if n := sumOf(t, path, `SELECT COUNT(*) FROM sales`); n != 4 {
		t.Fatalf("sales = %d, want 4", n)
	}
	if got := sumOf(t, path, `SELECT SUM(total) FROM sales`); got != 100+200+1200+600 {
		t.Fatalf("sales total = %d", got)
	}
	if n := sumOf(t, path, `SELECT COUNT(*) FROM sale_lines`); n != 1 {
		t.Fatalf("sale_lines = %d", n)
	}
	if n := sumOf(t, path, `SELECT COUNT(*) FROM items WHERE id='i1'`); n != 1 {
		t.Fatal("item lost")
	}
	if len(quarantined(t, path)) == 0 {
		t.Fatal("the old file was not kept in quarantine")
	}
	// and the next boot is the quiet path: nothing to do, no new quarantine
	n := len(quarantined(t, path))
	again, err := openSnap(path)
	if err != nil {
		t.Fatal(err)
	}
	again.Close()
	if len(quarantined(t, path)) != n {
		t.Fatal("a healthy boot must not swap again")
	}
}

// A crash between the two renames of the swap is finished or undone at the
// next boot; the live path never stays empty.
func TestMigrateOnCopy_InterruptedSwapIsRecoveredAtNextBoot(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	path := newDBAtVersion(t, top)
	qdir := QuarantineDir(path)
	if err := os.MkdirAll(qdir, 0o755); err != nil {
		t.Fatal(err)
	}
	qpath := filepath.Join(qdir, "pre-migrate-test.db")
	if err := os.Rename(path, qpath); err != nil { // crash after the first rename
		t.Fatal(err)
	}
	if err := writeSwapJournal(path, swapJournal{Candidate: filepath.Join(qdir, "missing.db"), Quarantine: qpath}); err != nil {
		t.Fatal(err)
	}
	d, err := openSnap(path)
	if err != nil {
		t.Fatalf("Open after an interrupted swap: %v", err)
	}
	d.Close()
	if n := sumOf(t, path, `SELECT COUNT(*) FROM sales`); n != 2 {
		t.Fatalf("sales = %d, want the quarantined file restored", n)
	}
}

// Review 2026-12-13: between the two renames the live path is empty, and any
// opener that does not run the swap recovery (openRaw creates a missing file)
// leaves a fresh database there. The journal state, not "a file exists", must
// decide: with the verified file and the quarantined file both present the
// swap is half done, and the verified file takes its place. The stray file is
// kept aside, never deleted.
func TestMigrateOnCopy_InterruptedSwapWinsOverAStrayFreshFile(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	path := newDBAtVersion(t, top)
	qdir := QuarantineDir(path)
	if err := os.MkdirAll(qdir, 0o755); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(filepath.Dir(path), repairDirName)
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	cand := filepath.Join(work, "candidate-test.db")
	if err := copyFile(path, cand); err != nil {
		t.Fatal(err)
	}
	qpath := filepath.Join(qdir, "pre-migrate-test.db")
	if err := os.Rename(path, qpath); err != nil { // crash after the first rename
		t.Fatal(err)
	}
	if err := writeSwapJournal(path, swapJournal{Candidate: cand, Quarantine: qpath}); err != nil {
		t.Fatal(err)
	}
	// something opened the empty path before the till's own boot
	stray, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	stray.Close()
	if n := sumOf(t, path, `SELECT COUNT(*) FROM sales`); n != 0 {
		t.Fatalf("precondition: the stray file is a fresh database, sales = %d", n)
	}

	d, err := openSnap(path)
	if err != nil {
		t.Fatalf("Open after an interrupted swap: %v", err)
	}
	d.Close()
	if n := sumOf(t, path, `SELECT COUNT(*) FROM sales`); n != 2 {
		t.Fatalf("sales = %d, want the verified file with the shop's 2 sales, not the stray fresh one", n)
	}
	kept := false
	for _, n := range quarantined(t, path) {
		if strings.HasPrefix(n, "stray-") {
			kept = true
		}
	}
	if !kept {
		t.Fatal("the stray file must be kept aside in quarantine, not deleted")
	}
	if _, err := os.Stat(path + swapJournalSuffix); !os.IsNotExist(err) {
		t.Fatal("the journal must be gone after the recovery")
	}
}

// Review 2026-12-13 (ADR-0257 decision 2): a repair never drops a column of a
// sales or tax table. If the old file holds a column this build's table has no
// place for, the repair stops and the live file stays as it was.
func TestMigrateOnCopy_RepairStopsWhenASalesColumnWouldBeDropped(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	if top < 149 {
		t.Skip("migration 149 not embedded")
	}
	path := newDBAtVersion(t, top)
	d := openRawLive(t, path)
	for _, s := range []string{
		`ALTER TABLE sales ADD COLUMN field_build_note TEXT`,
		`UPDATE sales SET field_build_note = 'evidence'`,
		`UPDATE schema_migrations SET name='149_other_build.sql', checksum='0123456789abcdef' WHERE version=149`,
		`PRAGMA wal_checkpoint(TRUNCATE)`,
	} {
		if _, err := d.DB.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	d.Close()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := openSnap(path); err == nil {
		r.Close()
		t.Fatal("the repair dropped a sales column without stopping")
	} else if !strings.Contains(err.Error(), "field_build_note") {
		t.Fatalf("error does not name the column: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("the live file changed although the repair stopped")
	}
	if n := sumOf(t, path, `SELECT COUNT(*) FROM sales WHERE field_build_note = 'evidence'`); n != 2 {
		t.Fatalf("sales with the column = %d, want 2", n)
	}
}

// Tester report 2026-12-13 (A): a silent repair must not look like a restored
// backup. The repair carries every sale, the number series and the till's
// identity rows over unchanged, so no receipt or Z number jump is owed: no
// number-jump marker is left, the counters stand where they stood, and the
// install id and host tag the restore check compares are the same rows. (A
// genuine restore of an old backup still jumps: backup.go and enroll own that,
// untouched here.)
func TestMigrateOnCopy_RepairOwesNoNumberJumpAndKeepsTheCounters(t *testing.T) {
	stubSeams(t)
	top := latestEmbeddedVersion(t)
	if top < 149 {
		t.Skip("migration 149 not embedded")
	}
	path := newDBAtVersion(t, top)
	d := openRawLive(t, path)
	for _, s := range []string{
		`INSERT OR REPLACE INTO number_series (kind, series, last, period) VALUES ('receipt', '', 41, ''), ('z', '', 7, '')`,
		`INSERT OR REPLACE INTO settings (key, value) VALUES ('till_identity.install_id', 'install-abc'), ('till_identity.host_tag', 'host-xyz')`,
		`UPDATE schema_migrations SET checksum='0123456789abcdef' WHERE version=149`,
		`PRAGMA wal_checkpoint(TRUNCATE)`,
	} {
		if _, err := d.DB.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	d.Close()
	r, err := openSnap(path)
	if err != nil {
		t.Fatalf("the till must repair itself and boot: %v", err)
	}
	r.Close()
	if len(quarantined(t, path)) == 0 {
		t.Fatal("precondition: the repair must have run")
	}
	if NumberJumpPending(path) {
		t.Fatal("the repair left a number-jump marker: the next receipt would skip ahead as after a restored backup")
	}
	if n := sumOf(t, path, `SELECT last FROM number_series WHERE kind='receipt' AND series=''`); n != 41 {
		t.Fatalf("receipt counter = %d, want 41 (contiguous)", n)
	}
	if n := sumOf(t, path, `SELECT last FROM number_series WHERE kind='z' AND series=''`); n != 7 {
		t.Fatalf("Z counter = %d, want 7", n)
	}
	if n := sumOf(t, path, `SELECT COUNT(*) FROM settings WHERE (key='till_identity.install_id' AND value='install-abc') OR (key='till_identity.host_tag' AND value='host-xyz')`); n != 2 {
		t.Fatalf("identity rows kept = %d, want 2 (a changed install id reads as a restore and jumps the numbers)", n)
	}
}

// Tester report 2026-12-13 (B): when only the content differs the message
// names both checksums, not the same file name twice.
func TestLedgerProblem_SameNameOtherContentNamesBothChecksums(t *testing.T) {
	top := latestEmbeddedVersion(t)
	if top < 149 {
		t.Skip("migration 149 not embedded")
	}
	path := newDBAtVersion(t, top)
	d := openRawLive(t, path)
	if _, err := d.DB.Exec(`UPDATE schema_migrations SET checksum='0123456789abcdef0123' WHERE version=149`); err != nil {
		t.Fatal(err)
	}
	migs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	perr := ledgerProblem(d.DB, migs, top)
	if perr == nil {
		t.Fatal("no problem reported")
	}
	if !strings.Contains(perr.Error(), "recorded with checksum 0123456789ab,") || strings.Contains(perr.Error(), "is recorded as") {
		t.Fatalf("message = %q, want both checksum prefixes", perr)
	}
}

// The host of a start shows how far the update is (ut-docs#8855): the
// migrations of the copy are reported, an up-to-date database reports none.
func TestMigrateOnCopy_ReportsProgress(t *testing.T) {
	path := filepath.Join(t.TempDir(), "till.db")
	raw, err := openRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	migs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	last := migs[len(migs)-1].Version
	if err := raw.migrateUpTo(migs[len(migs)-3].Version); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	open := func() (got []string) {
		d, err := OpenWithOptions(path, Options{PreMigrationSnapshot: true, Progress: func(done, total int) {
			got = append(got, fmt.Sprintf("%d/%d", done, total))
		}})
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		if v, err := readCurrentVersion(d.DB); err != nil || v != last {
			t.Fatalf("version = %d (%v), want %d", v, err, last)
		}
		return got
	}
	if got := strings.Join(open(), " "); got != "0/2 1/2 2/2" {
		t.Fatalf("progress = %q, want 0/2 1/2 2/2", got)
	}
	if got := open(); len(got) != 0 {
		t.Fatalf("an up-to-date database reported %v", got)
	}
}
