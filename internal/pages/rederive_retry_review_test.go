package pages

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// retryProbe drives a rederiveRetry by hand: its own "behind the store"
// mark, a recorded wait that does not sleep, and a counted run.
type retryProbe struct {
	stale atomic.Bool
	runs  atomic.Int32
	mu    sync.Mutex
	waits []time.Duration
	r     *rederiveRetry
}

func newRetryProbe(t *testing.T, run func(p *retryProbe, n int32)) *retryProbe {
	t.Helper()
	p := &retryProbe{}
	p.stale.Store(true)
	p.r = &rederiveRetry{
		bg:    t.Context(),
		stale: p.stale.Load,
		wait: func(ctx context.Context, d time.Duration) bool {
			p.mu.Lock()
			p.waits = append(p.waits, d)
			p.mu.Unlock()
			return ctx.Err() == nil
		},
		run: func(context.Context) { run(p, p.runs.Add(1)) },
	}
	return p
}

func (p *retryProbe) waitIdle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for p.r.isRunning() {
		if time.Now().After(deadline) {
			t.Fatal("the retry is still running after 5 s")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// The retry goes on until a run has read the store, and waits longer each
// time: 2 s, 4 s, 8 s, 16 s, then 30 s each.
func TestRederiveRetry_RunsUntilCaughtUpWithGrowingWaits(t *testing.T) {
	p := newRetryProbe(t, func(p *retryProbe, n int32) {
		if n == 7 {
			p.stale.Store(false)
		}
	})
	p.r.start()
	p.waitIdle(t)
	if got := p.runs.Load(); got != 7 {
		t.Fatalf("runs = %d, want 7 (six failed reads, then the one that caught up)", got)
	}
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.waits) != len(want) {
		t.Fatalf("waits = %v, want %v", p.waits, want)
	}
	for i := range want {
		if p.waits[i] != want[i] {
			t.Fatalf("waits = %v, want %v", p.waits, want)
		}
	}
}

// When the retry has caught up it lets go: a later skipped re-derive gets a
// retry of its own, starting again from the short wait.
func TestRederiveRetry_ALaterSkipIsRetriedAgain(t *testing.T) {
	p := newRetryProbe(t, func(p *retryProbe, n int32) { p.stale.Store(false) })
	p.r.start()
	p.waitIdle(t)
	if got := p.runs.Load(); got != 1 {
		t.Fatalf("first retry: runs = %d, want 1", got)
	}
	p.stale.Store(true)
	p.r.start()
	p.waitIdle(t)
	if got := p.runs.Load(); got != 2 {
		t.Fatalf("second retry: runs = %d, want 2 (the first retry never let go)", got)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.waits) != 2 || p.waits[1] != 2*time.Second {
		t.Fatalf("waits = %v, want two waits of 2 s", p.waits)
	}
}

// start() while a retry runs starts no second one.
func TestRederiveRetry_OneAtATime(t *testing.T) {
	release := make(chan struct{})
	p := newRetryProbe(t, func(p *retryProbe, n int32) {
		<-release
		p.stale.Store(false)
	})
	p.r.start()
	for i := 0; i < 20; i++ {
		p.r.start()
	}
	close(release)
	p.waitIdle(t)
	if got := p.runs.Load(); got != 1 {
		t.Fatalf("runs = %d, want 1", got)
	}
}

// Money review, round 2: letting go and looking at the mark is one step. A
// re-derive that fails just as the retry sees "caught up" (it marks the
// state and asks for a retry while the old one is on its way out) must not
// leave the mark with no retry.
func TestRederiveRetry_ASkipWhileTheRetryEndsIsStillRetried(t *testing.T) {
	p := &retryProbe{}
	p.stale.Store(true)
	var raced atomic.Bool
	asked := make(chan struct{})
	p.r = &rederiveRetry{
		bg:   t.Context(),
		wait: func(ctx context.Context, d time.Duration) bool { return ctx.Err() == nil },
		run: func(context.Context) {
			if p.runs.Add(1) >= 1 {
				p.stale.Store(false)
			}
		},
	}
	p.r.stale = func() bool {
		v := p.stale.Load()
		// The retry's last look: it sees "caught up". Right then another
		// re-derive fails: marks the state and asks for a retry.
		if !v && p.runs.Load() == 1 && raced.CompareAndSwap(false, true) {
			p.stale.Store(true)
			go func() {
				defer close(asked)
				p.r.start()
			}()
			time.Sleep(50 * time.Millisecond) // the ask arrives before the old retry has let go
		}
		return v
	}
	p.r.start()
	select {
	case <-asked:
	case <-time.After(5 * time.Second):
		t.Fatal("the second ask never returned")
	}
	deadline := time.Now().Add(5 * time.Second)
	for p.stale.Load() || p.r.isRunning() {
		if time.Now().After(deadline) {
			t.Fatalf("the state stayed marked with no retry running: stale %v, running %v, runs %d", p.stale.Load(), p.r.isRunning(), p.runs.Load())
		}
		time.Sleep(2 * time.Millisecond)
	}
	if got := p.runs.Load(); got != 2 {
		t.Fatalf("runs = %d, want 2", got)
	}
}

// A run that panics does not end the retrying: it is recovered and the
// retry goes on, with the wait still growing.
func TestRederiveRetry_GoesOnAfterAPanic(t *testing.T) {
	p := newRetryProbe(t, func(p *retryProbe, n int32) {
		if n <= 2 {
			panic("re-derive fell over")
		}
		p.stale.Store(false)
	})
	p.r.start()
	deadline := time.Now().Add(5 * time.Second)
	for p.stale.Load() || p.r.isRunning() {
		if time.Now().After(deadline) {
			t.Fatalf("after a panic the state stayed marked: runs %d, running %v", p.runs.Load(), p.r.isRunning())
		}
		time.Sleep(2 * time.Millisecond)
	}
	if got := p.runs.Load(); got != 3 {
		t.Fatalf("runs = %d, want 3", got)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}
	if len(p.waits) != 3 || p.waits[0] != want[0] || p.waits[1] != want[1] || p.waits[2] != want[2] {
		t.Fatalf("waits = %v, want %v", p.waits, want)
	}
}

// The retry belongs to the till's background work: it stops at shutdown,
// in the middle of a wait, runs nothing after it, starts nothing after it,
// and its runs get a context that ends with the till.
func TestRederiveRetry_StopsAtShutdown(t *testing.T) {
	bg, stop := context.WithCancel(t.Context())
	defer stop()
	var stale atomic.Bool
	stale.Store(true)
	var runs atomic.Int32
	waiting := make(chan struct{}, 1)
	r := &rederiveRetry{
		bg:    bg,
		stale: stale.Load,
		wait: func(ctx context.Context, d time.Duration) bool {
			select {
			case waiting <- struct{}{}:
			default:
			}
			return waitOrDone(ctx, time.Hour)
		},
		run: func(context.Context) { runs.Add(1) },
	}
	r.start()
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("the retry never got to its wait")
	}
	stop()
	deadline := time.Now().Add(5 * time.Second)
	for r.isRunning() {
		if time.Now().After(deadline) {
			t.Fatal("the retry kept waiting after shutdown")
		}
		time.Sleep(2 * time.Millisecond)
	}
	if got := runs.Load(); got != 0 {
		t.Fatalf("the retry ran %d time(s) after shutdown", got)
	}
	r.start()
	time.Sleep(20 * time.Millisecond)
	if r.isRunning() || runs.Load() != 0 {
		t.Fatalf("a retry started after shutdown: running %v, runs %d", r.isRunning(), runs.Load())
	}

	// A run's context ends with the till.
	bg2, stop2 := context.WithCancel(t.Context())
	defer stop2()
	got := make(chan context.Context, 1)
	var stale2 atomic.Bool
	stale2.Store(true)
	r2 := &rederiveRetry{
		bg:    bg2,
		stale: stale2.Load,
		wait:  func(ctx context.Context, d time.Duration) bool { return ctx.Err() == nil },
		run: func(c context.Context) {
			select {
			case got <- c:
			default:
			}
			<-c.Done()
			stale2.Store(false)
		},
	}
	r2.start()
	var runCtx context.Context
	select {
	case runCtx = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("no run")
	}
	stop2()
	select {
	case <-runCtx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("the run's context did not end at shutdown")
	}
}

// The real re-derive stops retrying when the till's background context
// ends: the pulled value is not applied afterwards.
func TestRederiveSettings_RetryStopsWithTheBackgroundContext(t *testing.T) {
	_, d := rederiveFixtureWith(t, 30*time.Millisecond, func(stop context.CancelFunc) { stop() })
	time.Sleep(300 * time.Millisecond)
	if got := d.CurrentState().Currency; got != "RWF" {
		t.Fatalf("a retry ran after shutdown: currency %q, want RWF", got)
	}
}

// Money review, round 2: a Settings save refused because the settings are
// being refreshed says so, in the shop's language, with 503: not a plain
// 500 "could not save".
func TestSettingsSave_WhileBehindTheStoreSaysTryAgain(t *testing.T) {
	mux, _ := rederiveFixture(t, time.Hour)
	const want = "Settings are being refreshed. Try again in a moment."
	if got := httpx.T("en", "settings.error.refreshing"); got != want {
		t.Fatalf("settings.error.refreshing = %q", got)
	}
	for _, c := range []struct {
		path string
		form url.Values
	}{
		{"/api/settings/save", url.Values{"currency_display": {"code"}}},
		{"/api/settings/idle-lock", url.Values{"minutes": {"17"}}},
		{"/api/settings/browsing-mode", url.Values{"mode": {common.BrowsingModeAllFilterChips}}},
	} {
		rec := postForm(mux, c.path, c.form, &mgrUser)
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s = %d (%q), want 503", c.path, rec.Code, rec.Body.String())
			continue
		}
		if got := strings.TrimSpace(rec.Body.String()); got != want {
			t.Errorf("%s body = %q, want %q", c.path, got, want)
		}
		if rec.Header().Get("X-UT-Response") != "refused" {
			t.Errorf("%s: the answer is not marked as a refusal, so the card would show the generic banner", c.path)
		}
		if rec.Header().Get("Retry-After") == "" {
			t.Errorf("%s: no Retry-After", c.path)
		}
	}
}

// An additional till that is behind its own store sends nothing to the main
// till: what it would send was built from the old values.
func TestSaveStateThrough_AdditionalTillBehindItsStoreSendsNothing(t *testing.T) {
	main := newSettingsSyncMain(t)
	mux, dp := newSettingsSyncReplica(t, main.srv.URL)
	common.MarkStateStale(dp.Settings, true)
	t.Cleanup(func() { common.MarkStateStale(dp.Settings, false) })

	base := dp.CurrentState()
	st := base
	st.IdleLockMinutes = 17
	if err := saveStateThrough(t.Context(), dp, elevationCheck{}, base, st, nil); !errors.Is(err, common.ErrStateStale) {
		t.Fatalf("saveStateThrough on an additional till behind its store = %v, want ErrStateStale", err)
	}
	rec := postForm(mux, "/api/settings/idle-lock", url.Values{"minutes": {"17"}}, &mgrUser)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("additional till idle-lock while behind = %d (%q), want 503", rec.Code, rec.Body.String())
	}
	if n := main.calls.Load(); n != 0 {
		t.Fatalf("the main till was called %d time(s)", n)
	}
	if got, ok, _ := main.dp.Settings.Get(t.Context(), common.KeyIdleLock); ok && got == "17" {
		t.Fatal("the change reached the main till")
	}
	if got, ok, _ := dp.Settings.Get(t.Context(), common.KeyIdleLock); ok && got == "17" {
		t.Fatal("the change was written on the additional till")
	}

	common.MarkStateStale(dp.Settings, false)
	if rec := postForm(mux, "/api/settings/idle-lock", url.Values{"minutes": {"17"}}, &mgrUser); rec.Code >= 300 {
		t.Fatalf("after catching up = %d (%q)", rec.Code, rec.Body.String())
	}
	if n := main.calls.Load(); n != 1 {
		t.Fatalf("main till calls after catching up = %d, want 1", n)
	}
}

func (r *rederiveRetry) isRunning() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running
}
