package data

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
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

// Reviewer finding 1 (HIGH): a batch whose sale was voided after it failed once
// must neither block the queue nor change its set under the same key.
func TestClaimUnsignedBatch_VoidedSaleStaysInItsBatchAndNeverBlocksTheQueue(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	seedUnsigned(t, dbx, "a", "R-a", "2026-06-15T09:00:00Z", 100, "backend", "x")
	if _, err := dbx.repo.QueueUnsignedSales(ctx, now); err != nil {
		t.Fatal(err)
	}
	b1, _ := dbx.repo.ClaimUnsignedBatch(ctx, now, 10, 8)
	if b1 == nil || len(b1.Sales) != 1 {
		t.Fatalf("first batch = %+v", b1)
	}
	_ = dbx.repo.MarkUnsignedBatchFailed(ctx, b1.ID, "http_500", now.Add(time.Minute))
	// The sale is voided, then another unsigned sale is queued.
	if _, err := dbx.d.DB.ExecContext(ctx, `UPDATE sales SET status = 'voided' WHERE id = 'a'`); err != nil {
		t.Fatal(err)
	}
	seedUnsigned(t, dbx, "c", "R-c", "2026-06-16T09:00:00Z", 100, "backend", "x")
	if _, err := dbx.repo.QueueUnsignedSales(ctx, now); err != nil {
		t.Fatal(err)
	}
	// While the failed batch waits, c is claimed in a NEW batch.
	b2, _ := dbx.repo.ClaimUnsignedBatch(ctx, now, 10, 8)
	if b2 == nil || b2.ID == b1.ID || len(b2.Sales) != 1 || b2.Sales[0].SaleID != "c" {
		t.Fatalf("c must be claimed in a new batch, got %+v", b2)
	}
	_ = dbx.repo.MarkUnsignedBatchSent(ctx, b2.ID, now)
	// When the retry is due it carries the ORIGINAL set under the SAME key.
	b3, _ := dbx.repo.ClaimUnsignedBatch(ctx, now.Add(2*time.Minute), 10, 8)
	if b3 == nil || b3.ID != b1.ID || len(b3.Sales) != 1 || b3.Sales[0].SaleID != "a" {
		t.Fatalf("retry must carry the original set under the same key, got %+v", b3)
	}
}

func TestClaimUnsignedBatch_ABatchWhoseSalesAreGoneIsClosedAndSkipped(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	seedUnsigned(t, dbx, "a", "R-a", "2026-06-15T09:00:00Z", 100, "backend", "x")
	_, _ = dbx.repo.QueueUnsignedSales(ctx, now)
	b1, _ := dbx.repo.ClaimUnsignedBatch(ctx, now, 10, 8)
	_ = dbx.repo.MarkUnsignedBatchFailed(ctx, b1.ID, "timeout", now)
	if _, err := dbx.d.DB.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	if _, err := dbx.d.DB.ExecContext(ctx, `DELETE FROM sales WHERE id = 'a'`); err != nil {
		t.Skipf("cannot delete the sale in this schema: %v", err)
	}
	seedUnsigned(t, dbx, "c", "R-c", "2026-06-16T09:00:00Z", 100, "backend", "x")
	_, _ = dbx.repo.QueueUnsignedSales(ctx, now)
	b2, err := dbx.repo.ClaimUnsignedBatch(ctx, now.Add(time.Minute), 10, 8)
	if err != nil || b2 == nil || len(b2.Sales) != 1 || b2.Sales[0].SaleID != "c" {
		t.Fatalf("the dead batch must be skipped, got %+v err %v", b2, err)
	}
}

// Reviewer finding 4: a sale a reconcile later confirmed signed is neither
// listed, counted, queued nor sent as unsigned; it has its own count.
func TestUnsignedSales_ConfirmedSignedAfterwardsIsExcludedAndCounted(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	seedUnsigned(t, dbx, "u", "R-u", "2026-06-15T09:00:00Z", 100, "backend", "x")
	seedUnsigned(t, dbx, "r", "R-r", "2026-06-15T10:00:00Z", 100, "backend", "x")
	if err := dbx.repo.InsertAudit(ctx, nil, "", "sale", "r", "fiscal_signing_reconciled", map[string]any{}, "2026-06-15T11:00:00Z", ""); err != nil {
		t.Fatal(err)
	}
	rows, _ := dbx.repo.ListUnsignedSales(ctx, UnsignedSalesFilter{})
	if len(rows) != 1 || rows[0].SaleID != "u" {
		t.Fatalf("list = %+v", rows)
	}
	if n, _ := dbx.repo.CountUnsignedSales(ctx, "", ""); n != 1 {
		t.Fatalf("count = %d", n)
	}
	if n, _ := dbx.repo.CountSignedAfterwards(ctx, "", ""); n != 1 {
		t.Fatalf("signed afterwards = %d, want 1", n)
	}
	if q, _ := dbx.repo.QueueUnsignedSales(ctx, time.Now()); q != 1 {
		t.Fatalf("queued %d, want only the unsigned one", q)
	}
}

// Reviewer finding 12: the reason is cut by characters, never in the middle of one.
func TestListUnsignedSales_ReasonIsTruncatedByRunes(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	long := ""
	for i := 0; i < 300; i++ {
		long += "é"
	}
	seedUnsigned(t, dbx, "u", "R-u", "2026-06-15T09:00:00Z", 100, "backend", long)
	rows, _ := dbx.repo.ListUnsignedSales(context.Background(), UnsignedSalesFilter{})
	if got := []rune(rows[0].Reason); len(got) != 200 || !utf8.ValidString(rows[0].Reason) {
		t.Fatalf("reason has %d runes, valid=%v", len(got), utf8.ValidString(rows[0].Reason))
	}
}

// Second review, finding 1 (HIGH): a sale voided or confirmed signed AFTER it was
// queued but BEFORE it was batched is never batched, and is un-queued.
func TestClaimUnsignedBatch_NewBatchSkipsSalesThatStoppedQualifyingBeforeBatching(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	seedUnsigned(t, dbx, "ok", "R-ok", "2026-06-15T09:00:00Z", 100, "backend", "x")
	seedUnsigned(t, dbx, "r", "R-r", "2026-06-15T09:01:00Z", 100, "backend", "x")
	seedUnsigned(t, dbx, "v", "R-v", "2026-06-15T09:02:00Z", 100, "backend", "x")
	if q, _ := dbx.repo.QueueUnsignedSales(ctx, now); q != 3 {
		t.Fatalf("queued %d, want 3", q)
	}
	_ = dbx.repo.InsertAudit(ctx, nil, "", "sale", "r", "fiscal_signing_reconciled", map[string]any{}, "2026-06-15T10:00:00Z", "")
	if _, err := dbx.d.DB.ExecContext(ctx, `UPDATE sales SET status = 'voided' WHERE id = 'v'`); err != nil {
		t.Fatal(err)
	}
	b, err := dbx.repo.ClaimUnsignedBatch(ctx, now, 10, 8)
	if err != nil || b == nil || len(b.Sales) != 1 || b.Sales[0].SaleID != "ok" {
		t.Fatalf("new batch must carry only [ok], got %+v err %v", b, err)
	}
	if st, _ := dbx.repo.UnsignedSendStats(ctx, 8); st.Pending != 1 {
		t.Fatalf("the two that stopped qualifying must be un-queued, pending = %d", st.Pending)
	}
}

// Second review, finding 2: a member confirmed signed after it was batched drops
// out of the payload and the rest get a NEW key; an unchanged set keeps its key.
func TestClaimUnsignedBatch_ReconciledMemberLeavesTheRetryAndTheKeyChanges(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC)
	seedUnsigned(t, dbx, "a", "R-a", "2026-06-15T09:00:00Z", 100, "backend", "x")
	seedUnsigned(t, dbx, "b", "R-b", "2026-06-15T09:01:00Z", 100, "backend", "x")
	_, _ = dbx.repo.QueueUnsignedSales(ctx, now)
	b1, _ := dbx.repo.ClaimUnsignedBatch(ctx, now, 10, 8)
	_ = dbx.repo.MarkUnsignedBatchFailed(ctx, b1.ID, "timeout", now)
	// Unchanged set on retry: same key.
	same, _ := dbx.repo.ClaimUnsignedBatch(ctx, now.Add(time.Minute), 10, 8)
	if same == nil || same.ID != b1.ID || len(same.Sales) != 2 {
		t.Fatalf("unchanged set must keep its key: %+v", same)
	}
	_ = dbx.repo.MarkUnsignedBatchFailed(ctx, same.ID, "timeout", now)
	_ = dbx.repo.InsertAudit(ctx, nil, "", "sale", "a", "fiscal_signing_reconciled", map[string]any{}, "2026-06-15T10:00:00Z", "")
	b2, _ := dbx.repo.ClaimUnsignedBatch(ctx, now.Add(time.Hour), 10, 8)
	if b2 == nil || len(b2.Sales) != 1 || b2.Sales[0].SaleID != "b" || b2.ID == b1.ID {
		t.Fatalf("after a member was confirmed signed: want [b] under a NEW key, got %+v", b2)
	}
	// If the last member is confirmed signed too, nothing is left to send.
	_ = dbx.repo.MarkUnsignedBatchFailed(ctx, b2.ID, "timeout", now)
	_ = dbx.repo.InsertAudit(ctx, nil, "", "sale", "b", "fiscal_signing_reconciled", map[string]any{}, "2026-06-15T10:00:00Z", "")
	if b3, _ := dbx.repo.ClaimUnsignedBatch(ctx, now.Add(2*time.Hour), 10, 8); b3 != nil {
		t.Fatalf("an all-signed batch must vanish, got %+v", b3)
	}
}

// Local-day filter: a sale at 22:30Z is on the next local day in Berlin.
func TestListUnsignedSales_FiltersByTheShopsLocalDay(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	seedUnsigned(t, dbx, "late", "R-late", "2026-06-15T22:30:00Z", 100, "backend", "x")
	if _, err := dbx.d.DB.ExecContext(ctx, `UPDATE sales SET local_date = '2026-06-16' WHERE id = 'late'`); err != nil { // Europe/Berlin, CEST
		t.Fatal(err)
	}
	if got, _ := dbx.repo.ListUnsignedSales(ctx, UnsignedSalesFilter{From: "2026-06-16", To: "2026-06-16"}); len(got) != 1 {
		t.Fatalf("local day 2026-06-16 must find it, got %d", len(got))
	}
	if got, _ := dbx.repo.ListUnsignedSales(ctx, UnsignedSalesFilter{From: "2026-06-15", To: "2026-06-15"}); len(got) != 0 {
		t.Fatalf("UTC day 2026-06-15 must not find it, got %d", len(got))
	}
	if n, _ := dbx.repo.CountUnsignedSales(ctx, "2026-06-16", "2026-06-16"); n != 1 {
		t.Fatalf("count = %d", n)
	}
}

func TestOpenSigningOutage_ConcurrentOpensWriteOneRow(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	at := time.Now().UTC().Add(-time.Hour)
	const n = 16
	var wg sync.WaitGroup
	var opened atomic.Int32
	var failed atomic.Int32
	winner := make(chan string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			reason := fmt.Sprintf("r%d", i)
			_, ok, err := dbx.repo.OpenSigningOutage(ctx, reason, at)
			if err != nil {
				failed.Add(1)
				return
			}
			if ok {
				opened.Add(1)
				winner <- reason
			}
		}(i)
	}
	wg.Wait()
	if failed.Load() != 0 || opened.Load() != 1 {
		t.Fatalf("failed=%d opened=%d, want 0 and 1", failed.Load(), opened.Load())
	}
	rows, err := dbx.repo.ListSigningOutages(ctx, 10)
	if err != nil || len(rows) != 1 || rows[0].EndedAt != "" || rows[0].Reason != <-winner {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
}

func TestOpenSigningOutage_IdempotentKeepsFirstReasonAndStart(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	t0 := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	_, _, _ = dbx.repo.OpenSigningOutage(ctx, "offline", t0)
	_, again, _ := dbx.repo.OpenSigningOutage(ctx, "breaker", t0.Add(2*time.Minute))
	rows, _ := dbx.repo.ListSigningOutages(ctx, 10)
	if again || len(rows) != 1 || rows[0].Reason != "offline" || rows[0].StartedAt != t0.Format(time.RFC3339) {
		t.Fatalf("again=%v rows=%+v", again, rows)
	}
}

func TestHasOpenSigningOutage(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	if has, err := dbx.repo.HasOpenSigningOutage(ctx); err != nil || has {
		t.Fatalf("empty: has=%v err=%v", has, err)
	}
	now := time.Now().UTC()
	_, _, _ = dbx.repo.OpenSigningOutage(ctx, "offline", now.Add(-time.Minute))
	if has, err := dbx.repo.HasOpenSigningOutage(ctx); err != nil || !has {
		t.Fatalf("open: has=%v err=%v", has, err)
	}
	_, _ = dbx.repo.CloseSigningOutages(ctx, now)
	if has, err := dbx.repo.HasOpenSigningOutage(ctx); err != nil || has {
		t.Fatalf("closed: has=%v err=%v", has, err)
	}
}

func TestSigningOutage_DurationSeconds(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Second)
	f := func(t time.Time) string { return t.Format(time.RFC3339) }
	if s, ok := (SigningOutage{StartedAt: f(base), EndedAt: f(base.Add(65 * time.Minute))}).DurationSeconds(); !ok || s != 3900 {
		t.Fatalf("closed = %d,%v", s, ok)
	}
	if _, ok := (SigningOutage{StartedAt: f(base)}).DurationSeconds(); ok {
		t.Fatal("open outage has no duration")
	}
	if _, ok := (SigningOutage{StartedAt: "junk", EndedAt: f(base)}).DurationSeconds(); ok {
		t.Fatal("malformed start must give no duration")
	}
	if _, ok := (SigningOutage{StartedAt: f(base), EndedAt: f(base.Add(-time.Minute))}).DurationSeconds(); ok {
		t.Fatal("negative span must give no duration")
	}
}
