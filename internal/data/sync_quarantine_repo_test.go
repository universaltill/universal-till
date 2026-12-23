package data

import (
	"context"
	"testing"
	"time"
)

// ut-docs#1127 / ADR-0065: the durable, queryable record of a quarantined
// LAN-sync journal entry.

func TestSyncQuarantineRepo_InsertAndList(t *testing.T) {
	d := b8OpenDB(t, "sync-quarantine.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	if err := repo.InsertJournalQuarantine(ctx, JournalQuarantineEntry{
		TillID: "till-2", SaleID: "sale-q1", ReceiptNo: "T2-Q001",
		Reason: "unknown voucher on redemption replay", PayloadJSON: `{"sale":{"id":"sale-q1"}}`,
		QuarantinedAt: "2026-08-26T10:00:00Z",
	}); err != nil {
		t.Fatalf("InsertJournalQuarantine: %v", err)
	}
	if err := repo.InsertJournalQuarantine(ctx, JournalQuarantineEntry{
		TillID: "till-3", SaleID: "sale-q2", ReceiptNo: "T3-Q001",
		Reason: "voucher id collision on issue replay", PayloadJSON: `{"sale":{"id":"sale-q2"}}`,
		QuarantinedAt: "2026-08-26T11:00:00Z",
	}); err != nil {
		t.Fatalf("InsertJournalQuarantine: %v", err)
	}

	entries, err := repo.ListJournalQuarantine(ctx, 10)
	if err != nil {
		t.Fatalf("ListJournalQuarantine: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	// Newest first.
	if entries[0].SaleID != "sale-q2" || entries[1].SaleID != "sale-q1" {
		t.Fatalf("order = %+v, want sale-q2 then sale-q1", entries)
	}
	if entries[0].Reason != "voucher id collision on issue replay" || entries[0].TillID != "till-3" {
		t.Fatalf("entries[0] = %+v", entries[0])
	}

	// A second insert for the same sale_id is a silent no-op (idempotent
	// guard, see InsertJournalQuarantine's own comment) -- the cursor
	// mechanics should make this unreachable in practice, but a duplicate
	// insert must not error or create a second row.
	if err := repo.InsertJournalQuarantine(ctx, JournalQuarantineEntry{
		TillID: "till-2", SaleID: "sale-q1", ReceiptNo: "T2-Q001",
		Reason: "reinserted, should be ignored", PayloadJSON: `{}`,
		QuarantinedAt: "2026-08-26T12:00:00Z",
	}); err != nil {
		t.Fatalf("duplicate InsertJournalQuarantine: %v", err)
	}
	entries, err = repo.ListJournalQuarantine(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries after duplicate insert = %d, want still 2", len(entries))
	}
}

func TestSyncQuarantineRepo_Count(t *testing.T) {
	d := b8OpenDB(t, "sync-quarantine-count.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	if n, err := repo.CountJournalQuarantine(ctx); err != nil {
		t.Fatalf("CountJournalQuarantine (empty): %v", err)
	} else if n != 0 {
		t.Fatalf("count = %d, want 0 on an empty table", n)
	}

	for i, saleID := range []string{"sale-c1", "sale-c2", "sale-c3"} {
		if err := repo.InsertJournalQuarantine(ctx, JournalQuarantineEntry{
			TillID: "till-2", SaleID: saleID, ReceiptNo: "T2-C00" + string(rune('1'+i)),
			Reason: "test entry", PayloadJSON: `{}`, QuarantinedAt: "2026-08-26T10:00:00Z",
		}); err != nil {
			t.Fatalf("InsertJournalQuarantine: %v", err)
		}
	}
	n, err := repo.CountJournalQuarantine(ctx)
	if err != nil {
		t.Fatalf("CountJournalQuarantine: %v", err)
	}
	if n != 3 {
		t.Fatalf("count = %d, want 3", n)
	}

	// A duplicate sale_id insert is a no-op (see InsertJournalQuarantine's
	// own idempotency guard) -- the count must not double-count it.
	if err := repo.InsertJournalQuarantine(ctx, JournalQuarantineEntry{
		TillID: "till-2", SaleID: "sale-c1", ReceiptNo: "T2-C001",
		Reason: "reinserted", PayloadJSON: `{}`, QuarantinedAt: "2026-08-26T12:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := repo.CountJournalQuarantine(ctx); err != nil {
		t.Fatal(err)
	} else if n != 3 {
		t.Fatalf("count after duplicate insert = %d, want still 3", n)
	}
}

func TestCountJournalQuarantinesSince_7597(t *testing.T) {
	d := b8OpenDB(t, "sync-quarantine-since.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)
	ins := func(id, till, reason, at string) {
		t.Helper()
		if err := repo.InsertJournalQuarantine(ctx, JournalQuarantineEntry{TillID: till, SaleID: id, ReceiptNo: id,
			Reason: reason, PayloadJSON: "{}", QuarantinedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	ins("a", "t1", "r1", "2030-01-01T10:00:00Z")
	ins("b", "t1", "r2", "2030-01-01T10:30:00Z")
	ins("c", "t1", "r3", "2030-01-01T10:40:00Z")
	ins("d", "t1", "r1", "2030-01-01T08:00:00Z") // too old
	ins("e", "t2", "r1", "2030-01-01T10:30:00Z") // other till
	since, _ := time.Parse(time.RFC3339, "2030-01-01T09:30:00Z")
	n, err := repo.CountJournalQuarantinesSince(ctx, "t1", []string{"r1", "r2"}, since)
	if err != nil || n != 2 {
		t.Fatalf("n=%d err=%v, want 2", n, err)
	}
}
