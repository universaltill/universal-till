package data_test

import (
	"context"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8080 slice 2: sales.test_mode (migration 148) must round-trip through
// sales_archive. ResetTransactionHistory copies an EXPLICIT column list, so a
// missed column silently comes back NULL. NULL, 0 and 1 are all seeded.
func TestResetThenRestoreRoundTrip_TestMode(t *testing.T) {
	d, x, _ := resetTestDB(t, "restore_test_mode.db")
	seedFullSale(t, x) // s1 (R1), s2 (R2 return)
	x(`INSERT INTO sales (id, receipt_no, subtotal, total) VALUES ('s3','R3',1,1)`)
	x(`UPDATE sales SET test_mode = 0 WHERE id = 's1'`)
	x(`UPDATE sales SET test_mode = 1 WHERE id = 's2'`)

	repo := data.NewPOSRepo(d.DB)
	ctx := context.Background()
	_, batchID, err := repo.ResetTransactionHistory(ctx, "", "")
	if err != nil {
		t.Fatalf("reset: %v", err)
	}
	want := map[string]string{"s1": "0", "s2": "1", "s3": "NULL"}
	read := func(q string, args ...any) map[string]string {
		t.Helper()
		rows, err := d.DB.Query(q, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := map[string]string{}
		for rows.Next() {
			var id string
			var v *int64
			if err := rows.Scan(&id, &v); err != nil {
				t.Fatal(err)
			}
			got[id] = "NULL"
			if v != nil {
				got[id] = map[int64]string{0: "0", 1: "1"}[*v]
			}
		}
		return got
	}
	check := func(what string, got map[string]string) {
		t.Helper()
		for id, w := range want {
			if got[id] != w {
				t.Errorf("%s %s test_mode = %q, want %q", what, id, got[id], w)
			}
		}
	}
	check("archived", read(`SELECT id, test_mode FROM sales_archive WHERE reset_batch_id = ?`, batchID))
	if _, err := repo.RestoreResetBatch(ctx, batchID, "", ""); err != nil {
		t.Fatalf("restore: %v", err)
	}
	check("restored", read(`SELECT id, test_mode FROM sales`))
}
