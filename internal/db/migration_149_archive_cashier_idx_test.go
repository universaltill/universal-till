package db

import (
	"path/filepath"
	"strings"
	"testing"
)

// ut-docs#7320: the archive is looked up by cashier_id (ManagedPayees, the
// bundle apply, the Worker filter); 001_init only indexed reset_batch_id.
func TestMigration149_ArchiveCashierIndex(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "till.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	rows, err := d.Query(`EXPLAIN QUERY PLAN SELECT 1 FROM worker_allocations_archive WHERE cashier_id = ?`, "x")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if !strings.Contains(strings.Join(plan, "|"), "idx_worker_allocations_archive_cashier") {
		t.Fatalf("archive cashier lookup does not use the index: %v", plan)
	}
}
