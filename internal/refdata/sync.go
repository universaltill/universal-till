package refdata

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	defaultMinInterval = 24 * time.Hour
	defaultRetryAfter  = 5 * time.Minute
	maxBackoff         = 24 * time.Hour
	maxUnpacked        = 256 << 20
)

// Status is what the status chip shows. State: "" (nothing to say), "downloading".
type Status struct {
	State        string
	Index, Total int
	Current      string
	LastError    string // a short code, never a URL or a token
}

// Syncer downloads the packs the till needs, one at a time, in the background.
type Syncer struct {
	Store *Store
	// Conn returns the cloud connection, nil when the till has no credential,
	// is a demo or is stopped.
	Conn func() *Client
	// Countries lists the countries to hold a pack for, the shop's first.
	Countries func() []string
	// Validate opens a downloaded file and refuses one this till cannot read
	// (data.ValidateRefPack); the SQL lives in internal/data.
	Validate func(path, id string) error
	// Idle reports that nobody is selling right now; the next download waits.
	Idle func() bool
	Now  func() time.Time
	// Wait is time.After in production; tests replace it.
	Wait func(ctx context.Context, d time.Duration) bool
	// MaxPerHour bounds the pack downloads this till starts per hour (0 = 12),
	// so flipping countries on a form cannot hammer the cloud.
	MaxPerHour int

	mu        sync.Mutex
	status    Status
	fails     int
	requested []string // countries asked for by a form, in order; not yet installed or missing
	sent      []time.Time
	wakeCh    chan struct{}
}

const maxRequested = 20

func (s *Syncer) wake() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.wakeCh == nil {
		s.wakeCh = make(chan struct{}, 1)
	}
	return s.wakeCh
}

// Request queues a country's pack for the background download right away (a
// form picked it). It never blocks and never downloads inline; it returns true
// when the pack is queued or already on its way, false when there is nothing
// to wait for (installed, known to have no pack, not a country code).
func (s *Syncer) Request(cc string) bool {
	cc = strings.ToUpper(strings.TrimSpace(cc))
	if len(cc) != 2 || strings.Trim(cc, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" {
		return false
	}
	if s.Store.Available(cc) || s.Store.IsMissing(cc, s.now()) {
		return false
	}
	s.mu.Lock()
	for _, r := range s.requested {
		if r == cc {
			s.mu.Unlock()
			return true
		}
	}
	if len(s.requested) >= maxRequested {
		s.mu.Unlock()
		return false
	}
	s.requested = append(s.requested, cc)
	s.mu.Unlock()
	select {
	case s.wake() <- struct{}{}:
	default:
	}
	return true
}

func (s *Syncer) drop(cc string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, r := range s.requested {
		if r == cc {
			s.requested = append(s.requested[:i], s.requested[i+1:]...)
			return
		}
	}
}

func (s *Syncer) requestedList() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requested...)
}

// allow reports whether one more pack download may start now; when not, the
// time until one may.
func (s *Syncer) allow() (bool, time.Duration) {
	limit := s.MaxPerHour
	if limit <= 0 {
		limit = 12
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.sent[:0]
	for _, t := range s.sent {
		if now.Sub(t) < time.Hour {
			kept = append(kept, t)
		}
	}
	s.sent = kept
	if len(s.sent) >= limit {
		return false, time.Hour - now.Sub(s.sent[0]) + time.Second
	}
	return true, 0
}

func (s *Syncer) noteSent() { s.mu.Lock(); s.sent = append(s.sent, s.now()); s.mu.Unlock() }

// Status is a snapshot for the chip.
func (s *Syncer) Status() Status { s.mu.Lock(); defer s.mu.Unlock(); return s.status }

func (s *Syncer) set(st Status) { s.mu.Lock(); s.status = st; s.mu.Unlock() }

func (s *Syncer) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Run loops until ctx ends: wait for the first check-in to settle, then step.
func (s *Syncer) Run(ctx context.Context, startDelay time.Duration) {
	if !s.waitWake(ctx, startDelay) {
		return
	}
	for {
		if !s.waitWake(ctx, s.Step(ctx)) {
			return
		}
	}
}

// waitWake waits d, or less when a form requests a pack.
func (s *Syncer) waitWake(ctx context.Context, d time.Duration) bool {
	if s.Wait != nil {
		return s.Wait(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	case <-s.wake():
		return true
	}
}

// Step runs one round (manifest if due, then the missing packs) and returns how
// long to wait before the next. It never panics out and never blocks a sale.
func (s *Syncer) Step(ctx context.Context) time.Duration {
	c := (*Client)(nil)
	if s.Conn != nil {
		c = s.Conn()
	}
	if c == nil {
		s.set(Status{})
		return 10 * time.Minute
	}
	asked := s.requestedList()
	idle := s.Idle == nil || s.Idle()
	if !idle && len(asked) == 0 {
		return 30 * time.Second
	}
	st := s.Store.Load()
	now := s.now()
	interval := defaultMinInterval
	if st.Manifest != nil && st.Manifest.MinIntervalSeconds > 0 {
		interval = time.Duration(st.Manifest.MinIntervalSeconds) * time.Second
	}
	if st.Manifest == nil || now.Sub(st.ManifestAt) >= interval || now.Before(st.ManifestAt) {
		if !idle && st.Manifest != nil {
			// A form asked for a pack: the manifest we hold is good enough.
		} else {
			m, etag, notMod, err := c.FetchManifest(ctx, st.ManifestETag)
			if err != nil {
				return s.failed(err, st.Manifest)
			}
			_ = s.Store.Update(func(x *State) {
				x.ManifestAt = now
				if !notMod {
					x.ManifestETag, x.Manifest = etag, &m
				}
			})
			st = s.Store.Load()
		}
	}
	if st.Manifest == nil {
		return interval
	}
	// Order: base, what a form asked for, then the shop's country and the
	// countries already saved on addresses.
	type job struct {
		p     Pack
		asked bool
	}
	need := []string{"base"}
	need = append(need, asked...)
	need = append(need, s.wanted()...)
	var todo []job
	seen := map[string]bool{}
	for _, id := range need {
		if seen[key(id)] {
			continue
		}
		seen[key(id)] = true
		isAsked := id == "base" && len(asked) > 0 // a country needs the base pack too
		for _, a := range asked {
			isAsked = isAsked || a == key(id)
		}
		if id != "base" && s.Store.IsMissing(id, now) {
			s.drop(key(id))
			continue
		}
		p, ok := st.Manifest.Pack(id)
		if !ok {
			if id != "base" {
				s.Store.MarkMissing(id, now) // no pack for it: free text for a day
			}
			s.drop(key(id))
			continue
		}
		if in, have := st.Installed[key(id)]; have && strings.EqualFold(in.SHA256, p.SHA256) && s.Store.Available(id) {
			s.drop(key(id))
			continue
		}
		todo = append(todo, job{p, isAsked})
	}
	for i, j := range todo {
		if !j.asked && s.Idle != nil && !s.Idle() {
			s.set(Status{})
			return 30 * time.Second
		}
		if ok, wait := s.allow(); !ok {
			s.set(Status{})
			return wait
		}
		s.noteSent()
		s.set(Status{State: "downloading", Index: i + 1, Total: len(todo), Current: j.p.ID})
		if err := s.fetchOne(ctx, c, j.p, st.Manifest.Version); err != nil {
			var e *Error
			if errors.As(err, &e) && e.Status == http.StatusNotFound && e.Code == "pack_not_found" && j.p.ID != "base" {
				s.Store.MarkMissing(j.p.ID, s.now())
				s.drop(key(j.p.ID))
				continue
			}
			return s.failed(err, st.Manifest)
		}
		s.drop(key(j.p.ID))
	}
	s.fails = 0
	s.set(Status{})
	next := interval - now.Sub(s.Store.Load().ManifestAt)
	return max(next, time.Hour)
}

// pinned is the shop's own country: never evicted.
func (s *Syncer) pinned() string {
	if w := s.wanted(); len(w) > 0 {
		return w[0]
	}
	return ""
}

func (s *Syncer) wanted() []string {
	if s.Countries == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, c := range s.Countries() {
		if len(out) > MaxCountryPacks {
			break // the shop country plus the cap: more would only evict each other
		}
		c = strings.ToUpper(strings.TrimSpace(c))
		if len(c) == 2 && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}

func (s *Syncer) fetchOne(ctx context.Context, c *Client, p Pack, version string) error {
	part := s.Store.DownloadPath(p.ID)
	if err := os.MkdirAll(filepath.Dir(part), 0o700); err != nil {
		return err
	}
	if err := c.Download(ctx, p, part); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(part), FileName(p.ID)+".tmp")
	if err := gunzipTo(part, tmp); err != nil {
		_ = os.Remove(part)
		_ = os.Remove(tmp)
		return ErrBadPack
	}
	if s.Validate != nil {
		if err := s.Validate(tmp, p.ID); err != nil {
			_ = os.Remove(part)
			_ = os.Remove(tmp)
			return ErrBadPack
		}
	}
	if err := s.Store.Install(p.ID, tmp, p, version, s.now(), s.pinned(), s.wanted()...); err != nil {
		return err
	}
	_ = os.Remove(part)
	return nil
}

func gunzipTo(src, dst string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer zr.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(zr, maxUnpacked+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxUnpacked {
		err = ErrBadPack
	}
	return err
}

// failed maps an error to the wait before the next round (the contract's table).
func (s *Syncer) failed(err error, m *Manifest) time.Duration {
	s.fails++
	code := "offline"
	var e *Error
	if errors.As(err, &e) && e.Code != "" {
		code = e.Code
	}
	s.set(Status{LastError: code})
	if errors.Is(err, ErrBadPack) {
		return s.backoff(m, 0)
	}
	if !errors.As(err, &e) {
		return s.backoff(m, 0)
	}
	switch {
	case e.Status == http.StatusUnauthorized:
		return time.Hour
	case e.Status == http.StatusForbidden, e.Status == http.StatusNotFound,
		e.Status == http.StatusServiceUnavailable && (e.Code == "refdata_not_built"):
		return defaultMinInterval // installed packs only, ask again tomorrow
	case e.Status == http.StatusTooManyRequests, e.Status >= 500, e.Status == 0:
		return s.backoff(m, e.RetryAfter)
	}
	return s.backoff(m, 0)
}

// backoff: the server's Retry-After, else retry_after_seconds; doubling with
// jitter while the failures go on, capped at a day. The first failure follows
// Retry-After exactly and no wait is ever shorter than it.
func (s *Syncer) backoff(m *Manifest, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 && (s.fails <= 1 || retryAfter >= maxBackoff) {
		return min(retryAfter, maxBackoff)
	}
	base := defaultRetryAfter
	if retryAfter > 0 {
		base = retryAfter
	} else if m != nil && m.RetryAfterSeconds > 0 {
		base = time.Duration(m.RetryAfterSeconds) * time.Second
	}
	d := base
	for i := 1; i < s.fails && d < maxBackoff; i++ {
		d *= 2
	}
	d = min(d, maxBackoff)
	return max(d/2+time.Duration(rand.Int63n(int64(d/2)+1)), min(retryAfter, maxBackoff))
}
