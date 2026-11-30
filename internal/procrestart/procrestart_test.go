package procrestart

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// These tests mutate the package-level seams (osExecutable, reexecFn,
// reexecDelay, sleep) — the same hermetic convention internal/selfupdate's own
// tests use — so a test can observe the scheduled re-exec WITHOUT ever
// letting a real syscall.Exec replace the test binary mid-run.

func stubSeams(t *testing.T) (reexecd chan string) {
	t.Helper()
	reexecd = make(chan string, 4)
	oldExec, oldReexec, oldDelay := osExecutable, reexecFn, reexecDelay
	osExecutable = func() (string, error) { return "/fake/unitill-pos", nil }
	reexecFn = func(path string) error { reexecd <- path; return nil }
	reexecDelay = 5 * time.Millisecond
	t.Cleanup(func() {
		osExecutable, reexecDelay = oldExec, oldDelay
		// A failed test can leave a scheduled goroutine parked mid-restart;
		// once holdSleep's cleanup wakes it, it must never reach the real
		// syscall.Exec and replace the test binary.
		if t.Failed() {
			reexecFn = func(string) error { return nil }
			return
		}
		reexecFn = oldReexec
	})
	return reexecd
}

// holdSleep replaces the flush-delay sleep with one that blocks until the
// test calls release, reporting the duration it was asked to wait on slept.
// While it is held, "Restart() has returned" and "the hook has started" are
// facts about ordering, not about how fast a loaded CI runner is — the old
// `time.Since(start) >= reexecDelay` check failed whenever the runner took
// longer than the 5 ms stub delay to get back from Restart() (ut-docs#3497).
func holdSleep(t *testing.T) (slept <-chan time.Duration, release func()) {
	t.Helper()
	ch := make(chan time.Duration, 4)
	gate := make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	old := sleep
	sleep = func(d time.Duration) { ch <- d; <-gate }
	t.Cleanup(func() {
		release() // never strand the scheduled goroutine
		sleep = old
	})
	return ch, release
}

// restartReturns calls Restart() and fails the test if it hasn't returned
// within a generous bound. Used with holdSleep: the delay is held open, so a
// Restart() that waited on it (or ran the re-exec inline) never returns.
func restartReturns(t *testing.T) {
	t.Helper()
	done := make(chan struct{})
	go func() { Restart(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Restart() did not return while the flush delay was still pending — it must schedule, not wait")
	}
}

// Supported() is purely the build-tag decision (reexec_unix.go vs
// reexec_windows.go): a test can only assert it portably against the GOOS
// the test binary is actually running on.
func TestSupportedMatchesGOOS(t *testing.T) {
	want := execSupportedGOOS()
	if got := Supported(); got != want {
		t.Fatalf("Supported() on %s = %v, want %v", runtime.GOOS, got, want)
	}
}

// Restart() must return immediately (the caller is an HTTP handler whose
// response has to flush before the process image is replaced) and only
// AFTER reexecDelay hand the running executable's path to reexecFn.
func TestRestartSchedulesDelayedReexecOfOwnExecutable(t *testing.T) {
	reexecd := stubSeams(t)
	slept, release := holdSleep(t)

	restartReturns(t)
	select {
	case d := <-slept:
		if d != reexecDelay {
			t.Fatalf("flush delay = %v, want reexecDelay (%v)", d, reexecDelay)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Restart() never started the flush delay")
	}
	select {
	case <-reexecd:
		t.Fatal("re-exec fired before the flush delay ended; it must be delayed so the HTTP response can flush")
	default:
	}

	release()

	select {
	case exe := <-reexecd:
		if exe != "/fake/unitill-pos" {
			t.Fatalf("re-exec'd %q, want the running executable /fake/unitill-pos", exe)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("re-exec never fired after reexecDelay")
	}
}

// A re-exec failure is logged, never panicked: the goroutine has no caller
// left to return an error to, and a till mid-"restart" must not crash.
func TestRestartSurvivesReexecError(t *testing.T) {
	reexecd := stubSeams(t)
	old := reexecFn
	reexecFn = func(path string) error { reexecd <- path; return errors.New("boom") }
	t.Cleanup(func() { reexecFn = old })

	Restart()
	select {
	case <-reexecd:
	case <-time.After(2 * time.Second):
		t.Fatal("re-exec never attempted")
	}
	// Give the goroutine a moment to run its error path; a panic there would
	// take the whole test binary down, which is the assertion.
	time.Sleep(20 * time.Millisecond)
}

// SetBeforeRestart's hook must run CONCURRENTLY with Restart's flush-delay
// sleep (started immediately, not after the sleep) but must still be fully
// complete strictly BEFORE reexecFn runs — it exists so a caller
// (internal/app) can cleanly stop hardware-plugin child processes that an
// exec of this process alone would never reach (ut-docs#1616) — and
// Restart() must still return immediately regardless, same as every other
// Restart() caller.
func TestRestartRunsBeforeRestartHookBeforeReexec(t *testing.T) {
	reexecd := stubSeams(t)
	t.Cleanup(func() { SetBeforeRestart(nil) })

	var order []string
	hookRan := make(chan struct{})
	hookGate := make(chan struct{})
	SetBeforeRestart(func(ctx context.Context) {
		order = append(order, "hook")
		close(hookRan)
		<-hookGate // still running when the flush delay ends
	})
	oldReexec := reexecFn
	reexecFn = func(path string) error {
		order = append(order, "reexec")
		reexecd <- path
		return nil
	}
	t.Cleanup(func() { reexecFn = oldReexec })

	_, release := holdSleep(t)
	restartReturns(t)

	select {
	case <-hookRan:
	case <-time.After(2 * time.Second):
		close(hookGate)
		t.Fatal("beforeRestart hook never ran")
	}
	// End the flush delay while the hook is still running: the re-exec must
	// keep waiting for the hook, not just for the delay.
	release()
	select {
	case <-reexecd:
		close(hookGate)
		t.Fatal("re-exec fired while the beforeRestart hook was still running")
	case <-time.After(50 * time.Millisecond):
	}
	close(hookGate)
	select {
	case <-reexecd:
	case <-time.After(2 * time.Second):
		t.Fatal("reexecFn never ran")
	}

	if len(order) != 2 || order[0] != "hook" || order[1] != "reexec" {
		t.Fatalf("call order = %v, want [hook reexec]", order)
	}
}

// The hook must START concurrently with the flush-delay sleep, not after it
// — a silent regression back to sequential (hook only starts once the sleep
// ends) would reintroduce the additive-latency bug this design fixed
// (ut-docs#1616 review finding: web/ui/partials/pairing_wait.html times its
// first health probe off reexecDelay alone) without TestRestartRunsBefore
// RestartHookBeforeReexec catching it — that test only proves ordering
// (hook fully done before reexec), not that the hook started early.
func TestRestartHookStartsConcurrentlyNotAfterSleep(t *testing.T) {
	reexecd := stubSeams(t)
	t.Cleanup(func() { SetBeforeRestart(nil) })

	hookStarted := make(chan struct{}, 1)
	SetBeforeRestart(func(context.Context) {
		hookStarted <- struct{}{}
	})

	// The flush delay is held open for the whole wait below: a hook that
	// only starts once the delay ends can never be observed here.
	_, release := holdSleep(t)
	restartReturns(t)

	select {
	case <-hookStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("beforeRestart hook did not start while the flush delay was pending — " +
			"it must start concurrently with the delay, not after it")
	}
	release()

	select {
	case <-reexecd:
	case <-time.After(2 * time.Second):
		t.Fatal("reexecFn never ran")
	}
}

// The default hook is a no-op: every other test in this package never calls
// SetBeforeRestart, so Restart() must work exactly as before when nothing
// has registered a hook.
func TestRestartDefaultBeforeRestartHookIsNoop(t *testing.T) {
	reexecd := stubSeams(t)
	Restart()
	select {
	case <-reexecd:
	case <-time.After(2 * time.Second):
		t.Fatal("re-exec never fired with the default (no-op) beforeRestart hook")
	}
}

// If the running executable can't even be located, nothing is scheduled —
// there is no path to exec — rather than a goroutine that fails later.
func TestRestartSkipsWhenExecutableUnknown(t *testing.T) {
	reexecd := stubSeams(t)
	old := osExecutable
	osExecutable = func() (string, error) { return "", errors.New("no exe") }
	t.Cleanup(func() { osExecutable = old })

	Restart()
	select {
	case exe := <-reexecd:
		t.Fatalf("re-exec fired with %q despite os.Executable failing", exe)
	case <-time.After(50 * time.Millisecond):
	}
}

// ut-docs#3220: a registered in-process restarter (the mobile package's)
// replaces the re-exec entirely — reexecFn must never run, Supported() is
// true whatever the build tag says, and the beforeRestart hook still runs
// first.
func TestRestartUsesRegisteredRestarterInsteadOfReexec(t *testing.T) {
	reexecd := stubSeams(t)
	t.Cleanup(func() { SetRestarter(nil, nil); SetBeforeRestart(nil) })

	var order []string
	restarted := make(chan struct{})
	SetBeforeRestart(func(context.Context) { order = append(order, "hook") })
	SetRestarter(func() error {
		order = append(order, "restarter")
		close(restarted)
		return nil
	}, nil)
	if !Supported() || !InProcess() {
		t.Fatalf("Supported()=%v InProcess()=%v with a restarter registered, want both true", Supported(), InProcess())
	}

	Restart()
	select {
	case <-restarted:
	case <-time.After(2 * time.Second):
		t.Fatal("registered restarter never ran")
	}
	select {
	case exe := <-reexecd:
		t.Fatalf("re-exec'd %q although an in-process restarter is registered", exe)
	case <-time.After(20 * time.Millisecond):
	}
	if len(order) != 2 || order[0] != "hook" || order[1] != "restarter" {
		t.Fatalf("call order = %v, want [hook restarter]", order)
	}
}

// Clearing the restarter restores the build-tag answer and the re-exec path.
func TestSetRestarterNilRestoresReexec(t *testing.T) {
	reexecd := stubSeams(t)
	SetRestarter(func() error { t.Error("cleared restarter ran"); return nil }, nil)
	SetRestarter(nil, nil)

	if got, want := Supported(), execSupportedGOOS(); got != want {
		t.Fatalf("Supported() after clearing = %v, want %v", got, want)
	}
	Restart()
	select {
	case <-reexecd:
	case <-time.After(2 * time.Second):
		t.Fatal("re-exec never fired after the restarter was cleared")
	}
}

// A failing restarter is logged, never panicked (same as a re-exec error).
func TestRestartSurvivesRestarterError(t *testing.T) {
	stubSeams(t)
	t.Cleanup(func() { SetRestarter(nil, nil) })
	ran := make(chan struct{})
	SetRestarter(func() error { close(ran); return errors.New("boom") }, nil)
	Restart()
	select {
	case <-ran:
	case <-time.After(2 * time.Second):
		t.Fatal("restarter never ran")
	}
	time.Sleep(20 * time.Millisecond)
}

// execSupportedGOOS mirrors the build tags: re-exec everywhere but Windows,
// iOS and Android.
func execSupportedGOOS() bool {
	switch runtime.GOOS {
	case "windows", "ios", "android":
		return false
	}
	return true
}

// ut-docs#7327 review I2: a restart asked for while the embedding is still
// booting (restarter not ready) waits, and must not stop the hardware
// plugins (the beforeRestart hook) until it knows the restart will happen.
func TestRestartWaitsForReadinessBeforeStoppingPlugins(t *testing.T) {
	stubSeams(t)
	oldPoll, oldMax := readyPoll, readyMax
	readyPoll, readyMax = time.Millisecond, 2*time.Second
	t.Cleanup(func() {
		readyPoll, readyMax = oldPoll, oldMax
		SetRestarter(nil, nil)
		SetBeforeRestart(nil)
	})
	var ready atomic.Bool
	var mu sync.Mutex
	var order []string
	note := func(s string) { mu.Lock(); order = append(order, s); mu.Unlock() }
	restarted := make(chan struct{})
	SetBeforeRestart(func(context.Context) { note("hook") })
	SetRestarter(func() error { note("restarter"); close(restarted); return nil }, func() bool { return ready.Load() })

	Restart()
	time.Sleep(60 * time.Millisecond)
	mu.Lock()
	early := len(order)
	mu.Unlock()
	if early != 0 {
		t.Fatalf("hook/restarter ran %d times before the embedding was ready: %v", early, order)
	}
	ready.Store(true)
	select {
	case <-restarted:
	case <-time.After(2 * time.Second):
		t.Fatal("the restart never ran after the embedding became ready (dropped)")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 2 || order[0] != "hook" || order[1] != "restarter" {
		t.Fatalf("order = %v, want [hook restarter]", order)
	}
}

// If the embedding never becomes ready the restart is abandoned WITHOUT
// stopping the plugins.
func TestRestartNeverReadyDoesNotStopPlugins(t *testing.T) {
	stubSeams(t)
	oldPoll, oldMax := readyPoll, readyMax
	readyPoll, readyMax = time.Millisecond, 30*time.Millisecond
	t.Cleanup(func() {
		readyPoll, readyMax = oldPoll, oldMax
		SetRestarter(nil, nil)
		SetBeforeRestart(nil)
	})
	var hooked atomic.Bool
	SetBeforeRestart(func(context.Context) { hooked.Store(true) })
	SetRestarter(func() error { t.Error("restarter ran although never ready"); return nil }, func() bool { return false })
	Restart()
	time.Sleep(150 * time.Millisecond)
	if hooked.Load() {
		t.Fatal("plugins were stopped for a restart that never happened")
	}
}
