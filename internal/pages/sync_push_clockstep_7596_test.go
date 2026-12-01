package pages

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// ut-docs#7596: a replica whose clock steps back must still push the sales it
// completes afterwards; selection is "not yet accepted", not "after a cursor".
// Fixed dates are far outside the 60-day fixture window (guard-fixed-dates).

func clockStepQueued(t *testing.T, ctx context.Context, repo *data.POSRepo) int {
	t.Helper()
	n, err := countQueuedSales(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func clockStepProblems() int {
	n := 0
	for _, p := range logging.Recent() {
		if p.Key == ClockSteppedBackProblemKey {
			n++
		}
	}
	return n
}

func TestSyncPushSales_ClockStepBack_StrandedSaleIsPushed_7596(t *testing.T) {
	ctx := context.Background()
	logging.ResetRecent()
	t.Cleanup(func() { logging.ResolveProblems(ClockSteppedBackProblemKey); logging.ResetRecent() })
	T := time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC)
	pdp, rdp, push := pushSettleHarness(t, T)
	repo := data.NewPOSRepo(rdp.Db)

	seedLocalSale(t, rdp, "cs-a", "R-cs-a", T.Format(time.RFC3339))
	salesPushNow = func() time.Time { return T.Add(6 * time.Second) }
	push()
	if n := primarySaleCount(t, pdp, "cs-%"); n != 1 || clockStepQueued(t, ctx, repo) != 0 {
		t.Fatalf("after A: primary=%d queue=%d, want 1/0", n, clockStepQueued(t, ctx, repo))
	}
	if clockStepProblems() != 0 {
		t.Fatal("a forward sequence raised the clock-step Problem")
	}

	back := T.Add(-40 * time.Minute)
	seedLocalSale(t, rdp, "cs-b", "R-cs-b", back.Format(time.RFC3339))
	if q := clockStepQueued(t, ctx, repo); q != 1 {
		t.Fatalf("stranded sale B: queue depth = %d, want 1", q)
	}
	salesPushNow = func() time.Time { return back.Add(6 * time.Second) }
	push()
	if n := primarySaleCount(t, pdp, "cs-%"); n != 2 || clockStepQueued(t, ctx, repo) != 0 {
		t.Fatalf("after B: primary=%d queue=%d, want 2/0", n, clockStepQueued(t, ctx, repo))
	}
	// AC11: exactly one open Problem; a second back-dated sale adds none.
	if !logging.HasOpenProblem(ClockSteppedBackProblemKey) || clockStepProblems() != 1 {
		t.Fatalf("clock-step Problem: open=%v entries=%d, want open and 1", logging.HasOpenProblem(ClockSteppedBackProblemKey), clockStepProblems())
	}
	seedLocalSale(t, rdp, "cs-c", "R-cs-c", back.Add(time.Minute).Format(time.RFC3339))
	salesPushNow = func() time.Time { return back.Add(time.Minute + 6*time.Second) }
	push()
	if n := primarySaleCount(t, pdp, "cs-%"); n != 3 {
		t.Fatalf("second back-dated sale: primary has %d, want 3", n)
	}
	if clockStepProblems() != 1 {
		t.Fatalf("second back-dated sale raised another Problem (%d entries)", clockStepProblems())
	}
}

// A sale stamped a second before an already-sent one (inside the settle
// window) is still pushed and is not a clock step.
func TestSyncPushSales_SmallStepBackAndSameSecondRaiseNoProblem_7596(t *testing.T) {
	ctx := context.Background()
	logging.ResetRecent()
	t.Cleanup(func() { logging.ResolveProblems(ClockSteppedBackProblemKey); logging.ResetRecent() })
	T := time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC)
	pdp, rdp, push := pushSettleHarness(t, T.Add(10*time.Second))
	repo := data.NewPOSRepo(rdp.Db)
	seedLocalSale(t, rdp, "sm-zzz", "R-sm-zzz", T.Format(time.RFC3339))
	push()
	seedLocalSale(t, rdp, "sm-aaa", "R-sm-aaa", T.Format(time.RFC3339))                     // same second, smaller id
	seedLocalSale(t, rdp, "sm-back", "R-sm-back", T.Add(-time.Second).Format(time.RFC3339)) // 1s back
	push()
	if n := primarySaleCount(t, pdp, "sm-%"); n != 3 || clockStepQueued(t, ctx, repo) != 0 {
		t.Fatalf("primary=%d queue=%d, want 3/0", n, clockStepQueued(t, ctx, repo))
	}
	if clockStepProblems() != 0 {
		t.Fatalf("a small step / same-second sale raised the Problem (%d)", clockStepProblems())
	}
}

// Several back-dated sales spanning a batch boundary (size 2) reach the
// primary exactly once each.
func TestSyncPushSales_ClockStepBack_ManySalesAcrossBatches_7596(t *testing.T) {
	ctx := context.Background()
	T := time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC)
	pdp, rdp, push := pushSettleHarness(t, T.Add(6*time.Second))
	repo := data.NewPOSRepo(rdp.Db)
	seedLocalSale(t, rdp, "mb-a", "R-mb-a", T.Format(time.RFC3339))
	push()
	if err := rdp.Settings.Set(ctx, "sync.push_batch_size", "2"); err != nil {
		t.Fatal(err)
	}
	back := T.Add(-time.Hour)
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("mb-b%d", i)
		seedLocalSale(t, rdp, id, "R-"+id, back.Add(time.Duration(i)*time.Second).Format(time.RFC3339))
	}
	for i := 0; i < 5 && clockStepQueued(t, ctx, repo) > 0; i++ {
		push()
	}
	if q := clockStepQueued(t, ctx, repo); q != 0 {
		t.Fatalf("queue = %d, want 0", q)
	}
	for _, id := range []string{"mb-a", "mb-b0", "mb-b1", "mb-b2", "mb-b3", "mb-b4"} {
		if n := primarySaleCount(t, pdp, id); n != 1 {
			t.Fatalf("%s on primary %d times, want 1", id, n)
		}
	}
}

// AC3: a stranded sale is counted and replayed by the re-join replay.
func TestReplayUnsentJournal_SendsStrandedBackdatedSale_7596(t *testing.T) {
	r := newPushRig(t)
	ctx := context.Background()
	repo := data.NewPOSRepo(r.replicaDp.Db)
	T := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	seedLocalSale(t, r.replicaDp, "rs-a", "R-rs-a", T.Format(time.RFC3339))
	if err := repo.MarkSalesPushed(ctx, []string{"rs-a"}, T); err != nil {
		t.Fatal(err)
	}
	if err := r.replicaDp.Settings.Set(ctx, "sync.push_cursor", T.Format(time.RFC3339)+"|rs-a"); err != nil {
		t.Fatal(err)
	}
	r.fake.limit.Store(1 << 30)
	seedLocalSale(t, r.replicaDp, "rs-b", "R-rs-b", T.Add(-40*time.Minute).Format(time.RFC3339))
	if n := countUnsentSales(ctx, r.replicaDp); n != 1 {
		t.Fatalf("countUnsentSales = %d, want 1", n)
	}
	out, err := replayUnsentJournal(ctx, r.replicaDp, r.client, r.srv.URL, "token-abc", "")
	if err != nil {
		t.Fatal(err)
	}
	if out.Sales != 1 || !r.onPrimary(t, "rs-b") || r.onPrimary(t, "rs-a") {
		t.Fatalf("replay sent %d; rs-b on primary=%v", out.Sales, r.onPrimary(t, "rs-b"))
	}
	// The replay never marks (a join can still fail after it): rs-b stays queued.
	if n := countUnsentSales(ctx, r.replicaDp); n != 1 {
		t.Fatalf("unsent after replay = %d, want 1 (the replay must not mark)", n)
	}
}

// AC4: a back-dated sale refused alone (413) is held and stays counted.
func TestSyncPush413_BackdatedOversizedSaleIsHeldAndCounted_7596(t *testing.T) {
	r := newPushRig(t)
	ctx := context.Background()
	repo := data.NewPOSRepo(r.replicaDp.Db)
	noKicks(t)
	base := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	seedLocalSale(t, r.replicaDp, "bd-a", "R-bd-a", base.Format(time.RFC3339))
	if err := repo.MarkSalesPushed(ctx, []string{"bd-a"}, base); err != nil {
		t.Fatal(err)
	}
	r.seedBig(t, "bd-big", base.Add(-time.Hour), 20*r.oneSale)
	r.fake.limit.Store(int64(3 * r.oneSale))
	for i := 0; i < 3; i++ {
		r.tick()
	}
	if r.onPrimary(t, "bd-big") {
		t.Fatal("oversized sale reached the primary")
	}
	if r.setting("sync.push_held_sale") != "bd-big" {
		t.Fatalf("held = %q, want bd-big", r.setting("sync.push_held_sale"))
	}
	if q := r.queued(t); q != 1 {
		t.Fatalf("queued = %d, want 1", q)
	}
}

// Review F3: the Problem resolves once a fully accepted push holds no
// back-dated sale (the clock is right again), so a later step back is
// reported again instead of staying silent until the process restarts.
func TestSyncPushSales_ClockStepBack_ProblemResolvesWhenClockRecovers_7596(t *testing.T) {
	logging.ResetRecent()
	t.Cleanup(func() { logging.ResolveProblems(ClockSteppedBackProblemKey); logging.ResetRecent() })
	T := time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC)
	_, rdp, push := pushSettleHarness(t, T)
	seedLocalSale(t, rdp, "rc-a", "R-rc-a", T.Format(time.RFC3339))
	salesPushNow = func() time.Time { return T.Add(6 * time.Second) }
	push()

	back := T.Add(-40 * time.Minute)
	seedLocalSale(t, rdp, "rc-b", "R-rc-b", back.Format(time.RFC3339))
	salesPushNow = func() time.Time { return back.Add(6 * time.Second) }
	push()
	if !logging.HasOpenProblem(ClockSteppedBackProblemKey) {
		t.Fatal("step back raised no Problem")
	}

	// The clock is right again: a sale after the high-water mark is pushed.
	later := T.Add(time.Hour)
	seedLocalSale(t, rdp, "rc-c", "R-rc-c", later.Format(time.RFC3339))
	salesPushNow = func() time.Time { return later.Add(6 * time.Second) }
	push()
	if logging.HasOpenProblem(ClockSteppedBackProblemKey) {
		t.Fatal("the Problem stayed open after the clock recovered")
	}

	// A later step back is reported again.
	again := later.Add(-time.Hour)
	seedLocalSale(t, rdp, "rc-d", "R-rc-d", again.Format(time.RFC3339))
	salesPushNow = func() time.Time { return again.Add(6 * time.Second) }
	push()
	if !logging.HasOpenProblem(ClockSteppedBackProblemKey) {
		t.Fatal("a second step back was not reported")
	}
}
