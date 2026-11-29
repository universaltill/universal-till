package tse

import (
	"context"
	"sync"
	"time"
)

// DefaultTimeSyncInterval is the vendor's proposed resync interval
// (GetTimeSyncInterval = 1800 s, ADR-0229 Decision 4 rule 9).
const DefaultTimeSyncInterval = 1800 * time.Second

// DefaultMaxForwardJump is how far the wall clock may run ahead of the
// monotonic clock between two syncs before the time is called implausible.
const DefaultMaxForwardJump = 10 * time.Minute

// TimeSyncOptions configures a TimeSync.
type TimeSyncOptions struct {
	// TimeAdminPIN authenticates the unattended time update. It comes from
	// the sealed credential store (ADR-0045), never from settings.
	TimeAdminPIN Secret
	Interval     time.Duration // default DefaultTimeSyncInterval
	MaxForward   time.Duration // default DefaultMaxForwardJump
	Now          func() time.Time
	// Mono reads a monotonic clock that is independent of the wall clock
	// (default: time.Since a start point). Tests inject it.
	Mono  func() time.Duration
	After func(time.Duration) <-chan time.Time
}

// TimeSync sets the TSE clock after every power-up/open and about every
// 1800 s while running. The TSE has no clock and no battery; no transaction
// may start before the time is set (clock_not_set).
type TimeSync struct {
	d        Device
	opt      TimeSyncOptions
	mu       sync.Mutex
	last     time.Time     // last time we pushed
	lastMono time.Duration // monotonic reading at that push
	rebased  int           // forward gaps accepted as a device sleep
	sign     time.Time     // last signed time we were told about
	err      error
}

// NewTimeSync builds a scheduler.
func NewTimeSync(d Device, opt TimeSyncOptions) *TimeSync {
	if opt.Interval <= 0 {
		opt.Interval = DefaultTimeSyncInterval
	}
	if opt.MaxForward <= 0 {
		opt.MaxForward = DefaultMaxForwardJump
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Mono == nil {
		start := time.Now()
		opt.Mono = func() time.Duration { return time.Since(start) }
	}
	if opt.After == nil {
		opt.After = time.After
	}
	return &TimeSync{d: d, opt: opt}
}

// NoteSigned records the log time of the latest signature so a till clock
// that falls behind it is refused.
func (s *TimeSync) NoteSigned(t time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.After(s.sign) {
		s.sign = t
	}
}

// LastError is the most recent sync failure, nil after a success.
func (s *TimeSync) LastError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// SyncNow plausibility-checks the till clock and pushes it as TimeAdmin. The
// driver never "fixes" an implausible clock silently: it returns
// KindClockImplausible, a hard-gate state.
func (s *TimeSync) SyncNow(ctx context.Context) error {
	now := s.opt.Now()
	mono := s.opt.Mono()
	s.mu.Lock()
	last, lastMono, sign := s.last, s.lastMono, s.sign
	s.mu.Unlock()
	if err := s.plausible(now, mono, last, lastMono, sign); err != nil {
		s.setErr(err)
		return err
	}
	err := WithAuth(ctx, s.d, UserTimeAdmin, s.opt.TimeAdminPIN, func() error {
		return s.d.UpdateTime(ctx, now)
	})
	if err == nil {
		s.mu.Lock()
		s.last, s.lastMono = now, mono
		s.mu.Unlock()
	}
	s.setErr(err)
	return err
}

func (s *TimeSync) setErr(err error) {
	s.mu.Lock()
	s.err = err
	s.mu.Unlock()
}

// String never prints the TimeAdmin PIN (ADR-0229 Decision 4 rule 4).
func (s *TimeSync) String() string { return "tse.TimeSync{TimeAdminPIN: " + redacted + "}" }

// GoString mirrors String for %#v.
func (s *TimeSync) GoString() string { return s.String() }

// Rebased counts forward gaps accepted as a device sleep (diagnostics).
func (s *TimeSync) Rebased() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rebased
}

func (s *TimeSync) plausible(now time.Time, mono time.Duration, last time.Time, lastMono time.Duration, sign time.Time) error {
	bad := func(why string) error {
		return &Error{Kind: KindClockImplausible, Op: "TimeSync", Detail: why, RemainingTries: -1}
	}
	if !sign.IsZero() && now.Before(sign) {
		return bad("till clock is before the last signed time")
	}
	if !last.IsZero() {
		if now.Before(last) {
			return bad("till clock moved backwards")
		}
		// Wall delta ahead of the monotonic delta by more than MaxForward
		// is a device sleep (the monotonic clock stops while the tablet
		// suspends; a doze or a closed lid can last hours), not a fault:
		// re-base on the new wall time instead of refusing every later tick
		// until restart (ut-docs#7327 review I7). What stays refused is the
		// direction that matters for a fiscal log: backwards, and before the
		// last signed time (both checked above and always).
		wall := now.Round(0).Sub(last.Round(0)) // Round(0) strips the monotonic reading: wall time only
		if wall-(mono-lastMono) > s.opt.MaxForward {
			s.mu.Lock()
			s.rebased++
			s.mu.Unlock()
		}
	}
	return nil
}

// Run syncs once immediately (power-up / open) and then every Interval until
// ctx ends. A failed sync is recorded in LastError and retried at the next
// tick; callers read LastError and Health for the hard gate.
func (s *TimeSync) Run(ctx context.Context) error {
	_ = s.SyncNow(ctx)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.opt.After(s.opt.Interval):
			_ = s.SyncNow(ctx)
		}
	}
}
