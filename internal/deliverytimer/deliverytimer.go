// Package deliverytimer runs a periodic job on the till's own clock with no
// network: the delivery kitchen-ticket printer (ADR-0215 Decision 2
// "scheduled orders": the till prints the ticket at scheduled_start_at, so it
// works offline; ut-docs#6988 T2). It ticks once at start (a till switched off
// catches up at once), then every interval and whenever nudged (a channel
// order was just applied). The job itself is idempotent (it claims what it
// prints in the database), so an extra tick never double prints.
package deliverytimer

import (
	"context"
	"time"
)

// Clock is the injected time source: production uses SystemClock, tests a
// fake whose After the test fires (no sleeping in tests).
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// SystemClock is the real clock.
type SystemClock struct{}

func (SystemClock) Now() time.Time                         { return time.Now() }
func (SystemClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Runner calls Tick with the clock's time at start, after every Interval and
// on Nudge.
type Runner struct {
	interval time.Duration
	clock    Clock
	tick     func(ctx context.Context, now time.Time)
	nudge    chan struct{}
}

// New builds a Runner; interval <= 0 means 30 seconds.
func New(interval time.Duration, clock Clock, tick func(ctx context.Context, now time.Time)) *Runner {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	if clock == nil {
		clock = SystemClock{}
	}
	return &Runner{interval: interval, clock: clock, tick: tick, nudge: make(chan struct{}, 1)}
}

// Nudge asks for a tick now. Never blocks; nudges while one is pending
// coalesce. Safe on a nil Runner.
func (r *Runner) Nudge() {
	if r == nil {
		return
	}
	select {
	case r.nudge <- struct{}{}:
	default:
	}
}

// Run blocks until ctx is done.
func (r *Runner) Run(ctx context.Context) {
	r.tick(ctx, r.clock.Now())
	for {
		wait := r.clock.After(r.interval)
		select {
		case <-ctx.Done():
			return
		case now := <-wait:
			r.tick(ctx, now)
		case <-r.nudge:
			r.tick(ctx, r.clock.Now())
		}
	}
}
