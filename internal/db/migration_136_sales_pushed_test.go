package db

import (
	"path/filepath"
	"testing"
)

// ut-docs#7596: migration 136 backfills sales_pushed from the stored
// sync.push_cursor. See the SQL header for the rule.
func migration136Seed(t *testing.T, cursor string, sales [][3]string) map[string]bool {
	t.Helper()
	d := openMigratedTo(t, filepath.Join(t.TempDir(), "r.db"), 135)
	defer d.Close()
	if cursor != "" {
		if _, err := d.DB.Exec(`INSERT INTO settings (key, value) VALUES ('sync.push_cursor', ?)`, cursor); err != nil {
			t.Fatal(err)
		}
	}
	// sales = {id, created_at, till_id}, inserted in the order given (rowid order).
	for _, s := range sales {
		if _, err := d.DB.Exec(`INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at, till_id)
VALUES (?, ?, 'completed', 'sale', 'GBP', 100, 0, 20, 120, ?, ?)`, s[0], "R-"+s[0], s[1], s[2]); err != nil {
			t.Fatalf("seed %s: %v", s[0], err)
		}
	}
	if err := d.migrateUpTo(136); err != nil {
		t.Fatalf("migrate 136: %v", err)
	}
	got := map[string]bool{}
	rows, err := d.DB.Query(`SELECT sale_id FROM sales_pushed`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		got[id] = true
	}
	return got
}

func checkMarked(t *testing.T, got map[string]bool, want ...string) {
	t.Helper()
	w := map[string]bool{}
	for _, id := range want {
		w[id] = true
	}
	if len(got) != len(w) {
		t.Fatalf("marked = %v, want %v", got, w)
	}
	for id := range w {
		if !got[id] {
			t.Fatalf("marked = %v, want %v", got, w)
		}
	}
}

func TestMigration136CursorWithID(t *testing.T) {
	got := migration136Seed(t, "2026-01-02T10:00:00Z|m", [][3]string{
		{"a-before", "2026-01-02T09:00:00Z", ""},
		{"b-same-le", "2026-01-02T10:00:00Z", ""},
		{"m", "2026-01-02T10:00:00Z", ""},
		{"z-same-gt", "2026-01-02T10:00:00Z", ""},
		{"c-after", "2026-01-02T11:00:00Z", ""},
	})
	checkMarked(t, got, "a-before", "b-same-le", "m")
}

// A sale inserted after the cursor sale but stamped earlier is exactly the
// one a clock step-back stranded: left unmarked, so the next push sends it.
func TestMigration136StrandedAfterCursorSaleStaysUnmarked(t *testing.T) {
	got := migration136Seed(t, "2026-01-02T10:00:00Z|m", [][3]string{
		{"old", "2026-01-02T09:00:00Z", ""},
		{"m", "2026-01-02T10:00:00Z", ""},
		{"stranded", "2026-01-02T09:30:00Z", ""},
	})
	checkMarked(t, got, "old", "m")
}

func TestMigration136BareCursorLeavesSecondUnmarked(t *testing.T) {
	got := migration136Seed(t, "2026-01-02T10:00:00Z", [][3]string{
		{"before", "2026-01-02T09:59:59Z", ""},
		{"at", "2026-01-02T10:00:00Z", ""},
		{"after", "2026-01-02T10:00:01Z", ""},
	})
	checkMarked(t, got, "before")
}

func TestMigration136NoCursorMarksNothing(t *testing.T) {
	got := migration136Seed(t, "", [][3]string{{"a", "2026-01-02T09:00:00Z", ""}})
	checkMarked(t, got)
}

func TestMigration136JournaledInSalesNeverMarked(t *testing.T) {
	got := migration136Seed(t, "2026-01-02T10:00:00Z|m", [][3]string{
		{"own", "2026-01-02T09:00:00Z", ""},
		{"foreign", "2026-01-02T09:00:00Z", "till-x"},
		{"m", "2026-01-02T10:00:00Z", ""},
	})
	checkMarked(t, got, "own", "m")
}
