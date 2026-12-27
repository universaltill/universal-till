package data

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"
)

// ut-docs#7021 (ADR-0044 D1 amendment): the fiscal sign journal.

func newFiscalSignJournalDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	for _, f := range []string{"163_fiscal_sign_journal.sql", "182_fiscal_sign_journal_ask.sql"} {
		mig, err := os.ReadFile("../db/migrations/" + f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(mig)); err != nil {
			t.Fatalf("apply %s: %v", f, err)
		}
	}
	return db
}

func fsjEntry(id string, at time.Time) FiscalSignEntry {
	return FiscalSignEntry{SaleID: id, SaleType: "sale", AmountMinor: 1250, Currency: "EUR", ActorID: "u1", AskedAt: at}
}

func TestFiscalSignJournal_BeginTwiceRefused(t *testing.T) {
	r := NewFiscalSignJournalRepo(newFiscalSignJournalDB(t))
	ctx := context.Background()
	if err := r.Begin(ctx, fsjEntry("s1", time.Now())); err != nil {
		t.Fatalf("first Begin: %v", err)
	}
	if err := r.Begin(ctx, fsjEntry("s1", time.Now())); !errors.Is(err, ErrFiscalSignJournalExists) {
		t.Fatalf("second Begin = %v, want ErrFiscalSignJournalExists", err)
	}
}

func TestFiscalSignJournal_DeleteKeepsOpenRows(t *testing.T) {
	r := NewFiscalSignJournalRepo(newFiscalSignJournalDB(t))
	ctx := context.Background()
	if err := r.Begin(ctx, fsjEntry("s1", time.Now())); err != nil {
		t.Fatal(err)
	}
	e := fsjEntry("s1", time.Now())
	e.Outcome, e.EvidenceJSON, e.Reason = "approved", `{"signature":"sig"}`, "pos.toast.tender_failed"
	if err := r.MarkSignedNoSale(ctx, e); err != nil {
		t.Fatalf("MarkSignedNoSale: %v", err)
	}
	if err := r.Delete(ctx, "s1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	got, ok, err := r.Get(ctx, "s1")
	if err != nil || !ok || got.State != FiscalSignSignedNoSale || got.EvidenceJSON != `{"signature":"sig"}` || got.Outcome != "approved" {
		t.Fatalf("Get after Delete = %+v %v %v, want the signed_no_sale row kept", got, ok, err)
	}
	// An asked row is deletable.
	if err := r.Begin(ctx, fsjEntry("s2", time.Now())); err != nil {
		t.Fatal(err)
	}
	if err := r.Delete(ctx, "s2"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := r.Get(ctx, "s2"); ok {
		t.Fatal("asked row should be deleted")
	}
}

func TestFiscalSignJournal_ListAskedBeforeCutoff(t *testing.T) {
	r := NewFiscalSignJournalRepo(newFiscalSignJournalDB(t))
	ctx := context.Background()
	now := time.Now()
	if err := r.Begin(ctx, fsjEntry("old", now.Add(-time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := r.Begin(ctx, fsjEntry("new", now.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	got, err := r.ListAskedBefore(ctx, now, 10)
	if err != nil || len(got) != 1 || got[0].SaleID != "old" {
		t.Fatalf("ListAskedBefore = %+v %v, want only old", got, err)
	}
	if err := r.MarkWarned(ctx, "old", FiscalSignReasonRestart); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.ListAskedBefore(ctx, now, 10); len(got) != 0 {
		t.Fatalf("warned row must leave the asked list, got %+v", got)
	}
	open, err := r.ListOpen(ctx, 10)
	if err != nil || len(open) != 1 || open[0].SaleID != "old" || open[0].State != FiscalSignWarned || open[0].Reason != FiscalSignReasonRestart {
		t.Fatalf("ListOpen = %+v %v, want the warned row", open, err)
	}
}

func TestFiscalSignJournal_MarkHandledOnlyClosesOpenRows(t *testing.T) {
	r := NewFiscalSignJournalRepo(newFiscalSignJournalDB(t))
	ctx := context.Background()
	if err := r.Begin(ctx, fsjEntry("s1", time.Now())); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.MarkHandled(ctx, "s1"); err != nil || ok {
		t.Fatalf("MarkHandled on an asked row = %v, %v; want false (not listed yet)", ok, err)
	}
	if err := r.MarkSignedNoSale(ctx, FiscalSignEntry{SaleID: "s1", Outcome: "approved", Reason: "x"}); err != nil {
		t.Fatal(err)
	}
	if ok, err := r.MarkHandled(ctx, "s1"); err != nil || !ok {
		t.Fatalf("MarkHandled = %v, %v; want true", ok, err)
	}
	if ok, _ := r.MarkHandled(ctx, "s1"); ok {
		t.Fatal("a second MarkHandled must report false")
	}
	if open, _ := r.ListOpen(ctx, 10); len(open) != 0 {
		t.Fatalf("handled row still open: %+v", open)
	}
	if e, ok, _ := r.Get(ctx, "s1"); !ok || e.State != FiscalSignHandled || e.Outcome != "approved" {
		t.Fatalf("handled row lost its answer: %+v ok=%v", e, ok)
	}
}

// Handled rows are kept: the row holds the till's only full copy of the
// signer's answer (ut-docs#7021 review), so nothing prunes them.
func TestFiscalSignJournal_HandledRowKeepsItsAnswer(t *testing.T) {
	r := NewFiscalSignJournalRepo(newFiscalSignJournalDB(t))
	ctx := context.Background()
	if err := r.Begin(ctx, fsjEntry("old", time.Now().Add(-400*24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := r.MarkSignedNoSale(ctx, FiscalSignEntry{SaleID: "old", Outcome: "approved", EvidenceJSON: `{"x":1}`}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.MarkHandled(ctx, "old"); err != nil {
		t.Fatal(err)
	}
	if e, ok, err := r.Get(ctx, "old"); err != nil || !ok || e.EvidenceJSON != `{"x":1}` {
		t.Fatalf("handled row = %+v ok=%v err=%v, want it kept with its evidence", e, ok, err)
	}
}

// A provider-backed refund asks even when the asked row could not be written;
// its answer is then kept in a new signed_no_sale row.
func TestFiscalSignJournal_MarkSignedNoSaleWithoutAskedRowInserts(t *testing.T) {
	r := NewFiscalSignJournalRepo(newFiscalSignJournalDB(t))
	ctx := context.Background()
	in := FiscalSignEntry{SaleID: "norow", SaleType: "return", AmountMinor: 700, Currency: "EUR", ActorID: "u1", Outcome: "approved", EvidenceJSON: `{"y":2}`}
	if err := r.MarkSignedNoSale(ctx, in); err != nil {
		t.Fatal(err)
	}
	e, ok, err := r.Get(ctx, "norow")
	if err != nil || !ok || e.State != FiscalSignSignedNoSale || e.AmountMinor != 700 || e.Currency != "EUR" || e.EvidenceJSON != `{"y":2}` || e.SaleType != "return" {
		t.Fatalf("row = %+v ok=%v err=%v, want a signed_no_sale return of 700 EUR with its evidence", e, ok, err)
	}
	if err := r.MarkSignedNoSale(ctx, in); err == nil {
		t.Fatal("a second mark on a row no longer asked must fail, not overwrite")
	}
}
