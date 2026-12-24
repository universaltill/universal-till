package data

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"sync"
	"testing"
)

func newHoldDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	mig, err := os.ReadFile("../db/migrations/178_payment_holds.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(mig)); err != nil {
		t.Fatalf("apply migration: %v", err)
	}
	return db
}

func placedHold(t *testing.T, r *PaymentHoldRepo) PaymentHold {
	t.Helper()
	ctx := context.Background()
	h, err := r.Begin(ctx, PaymentHold{MethodID: "card_x", AmountMinor: 5000, Currency: "GBP"})
	if err != nil {
		t.Fatal(err)
	}
	if h.State != HoldPlacing || h.AuthorizeRequestID != "hold:"+h.ID {
		t.Fatalf("begin = %+v", h)
	}
	if err := r.Placed(ctx, h.ID, "pi_1", ""); err != nil {
		t.Fatal(err)
	}
	h, _, _ = r.Get(ctx, h.ID)
	return h
}

// A capture is written down before it is asked, and only once.
func TestPaymentHold_CaptureStartsOnceAndRepeatsTheSameEvent(t *testing.T) {
	r := NewPaymentHoldRepo(newHoldDB(t))
	ctx := context.Background()
	h := placedHold(t, r)
	if _, err := r.BeginOp(ctx, h.ID, HoldOpCapture, 5001); !errors.Is(err, ErrHoldAmount) {
		t.Fatalf("capture above the hold: %v", err)
	}
	op, err := r.BeginOp(ctx, h.ID, HoldOpCapture, 4200)
	if err != nil || op.EventID != "capture:"+h.ID+":1" || op.Repeat {
		t.Fatalf("first capture = %+v, %v", op, err)
	}
	again, err := r.BeginOp(ctx, h.ID, HoldOpCapture, 4200) // unknown answer, Pay again
	if err != nil || again.EventID != op.EventID || !again.Repeat {
		t.Fatalf("repeat = %+v, %v, want the same event", again, err)
	}
	for _, c := range []struct {
		op     string
		amount int64
	}{{HoldOpCapture, 4000}, {HoldOpRelease, 0}} {
		if _, err := r.BeginOp(ctx, h.ID, c.op, c.amount); !errors.Is(err, ErrHoldBusy) {
			t.Errorf("%s %d while a capture is open: %v", c.op, c.amount, err)
		}
	}
	if err := r.FinishOp(ctx, op, HoldResult{OK: true, CapturedMinor: 4200, Ref: "ch_1"}); err != nil {
		t.Fatal(err)
	}
	got, _, _ := r.Get(ctx, h.ID)
	if got.State != HoldCaptured || got.CapturedMinor != 4200 || got.CaptureRef != "ch_1" {
		t.Fatalf("after capture = %+v", got)
	}
	if _, err := r.BeginOp(ctx, h.ID, HoldOpCapture, 4200); !errors.Is(err, ErrHoldBusy) {
		t.Fatalf("second capture: %v", err)
	}
}

// still_held puts it back; the next try is a new event. hold_gone ends it.
func TestPaymentHold_DefiniteAnswers(t *testing.T) {
	r := NewPaymentHoldRepo(newHoldDB(t))
	ctx := context.Background()
	h := placedHold(t, r)
	op, _ := r.BeginOp(ctx, h.ID, HoldOpRelease, 0)
	if err := r.FinishOp(ctx, op, HoldResult{Error: HoldErrStillHeld}); err != nil {
		t.Fatal(err)
	}
	op2, err := r.BeginOp(ctx, h.ID, HoldOpCapture, 100)
	if err != nil || op2.EventID != "capture:"+h.ID+":2" {
		t.Fatalf("after still_held = %+v %v", op2, err)
	}
	if err := r.FinishOp(ctx, op2, HoldResult{Error: HoldErrGone}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := r.Get(ctx, h.ID); got.State != HoldGone {
		t.Fatalf("state = %s", got.State)
	}
}

// Anything else leaves it open: unknown, never released or captured by guess.
func TestPaymentHold_UnclearAnswersStayOpen(t *testing.T) {
	r := NewPaymentHoldRepo(newHoldDB(t))
	ctx := context.Background()
	h := placedHold(t, r)
	op, _ := r.BeginOp(ctx, h.ID, HoldOpCapture, 4200)
	for _, res := range []HoldResult{{}, {Error: "timeout"}, {OK: true, CapturedMinor: 4100}, {OK: true}} {
		if err := r.FinishOp(ctx, op, res); err != nil {
			t.Fatal(err)
		}
		if got, _, _ := r.Get(ctx, h.ID); got.State != HoldCapturing {
			t.Fatalf("%+v: state = %s, want capturing", res, got.State)
		}
	}
	// A finish of an older event never changes the newer one.
	stale := op
	stale.EventID, stale.Seq = "capture:"+h.ID+":0", 0
	if err := r.FinishOp(ctx, stale, HoldResult{OK: true, CapturedMinor: 4200}); !errors.Is(err, ErrHoldBusy) {
		t.Fatalf("stale finish: %v", err)
	}
}

// Ten screens tap Capture at once: one capture event exists.
func TestPaymentHold_ConcurrentStartsMakeOneEvent(t *testing.T) {
	db := newHoldDB(t)
	r := NewPaymentHoldRepo(db)
	h := placedHold(t, r)
	var wg sync.WaitGroup
	var mu sync.Mutex
	first := 0
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			op, err := r.BeginOp(context.Background(), h.ID, HoldOpCapture, 4200)
			if err == nil && !op.Repeat {
				mu.Lock()
				first++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if first != 1 {
		t.Fatalf("first starts = %d, want 1", first)
	}
}

func TestPaymentHold_OpenListsEverythingNotSettled(t *testing.T) {
	r := NewPaymentHoldRepo(newHoldDB(t))
	ctx := context.Background()
	placedHold(t, r)
	h2 := placedHold(t, r)
	op, _ := r.BeginOp(ctx, h2.ID, HoldOpRelease, 0)
	_ = r.FinishOp(ctx, op, HoldResult{OK: true})
	h3, _ := r.Begin(ctx, PaymentHold{MethodID: "card_x", AmountMinor: 700, Currency: "GBP"}) // still placing: a crash
	open, err := r.Open(ctx)
	if err != nil || len(open) != 2 || open[1].ID != h3.ID {
		t.Fatalf("open = %+v %v", open, err)
	}
	sum, err := r.HeldTotal(ctx, "GBP")
	if err != nil || sum != 5700 {
		t.Fatalf("held total = %d %v, want 5700 (a placing hold may be held)", sum, err)
	}
}
