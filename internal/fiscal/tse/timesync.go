package tse

import (
	"context"
	"sync"
	"time"
)

// DefaultTimeSyncInterval is the vendor's proposed resync interval
// (GetTimeSyncInterval = 1800 s, ADR-0229 Decision 4 rule 9).
const DefaultTimeSyncInterval = 1800 * time.Second

// TimeSyncOptions configures a TimeSync.
type TimeSyncOptions struct {
	// TimeAdminPIN authenticates the unattended time update. It comes from
	// the sealed credential store (ADR-0045), never from settings.
	TimeAdminPIN Secret
	Now          func() time.Time
}

// TimeSync sets the TSE clock after every power-up/open and about every
// 1800 s while running. The TSE has no clock and no battery; no transaction
// may start before the time is set (clock_not_set).
type TimeSync struct {
	d    Device
	opt  TimeSyncOptions
	mu   sync.Mutex
	last time.Time // last time we pushed
	sign time.Time // last signed time we were told about
}

// NewTimeSync builds the clock pusher; the signing device service decides when.
func NewTimeSync(d Device, opt TimeSyncOptions) *TimeSync {
	if opt.Now == nil {
		opt.Now = time.Now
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

// SyncNow plausibility-checks the till clock and pushes it as TimeAdmin. The
// driver never "fixes" an implausible clock silently: it returns
// KindClockImplausible, a hard-gate state.
func (s *TimeSync) SyncNow(ctx context.Context) error {
	now := s.opt.Now()
	s.mu.Lock()
	last, sign := s.last, s.sign
	s.mu.Unlock()
	if err := s.plausible(now, last, sign); err != nil {
		return err
	}
	err := WithAuth(ctx, s.d, UserTimeAdmin, s.opt.TimeAdminPIN, func() error {
		return s.d.UpdateTime(ctx, now)
	})
	if err == nil {
		s.mu.Lock()
		s.last = now
		s.mu.Unlock()
	}
	return err
}

// String never prints the TimeAdmin PIN (ADR-0229 Decision 4 rule 4).
func (s *TimeSync) String() string { return "tse.TimeSync{TimeAdminPIN: " + redacted + "}" }

// GoString mirrors String for %#v.
func (s *TimeSync) GoString() string { return s.String() }

func (s *TimeSync) plausible(now, last, sign time.Time) error {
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
		// A forward jump is never refused: the monotonic clock stops while a
		// tablet suspends, so a doze or a closed lid can leave the wall clock
		// hours ahead, and refusing it would latch every later tick until
		// restart (ut-docs#7327 review I7). What stays refused is the
		// direction that matters for a fiscal log: backwards, and before the
		// last signed time.
	}
	return nil
}
