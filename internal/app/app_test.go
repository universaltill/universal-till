package app

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
)

// drainBackgroundServices must not block past wg reaching zero: a fast
// goroutine finishing well inside the timeout must let Run proceed promptly,
// not wait out the whole bound every time.
func TestDrainBackgroundServices_ReturnsAsSoonAsWgIsDone(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		time.Sleep(20 * time.Millisecond)
		wg.Done()
	}()

	start := time.Now()
	drainBackgroundServices(&wg, logging.L(), 5*time.Second, "background services")
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("drainBackgroundServices took %s, want well under the 5s timeout", elapsed)
	}
}

// Run joins a SECOND, independent WaitGroup the same way (deps.AsyncWork,
// ut-docs#513) — this proves drainBackgroundServices behaves identically for
// any caller, not just the wg it happens to be named after, with a distinct
// label plumbed through to the timeout log line. Deliberately as thin as
// TestDrainBackgroundServices_ReturnsAsSoonAsWgIsDone above: the drain
// mechanism itself (return-on-done, timeout-and-log) is already covered by
// that test and TestDrainBackgroundServices_TimesOutAndLogsWhenWgNeverCompletes
// below — this only guards that a second, differently-labelled caller works
// the same way, which is what ut-docs#513 actually adds.
func TestDrainBackgroundServices_WaitsForAsyncWorkLikeAnyOtherWaitGroup(t *testing.T) {
	var asyncWork sync.WaitGroup
	asyncWork.Add(1)
	go func() {
		time.Sleep(20 * time.Millisecond)
		asyncWork.Done()
	}()

	start := time.Now()
	drainBackgroundServices(&asyncWork, logging.L(), 5*time.Second, "async print/kitchen/invoice work")
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("drainBackgroundServices took %s, want well under the 5s timeout", elapsed)
	}
}

// A service that never joins (ignores ctx cancellation, or a real bug in a
// Start function) must not hang shutdown forever: drainBackgroundServices
// must return once its bound elapses, and log loudly that it gave up rather
// than closing the database silently as if nothing were still running.
func TestDrainBackgroundServices_TimesOutAndLogsWhenWgNeverCompletes(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(1)          // deliberately never Done() — simulates a wedged background service
	t.Cleanup(wg.Done) // let the real goroutine this spawns eventually finish after the test

	start := time.Now()
	drainBackgroundServices(&wg, logging.L(), 100*time.Millisecond, "background services")
	elapsed := time.Since(start)
	if elapsed < 100*time.Millisecond {
		t.Fatalf("drainBackgroundServices returned after %s, before its own 100ms timeout elapsed", elapsed)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("drainBackgroundServices took %s, want close to its 100ms timeout", elapsed)
	}

	found := false
	for _, p := range logging.Recent() {
		if p.Level == "ERROR" && strings.Contains(p.Msg, "background services still running") {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("expected an ERROR log noting background services were still running after timeout")
	}
}

// listenPort feeds the mDNS advertiser's SRV record (ut-docs#264) — it must
// parse a normal ":8080"-style UT_LISTEN_ADDR and fall back sanely rather
// than ever return 0 (mdns.NewMDNSService rejects a zero port outright).
func TestListenPort_ParsesConfiguredPort(t *testing.T) {
	cases := map[string]int{
		":8080":          8080,
		"0.0.0.0:9090":   9090,
		"127.0.0.1:3000": 3000,
		"not-an-address": 8080, // fallback
		"":               8080, // fallback
		":0":             8080, // fallback — a literal 0 is as useless as unparseable
	}
	for addr, want := range cases {
		if got := listenPort(addr); got != want {
			t.Errorf("listenPort(%q) = %d, want %d", addr, got, want)
		}
	}
}

// Run must join its background goroutines on EVERY return path, not just a
// caller-driven ctx cancel. This drives a real boot all the way through
// enroll.Init (config.Init's default marketplace endpoint means a fresh,
// unenrolled till always starts enroll's background registration/signing-key
// loop) and then fails at server.Start's listen step on a deliberately
// unbindable address — an early startup error, with the caller's ctx (never
// cancelled here) still fully live. Before the fix, nothing told enroll's
// loop to stop in this case, so Run's drain would always hit its full 10s
// timeout waiting on a goroutine nothing had cancelled. The drain-timeout
// ERROR log (which a real regression always emits) is the primary proof that
// the internally-derived bgCtx (not the caller's ctx) is what actually stops
// it; the wall-clock bound below is only a backstop on top of that.
func TestRun_JoinsBackgroundGoroutinesOnEarlyServerError(t *testing.T) {
	// Healthy boot (migrations, plugin load, ...) was measured at 10.1-10.3s
	// under -race with a concurrent `go test ./...` (ut-docs#4258), so a
	// wall-clock bound at the bare drain timeout flaked. The drain-timeout
	// ERROR log check below is what catches a bgCtx/join regression,
	// whatever the boot time (a regression measured 19.9s — under this
	// bound — and failed on the log). The wall-clock bound only catches a
	// shutdown that hangs well past every drain.
	//
	// Boot grew with the migration chain (124-134 and more): main and PR
	// runs of the race job now measure 24-25s of boot with five packages in
	// parallel on 4 cores (PR #2790 11:02, #2805 11:33), with no drain
	// timeout logged. The allowance is raised to 30s: still well under a
	// real hang, and the log check above remains the regression signal.
	const bootAllowance = 30 * time.Second

	dataDir := t.TempDir()
	seedMigratedDB(t, dataDir) // ut-docs#7275: boot, not migration, is under test
	t.Setenv("UT_DATA_DIR", dataDir)
	t.Setenv("UT_ENV_FILE", filepath.Join(t.TempDir(), "does-not-exist.env"))
	t.Setenv("UT_AUTH", "off")
	t.Setenv("UT_OPEN_BROWSER", "false")
	t.Setenv("UT_LISTEN_ADDR", "not-a-valid-listen-address") // server.Start fails fast at bind

	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- Run(context.Background()) }() // ctx never cancelled by this test

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Run succeeded despite an unbindable UT_LISTEN_ADDR")
		}
		// Two signals distinguish "a healthy boot that happened to be slow"
		// (a loaded CI runner once took 3.7s of legitimate startup — a plain
		// wall-clock threshold flaked there, 2026-07-31) from the regression
		// this test exists for. A real bgCtx/join regression ALWAYS costs the
		// full drain bound on top of boot time AND logs the drain-timeout
		// error; a slow-but-healthy boot does neither.
		t.Logf("Run returned after %s", time.Since(start))
		if elapsed := time.Since(start); elapsed >= backgroundDrainTimeout+bootAllowance {
			t.Fatalf("Run took %s (>= the %s drain timeout + %s boot allowance) to return a startup error — "+
				"shutdown hung well past the drain bound",
				elapsed, backgroundDrainTimeout, bootAllowance)
		}
		// "still running" (not the more specific "background services still
		// running") deliberately catches a timeout on EITHER of Run's two
		// drains (the background-services wg, or deps.AsyncWork — ut-docs#513)
		// — pages.Init has already run by the time server.Start's bind fails
		// here, so both drains execute during this test's shutdown.
		for _, p := range logging.Recent() {
			if p.Level == "ERROR" && p.At.After(start) &&
				strings.Contains(p.Msg, "still running") {
				t.Fatalf("Run's drain hit its timeout on an early startup error: %s", p.Msg)
			}
		}
	case <-time.After(60 * time.Second):
		t.Fatal("Run did not return within 60s of an unbindable listen address")
	}
}

// TestRun_WaitsForAsyncWorkBeforeClosingDatabase proves the actual wiring
// ut-docs#513 adds: that Run's own shutdown sequence drains deps.AsyncWork
// before its deferred database.Close() runs — not just that
// drainBackgroundServices works correctly for an arbitrary WaitGroup
// (TestDrainBackgroundServices_WaitsForAsyncWorkLikeAnyOtherWaitGroup above)
// or that pages.Init hands back the right *common.Deps instance
// (internal/pages/print_api_test.go's TestInit_ReturnedDepsIsTheSame...).
// Independent review of an earlier draft of this fix found, by deleting the
// wiring in app.go's deferred cleanup and re-running the full suite, that
// every other test in this package and internal/pages stayed green —
// proving neither of those tests actually exercises Run's own shutdown
// path. This one does, by racing a controlled AsyncWork goroutine against
// a real Run() boot-and-shutdown cycle via the pagesInit seam:
//
// pagesInit is swapped for a wrapper that, right after the real pages.Init
// returns, registers an AsyncWork-tracked goroutine sleeping 300ms — long
// enough that every OTHER shutdown step (server.Start's own graceful stop
// with no live connections to wait on, the background-services wg drain —
// everything reacts to bgCtx being cancelled near-instantly) has already
// finished in the buggy case, so a missing AsyncWork drain reliably loses
// this race rather than getting lucky — then queries deps.Db directly and
// reports whatever error it gets. If Run's shutdown drains AsyncWork first
// (the fix), Run cannot return until that goroutine finishes, so the query
// always succeeds regardless of the sleep. If the drain is missing (the
// bug), database.Close() runs while the goroutine is still asleep and its
// query fails with "sql: database is closed".
func TestRun_WaitsForAsyncWorkBeforeClosingDatabase(t *testing.T) {
	dataDir := t.TempDir()
	seedMigratedDB(t, dataDir) // ut-docs#7275: boot, not migration, is under test
	t.Setenv("UT_DATA_DIR", dataDir)
	t.Setenv("UT_ENV_FILE", filepath.Join(t.TempDir(), "does-not-exist.env"))
	t.Setenv("UT_AUTH", "off")
	t.Setenv("UT_OPEN_BROWSER", "false")
	t.Setenv("UT_LISTEN_ADDR", "127.0.0.1:0") // OS-assigned free port — a real, successful bind, unlike the early-error test above

	origPagesInit := pagesInit
	t.Cleanup(func() { pagesInit = origPagesInit })

	initReached := make(chan struct{})
	asyncQueryErr := make(chan error, 1)
	pagesInit = func(ctx, bgCtx context.Context, cfg *config.Config, pm *plugins.Manager, dbConn *sql.DB, catalogRepo *marketplace.CatalogRepository, wg *sync.WaitGroup) (http.Handler, *common.Deps) {
		handler, deps := origPagesInit(ctx, bgCtx, cfg, pm, dbConn, catalogRepo, wg)
		deps.AsyncWork.Add(1)
		go func() {
			defer deps.AsyncWork.Done()
			time.Sleep(300 * time.Millisecond)
			var one int
			asyncQueryErr <- deps.Db.QueryRow("SELECT 1").Scan(&one)
		}()
		close(initReached)
		return handler, deps
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx) }()

	select {
	case <-initReached:
		// pages.Init has returned and the AsyncWork goroutine is registered
		// (Add happened synchronously before the wrapper returned) — safe to
		// trigger shutdown now, deterministically, regardless of how long
		// boot took to get here.
	case <-time.After(30 * time.Second):
		t.Fatal("Run did not reach pages.Init within 30s")
	}
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned an error on a clean shutdown: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Run did not return within 30s of ctx cancellation")
	}

	select {
	case err := <-asyncQueryErr:
		if err != nil {
			t.Fatalf("AsyncWork goroutine's DB query failed after Run returned: %v — "+
				"database.Close() ran before the goroutine finished, meaning Run's shutdown "+
				"did not actually wait for deps.AsyncWork", err)
		}
	case <-time.After(time.Second):
		t.Fatal("AsyncWork goroutine never reported a result after Run returned — it may never have run")
	}
}

// fakePluginShutdowner is a minimal pluginShutdowner double — proof that the
// restart-hook seam Run wires (ut-docs#1616) is testable without a real
// Supervisor, and specifically that it IS Shutdown being called, not just
// that some hook fires (the gap a prior review round found: both
// internal/procrestart's and internal/selfupdate's own tests only proved a
// hook ran, never what it was wired to).
type fakePluginShutdowner struct {
	called  bool
	ctxUsed context.Context
	err     error
}

func (f *fakePluginShutdowner) Shutdown(ctx context.Context) error {
	f.called = true
	f.ctxUsed = ctx
	return f.err
}

func TestStopPluginsBeforeRestart_CallsShutdownBounded(t *testing.T) {
	fake := &fakePluginShutdowner{}
	hook := stopPluginsBeforeRestart(fake, logging.L())

	hook(context.Background())

	if !fake.called {
		t.Fatal("stopPluginsBeforeRestart's hook did not call Shutdown at all")
	}
	if deadline, ok := fake.ctxUsed.Deadline(); !ok {
		t.Fatal("Shutdown was called with a context that has no deadline — a wedged plugin could hang a restart forever")
	} else if remaining := time.Until(deadline); remaining <= 0 || remaining > 5*time.Second {
		t.Fatalf("Shutdown's context deadline is %v from now, want a positive bound of at most 5s", remaining)
	}
}

// A Shutdown error must not panic or block the hook — it's logged (there is
// no caller left to return it to; the hook signature is func(context.Context)
// with no error return) and the restart proceeds regardless.
func TestStopPluginsBeforeRestart_SurvivesShutdownError(t *testing.T) {
	fake := &fakePluginShutdowner{err: errors.New("plugin wedged")}
	hook := stopPluginsBeforeRestart(fake, logging.L())

	hook(context.Background()) // must not panic

	if !fake.called {
		t.Fatal("Shutdown was never called")
	}
}
