// Package procrestart restarts the running till process in place — the same
// PID, the same argv and environment — after a short delay that lets the
// HTTP response which asked for it flush first.
//
// Why this exists (ut-docs#1550): joining a primary (internal/pages'
// completeJoin) stages a downloaded database snapshot via
// db.StageRestoreFromReader, and db.ApplyPendingRestore only ever runs once,
// before db.Open() at process startup (internal/app/app.go). The process
// genuinely has to restart for the join to take effect — that is structural,
// not cosmetic — and a Pi kiosk operator has no shell to do it from, which
// left the "joined — restart this till to finish" screen a real dead end.
//
// The mechanism is a deliberate, independent copy of the one
// internal/selfupdate has used in production since its first release:
// syscall.Exec of the current executable (reexec_unix.go). Because exec
// replaces the image in the SAME process, the data-directory lock
// (internal/db/lock.go) and the listening socket are both released through
// their CLOEXEC flags at the instant of exec and re-acquired cleanly by the
// new image's Run() — verified directly (an F_GETFD probe on both the lock
// fd and the listener), not just inferred from selfupdate's own track
// record. selfupdate is not reused directly, on purpose: its
// reexecFn/reexecDelay are unexported, and it is a battle-tested
// production-critical path with no reason to be touched for this feature.
//
// A hardware-plugin child process (internal/plugins, exec.CommandContext
// with no SysProcAttr/process-group/Pdeathsig) is NOT reparented, cancelled
// or signalled by an exec of ITS parent — the PID is unchanged and the
// plugin's own context is never cancelled on its own, so left alone it would
// survive across the restart and the new image could spawn a second one
// (review finding, ut-docs#1550, tracked and fixed as ut-docs#1616).
// SetBeforeRestart below is the fix: internal/app.Run wires it to
// internal/plugins.Supervisor.Shutdown, run (bounded) before the re-exec
// below, so every hardware-plugin process is stopped first. Pre-existing gap
// in selfupdate too, fixed there the same way.
//
// Windows has no in-place exec (reexec_windows.go). There the desktop app
// that started the till starts it again: the till ends with
// ShellRestartExitCode (EnvShellRestart, ut-docs#1614). A till started
// without the desktop app is unsupported, and callers tell the operator to
// close and reopen the app.
//
// iOS and Android can't re-exec either (reexec_mobile.go): there the till is
// a gomobile library inside the app process — iOS forbids exec, and on
// Android it would replace the whole app. The mobile package registers an
// in-process restarter instead (SetRestarter: stop the server, start it
// again on the same data dir and port), and Supported() is true only when
// one of the two mechanisms really exists (ut-docs#3220).
package procrestart

import (
	"context"
	"os"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
)

// EnvShellRestart is set to "1" by the desktop shell for a till it starts
// again when it ends with ShellRestartExitCode (Windows, ut-docs#1614).
const (
	EnvShellRestart      = "UT_SHELL_RESTART"
	ShellRestartExitCode = 75
)

func shellRestarts() bool { return os.Getenv(EnvShellRestart) == "1" }

var osExit = os.Exit // test seam

// Test seams. Production code never changes these; tests do, so Restart()
// can be observed without a real syscall.Exec replacing the test binary
// mid-run — the same convention as internal/selfupdate's own seams.
var (
	osExecutable = os.Executable
	reexecFn     = reexec
	// reexecDelay gives the in-flight HTTP response that requested the
	// restart time to reach the browser before the process image is
	// replaced — same value selfupdate.Apply uses for the same reason.
	reexecDelay = 1500 * time.Millisecond
	// sleep waits out reexecDelay. A seam so tests can hold the delay open
	// and assert structurally — "Restart returned while the delay is still
	// pending" — instead of racing a wall clock (ut-docs#3497).
	sleep = time.Sleep
)

// beforeRestart runs concurrently with Restart's flush-delay sleep — started
// as soon as Restart schedules its re-exec, not after the delay — and is
// always fully complete before the re-exec itself, giving the caller a
// chance to cleanly stop anything an exec of THIS process alone won't reach
// — specifically hardware-plugin child processes (internal/plugins.Supervisor),
// which are not reparented, cancelled or signalled by an exec of their
// parent (ut-docs#1616). No-op by default: a caller with nothing to clean up
// (e.g. every test in this package) never needs to set it.
var beforeRestart = func(context.Context) {}

// SetBeforeRestart registers the hook above. Call once at startup — from
// internal/app.Run, the only place that holds the plugin Supervisor —
// before any HTTP handler can reach Restart(). A nil fn resets to the
// no-op default.
func SetBeforeRestart(fn func(context.Context)) {
	if fn == nil {
		fn = func(context.Context) {}
	}
	beforeRestart = fn
}

// restarter, when set, replaces the re-exec: an in-process restart
// registered by an embedding that can't exec (the mobile package on
// iOS/Android — ut-docs#3220).
var restarter atomic.Pointer[func() error]

// SetRestarter registers an in-process restart used instead of re-exec.
// Call it before the server starts (the mobile package does it from init).
// ready, when non-nil, reports whether the restart can run yet; a restart
// requested before that waits (and stops no plugin) instead of being dropped.
// A nil fn clears both.
func SetRestarter(fn func() error, ready func() bool) {
	if fn == nil {
		restarter.Store(nil)
		restartReady.Store(nil)
		return
	}
	if ready == nil {
		restartReady.Store(nil)
	} else {
		restartReady.Store(&ready)
	}
	restarter.Store(&fn)
}

// restartReady, when set, says whether the registered restarter can run right
// now. The mobile package reports false while Start is still booting, so a
// restart requested during startup (the Android LAN setting's reconcile) waits
// instead of failing with "not running" and being dropped. It is registered
// together with the restarter (SetRestarter's second argument).
var restartReady atomic.Pointer[func() bool]

// Poll interval and ceiling for that wait. Vars only as test seams.
var (
	readyPoll = 200 * time.Millisecond
	readyMax  = 2 * time.Minute
)

// waitReady blocks until the registered restarter is ready. It reports false
// when it never became ready within readyMax. Always true when no check is
// registered or no in-process restarter is in use.
func waitReady(poll, max time.Duration) bool {
	f := restartReady.Load()
	if f == nil || !InProcess() {
		return true
	}
	deadline := time.Now().Add(max)
	for !(*f)() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(poll)
	}
	return true
}

// Supported reports whether Restart can really restart the till on this
// platform: an in-place re-exec (build tags — reexec_unix.go, never on
// Windows, iOS or Android) or a registered in-process restarter. A template
// branches on it to show either the auto-restart flow or the honest "close
// and reopen" instruction — never a button that can't work.
func Supported() bool {
	return supported || InProcess() || shellRestarts()
}

// InProcess reports whether Restart uses a registered in-process restarter
// rather than re-exec.
func InProcess() bool {
	return restarter.Load() != nil
}

// Restart schedules an in-place re-exec of the running executable (or the
// registered in-process restarter) after reexecDelay and returns
// immediately. It never blocks the caller; a
// re-exec failure is logged (there is no caller left to return it to) and
// the operator can retry or restart by hand. If the running executable
// cannot be located — practically impossible, but not worth a goroutine
// that only fails later — nothing is scheduled and the error is logged.
func Restart() {
	if fn := restarter.Load(); fn != nil {
		logging.L().Infof("[procrestart] restarting in-process in %v", reexecDelay)
		scheduleRestart("in-process restart", *fn)
		return
	}
	if shellRestarts() {
		logging.L().Infof("[procrestart] ending in %v; the desktop app starts the till again", reexecDelay)
		scheduleRestart("restart by the desktop app", func() error { osExit(ShellRestartExitCode); return nil })
		return
	}
	exe, err := osExecutable()
	if err != nil {
		logging.L().Errorf("[procrestart] locate executable: %v (restart manually)", err)
		return
	}
	logging.L().Infof("[procrestart] restarting %s in %v", exe, reexecDelay)
	scheduleRestart("re-exec", func() error { return reexecFn(exe) })
}

// scheduleRestart runs restart after reexecDelay on its own goroutine, with
// the beforeRestart hook overlapping the delay.
func scheduleRestart(what string, restart func() error) {
	poll, max := readyPoll, readyMax // read here, not in the goroutine (test seams)
	go func() {
		defer logging.RecoverAndLog("procrestart.scheduleRestart")
		// Know the restart will happen before anything is stopped: the
		// hardware plugins are shut down by the hook below, and a restart that
		// then fails would leave them stopped with no compensating restart.
		if !waitReady(poll, max) {
			logging.L().Errorf("[procrestart] %s abandoned: the till was not ready within %v (restart manually)", what, max)
			return
		}
		// Run beforeRestart CONCURRENTLY with the flush-delay sleep below,
		// not sequentially after it (ut-docs#1616 review finding): stopping
		// hardware plugins can itself take real time (bounded, but not
		// free), and running it after reexecDelay would push the actual
		// re-exec later than callers assume —
		// web/ui/partials/pairing_wait.html times its first health probe
		// off reexecDelay alone. Overlapping the two means the common case
		// (no plugin running, or a fast stop) adds no extra delay at all;
		// only a genuinely slow/stuck plugin pushes the re-exec past
		// reexecDelay, and only by the time it actually needed.
		//
		// Skipped entirely when Supported() is false (Windows without the desktop app): Restart is
		// documented (internal/pages/pairing_join.go) as a safe, logged
		// no-op on a platform that can't in-place exec — nothing ever
		// actually restarts there, so stopping hardware plugins here would
		// just kill them permanently with no compensating restart.
		var hookDone <-chan struct{}
		if Supported() {
			done := make(chan struct{})
			hookDone = done
			go func() {
				defer logging.RecoverAndLog("procrestart.beforeRestart")
				// Deferred so a recovered panic in the hook still releases
				// the unbounded <-hookDone below and the restart goes ahead.
				defer close(done)
				beforeRestart(context.Background())
			}()
		}
		sleep(reexecDelay)
		if hookDone != nil {
			<-hookDone
		}
		if err := restart(); err != nil {
			logging.L().Errorf("[procrestart] %s failed (restart manually): %v", what, err)
		}
	}()
}
