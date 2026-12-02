package deliverytimer

import (
	"context"
	"testing"
	"time"
)

// fakeClock: Now is set by the test; After hands back a channel the test fires.
type fakeClock struct {
	now    time.Time
	timers chan chan time.Time
}

func newFake(now time.Time) *fakeClock {
	return &fakeClock{now: now, timers: make(chan chan time.Time, 8)}
}

func (f *fakeClock) Now() time.Time { return f.now }
func (f *fakeClock) After(time.Duration) <-chan time.Time {
	c := make(chan time.Time, 1)
	f.timers <- c
	return c
}

func TestRunner_TicksAtStartOnTimerAndOnNudge(t *testing.T) {
	start := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	clk := newFake(start)
	ticks := make(chan time.Time, 8)
	r := New(30*time.Second, clk, func(_ context.Context, now time.Time) { ticks <- now })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()

	if got := <-ticks; !got.Equal(start) {
		t.Fatalf("start tick at %v, want %v (a restart catches up at once)", got, start)
	}
	timer := <-clk.timers
	later := start.Add(30 * time.Second)
	timer <- later
	if got := <-ticks; !got.Equal(later) {
		t.Fatalf("timer tick at %v, want the timer's time %v", got, later)
	}
	<-clk.timers // the next wait is armed
	clk.now = later.Add(time.Second)
	r.Nudge()
	r.Nudge() // a second nudge while one is pending coalesces, never blocks
	if got := <-ticks; !got.Equal(clk.now) {
		t.Fatalf("nudge tick at %v", got)
	}
	cancel()
	<-done
}

func TestRunner_NilIsSafe(t *testing.T) {
	var r *Runner
	r.Nudge() // a till without the runner (tests, a satellite) must not panic
}
