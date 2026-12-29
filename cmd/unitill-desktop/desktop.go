//go:build desktop

// unitill-desktop — a native desktop app that runs the Universal Till server
// and shows it in an embedded WebView window (no browser chrome). It launches
// the sibling `unitill-pos` binary, waits for it to accept connections, then
// opens the window; closing the window stops the server.
//
// The window itself is platform-specific (showWindow): macOS uses a native
// WKWebView shell with clipboard, file pickers, camera permission and popups
// (webkit_darwin.go); other platforms use webview_go (webview_fallback.go).
//
// Before spawning that child, this process also starts a loopback-only
// control listener (control.go, ut-docs#882) and hands its address to the
// child via UT_DESKTOP_CONTROL_ADDR — the live, no-relaunch channel a
// PIN-gated exit-to-os/apply-mode request from unitill-pos uses to reach
// the native window this process owns.
//
// Build (macOS/Windows/Linux, needs CGO + the system WebView):
//
//	go build -tags desktop -o unitill-desktop ./cmd/unitill-desktop
package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/procjob"
	"github.com/universaltill/universal-till/internal/procrestart"
	"github.com/universaltill/universal-till/web/locales"

	"github.com/universaltill/universal-till/internal/recovery"
)

// The native window toolkits (Cocoa on macOS, GTK via webview_go elsewhere)
// require all UI calls on the process's FIRST thread. Locking during package
// init — before main() and before any other goroutine exists — pins the main
// goroutine to that initial thread. Without this, main() blocking on the
// wait-for-server dial loop lets the scheduler migrate it to another thread,
// and Cocoa aborts in showWindow with "API misuse: setting the main menu on
// a non-main thread" — the v0.2.11 field crash (app flashed and never opened;
// the spawned unitill-pos servers were left orphaned).
func init() {
	runtime.LockOSThread()
}

func main() {
	// Shell log file (ut-docs#2720): a Windows GUI launch has no console,
	// so everything this process says would otherwise vanish. desktop.log
	// sits beside the till's own till.log; rotated, size-bounded, redacted.
	// Best-effort: a shell that can't write its log still opens the till.
	if p, on := shellLogPath(os.Getenv("UT_LOG_FILE"), os.Getenv("UT_DATA_DIR"), paths.Default(), runtime.GOOS); on {
		if err := logging.AttachFile(p); err != nil {
			fmt.Fprintln(os.Stderr, "log file unavailable:", err)
		} else {
			defer logging.DetachFile()
		}
	}
	logging.L().Infof("unitill-desktop starting: version=%s os=%s/%s args=%d log_file=%q",
		buildinfo.Version, runtime.GOOS, runtime.GOARCH, len(os.Args)-1, logging.FilePath())

	// Hidden install-time invocation (ut-docs#1040), checked before ANY
	// window/attach logic: `unitill-desktop --install-autostart` writes this
	// binary's own XDG autostart entry (reconcileAutostart, the same code
	// every normal launch reconciles with) and exits — no server, no
	// window, no display needed. Run by the .deb postinstall as the
	// detected login user on a desktop-OS Pi, so the desktop session
	// launches the till once, after which the normal
	// fetchShellPrefs→reconcileAutostart loop owns the entry.
	if installAutostartRequested(os.Args[1:]) {
		if err := reconcileAutostart(true); err != nil {
			fmt.Fprintln(logging.Stderr(), "install autostart entry:", err)
			os.Exit(1)
		}
		return
	}

	// Attach mode: on a .deb install the till already runs as a systemd
	// service on :8080 — spawning a second server would fight over the same
	// database. If something that answers our /healthz is already there,
	// just open the window on it (also makes a second app launch join the
	// running till instead of starting another).
	//
	// ut-docs#1199: a single probe here used to lose the cold-boot race
	// against a systemd service that hasn't bound :8080 yet, spawning a
	// second server (as the desktop user, trading against its own SQLite
	// file) instead of attaching to the real one. waitForAttach retries
	// across a window attachDeadline computes per-OS: on Linux, while
	// ut-docs#1093's own startup gate is active, it runs until uptime
	// reaches max(gate, floor) — by default the same window the gate
	// already holds the shell back for; if the gate is disabled or uptime
	// is unreadable, attachDeadline gives the retry its own floor from
	// launch (ut-docs#1278, ut-docs#2248; tunable via
	// UT_SHELL_ATTACH_RETRY_SECONDS) rather than collapsing to one probe. A warm launch or a
	// platform with no gate at all still decides from one probe, and only a
	// cold boot gets a real chance to see the service come up before giving
	// up and spawning.
	if waitForAttach(attachDeadline(), func() bool { return tillAlreadyRunning("127.0.0.1:8080") }, time.Sleep, time.Now) {
		// No child to hand UT_DESKTOP_CONTROL_ADDR/_TOKEN to here — that
		// server process was started independently (typically the .deb's
		// systemd service) and never got them. Window control in this
		// branch travels the polled channel instead (ADR-0064,
		// ut-docs#1039): showWindow long-polls the server's live window
		// mode (shell_poll.go), shell → server only, which needs no env
		// handoff at all — exactly because this topology is where the
		// env-handed channel could never work (you cannot add env to a
		// process you did not spawn, and the systemd service runs as a
		// different OS user). Still starts its own listener rather than
		// special-casing this path with a nil controlServer: cheap, and
		// keeps showWindow's contract (a non-nil *controlServer whenever a
		// window exists) uniform across both branches. showWindow itself
		// owns Close()'ing it (ordered ahead of destroying the native
		// window — ut-docs#882 review m1), not this caller.
		ctl, err := newControlServer()
		if err != nil {
			fmt.Fprintln(logging.Stderr(), "control channel unavailable:", err)
		}
		logging.L().Infof("attaching to the till already running on 127.0.0.1:8080")
		// No child here: a service manager restarts that server, so the window waits.
		showWindow("http://127.0.0.1:8080", "Universal Till", -1, ctl, &shellWindow{})
		return
	}

	// Prefer :8080 (so the operator can also open the till in a normal browser
	// at a known address), falling back to any free port if it's taken.
	port := freePort("8080")
	// ut-docs#6955: bind every interface so tills on the shop network can pair
	// with this main till, but the server only lets this machine in until the
	// shop allows others (UT_LAN_GATE, internal/lanaccess). The window below
	// still talks to loopback.
	addr := "127.0.0.1:" + port
	listenAddr := ":" + port

	// The POS binary ships next to this executable; fall back to PATH in dev.
	dir := "."
	if exe, err := os.Executable(); err == nil {
		dir = filepath.Dir(exe)
	}
	posBin := filepath.Join(dir, posBinaryName())
	if _, err := os.Stat(posBin); err != nil {
		posBin = posBinaryName() // dev: rely on PATH / current dir
	}

	// The server resolves web/ relative to its working directory. That is the
	// executable's own dir in dev and in the tar/deb layout, but inside a macOS
	// .app the binaries live in Contents/MacOS while web/ (a resource, not code)
	// lives in Contents/Resources — so codesign accepts the bundle. Pick
	// whichever dir actually contains web/.
	workDir := dir
	if !dirHasWeb(workDir) {
		// mac .app: binaries in Contents/MacOS, web/ in Contents/Resources.
		// deb: binaries in /opt/unitill/bin, web/ in /opt/unitill.
		for _, cand := range []string{filepath.Join(dir, "..", "Resources"), filepath.Join(dir, "..")} {
			if dirHasWeb(cand) {
				workDir = cand
				break
			}
		}
	}

	// Loopback-only control listener (ut-docs#882): started before the
	// child so its address+token can be handed over via env, mirroring how
	// the child hands *this* process nothing back — the channel is
	// one-way, unitill-pos calling into unitill-desktop, never the
	// reverse. A bind failure is logged and otherwise ignored: the till
	// must still open with exit-to-os/apply-mode simply falling back to
	// NoopWindowController, same as it always has. showWindow itself owns
	// Close()'ing it (ordered ahead of destroying the native window —
	// ut-docs#882 review m1), not this caller.
	ctl, ctlErr := newControlServer()
	if ctlErr != nil {
		fmt.Fprintln(logging.Stderr(), "control channel unavailable:", ctlErr)
	}

	// We supply the window ourselves, so tell the server not to also pop a
	// browser. Strip any inherited control env first (ut-docs#882 review
	// n2) — os.Environ() reflects THIS process's own environment, which on
	// a relaunch (or a parent shell that set these for its own reasons)
	// could already carry a stale UT_DESKTOP_CONTROL_ADDR/_TOKEN; appending
	// a fresh pair on top only shadows the stale one when ctl != nil; if
	// the bind just failed, the child must inherit neither, not a value
	// pointing at some other process's now-unrelated listener.
	env := filterEnv(os.Environ(), envDesktopControlAddr, envDesktopControlToken, procrestart.EnvShellRestart)
	env = append(env, "UT_OPEN_BROWSER=0", "UT_LISTEN_ADDR="+listenAddr, "UT_LAN_GATE=1")
	if ctl != nil {
		env = append(env, envDesktopControlAddr+"="+ctl.Addr(), envDesktopControlToken+"="+ctl.Token())
	}
	// Windows cannot exec in place: there this shell starts the till again
	// when it asks for a restart (ut-docs#1614).
	restarts := runtime.GOOS == "windows"
	if restarts {
		env = append(env, procrestart.EnvShellRestart+"=1")
	}

	// The server that runs now; a restart replaces it.
	var child atomic.Pointer[os.Process]
	startServer := func() (<-chan error, error) {
		cmd := exec.Command(posBin)
		cmd.Dir = workDir // so web/ resolves; data/ defaults to the per-user dir
		cmd.Env = env
		logging.L().Infof("starting till server %s (workdir %q) on %s", posBin, workDir, addr)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		configureChild(cmd) // Windows: keep the server's console window hidden
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		child.Store(cmd.Process)
		if serverStopExpected.Load() { // the window closed while it started
			_ = cmd.Process.Kill()
		}
		// ut-docs#2760: the deferred Kill below never runs when this process
		// crashes or is killed, which orphaned unitill-pos.exe on Windows (it
		// then held the data directory and blocked the installer). A
		// kill-on-close job makes the OS stop the server whenever this process
		// ends. A failure is logged and the till opens anyway.
		if err := procjob.KillWithParent(cmd.Process); err != nil {
			logging.L().Warnf("till server %d is not tied to the shell's lifetime (it may outlive a crash): %v", cmd.Process.Pid, err)
		}
		// macOS close handler SIGTERMs the server by PID (webkit_darwin.go), so the
		// PID is handed over at spawn time and cleared by markChildReaped the
		// moment the child is reaped — a reaped PID can be reused by an
		// unrelated process. No-op on other platforms.
		setChildPid(cmd.Process.Pid)
		// Reap the child on every platform to notice an early exit (a macOS
		// kernel SIGKILL for an invalid code signature used to look like a plain
		// 10s timeout and a blank window — ut-docs#5021).
		ended := make(chan error, 1)
		go func() {
			defer logging.RecoverAndLog("desktop.childReap")
			// On a panic ended is never signalled: waitForChild then sees only
			// ready or timeout, so an early child exit is reported as a timeout.
			err := cmd.Wait()
			markChildReaped() // before ended is signalled, so the PID is cleared first
			ended <- err
		}()
		return ended, nil
	}
	exited, err := startServer()
	if err != nil {
		fmt.Fprintln(logging.Stderr(), "failed to start the till:", err)
		os.Exit(1)
	}
	defer stopServerWithShell(func() error { return child.Load().Kill() })

	// Wait (up to ~10s) for the server to accept connections, stopping early
	// if it exits first (ut-docs#2760) so desktop.log says why.
	outcome, exitErr := waitForChild(func() bool {
		c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err != nil {
			return false
		}
		_ = c.Close()
		return true
	}, exited, 100, 100*time.Millisecond, time.Sleep)
	switch outcome {
	case childExited:
		logging.L().Errorf("till server exited before it accepted connections (%v); see till.log in the data folder for the reason — another Universal Till may already be running against the same data", exitErr)
		// Nothing is listening: say so instead of opening the window on a
		// dead URL (blank page, no guidance — ut-docs#5021).
		reason := ""
		if exitErr != nil {
			reason = exitErr.Error()
		}
		showStartupFailure("Universal Till", renderFailure(startupFailurePage, reason), ctl)
		return
	case childTimedOut:
		logging.L().Warnf("till server not answering on %s after 10s; opening the window anyway", addr)
	}

	// From here on the server's end closes the window or says why
	// (ut-docs#8871).
	win := &shellWindow{stoppedPage: func(reason string) string { return renderFailure(tillStoppedPage, reason) }}
	go func() {
		defer logging.RecoverAndLog("desktop.watchChildEnd")
		restart := startServer
		if !restarts {
			restart = nil
		}
		watchChildEnd(exited, serverStopExpected.Load, win, restart)
	}()

	// Blocks until the window closes. On macOS closing the window terminates the
	// process (skipping the deferred Kill), so the window's close handler
	// SIGTERMs the server PID set by setChildPid above.
	showWindow("http://"+addr, "Universal Till", child.Load().Pid, ctl, win)
}

// renderFailure fills one of the shell's own pages with this machine's
// language and log folder.
func renderFailure(page func(tr func(string) string, lang, dataDir, reason string) string, reason string) string {
	logDir := filepath.Join(shellDataDir(os.Getenv("UT_DATA_DIR"), paths.Default()), "logs")
	if p, on := shellLogPath(os.Getenv("UT_LOG_FILE"), os.Getenv("UT_DATA_DIR"), paths.Default(), runtime.GOOS); on {
		logDir = filepath.Dir(p)
	}
	lang := availableShellLang(locales.FS, shellLang(os.Getenv, platformPreferredLang()))
	return page(loadShellTranslator(locales.FS, lang), lang, logDir, reason)
}

// tillAlreadyRunning reports whether a Universal Till server answers on addr
// (its /healthz — not just any process squatting on the port).
//
// "Running" here is deliberately NOT the same thing as "healthy"
// (ut-docs#2397, mirroring mobile.waitUntilReady's ut-docs#1437 fix): a
// healthy till answers /healthz 200, but it can also be sitting in recovery
// mode (ADR-0075) on a startup failure an operator can plausibly fix —
// migrations, a corrupt DB file, disk full — and internal/recovery's
// healthHandler deliberately keeps answering 503 for the entire time
// recovery mode is serving. Before this fix, a relaunch while an existing
// unitill-pos was in recovery mode didn't attach to it — it spawned a
// second unitill-pos against the same locked data dir, which hit
// db.ErrDataDirLocked and hard-exited. A response now also counts as
// "running" when it's a 503 carrying recovery.HeaderMode:
// recovery.ModeRecovery; any other response (a bare 503, connection
// refused, etc.) still means "not running".
func tillAlreadyRunning(addr string) bool {
	client := &http.Client{Timeout: 1500 * time.Millisecond}
	resp, err := client.Get("http://" + addr + "/healthz")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return true
	}
	return resp.StatusCode == http.StatusServiceUnavailable &&
		resp.Header.Get(recovery.HeaderMode) == recovery.ModeRecovery
}

// freePort returns `preferred` when that port is free (so the till lives at a
// predictable address), else a free loopback port chosen by the OS. The server
// has its own next-free-port fallback for the small probe→bind race.
func freePort(preferred string) string {
	if preferred != "" {
		if ln, err := net.Listen("tcp", "127.0.0.1:"+preferred); err == nil {
			_ = ln.Close()
			return preferred
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return preferred
	}
	defer ln.Close()
	_, p, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		return preferred
	}
	return p
}

// dirHasWeb reports whether dir contains a web/ subdirectory.
func dirHasWeb(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, "web"))
	return err == nil && info.IsDir()
}

// filterEnv returns env with any entry whose key (the part before "=")
// matches one of names removed — used to strip a possibly-stale inherited
// UT_DESKTOP_CONTROL_ADDR/_TOKEN before deciding whether to set a fresh
// pair (ut-docs#882 review n2).
func filterEnv(env []string, names ...string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		drop := false
		for _, n := range names {
			if key == n {
				drop = true
				break
			}
		}
		if !drop {
			out = append(out, kv)
		}
	}
	return out
}
