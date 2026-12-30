package db

import (
	"path/filepath"
	"testing"
)

// builtinCountryQAMigrationVersion is 185_builtin_country_qa.sql
// (ut-docs#8894, ADR-0100). Migration files are never renumbered once
// merged; TestMigration185_IsOnDisk pins this constant to that filename.
const builtinCountryQAMigrationVersion = 185

type qaCountryRow struct {
	nameKey, currency, symbol, locale, updatedAt string
	taxRateBP, archiveMinDays                    int64
	inclusive, builtin                           int
}

func readQACountryRow(t *testing.T, d *DB) (qaCountryRow, int) {
	t.Helper()
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM country_settings WHERE code = 'QA'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		return qaCountryRow{}, n
	}
	var r qaCountryRow
	if err := d.QueryRow(`SELECT name_key, currency, currency_symbol, default_locale, updated_at,
	        tax_rate_bp, archive_min_days, tax_inclusive, is_builtin
	   FROM country_settings WHERE code = 'QA'`).Scan(
		&r.nameKey, &r.currency, &r.symbol, &r.locale, &r.updatedAt,
		&r.taxRateBP, &r.archiveMinDays, &r.inclusive, &r.builtin); err != nil {
		t.Fatal(err)
	}
	return r, n
}

func replayMigration185(t *testing.T, d *DB) {
	t.Helper()
	m := loadMigrationVersion(t, builtinCountryQAMigrationVersion)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := execMigrationStatements(tx, m); err != nil {
		tx.Rollback()
		t.Fatalf("replay of 185 must not fail: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// TestMigration185_FreshOpenSeedsQA: a fresh database carries exactly one QA
// row with the shipped defaults, stamped with the seed's epoch updated_at so
// it never outranks an operator's own edit in admin sync.
func TestMigration185_FreshOpenSeedsQA(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "m185.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	got, n := readQACountryRow(t, d)
	if n != 1 {
		t.Fatalf("QA rows after fresh Open = %d, want 1", n)
	}
	want := qaCountryRow{
		nameKey: "country.iso.qa", currency: "QAR", symbol: "", locale: "ar-QA",
		updatedAt: "1970-01-01T00:00:00Z", taxRateBP: 0, archiveMinDays: 3650,
		inclusive: 1, builtin: 1,
	}
	if got != want {
		t.Fatalf("QA row = %+v, want %+v", got, want)
	}
}

// TestMigration185_PromotesOperatorCreatedQA: a till whose operator already
// created a custom QA country before this release keeps every value they
// chose. The row only becomes builtin (what CountrySettingsRepo.Upsert would
// do on its next save anyway) and a blank name_key gains the locale key.
func TestMigration185_PromotesOperatorCreatedQA(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "m185-custom.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	if _, err := d.Exec(`DELETE FROM country_settings WHERE code = 'QA'`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO country_settings
	    (code, name_key, currency, currency_symbol, tax_rate_bp, tax_inclusive, archive_min_days, is_builtin, updated_at, default_locale)
	    VALUES ('QA', '', 'USD', '$', 500, 0, 4000, 0, '2026-09-01T10:00:00Z', 'en-GB')`); err != nil {
		t.Fatal(err)
	}

	replayMigration185(t, d)

	got, n := readQACountryRow(t, d)
	if n != 1 {
		t.Fatalf("QA rows after replay = %d, want 1", n)
	}
	want := qaCountryRow{
		nameKey: "country.iso.qa", currency: "USD", symbol: "$", locale: "en-GB",
		updatedAt: "2026-09-01T10:00:00Z", taxRateBP: 500, archiveMinDays: 4000,
		inclusive: 0, builtin: 1,
	}
	if got != want {
		t.Fatalf("operator QA row after 185 = %+v, want %+v (operator values kept, only promoted to builtin)", got, want)
	}
}

// TestMigration185_KeepsOperatorNameKey: a custom QA row that already names
// itself keeps that name.
func TestMigration185_KeepsOperatorNameKey(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "m185-name.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	if _, err := d.Exec(`UPDATE country_settings SET name_key = 'custom.qa', is_builtin = 0 WHERE code = 'QA'`); err != nil {
		t.Fatal(err)
	}
	replayMigration185(t, d)

	got, _ := readQACountryRow(t, d)
	if got.nameKey != "custom.qa" || got.builtin != 1 {
		t.Fatalf("QA row = %+v, want name_key custom.qa kept and builtin=1", got)
	}
}

// TestMigration185_ReplayIsNoOp replays 185 against a database that already
// has the row; nothing may change and nothing may fail.
func TestMigration185_ReplayIsNoOp(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "m185-idem.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	before, _ := readQACountryRow(t, d)
	for i := 0; i < 2; i++ {
		replayMigration185(t, d)
	}
	after, n := readQACountryRow(t, d)
	if n != 1 || after != before {
		t.Fatalf("after replays QA rows = %d, row = %+v, want 1 row unchanged from %+v", n, after, before)
	}
}

// TestMigration185_IsOnDisk guards the number this file's sibling tests
// hardcode.
func TestMigration185_IsOnDisk(t *testing.T) {
	m := loadMigrationVersion(t, builtinCountryQAMigrationVersion)
	if m.Name != "185_builtin_country_qa.sql" {
		t.Fatalf("migration %d on disk is %q, want 185_builtin_country_qa.sql", builtinCountryQAMigrationVersion, m.Name)
	}
}
