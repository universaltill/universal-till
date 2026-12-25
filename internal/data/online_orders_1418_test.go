package data

import (
	"context"
	"testing"
	"time"
)

func addOnline(t *testing.T, r *OnlineOrdersRepo, id string, now time.Time, left time.Duration) {
	t.Helper()
	if err := r.Add(context.Background(), OnlineOrder{ID: id, DirectiveID: "dir-" + id, LinesJSON: "[]", PreviewJSON: "[]",
		QuotedMinor: 900, TotalMinor: 900, Currency: "EUR", ExpiresAt: onlineOrderTime(now.Add(left))}, now); err != nil {
		t.Fatal(err)
	}
}

// An accepted order is decided once, and its answer for the cloud is stored
// in the same step.
func TestOnlineOrders_AcceptStoresTheAnswerOnce(t *testing.T) {
	dbo, _ := openTablesTestDB(t)
	ctx, now := context.Background(), time.Now()
	r := NewOnlineOrdersRepo(dbo.DB)
	addOnline(t, r, "g1", now, 9*time.Minute)
	addOnline(t, r, "g1", now, time.Hour) // delivered again: the first row stays
	w, err := r.Waiting(ctx, now)
	if err != nil || len(w) != 1 || w[0].ExpiresAt != onlineOrderTime(now.Add(9*time.Minute)) {
		t.Fatalf("waiting = %+v %v", w, err)
	}
	a := OnlineOrderAcceptance{CounterOrderID: "hold-1", DisplayNo: "C-1", TrackingToken: "tok", TotalMinor: 850, Currency: "EUR", ReadyAt: onlineOrderTime(now.Add(20 * time.Minute))}
	if done, err := r.Accept(ctx, "g1", "", a, now); !done || err != nil {
		t.Fatalf("accept = %v %v", done, err)
	}
	if done, _ := r.Accept(ctx, "g1", "", a, now); done {
		t.Fatal("accepted twice")
	}
	if done, _ := r.Refuse(ctx, "g1", "busy", "", now); done {
		t.Fatal("an accepted order was refused")
	}
	g, ok, err := NewGuestOrderResultsRepo(dbo.DB).Get(ctx, "g1")
	if err != nil || !ok || g.Status != "applied" || g.DirectiveID != "dir-g1" || g.DisplayNo != "C-1" || g.TotalMinor != 850 || g.TrackingToken != "tok" || g.ReadyAt != a.ReadyAt || g.Posted {
		t.Fatalf("stored answer = %+v %v %v", g, ok, err)
	}
	if done, _ := r.MarkReady(ctx, "g1", now); !done {
		t.Fatal("not marked ready")
	}
	if st, _ := r.StagesByToken(ctx); st["tok"].Stage != OnlineOrderReady {
		t.Fatalf("stages = %+v", st)
	}
	if s, _ := r.StageOfCounterOrder(ctx, "hold-1"); s != OnlineOrderReady {
		t.Fatalf("stage of the parked order = %q", s)
	}
	if s, _ := r.StageOfCounterOrder(ctx, ""); s != "" {
		t.Fatalf("stage of no order = %q", s)
	}
}

func TestOnlineOrders_ExpireAndRefuse(t *testing.T) {
	dbo, _ := openTablesTestDB(t)
	ctx, now := context.Background(), time.Now()
	r := NewOnlineOrdersRepo(dbo.DB)
	results := NewGuestOrderResultsRepo(dbo.DB)
	addOnline(t, r, "late", now, time.Minute)
	addOnline(t, r, "placed", now, time.Minute)
	addOnline(t, r, "no", now, time.Hour)
	// The till died after it placed this one: it must not be refused.
	if _, err := NewKioskCounterOrdersRepo(dbo.DB).Create(ctx, KioskCounterOrder{ID: "hold-9", Status: KioskCounterOrderStatusHeld, GuestOrderID: "placed", Lines: []KioskCounterOrderLine{{Name: "Tea", Qty: 1}}}); err != nil {
		t.Fatal(err)
	}
	w, err := r.Waiting(ctx, now.Add(2*time.Minute))
	if err != nil || len(w) != 2 || w[0].ID != "placed" || w[1].ID != "no" {
		t.Fatalf("waiting = %+v %v", w, err)
	}
	if g, ok, _ := results.Get(ctx, "late"); !ok || g.Status != "failed" || g.Message != OnlineOrderNoAnswer {
		t.Fatalf("expired answer = %+v", g)
	}
	if done, _ := r.Refuse(ctx, "placed", "busy", "", now); done {
		t.Fatal("refused an order that is already placed")
	}
	if done, err := r.Refuse(ctx, "no", "sold_out", "", now); !done || err != nil {
		t.Fatalf("refuse = %v %v", done, err)
	}
	if g, _, _ := results.Get(ctx, "no"); g.Message != "sold_out" {
		t.Fatalf("refused answer = %+v", g)
	}
	addOnline(t, r, "new", now.Add(8*24*time.Hour), time.Hour)
	if _, ok, _ := r.Get(ctx, "late"); ok {
		t.Fatal("a row past seven days was kept")
	}
}

// Review N6(a): the shop cancels the parked order of an accepted website
// order; its customer's tracking reads "cancelled" from then on.
func TestOnlineOrders_CancelledOrderIsTracked(t *testing.T) {
	dbo, _ := openTablesTestDB(t)
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
	r := NewOnlineOrdersRepo(dbo.DB)
	addOnline(t, r, "g1", now, 9*time.Minute)
	addOnline(t, r, "g2", now, 9*time.Minute)
	for id, hold := range map[string]string{"g1": "hold-1", "g2": "hold-2"} {
		a := OnlineOrderAcceptance{CounterOrderID: hold, DisplayNo: "C-" + id, TrackingToken: "tok-" + id, TotalMinor: 300, Currency: "EUR", ReadyAt: onlineOrderTime(now.Add(20 * time.Minute))}
		if done, err := r.Accept(ctx, id, "", a, now); !done || err != nil {
			t.Fatalf("accept %s = %v %v", id, done, err)
		}
	}
	if n, err := r.MarkCancelled(ctx, "hold-1", now.Add(time.Minute)); n != 1 || err != nil {
		t.Fatalf("mark = %d %v", n, err)
	}
	if n, _ := r.MarkCancelled(ctx, "hold-x", now); n != 0 {
		t.Error("an order not from the website was marked")
	}
	got, err := r.CancelledSince(ctx, now.Add(-time.Hour))
	if err != nil || len(got) != 1 || got[0].Token != "tok-g1" || got[0].DisplayNo != "C-g1" || got[0].Status != "cancelled" || got[0].StatusUpdatedAt != onlineOrderTime(now.Add(time.Minute)) {
		t.Fatalf("cancelled = %+v %v", got, err)
	}
	if got, _ := r.CancelledSince(ctx, now.Add(2*time.Minute)); len(got) != 0 {
		t.Errorf("an old cancellation is still tracked: %+v", got)
	}
}
