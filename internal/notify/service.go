package notify

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/clock"
	"github.com/universaltill/universal-till/internal/logging"
)

// Service implements Notifier over a Store. It does no SQL and no file I/O:
// the memory probe is injected.
type Service struct {
	store Store
	mem   func() (uint64, bool)
	now   func() time.Time
	logf  func(format string, args ...any)
	lim   Limits

	cloudVisible func() bool

	mu          sync.Mutex
	memAt       time.Time
	memLow      bool
	floorLogged bool
}

// NewService returns the Service. mem may be nil (no floor).
func NewService(store Store, mem func() (uint64, bool)) *Service {
	return &Service{
		store: store, mem: mem, now: clock.Now, lim: DefaultLimits(),
		logf:         func(f string, a ...any) { logging.L().Warnf(f, a...) },
		cloudVisible: func() bool { return true },
	}
}

// WithLimits overrides the caps (tests).
func (s *Service) WithLimits(l Limits) *Service { s.lim = l; return s }

// WithClock overrides the clock (tests).
func (s *Service) WithClock(now func() time.Time) *Service { s.now = now; return s }

// WithLog overrides the logger (tests).
func (s *Service) WithLog(f func(string, ...any)) *Service { s.logf = f; return s }

// WithCloudVisible sets whether cloud_notice rows are shown (pages passes the
// store-channel link-out rule). Default true.
func (s *Service) WithCloudVisible(fn func() bool) *Service { s.cloudVisible = fn; return s }

var _ Notifier = (*Service)(nil)

// belowFloor reads the memory probe at most once per memCheckEvery.
func (s *Service) belowFloor(now time.Time) bool {
	if s.mem == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.memAt.IsZero() || now.Sub(s.memAt) >= memCheckEvery {
		avail, ok := s.mem()
		s.memAt = now
		s.memLow = ok && avail < MemFloorBytes
		if !s.memLow {
			s.floorLogged = false
		}
	}
	return s.memLow
}

// BelowFloor reports whether available memory is under the floor (the bell
// then renders empty without querying; ADR-0176 §12).
func (s *Service) BelowFloor() bool { return s.belowFloor(s.now().UTC()) }

func (s *Service) query(v Viewer, now time.Time) Query {
	q := Query{Now: now, Allowed: v.Allowed, CloudVisible: s.cloudVisible()}
	for _, k := range Kinds() {
		if !k.CountsInBadge {
			q.NonCounting = append(q.NonCounting, k.Name)
		}
		if k.Dot {
			q.DotKinds = append(q.DotKinds, k.Name)
		}
	}
	return q
}

// Raise validates the item and stores it. It never panics and never blocks a
// sale: callers run it off the sale path and only log the error.
func (s *Service) Raise(ctx context.Context, it Item) (string, error) {
	k, err := Validate(it)
	if err != nil {
		return "", err
	}
	now := s.now().UTC()
	if s.belowFloor(now) {
		s.mu.Lock()
		first := !s.floorLogged
		s.floorLogged = true
		s.mu.Unlock()
		if first {
			s.logf("notify: below the %d MiB memory floor, notifications are dropped until it recovers", MemFloorBytes>>20)
		}
		return "", ErrBelowFloor
	}
	rec := Record{
		Kind: k.Name, Key: it.Key, Variant: it.Variant, Source: k.Source,
		Severity: it.Severity, Target: it.Target, Pinned: it.Pinned,
		Permission: k.Permission, Supersedes: k.Supersedes,
	}
	if rec.Variant == "" && len(k.Variants) > 0 {
		rec.Variant = k.Variants[0]
	}
	if rec.Severity == "" {
		rec.Severity = k.Severity
	}
	if rec.Target == "" && len(k.Targets) > 0 {
		rec.Target = k.Targets[0]
	}
	if rec.Permission == "" {
		rec.Permission = ViewPermission
	}
	if rec.ParamsJSON, err = paramsJSON(it.Params); err != nil {
		return "", err
	}
	if rec.TargetParams, err = paramsJSON(it.TargetParams); err != nil {
		return "", err
	}
	if k.TTL > 0 {
		rec.ExpiresAt = now.Add(k.TTL)
	}
	id, changed, err := s.store.Upsert(ctx, rec, s.lim, now)
	if err != nil {
		if errors.Is(err, ErrFull) || errors.Is(err, ErrProducerCap) {
			s.logf("notify: dropped %s/%s: %v", k.Name, it.Key, err)
		}
		return "", err
	}
	if changed {
		Touch()
	}
	return id, nil
}

// Resolve deletes the rows of a kind (key "" = all).
func (s *Service) Resolve(ctx context.Context, kind, key string) error {
	n, err := s.store.DeleteKind(ctx, kind, key)
	if err != nil {
		return err
	}
	if n > 0 {
		Touch()
	}
	return nil
}

// ListKeys returns the dedupe keys held for a kind (producers' reconcile).
func (s *Service) ListKeys(ctx context.Context, kind string) ([]string, error) {
	return s.store.ListKeys(ctx, kind)
}

// MarkRead sets read_at once.
func (s *Service) MarkRead(ctx context.Context, id string) error {
	if err := s.store.MarkRead(ctx, id, s.now()); err != nil {
		return err
	}
	Touch()
	return nil
}

// Dismiss refuses pinned, critical and non-dismissible rows.
func (s *Service) Dismiss(ctx context.Context, id string) error {
	row, ok, err := s.store.Row(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	k, _ := Lookup(row.Kind)
	if row.Pinned || row.Severity == SevCritical || !k.Dismissible {
		return ErrNotDismissible
	}
	if err := s.store.Dismiss(ctx, id, s.now()); err != nil {
		return err
	}
	Touch()
	return nil
}

// Undismiss restores a row dismissed within UndoServerWindow.
func (s *Service) Undismiss(ctx context.Context, id string) error {
	if err := s.store.Undismiss(ctx, id, s.now().Add(-UndoServerWindow)); err != nil {
		return err
	}
	Touch()
	return nil
}

// Acknowledge acknowledges a critical row.
func (s *Service) Acknowledge(ctx context.Context, id string) error {
	if err := s.store.Acknowledge(ctx, id, s.now()); err != nil {
		return err
	}
	Touch()
	return nil
}

// MarkAllRead marks the viewer's unread, non-pinned rows read.
func (s *Service) MarkAllRead(ctx context.Context, v Viewer) error {
	now := s.now().UTC()
	if err := s.store.MarkAllRead(ctx, s.query(v, now), now); err != nil {
		return err
	}
	Touch()
	return nil
}

// Count returns the bell's badge.
func (s *Service) Count(ctx context.Context, v Viewer) (Badge, error) {
	return s.store.Count(ctx, s.query(v, s.now().UTC()))
}

// List returns the viewer's rows for a tab.
func (s *Service) List(ctx context.Context, v Viewer, tab Tab) ([]Row, error) {
	return s.store.List(ctx, s.query(v, s.now().UTC()), tab)
}

// Get returns one row if the viewer may see it.
func (s *Service) Get(ctx context.Context, v Viewer, id string) (Row, bool, error) {
	return s.store.Get(ctx, s.query(v, s.now().UTC()), id)
}

// Housekeep deletes local rows past expires_at or read/dismissed over
// LocalRetention ago. Cloud rows are left to the cloud pull.
func (s *Service) Housekeep(ctx context.Context, now time.Time) error {
	n, err := s.store.PurgeLocal(ctx, now.UTC(), LocalRetention)
	if err != nil {
		return fmt.Errorf("notify housekeeping: %w", err)
	}
	if n > 0 {
		Touch()
	}
	return nil
}
