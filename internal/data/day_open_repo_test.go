package data

import (
	"context"
	"testing"
	"time"
)

// ut-docs#8701: the Power panel says "today is not closed yet" only when
// there is something to close.
func TestHasSalesSinceLastClose(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	fmtT := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }

	open, err := dbx.repo.HasSalesSinceLastClose(ctx, now)
	if err != nil || open {
		t.Fatalf("empty till: want false, got %v err=%v", open, err)
	}

	mustExec(t, dbx.d, `INSERT INTO sales (id, receipt_no, status, sale_type, subtotal, total, created_at)
VALUES ('s1', 'R1', 'completed', 'sale', 100, 100, ?)`, fmtT(-3*time.Hour))
	if open, err = dbx.repo.HasSalesSinceLastClose(ctx, now); err != nil || !open {
		t.Fatalf("a sale and no close yet: want true, got %v err=%v", open, err)
	}

	// The day is closed after that sale.
	mustExec(t, dbx.d, `INSERT INTO report_archive (id, kind, period, content_json, created_at)
VALUES ('z1', 'eod', 'p1', '{}', ?)`, now.Add(-2*time.Hour).Format(archiveTimestampFmt))
	if open, err = dbx.repo.HasSalesSinceLastClose(ctx, now); err != nil || open {
		t.Fatalf("closed after the last sale: want false, got %v err=%v", open, err)
	}

	// A sale after the close opens the day again.
	mustExec(t, dbx.d, `INSERT INTO sales (id, receipt_no, status, sale_type, subtotal, total, created_at)
VALUES ('s2', 'R2', 'completed', 'sale', 100, 100, ?)`, fmtT(-time.Hour))
	if open, err = dbx.repo.HasSalesSinceLastClose(ctx, now); err != nil || !open {
		t.Fatalf("a sale after the close: want true, got %v err=%v", open, err)
	}
}
