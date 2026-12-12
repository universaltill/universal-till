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

	mu     sync.Mutex
	status Status
	fails  int
}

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
	if !s.wait(ctx, startDelay) {
		return
	}
	for {
		if !s.wait(ctx, s.Step(ctx)) {
			return
		}
	}
}

func (s *Syncer) wait(ctx context.Context, d time.Duration) bool {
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
	if s.Idle != nil && !s.Idle() {
		return 30 * time.Second
	}
	st := s.Store.Load()
	now := s.now()
	interval := defaultMinInterval
	if st.Manifest != nil && st.Manifest.MinIntervalSeconds > 0 {
		interval = time.Duration(st.Manifest.MinIntervalSeconds) * time.Second
	}
	if st.Manifest == nil || now.Sub(st.ManifestAt) >= interval || now.Before(st.ManifestAt) {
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
	if st.Manifest == nil {
		return interval
	}
	need := []string{"base"}
	for _, cc := range s.wanted() {
		need = append(need, cc)
	}
	var todo []Pack
	for _, id := range need {
		p, ok := st.Manifest.Pack(id)
		if !ok {
			continue // no pack for it (e.g. no cities): free text stays
		}
		if in, have := st.Installed[key(id)]; have && strings.EqualFold(in.SHA256, p.SHA256) && s.Store.Available(id) {
			continue
		}
		todo = append(todo, p)
	}
	for i, p := range todo {
		if s.Idle != nil && !s.Idle() {
			s.set(Status{})
			return 30 * time.Second
		}
		s.set(Status{State: "downloading", Index: i + 1, Total: len(todo), Current: p.ID})
		if err := s.fetchOne(ctx, c, p, st.Manifest.Version); err != nil {
			return s.failed(err, st.Manifest)
		}
	}
	s.fails = 0
	s.set(Status{})
	next := interval - now.Sub(s.Store.Load().ManifestAt)
	return max(next, time.Hour)
}

func (s *Syncer) wanted() []string {
	if s.Countries == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, c := range s.Countries() {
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
	if err := s.Store.Install(p.ID, tmp, p, version, s.now(), s.wanted()...); err != nil {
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

// backoff: the server's Retry-After, else retry_after_seconds doubling with
// jitter, capped at a day.
func (s *Syncer) backoff(m *Manifest, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		return min(retryAfter, maxBackoff)
	}
	base := defaultRetryAfter
	if m != nil && m.RetryAfterSeconds > 0 {
		base = time.Duration(m.RetryAfterSeconds) * time.Second
	}
	d := base
	for i := 1; i < s.fails && d < maxBackoff; i++ {
		d *= 2
	}
	d = min(d, maxBackoff)
	return d/2 + time.Duration(rand.Int63n(int64(d/2)+1))
}
