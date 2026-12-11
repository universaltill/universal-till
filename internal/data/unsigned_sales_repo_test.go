package data

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// seedUnsigned inserts a completed sale with the unsigned_fiscal_signing marker
// the declare path writes (outcome + reason).
func seedUnsigned(t *testing.T, dbx *posTestDB, id, receipt, at string, total int64, outcome, reason string) {
	t.Helper()
	seedLifecycleSale(t, dbx, id, receipt, "sale", "completed", at, total, 0)
	if err := dbx.repo.InsertAudit(context.Background(), nil, "", "sale", id, "unsigned_fiscal_signing",
		map[string]any{"reason": reason, "outcome": outcome, "known_offline": false, "failed_at": at}, at, ""); err != nil {
		t.Fatal(err)
	}
}

func TestListUnsignedSales_RowsAndOnlyUnsignedOnes(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	seedUnsigned(t, dbx, "u1", "R-1", "2026-06-15T09:00:00Z", 1250, "backend", "signer did not answer")
	seedLifecycleSale(t, dbx, "ok", "R-2", "sale", "completed", "2026-06-15T10:00:00Z", 500, 0)
	seedUnsigned(t, dbx, "u3", "R-3", "2026-06-16T09:00:00Z", 99, "offline", "known offline")
	// A signer's own refusal is a different action and is not listed.
	seedLifecycleSale(t, dbx, "cant", "R-4", "sale", "completed", "2026-06-15T11:00:00Z", 10, 0)
	_ = dbx.repo.InsertAudit(ctx, nil, "", "sale", "cant", "unsigned_fiscal_cannot_sign", map[string]any{}, "2026-06-15T11:00:00Z", "")

	got, err := dbx.repo.ListUnsignedSales(ctx, UnsignedSalesFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 unsigned sales, got %+v", got)
	}
	a := got[0]
	if a.SaleID != "u1" || a.ReceiptNo != "R-1" || a.SoldAt != "2026-06-15T09:00:00Z" || a.Total.Minor() != 1250 ||
		a.Currency != "GBP" || a.ReasonCode != "backend" || a.Reason != "signer did not answer" ||
		a.OutageID != "" || a.ExportedAt != "" || a.SentAt != "" {
		t.Fatalf("row 0 = %+v", a)
	}
	if got[1].SaleID != "u3" || got[1].ReasonCode != "offline" {
		t.Fatalf("row 1 = %+v", got[1])
	}
	// Date filter: the whole final day is in.
	day, _ := dbx.repo.ListUnsignedSales(ctx, UnsignedSalesFilter{From: "2026-06-16", To: "2026-06-16"})
	if len(day) != 1 || day[0].SaleID != "u3" {
		t.Fatalf("date filter = %+v", day)
	}
	if n, _ := dbx.repo.CountUnsignedSales(ctx, "", ""); n != 2 {
		t.Fatalf("count = %d, want 2", n)
	}
}

func TestListUnsignedSales_PageIsBoundedAndCursorWalksEverything(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	const n = 12
	for i := 0; i < n; i++ {
		seedUnsigned(t, dbx, fmt.Sprintf("u%02d", i), fmt.Sprintf("R-%02d", i), fmt.Sprintf("2026-06-15T09:%02d:00Z", i), 100, "backend", "x")
	}
	var seen []string
	var at, id string
	for pages := 0; pages < 10; pages++ {
		rows, err := dbx.repo.ListUnsignedSales(ctx, UnsignedSalesFilter{Limit: 5, AfterSoldAt: at, AfterSaleID: id})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) > 5 {
			t.Fatalf("page of %d rows exceeds the limit 5", len(rows))
		}
		if len(rows) == 0 {
			break
		}
		for _, r := range rows {
			seen = append(seen, r.SaleID)
		}
		at, id = rows[len(rows)-1].SoldAt, rows[len(rows)-1].SaleID
	}
	if len(seen) != n || seen[0] != "u00" || seen[n-1] != "u11" {
		t.Fatalf("cursor walk saw %v", seen)
	}
	// A limit beyond the hard bound is clamped, never unbounded.
	if got := clampUnsignedLimit(1 << 20); got != UnsignedSalesMaxPage {
		t.Fatalf("clamp = %d, want %d", got, UnsignedSalesMaxPage)
	}
}

func TestSigningOutageLog_OpenCloseAndCount(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	start := time.Date(2026, 6, 15, 9, 0, 0, 0, time.UTC)
	id, opened, err := dbx.repo.OpenSigningOutage(ctx, "breaker", start)
	if err != nil || !opened || id == "" {
		t.Fatalf("open: id=%q opened=%v err=%v", id, opened, err)
	}
	// A second open while one lasts writes nothing.
	if _, again, _ := dbx.repo.OpenSigningOutage(ctx, "switch", start.Add(time.Minute)); again {
		t.Fatal("a second outage opened while one was open")
	}
	seedUnsigned(t, dbx, "a", "R-a", "2026-06-15T09:10:00Z", 100, "backend", "x")
	seedUnsigned(t, dbx, "b", "R-b", "2026-06-15T09:20:00Z", 100, "offline", "x")

	open, _ := dbx.repo.ListSigningOutages(ctx, 10)
	if len(open) != 1 || open[0].EndedAt != "" || open[0].UnsignedCount != 2 || open[0].Reason != "breaker" {
		t.Fatalf("open outage = %+v", open)
	}
	rows, _ := dbx.repo.ListUnsignedSales(ctx, UnsignedSalesFilter{})
	if len(rows) != 2 || rows[0].OutageID != id || rows[1].OutageID != id {
		t.Fatalf("sales not tied to the outage: %+v", rows)
	}
	seedUnsigned(t, dbx, "late", "R-c", "2026-06-15T10:30:00Z", 100, "backend", "x") // after the close
	n, err := dbx.repo.CloseSigningOutages(ctx, start.Add(time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("close: n=%d err=%v", n, err)
	}
	closed, _ := dbx.repo.ListSigningOutages(ctx, 10)
	if closed[0].EndedAt != "2026-06-15T10:00:00Z" || closed[0].UnsignedCount != 2 {
		t.Fatalf("closed outage = %+v", closed[0])
	}
	if n, _ := dbx.repo.CloseSigningOutages(ctx, start.Add(2*time.Hour)); n != 0 {
		t.Fatal("closing twice closed something")
	}
}

func TestUnsignedOutbox_QueueClaimRetryIdempotentBatchAndSent(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		seedUnsigned(t, dbx, fmt.Sprintf("u%d", i), fmt.Sprintf("R-%d", i), fmt.Sprintf("2026-06-15T09:0%d:00Z", i), 100, "backend", "x")
	}
	now := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	if q, err := dbx.repo.QueueUnsignedSales(ctx, now); err != nil || q != 3 {
		t.Fatalf("queued %d err %v, want 3", q, err)
	}
	if q, _ := dbx.repo.QueueUnsignedSales(ctx, now); q != 0 {
		t.Fatalf("queued again %d, want 0", q)
	}
	b, err := dbx.repo.ClaimUnsignedBatch(ctx, now, 2, 3)
	if err != nil || b == nil || len(b.Sales) != 2 {
		t.Fatalf("batch = %+v err %v", b, err)
	}
	first := b.ID
	// A failure keeps the SAME batch (same id, same sales) and waits for its time.
	if err := dbx.repo.MarkUnsignedBatchFailed(ctx, first, "http_500", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	b2, _ := dbx.repo.ClaimUnsignedBatch(ctx, now, 2, 3)
	if b2 == nil || b2.ID == first || len(b2.Sales) != 1 {
		t.Fatalf("while the first batch waits, the next claim is the rest: %+v", b2)
	}
	b3, _ := dbx.repo.ClaimUnsignedBatch(ctx, now.Add(2*time.Minute), 2, 3)
	if b3 == nil || b3.ID != first || len(b3.Sales) != 2 || b3.Attempts != 1 {
		t.Fatalf("retry must carry the same batch id and sales: %+v", b3)
	}
	if err := dbx.repo.MarkUnsignedBatchSent(ctx, first, now); err != nil {
		t.Fatal(err)
	}
	st, _ := dbx.repo.UnsignedSendStats(ctx, 3)
	if st.Sent != 2 || st.Pending != 1 || st.GivenUp != 0 {
		t.Fatalf("stats = %+v", st)
	}
	rows, _ := dbx.repo.ListUnsignedSales(ctx, UnsignedSalesFilter{})
	if rows[0].SentAt == "" || rows[1].SentAt == "" || rows[2].SentAt != "" {
		t.Fatalf("sent flags = %q %q %q", rows[0].SentAt, rows[1].SentAt, rows[2].SentAt)
	}
}

func TestUnsignedOutbox_RetriesAreBoundedAndQueueIsBounded(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	seedUnsigned(t, dbx, "u0", "R-0", "2026-06-15T09:00:00Z", 100, "backend", "x")
	now := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	_, _ = dbx.repo.QueueUnsignedSales(ctx, now)
	for i := 0; i < 3; i++ {
		b, _ := dbx.repo.ClaimUnsignedBatch(ctx, now.Add(time.Duration(i)*time.Hour), 10, 3)
		if b == nil {
			t.Fatalf("attempt %d: nothing to claim", i)
		}
		_ = dbx.repo.MarkUnsignedBatchFailed(ctx, b.ID, "timeout", now.Add(time.Duration(i)*time.Hour))
	}
	if b, _ := dbx.repo.ClaimUnsignedBatch(ctx, now.Add(24*time.Hour), 10, 3); b != nil {
		t.Fatalf("a batch past its attempts was claimed again: %+v", b)
	}
	if st, _ := dbx.repo.UnsignedSendStats(ctx, 3); st.GivenUp != 1 || st.Pending != 0 || st.LastErrCode != "timeout" {
		t.Fatalf("stats = %+v", st)
	}
	// "Send now" gives it a fresh set of attempts.
	_ = dbx.repo.ResetUnsignedRetry(ctx, 3)
	if b, _ := dbx.repo.ClaimUnsignedBatch(ctx, now.Add(24*time.Hour), 10, 3); b == nil {
		t.Fatal("reset did not make the given-up batch claimable")
	}
}
