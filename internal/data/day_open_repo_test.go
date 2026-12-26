package data

import (
	"context"
	"testing"
	"time"
)

// ut-docs#8701: the Power panel says "today is not closed yet" only when
// there is something to close.
func TestHasSalesSince(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	check := func(from time.Time, want bool, what string) {
		t.Helper()
		if got, err := dbx.repo.HasSalesSince(ctx, from, now); err != nil || got != want {
			t.Fatalf("%s: got %v err=%v, want %v", what, got, err, want)
		}
	}
	check(time.Time{}, false, "empty till")
	mustExec(t, dbx.d, `INSERT INTO sales (id, receipt_no, status, sale_type, subtotal, total, created_at)
VALUES ('s1', 'R1', 'completed', 'sale', 100, 100, ?)`, now.Add(-3*time.Hour).Format(time.RFC3339))
	check(time.Time{}, true, "a sale, never closed")
	check(now.Add(-2*time.Hour), false, "closed after the last sale")
	check(now.Add(-4*time.Hour), true, "a sale after the close")
}
