package db

import (
	"path/filepath"
	"testing"
)

// ut-docs#7846: one row per (original sale, attempt id).
func TestMigration142_RefundAttempts_UniquePerSaleAndAttempt(t *testing.T) {
	d := openMigratedTo(t, filepath.Join(t.TempDir(), "r.db"), 142)
	defer d.Close()
	ins := `INSERT INTO refund_attempts (original_sale_id, refund_attempt_id, return_sale_id) VALUES (?,?,?)`
	if _, err := d.DB.Exec(ins, "s1", "a1", "r1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(ins, "s1", "a1", "r2"); err == nil {
		t.Fatal("a second row for the same (sale, attempt) must be refused")
	}
	if _, err := d.DB.Exec(ins, "s2", "a1", "r3"); err != nil {
		t.Fatalf("same attempt id on another sale: %v", err)
	}
}
