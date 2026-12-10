package db

import (
	"path/filepath"
	"testing"
)

// ut-docs#8080 slice 2 (ADR-0204): 148_test_mode_stamp.sql adds a nullable
// test_mode to sales, sales_archive and report_archive. Rows written before
// it must read NULL (no backfill: an UPDATE of sales fires the 094 triggers).
func TestMigration148_TestModeColumnsNullable(t *testing.T) {
	const ver = 148
	const pre = 146 // 147 is held by another open PR; the column must be absent at 146
	d := openMigratedTo(t, filepath.Join(t.TempDir(), "pre148.db"), pre)
	for _, tbl := range []string{"sales", "sales_archive", "report_archive"} {
		if n := columnCount(t, d, tbl, "test_mode"); n != 0 {
			t.Fatalf("%s already has test_mode before 148", tbl)
		}
	}
	if _, err := d.DB.Exec(`INSERT INTO sales (id, receipt_no, subtotal, total) VALUES ('s-old','R-old',1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`INSERT INTO report_archive (id, kind, period, content_json) VALUES ('r-old','eod','p-old','{}')`); err != nil {
		t.Fatal(err)
	}
	if err := d.migrateUpTo(ver); err != nil {
		t.Fatalf("migrateUpTo(%d): %v", ver, err)
	}
	for _, tbl := range []string{"sales", "sales_archive", "report_archive"} {
		if n := columnCount(t, d, tbl, "test_mode"); n != 1 {
			t.Fatalf("%s lacks test_mode after 148", tbl)
		}
	}
	for _, q := range []string{
		`SELECT test_mode IS NULL FROM sales WHERE id = 's-old'`,
		`SELECT test_mode IS NULL FROM report_archive WHERE id = 'r-old'`,
	} {
		var isNull int
		if err := d.DB.QueryRow(q).Scan(&isNull); err != nil || isNull != 1 {
			t.Fatalf("%s = %d, %v; want NULL (no backfill)", q, isNull, err)
		}
	}
	if _, err := d.DB.Exec(`INSERT INTO sales (id, receipt_no, subtotal, total, test_mode) VALUES ('s-bad','R-bad',1,1,2)`); err == nil {
		t.Error("sales.test_mode = 2 accepted; CHECK (0,1) missing")
	}
	if _, err := d.DB.Exec(`INSERT INTO report_archive (id, kind, period, content_json, test_mode) VALUES ('r-bad','eod','p-bad','{}',2)`); err == nil {
		t.Error("report_archive.test_mode = 2 accepted; CHECK (0,1) missing")
	}
}
