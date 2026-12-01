package db

import (
	"path/filepath"
	"testing"
)

// ut-docs#7241 line d: migration 136 adds the per-version progress counter;
// a row written before it reads 0.
func TestMigration136AddsProgressCount(t *testing.T) {
	d := openMigratedTo(t, filepath.Join(t.TempDir(), "r.db"), 135)
	defer d.Close()
	if _, err := d.DB.Exec(`INSERT INTO plugin_handover (plugin_id, asked_version, attempts) VALUES ('p','1.0.0',2)`); err != nil {
		t.Fatal(err)
	}
	if err := d.migrateUpTo(136); err != nil {
		t.Fatalf("migrate 136: %v", err)
	}
	var n int
	if err := d.DB.QueryRow(`SELECT progress_count FROM plugin_handover WHERE plugin_id='p'`).Scan(&n); err != nil {
		t.Fatalf("progress_count column: %v", err)
	}
	if n != 0 {
		t.Fatalf("progress_count default = %d, want 0", n)
	}
}
