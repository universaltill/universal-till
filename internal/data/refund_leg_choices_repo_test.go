package data

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// ut-docs#7692: what the refund form asked for, kept beside the journal leg.

func newChoicesDB(t *testing.T) *sql.DB {
	t.Helper()
	// Absolute paths: other tests in this package chdir and do not restore.
	_, file, _, _ := runtime.Caller(0)
	dir := filepath.Join(filepath.Dir(file), "..", "db", "migrations")
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	for _, f := range []string{"115_payment_leg_journal.sql", "150_refund_leg_choices.sql"} {
		mig, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(mig)); err != nil {
			t.Fatalf("apply %s: %v", f, err)
		}
	}
	if _, err := db.Exec(`CREATE TABLE sales (id TEXT PRIMARY KEY, status TEXT)`); err != nil { // the journal asks if a return arrived (ut-docs#8587)
		t.Fatal(err)
	}
	return db
}

func TestRefundLegChoices_RoundTripAndFirstAskWins(t *testing.T) {
	db := newChoicesDB(t)
	r := NewRefundLegChoicesRepo(db)
	ctx := context.Background()
	first := RefundLegChoices{RequestID: "refund:s:demopay:a:0123456789abcdef", SaleID: "s", MethodID: "demopay", RefundLeg: "p2", QtyByLine: map[string]float64{"l2": 1}}
	if err := r.Save(ctx, first); err != nil {
		t.Fatal(err)
	}
	other := first
	other.RefundLeg, other.QtyByLine = "all", map[string]float64{"l1": 1}
	if err := r.Save(ctx, other); err != nil {
		t.Fatal(err)
	}
	got, ok, err := r.Get(ctx, first.RequestID)
	if err != nil || !ok {
		t.Fatalf("Get = %v %v", ok, err)
	}
	if got.RefundLeg != "p2" || got.MethodID != "demopay" || got.SaleID != "s" || len(got.QtyByLine) != 1 || got.QtyByLine["l2"] != 1 {
		t.Fatalf("Get = %+v, want the first save", got)
	}
	if _, ok, err := r.Get(ctx, "nope"); ok || err != nil {
		t.Fatalf("Get(missing) = %v %v", ok, err)
	}
}

func TestRefundLegChoices_SweepKeepsRowsWithAJournalChain(t *testing.T) {
	db := newChoicesDB(t)
	r := NewRefundLegChoicesRepo(db)
	ctx := context.Background()
	old := legTS(time.Now().Add(-LegJournalRetention - time.Hour))
	for _, id := range []string{"orphan", "chained"} {
		if _, err := db.Exec(`INSERT INTO refund_leg_choices (request_id, sale_id, method_id, qty_json, at) VALUES (?, 's', 'demopay', '{}', ?)`, id, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := NewPaymentLegJournalRepo(db).Append(ctx, legEntry("chained", LegAsked)); err != nil {
		t.Fatal(err)
	}
	if err := r.Save(ctx, RefundLegChoices{RequestID: "fresh", SaleID: "s", MethodID: "demopay", QtyByLine: map[string]float64{"l1": 1}}); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"orphan": false, "chained": true, "fresh": true} {
		if _, ok, _ := r.Get(ctx, id); ok != want {
			t.Errorf("row %s present = %v, want %v", id, ok, want)
		}
	}
}
