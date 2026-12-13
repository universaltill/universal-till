package data

import (
	"context"
	"testing"
	"time"
)

func newRefundReqDB(t *testing.T) *PaymentLegJournalRepo {
	t.Helper()
	return NewPaymentLegJournalRepo(newLegJournalDB(t))
}

func TestRefundLegRequest_SaveLoadUpsert_7692(t *testing.T) {
	r := newRefundReqDB(t)
	ctx := context.Background()
	k := RefundLegKey("S", "card", "a:0123456789abcdef")
	if _, ok, err := r.RefundLegRequest(ctx, k); ok || err != nil {
		t.Fatalf("empty read = %v, %v", ok, err)
	}
	if err := r.SaveRefundLegRequest(ctx, RefundLegRequest{RequestID: k, SaleID: "S", RefundLeg: "p1", Qty: map[int]string{0: "1", 2: "0.5"}}); err != nil {
		t.Fatal(err)
	}
	got, ok, err := r.RefundLegRequest(ctx, k)
	if err != nil || !ok || got.RefundLeg != "p1" || got.Qty[0] != "1" || got.Qty[2] != "0.5" || len(got.Qty) != 2 {
		t.Fatalf("got %+v ok=%v err=%v", got, ok, err)
	}
	if err := r.SaveRefundLegRequest(ctx, RefundLegRequest{RequestID: k, SaleID: "S", RefundLeg: "all", Qty: map[int]string{1: "3"}}); err != nil {
		t.Fatal(err)
	}
	got, _, _ = r.RefundLegRequest(ctx, k)
	if got.RefundLeg != "all" || len(got.Qty) != 1 || got.Qty[1] != "3" {
		t.Fatalf("upsert: got %+v, want the latest ask", got)
	}
}

func TestRefundLegRequest_SweptWithChain_7692(t *testing.T) {
	r := newRefundReqDB(t)
	ctx := context.Background()
	old := time.Now().Add(-100 * 24 * time.Hour)
	kOld := RefundLegKey("S", "card", "old:0123456789abcdef")
	for _, s := range []string{LegAsked, LegDeclined} {
		e := legEntry(kOld, s)
		e.At = old
		if err := r.Append(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	kOrphan := RefundLegKey("S", "card", "orphan:0123456789abcdef") // fixed-date:ok string key, not a clock read
	for _, k := range []string{kOld, kOrphan} {
		if err := r.SaveRefundLegRequest(ctx, RefundLegRequest{RequestID: k, SaleID: "S", Qty: map[int]string{0: "1"}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.db.Exec(`UPDATE refund_leg_requests SET at = ? WHERE request_id = ?`, legTS(old), kOld); err != nil {
		t.Fatal(err)
	}
	// A recent orphan stays; the old chain's record goes with the chain on the next ask.
	if err := r.Append(ctx, legEntry(RefundLegKey("S", "card", "new:0123456789abcdef"), LegAsked)); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := r.RefundLegRequest(ctx, kOld); ok {
		t.Fatal("record of a swept chain kept")
	}
	if _, ok, _ := r.RefundLegRequest(ctx, kOrphan); !ok {
		t.Fatal("recent orphan record swept")
	}
}

// Tester gap (ut-docs#7692): an open (unknown) leg is never swept, so its old
// record must stay too; without this the "NOT IN payment_leg_journal" half of
// the sweep was untested.
func TestRefundLegRequest_OldRecordOfOpenLegKept_7692(t *testing.T) {
	r := newRefundReqDB(t)
	ctx := context.Background()
	old := time.Now().Add(-100 * 24 * time.Hour)
	k := RefundLegKey("S", "card", "open:0123456789abcdef")
	for _, s := range []string{LegAsked, LegUnknown} {
		e := legEntry(k, s)
		e.At = old
		if err := r.Append(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.SaveRefundLegRequest(ctx, RefundLegRequest{RequestID: k, SaleID: "S", Qty: map[int]string{0: "1"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.Exec(`UPDATE refund_leg_requests SET at = ? WHERE request_id = ?`, legTS(old), k); err != nil {
		t.Fatal(err)
	}
	if err := r.Append(ctx, legEntry(RefundLegKey("S", "card", "next:0123456789abcdef"), LegAsked)); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := r.RefundLegRequest(ctx, k); !ok {
		t.Fatal("record of a still-open leg swept")
	}
}
