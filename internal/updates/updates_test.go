package updates

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
)

// These tests share package-level state (the atomic status, the seam vars, the
// build version) — none of them may use t.Parallel.

// withCheckServer points releasesURL at a local httptest server and pins
// buildinfo.Version, restoring both afterward. No test ever talks to the real
// GitHub API.
func withCheckServer(t *testing.T, version string, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	oldURL, oldVer := releasesURL, buildinfo.Version
	releasesURL = srv.URL
	buildinfo.Version = version
	t.Cleanup(func() {
		releasesURL = oldURL
		buildinfo.Version = oldVer
		srv.Close()
	})
}

func resetState(t *testing.T) {
	t.Helper()
	state.Store(Status{})
	t.Cleanup(func() { state.Store(Status{}) })
}

func TestCurrentZeroBeforeFirstCheck(t *testing.T) {
	resetState(t)
	if got := Current(); got != (Status{}) {
		t.Fatalf("Current() before any check = %+v, want zero", got)
	}
}

func TestCheckNowNewerRelease(t *testing.T) {
	resetState(t)
	withCheckServer(t, "0.1.2", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
			t.Errorf("Accept header = %q", got)
		}
		w.Write([]byte(`{"tag_name":"v0.2.0","html_url":"https://example.test/rel"}`))
	})
	got := CheckNow(context.Background())
	want := Status{Available: true, Latest: "0.2.0", URL: "https://example.test/rel"}
	if got != want {
		t.Fatalf("CheckNow = %+v, want %+v", got, want)
	}
	if Current() != want {
		t.Fatalf("Current after check = %+v, want %+v", Current(), want)
	}
}

func TestCheckNowSameVersionNotAvailable(t *testing.T) {
	resetState(t)
	withCheckServer(t, "0.2.0", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"tag_name":"v0.2.0","html_url":"u"}`))
	})
	got := CheckNow(context.Background())
	if got.Available {
		t.Fatalf("same version reported Available: %+v", got)
	}
	if got.Latest != "0.2.0" {
		t.Fatalf("Latest = %q, want 0.2.0", got.Latest)
	}
}

// A failed check must leave the previously known status in place.
func TestCheckFailuresLeaveStateUntouched(t *testing.T) {
	prior := Status{Available: true, Latest: "9.9.9", URL: "prior"}
	cases := []struct {
		name    string
		handler http.HandlerFunc
	}{
		{"http error", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusForbidden) }},
		{"bad json", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("{not json")) }},
		{"empty tag", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"tag_name":"  ","html_url":"u"}`)) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resetState(t)
			state.Store(prior)
			withCheckServer(t, "0.1.0", c.handler)
			if got := CheckNow(context.Background()); got != prior {
				t.Fatalf("failed check overwrote state: %+v, want %+v", got, prior)
			}
		})
	}
}

func TestCheckOnceUnreachableServer(t *testing.T) {
	resetState(t)
	// Nothing listening → connection refused, state untouched. Port 1 on
	// loopback is refused at once; a closed ephemeral port can be reused by a
	// later listener in the same binary (ut-docs#5080).
	old := releasesURL
	releasesURL = "http://127.0.0.1:1"
	t.Cleanup(func() { releasesURL = old })
	if got := CheckNow(context.Background()); got != (Status{}) {
		t.Fatalf("unreachable server changed state: %+v", got)
	}
}

func TestEnabledFromEnv(t *testing.T) {
	cases := []struct {
		val  string
		want bool
	}{
		{"", true}, // unset/empty → enabled
		{"0", false},
		{"false", false},
		{"FALSE", false},
		{"1", true},
		{"true", true},
		{"garbage", true}, // unparseable → enabled (documented: only explicit falsy disables)
	}
	for _, c := range cases {
		t.Run("val="+c.val, func(t *testing.T) {
			t.Setenv("UT_UPDATE_CHECK", c.val)
			if got := enabledFromEnv(); got != c.want {
				t.Errorf("enabledFromEnv() with %q = %v, want %v", c.val, got, c.want)
			}
		})
	}
}

// Start with checks disabled must return without spawning the checker (so wg
// must stay at zero — Wait returns instantly, and that's correct here since
// no goroutine was ever started). With an already-cancelled context the
// boot-wait goroutine exits on ctx.Done — and must actually register with wg
// first, or a caller waiting on wg would never notice it was ever running.
// Neither timer branch (30s boot wait elapsing, 24h ticker) is exercisable in
// a unit test without a fake clock — deliberately left uncovered rather than
// faked.
func TestStartDisabledAndCancelled(t *testing.T) {
	t.Setenv("UT_UPDATE_CHECK", "0")
	var disabledWG sync.WaitGroup
	Start(context.Background(), &disabledWG) // must be a no-op
	if !waitImmediately(&disabledWG) {
		t.Fatal("disabled Start registered a goroutine it never started")
	}

	// Not pre-cancelled this time: the goroutine must actually be running
	// (blocked in its own select) when we check, so a missing wg.Add can't
	// vacuously pass by racing an already-done ctx.
	t.Setenv("UT_UPDATE_CHECK", "1")
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	Start(ctx, &wg)
	if waitWithin(&wg, 150*time.Millisecond) {
		t.Fatal("wg.Wait() returned before ctx was even cancelled — checker goroutine not tracked")
	}
	cancel()
	if !waitWithin(&wg, 2*time.Second) {
		t.Fatal("Start's checker goroutine did not join wg within 2s of ctx cancel")
	}
}

// waitImmediately reports whether wg.Wait() returns without blocking at all.
func waitImmediately(wg *sync.WaitGroup) bool {
	return waitWithin(wg, 20*time.Millisecond)
}

func waitWithin(wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func TestNewer(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"0.1.3", "0.1.2", true},
		{"0.1.2", "0.1.2", false},
		{"0.1.2", "0.1.3", false},
		{"1.0.0", "0.9.9", true},
		{"0.2.0", "0.1.9", true},
		{"0.1.10", "0.1.9", true}, // numeric, not lexical
		{"0.1.3", "dev", true},    // any release beats a dev build
		{"0.1.3", "", true},
		// Prerelease suffixes (ut-docs#2759): a release beats its own
		// release candidates, rcs order among themselves, and a bare numeric
		// part still wins over any suffix on a lower version.
		{"0.22.2", "0.22.2-rc1", true},
		{"0.22.2-rc1", "0.22.2", false},
		{"0.22.2-rc2", "0.22.2-rc1", true},
		{"0.22.2-rc10", "0.22.2-rc9", true},
		{"0.22.2-rc1", "0.22.2-rc1", false},
		{"0.22.3-rc1", "0.22.2", true},
		{"0.22.2+build5", "0.22.2", false}, // build metadata never orders
	}
	for _, c := range cases {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%q,%q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// ADR-0194 §2.3 / ut-docs#6388: store channels never contact GitHub.
func TestCheckNow_NoRequestOnStoreChannels(t *testing.T) {
	for _, c := range []buildinfo.InstallChannel{buildinfo.ChannelPlay, buildinfo.ChannelAppStore} {
		t.Run(string(c), func(t *testing.T) {
			resetState(t)
			t.Cleanup(buildinfo.OverrideChannelForTest(c))
			hits := 0
			withCheckServer(t, "0.1.2", func(w http.ResponseWriter, r *http.Request) {
				hits++
				w.Write([]byte(`{"tag_name":"v9.9.9","html_url":"https://example.test/rel"}`))
			})
			if got := CheckNow(context.Background()); got != (Status{}) {
				t.Fatalf("CheckNow = %+v, want zero status", got)
			}
			if hits != 0 {
				t.Fatalf("%d request(s) made on %s", hits, c)
			}
			if Enabled() {
				t.Fatalf("Enabled() true on %s", c)
			}
		})
	}
	for _, c := range []buildinfo.InstallChannel{buildinfo.ChannelSideload, buildinfo.ChannelDirect} {
		t.Run(string(c)+"_checks", func(t *testing.T) {
			resetState(t)
			t.Cleanup(buildinfo.OverrideChannelForTest(c))
			withCheckServer(t, "0.1.2", func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte(`{"tag_name":"v0.2.0","html_url":"https://example.test/rel"}`))
			})
			if !CheckNow(context.Background()).Available {
				t.Fatal("update check must still work on " + string(c))
			}
		})
	}
}

// ut-docs#6958: version-only judgement of "installing target over running
// cannot move the DB below its applied schema".
func TestSchemaSafe(t *testing.T) {
	cases := []struct {
		target, running string
		want            bool
	}{
		{"0.36.3", "0.0.0-6955", false},
		{"0.36.3", "0.36.3-nightly.20261120.abc", false},
		{"0.36.4", "0.36.3-nightly.20261120.abc", false},
		{"0.37.0", "0.37.0-rc1", false},
		{"0.36.3", "0.36.2", true},
		{"v0.36.3", "v0.36.2", true},
		{"0.36.3", "dev", true},
		{"0.36.3", "", true},
		{"0.36.3", "0.36.2+build.5", true},
		{"0.37.0-rc1", "0.36.2", false},
	}
	for _, tc := range cases {
		if got := SchemaSafe(tc.target, tc.running); got != tc.want {
			t.Errorf("SchemaSafe(%q, %q) = %v, want %v", tc.target, tc.running, got, tc.want)
		}
	}
}

func TestCheckNowHeldBackForPreReleaseBuild(t *testing.T) {
	resetState(t)
	withCheckServer(t, "0.0.0-6955", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"tag_name":"v0.36.3","html_url":"u"}`))
	})
	got := CheckNow(context.Background())
	if got.Available || !got.HeldBack || got.Latest != "0.36.3" {
		t.Fatalf("CheckNow = %+v, want Available=false HeldBack=true Latest=0.36.3", got)
	}
}

func TestCheckNowPlainReleaseNotHeldBack(t *testing.T) {
	resetState(t)
	withCheckServer(t, "0.36.2", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"tag_name":"v0.36.3","html_url":"u"}`))
	})
	got := CheckNow(context.Background())
	if !got.Available || got.HeldBack {
		t.Fatalf("CheckNow = %+v, want Available=true HeldBack=false", got)
	}
}

// ut-docs#6387: a subscriber hears every stored status; a panicking one never
// stops the check or the other subscribers; the same name replaces.
func TestStatusHooksRunAfterCheckAndSurvivePanics(t *testing.T) {
	resetState(t)
	withCheckServer(t, "0.1.2", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"tag_name":"v0.2.0","html_url":"u"}`))
	})
	var got []Status
	SetStatusHook("panics", func(Status) { panic("boom") })
	SetStatusHook("records", func(s Status) { got = append(got, s) })
	t.Cleanup(func() { SetStatusHook("panics", nil); SetStatusHook("records", nil) })
	CheckNow(context.Background())
	if len(got) != 1 || got[0].Latest != "0.2.0" || !got[0].Available {
		t.Fatalf("hook saw %+v, want one Available 0.2.0 status", got)
	}
	SetStatusHook("records", func(Status) { t.Error("the replaced hook must not run") })
	SetStatusHook("records", func(s Status) { got = append(got, s) })
	CheckNow(context.Background())
	if len(got) != 2 {
		t.Fatalf("replacement hook ran %d times in total, want 2", len(got))
	}
}
