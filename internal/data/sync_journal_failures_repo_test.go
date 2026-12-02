package data

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// ut-docs#7597 (FS-2a): the main till's own count of journaled sales that
// keep failing to apply.

func TestRecordJournalFailure_CountsAndKeepsFirst_7597(t *testing.T) {
	d := b8OpenDB(t, "jf-count.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)
	t0 := time.Now().UTC().Truncate(time.Second)

	n, first, err := repo.RecordJournalFailure(ctx, "s1", "till-2", t0, "boom 1")
	if err != nil || n != 1 || !first.Equal(t0) {
		t.Fatalf("first: n=%d first=%v err=%v", n, first, err)
	}
	n, first, err = repo.RecordJournalFailure(ctx, "s1", "till-2", t0.Add(time.Hour), "boom 2")
	if err != nil || n != 2 || !first.Equal(t0) {
		t.Fatalf("second: n=%d first=%v (want %v) err=%v", n, first, t0, err)
	}
	var last, lastErr string
	if err := d.DB.QueryRow(`SELECT last_failed_at, last_error FROM sync_journal_failures WHERE sale_id='s1'`).Scan(&last, &lastErr); err != nil {
		t.Fatal(err)
	}
	if last != t0.Add(time.Hour).Format(time.RFC3339) || lastErr != "boom 2" {
		t.Fatalf("last = %q / %q", last, lastErr)
	}
	if c, err := repo.CountJournalFailures(ctx); err != nil || c != 1 {
		t.Fatalf("count = %d err=%v", c, err)
	}
	if err := repo.DeleteJournalFailure(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if c, _ := repo.CountJournalFailures(ctx); c != 0 {
		t.Fatalf("count after delete = %d", c)
	}
}

func TestRecordJournalFailure_PrunesRowsOlderThan30Days_7597(t *testing.T) {
	d := b8OpenDB(t, "jf-prune.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)
	now := time.Now().UTC().Truncate(time.Second)
	old := now.Add(-JournalFailureRetention - time.Hour)

	if _, _, err := repo.RecordJournalFailure(ctx, "old", "till-2", old, "x"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.RecordJournalFailure(ctx, "new", "till-2", now, "x"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.DB.QueryRow(`SELECT COUNT(*) FROM sync_journal_failures WHERE sale_id='old'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("old row survived: n=%d err=%v", n, err)
	}
	if c, _ := repo.CountJournalFailures(ctx); c != 1 {
		t.Fatalf("count = %d, want 1", c)
	}
}

func TestDeleteTill_RemovesItsJournalFailures_7597(t *testing.T) {
	d := b8OpenDB(t, "jf-till.db")
	ctx := context.Background()
	pos := NewPOSRepo(d.DB)
	tills := NewTillsRepo(d.DB)
	id2, err := tills.InsertTill(ctx, "Till 2", "hash2")
	if err != nil {
		t.Fatal(err)
	}
	id3, err := tills.InsertTill(ctx, "Till 3", "hash3")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	_, _, _ = pos.RecordJournalFailure(ctx, "a", id2, now, "x")
	_, _, _ = pos.RecordJournalFailure(ctx, "b", id3, now, "x")
	if err := pos.InsertJournalQuarantine(ctx, JournalQuarantineEntry{TillID: id2, SaleID: "q", ReceiptNo: "R", Reason: "r", PayloadJSON: "{}", QuarantinedAt: now.Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	if err := tills.DeleteTill(ctx, id2); err != nil {
		t.Fatal(err)
	}
	var a, b, q int
	_ = d.DB.QueryRow(`SELECT COUNT(*) FROM sync_journal_failures WHERE sale_id='a'`).Scan(&a)
	_ = d.DB.QueryRow(`SELECT COUNT(*) FROM sync_journal_failures WHERE sale_id='b'`).Scan(&b)
	_ = d.DB.QueryRow(`SELECT COUNT(*) FROM sync_journal_quarantine`).Scan(&q)
	if a != 0 || b != 1 || q != 1 {
		t.Fatalf("a=%d b=%d quarantine=%d, want 0/1/1", a, b, q)
	}
}

func TestJournalQuarantined_7597(t *testing.T) {
	d := b8OpenDB(t, "jf-q.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)
	if ok, err := repo.JournalQuarantined(ctx, "q1"); err != nil || ok {
		t.Fatalf("before: %v %v", ok, err)
	}
	if err := repo.InsertJournalQuarantine(ctx, JournalQuarantineEntry{TillID: "t", SaleID: "q1", ReceiptNo: "R", Reason: "r", PayloadJSON: "{}", QuarantinedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.JournalQuarantined(ctx, "q1"); err != nil || !ok {
		t.Fatalf("after: %v %v", ok, err)
	}
}

func TestJournalFailuresSurviveReopen_7597(t *testing.T) {
	path := testsupport.MigratedDBFile(t, filepath.Base("jf-reopen.db"))
	ctx := context.Background()
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := NewPOSRepo(d.DB).RecordJournalFailure(ctx, "s1", "till-2", time.Now().UTC(), strings.Repeat("e", 10)); err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	d2, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	if c, err := NewPOSRepo(d2.DB).CountJournalFailures(ctx); err != nil || c != 1 {
		t.Fatalf("after reopen: count=%d err=%v", c, err)
	}
}
