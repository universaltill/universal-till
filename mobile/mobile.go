// Package mobile is the gomobile-bind entry point for the Android/iOS till
// shells (ADR-0023, ut-docs): starts the same server internal/app.Run drives
// for the CLI/desktop build, in-process — a mobile app can't spawn a sibling
// binary the way cmd/unitill-desktop's WebView shell spawns unitill-pos as a
// child process, so this package drives the identical boot sequence directly
// instead. Once running, the native shell points its own WebView at the
// returned loopback address — same "start, poll until it answers, then show
// a window" shape as cmd/unitill-desktop/desktop.go, just in-process instead
// of a child process.
//
// What the server binds depends on the platform (ADR-0228, ut-docs#7327).
// On ANDROID it binds loopback only until the owner turns on "Allow other
// tills on this network" (marker file AND database value; default OFF), then
// all interfaces behind the Android connection gate. On iOS it binds ALL
// interfaces (0.0.0.0), as it always has, with no gate and none of the
// Android rules (androidRules). Where it is on all interfaces
// (ut-docs#1256), a phone/tablet till is LAN-reachable exactly like a
// Linux/Pi SERVICE till (the bare unitill-pos binary, config default
// UT_LISTEN_ADDR=:8080 — NOT cmd/unitill-desktop's WebView shell, which
// stays loopback-only, its own separate design) — it advertises over mDNS
// (internal/discovery) and other tills can discover it and pair with it as
// their primary. The security boundary is the one ADR-0033 already ships
// for every other platform, unchanged: approve-to-pair with a verification
// code (internal/pages/pairing_api.go) and a per-till bearer token on the
// /api/sync/* surface (internal/pages/sync_api.go). ADR-0023's original
// loopback-only bind was a conservative placeholder, not a considered
// permanent restriction. What the native shell receives from Start is
// still the loopback address — the WebView contract did not change.
//
// gomobile bind's cross-language boundary only supports a narrow set of
// types (strings, ints, bools, []byte, error, and a few others — no generics,
// no complex struct fields crossing directly) — this package's exported
// surface is deliberately minimal for that reason: three lifecycle
// functions plus a few setters and reporters (SetKioskPinned,
// ReportAndroidUpdateRefused/Accepted); SetBluetoothBridge, SetDiscoveryBridge and
// SetKioskBridge and SetUpdateBridge take the exported interface types declared IN this package,
// BluetoothBridge (ADR-0080), DiscoveryBridge (ut-docs#3218), KioskBridge
// (ut-docs#3466), UpdateBridge (ut-docs#6551) and TapToPayBridge (ut-docs#3049, with TapToPayCloud). Each must
// be declared here rather than merely referenced from its internal
// package (internal/bluetooth, internal/discovery): gobind only binds
// types from the package named on its command line, so a type from an unbound package compiles and builds a
// green .aar while silently dropping the function that referenced it (see
// BluetoothBridge's own doc comment for how this was found). The interface
// is itself built from bind-safe types only (string/int64/error), and the
// Go-interface-implemented-in-Kotlin "callback" shape is gomobile's
// standard mechanism for a Go handler that needs to reach native Android
// state — it is the pattern any future till-needs-native-hardware
// integration reuses (ADR-0080 §4), each declaring its own bind-local
// interface the same way.
//
// This package mutates PROCESS-WIDE environment variables (os.Setenv) to
// configure internal/app.Run, the same way the CLI's own pos.env/shell
// environment does. That's fine for a mobile app where this package owns
// the whole process, but means this is NOT safe to embed alongside other
// Go code that also touches os.Setenv/os.Environ() concurrently outside
// this package's own synchronization.
//
// Build (needs the Android SDK+NDK or Xcode, per platform — see
// ut-docs/adr/0023-android-ios-till-strategy.md for the full setup):
//
//	gomobile bind -target=android ./mobile
//	gomobile bind -target=ios ./mobile
package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/androidupdate"
	"github.com/universaltill/universal-till/internal/androidupdate/apkprefetch"
	"github.com/universaltill/universal-till/internal/androidupdate/installgate"
	"github.com/universaltill/universal-till/internal/app"
	"github.com/universaltill/universal-till/internal/bluetooth"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/cardreaders"
	"github.com/universaltill/universal-till/internal/credheal"
	"github.com/universaltill/universal-till/internal/devicepay"
	"github.com/universaltill/universal-till/internal/diagnostics"
	"github.com/universaltill/universal-till/internal/discovery"
	"github.com/universaltill/universal-till/internal/kiosk"
	"github.com/universaltill/universal-till/internal/lanandroid"
	"github.com/universaltill/universal-till/internal/listenport"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/paybroker"
	"github.com/universaltill/universal-till/internal/powerctl"
	"github.com/universaltill/universal-till/internal/procrestart"
	"github.com/universaltill/universal-till/internal/recovery"
	"github.com/universaltill/universal-till/internal/server"
	"github.com/universaltill/universal-till/internal/shellguard"
	"github.com/universaltill/universal-till/internal/tseshell"
)

// instance is one running server lifecycle. Start/Stop/IsRunning agree on
// current state by swapping this pointer under mu — never by holding mu
// across the blocking work (starting or stopping the actual server), so a
// slow Start can never make IsRunning/Stop block for the whole timeout.
type instance struct {
	dataDir string
	addr    string
	cancel  context.CancelFunc
	done    chan struct{} // closed once app.Run has fully returned
	err     error         // app.Run's result; only valid after done is closed
	// bound receives the server's one bind report (ut-docs#3290). nil in
	// the recovery-mode unit tests: a nil channel never fires.
	bound chan bindReport
	// listenAddr is the address runOnce asked the server to bind.
	listenAddr string
	// dbWork is true while app.Run works on the database, dbWorkEnded is
	// when it last stopped (nil: never) (ut-docs#8855).
	dbWork      atomic.Bool
	dbWorkEnded atomic.Pointer[time.Time]
}

// DatabaseWork and Migration are app.BootProgress.
func (i *instance) DatabaseWork(active bool) {
	if !active {
		now := time.Now()
		i.dbWorkEnded.Store(&now)
	}
	i.dbWork.Store(active)
}

// readyDeadline is when to give up on a server that does not answer. Database
// work does not count (after an update it can take minutes on a slow phone):
// the limit runs from its end.
func (i *instance) readyDeadline(began time.Time, limit time.Duration) time.Time {
	if i.dbWork.Load() {
		return time.Now().Add(limit)
	}
	if ended := i.dbWorkEnded.Load(); ended != nil && ended.After(began) {
		began = *ended
	}
	return began.Add(limit)
}

func (i *instance) Migration(done, total int) {
	startProgressMu.Lock()
	b := startProgress
	startProgressMu.Unlock()
	if b != nil {
		b.OnMigration(done, total)
	}
}

// StartProgressBridge is how the shell hears, during Start, how far the
// database update is: done of total migrations (ut-docs#8855). Called on the
// starting goroutine, so it must return quickly. It can start again at 0 (the
// update runs on a copy, and a refused copy is rebuilt).
type StartProgressBridge interface {
	OnMigration(done int, total int)
}

var (
	startProgressMu sync.Mutex
	startProgress   StartProgressBridge
)

// SetStartProgressBridge registers the shell's listener; nil removes it.
func SetStartProgressBridge(b StartProgressBridge) {
	startProgressMu.Lock()
	defer startProgressMu.Unlock()
	startProgress = b
}

// bindReport is what server.WithBoundAddr told runOnce about the bind.
type bindReport struct {
	addr  string
	moved bool
}

var (
	mu       sync.Mutex
	inst     *instance
	starting bool
	// ending is the done channel of a failed start that had not ended when
	// Start reported it; a new Start never runs beside it (ut-docs#8855).
	ending chan struct{}
	// restarting is non-nil (and closed when done) while restartInProcess
	// runs: Start and Stop wait for it and IsRunning reports true, so a
	// native caller (iOS TillController.resume's probe, Android's
	// TillService) never races the restart's own Stop/Start (ut-docs#3220).
	restarting chan struct{}
)

// Start boots the till server with its on-device data directory at dataDir
// (the native shell resolves this to whatever platform-appropriate sandboxed
// storage path it has — Android's Context.getFilesDir(), iOS's
// NSSearchPathForDirectoriesInDomains(.applicationSupportDirectory), or
// similar) and returns "127.0.0.1:<port>" once the server is confirmed
// accepting connections — ready for a WebView to load. That address may be
// serving the boot-failure recovery screen rather than the till itself
// (ut-docs#1437): a shell must load it either way and must not read a
// returned address as "healthy" — see waitUntilReady for the distinction.
//
// The returned address is what the in-process WebView loads, NOT what the
// server binds: the bind is "0.0.0.0:<port>" (every interface) on iOS and on
// Android while the LAN setting is ON, "127.0.0.1:<port>" on Android while it
// is OFF (the default; ADR-0228). A wildcard bind still accepts loopback
// connections, so the loopback address the caller gets works either way.
//
// The port is stable across launches (ut-docs#2722, chooseListenPort): the
// one served on last time (persisted in dataDir), else 8080, moving only if
// that is genuinely busy — paired replicas store this till's host:port.
//
// mDNS on Android (ut-docs#1256 gap, closed by ut-docs#2722): many Android
// Wi-Fi drivers drop inbound multicast an app hasn't asked to receive, so
// the native shell's TillService holds a WifiManager MulticastLock
// (CHANGE_WIFI_MULTICAST_STATE) while the server runs — without it an
// Android main till can't answer a replica searching for it after it moved.
// Still needs a real on-device check per device model; direct-IP sync and
// the pairing-code fallback work regardless.
//
// Idempotent while genuinely running: a second Start call with the same
// dataDir just returns the existing address (mirrors cmd/unitill-desktop's
// tillAlreadyRunning re-attach behavior — useful if the native shell's
// lifecycle calls Start more than once, e.g. iOS returning from
// background). A second Start with a DIFFERENT dataDir while already
// running is an error, not a silent ignore — the caller asked for
// something this process can't currently give it. If the server died on
// its own since the last successful Start (e.g. a listener error, not a
// Stop() call), Start does not lie about still being up — it notices via
// the dead instance's closed done channel and starts fresh instead of
// returning a stale address.
func Start(dataDir string) (string, error) {
	mu.Lock()
	waitForRestartLocked()
	mu.Unlock()
	return start(dataDir)
}

// start is Start without waiting for an in-process restart — the restart
// itself calls it.
func start(dataDir string) (string, error) {
	mu.Lock()
	if inst != nil {
		select {
		case <-inst.done:
			inst = nil // died on its own; fall through and start fresh
		default:
			if inst.dataDir != dataDir {
				addr := inst.addr
				mu.Unlock()
				return "", fmt.Errorf("mobile: already running against %q, cannot Start against %q (current address %s)", inst.dataDir, dataDir, addr)
			}
			addr := inst.addr
			mu.Unlock()
			return addr, nil
		}
	}
	if starting {
		mu.Unlock()
		return "", fmt.Errorf("mobile: Start already in progress")
	}
	starting = true
	mu.Unlock()
	defer func() {
		mu.Lock()
		starting = false
		mu.Unlock()
	}()
	if err := waitForEnding(); err != nil {
		return "", err
	}

	if err := os.Setenv("UT_DATA_DIR", dataDir); err != nil {
		return "", fmt.Errorf("mobile: set UT_DATA_DIR: %w", err)
	}
	// ut-docs#1239 (real device, 2026-08-28): an unrooted Android app has
	// no writable default temp directory — TMPDIR is unset and Go's
	// os.TempDir() fallback (/data/local/tmp) is not writable by an app
	// uid — so the Go-side os.CreateTemp callers (CSV/catalogue upload
	// staging, .bkp import, self-update) all die with an I/O error. Give
	// the process a temp dir inside its own sandbox. SQLite is NOT what
	// this protects: its temp-table needs are closed at the source by
	// temp_store=MEMORY in internal/db, and modernc's libc snapshots the
	// environment on first use, so a TMPDIR exported here may never reach
	// it anyway (independent review, 2026-08-28).
	//
	// A TMPDIR pointing at a directory that no longer exists counts as
	// unset — both for a host that rotated its dirs and for this very
	// export gone stale after a Stop/Start against a new dataDir (the
	// first draft's ==""-only guard left that stale path in place, and on
	// a TMPDIR-less machine it also poisoned os.TempDir() for the whole
	// process — every later os.CreateTemp/testing.TempDir failed with
	// ENOENT; same review).
	if cur := os.Getenv("TMPDIR"); cur == "" || !isDir(cur) {
		tmpDir := filepath.Join(dataDir, "tmp")
		if err := os.MkdirAll(tmpDir, 0o700); err != nil {
			return "", fmt.Errorf("mobile: create temp dir: %w", err)
		}
		if err := os.Setenv("TMPDIR", tmpDir); err != nil {
			return "", fmt.Errorf("mobile: set TMPDIR: %w", err)
		}
	}
	// The native shell supplies its own window/WebView; the server must
	// never try to open an OS browser on its own (same reasoning as
	// cmd/unitill-desktop/desktop.go's identical env var).
	if err := os.Setenv("UT_OPEN_BROWSER", "0"); err != nil {
		return "", fmt.Errorf("mobile: set UT_OPEN_BROWSER: %w", err)
	}
	// Bug report, 2026-07-28 (real device): the plugin store showed
	// "Marketplace: not connected" and registration failed with "dial tcp
	// 127.0.0.1:8081: connection refused". Root cause: config.Init's
	// UT_MARKETPLACE_ENDPOINT_URL default (internal/config/config.go) is a
	// dev-only loopback pointing at scripts/mock-marketplace, meant to be
	// overridden by a bundled pos.env in real distributions — the desktop
	// installers get this from packaging/pos.env.example
	// (UT_MARKETPLACE_ENDPOINT_URL=https://cloud.universaltill.com/api),
	// but nothing sets it for Android: there's no pos.env on a fresh phone
	// install, and this file never set it either. Only set it if the host
	// process doesn't already have one configured (e.g. a future
	// dev/staging override from the native Kotlin layer), same
	// don't-override-explicit-config posture as enroll.go.
	if os.Getenv("UT_MARKETPLACE_ENDPOINT_URL") == "" {
		if err := os.Setenv("UT_MARKETPLACE_ENDPOINT_URL", "https://cloud.universaltill.com/api"); err != nil {
			return "", fmt.Errorf("mobile: set UT_MARKETPLACE_ENDPOINT_URL: %w", err)
		}
	}

	// ADR-0228: the Android LAN rules apply only on Android. This package is
	// also the iOS library, which keeps its previous bind and no gate. app.Run
	// reads the env var and enables the rules (lanandroid.SetEnabled).
	rules := "0"
	if androidRules() {
		rules = "1"
	}
	if err := os.Setenv("UT_ANDROID_LAN_RULES", rules); err != nil {
		return "", fmt.Errorf("mobile: set UT_ANDROID_LAN_RULES: %w", err)
	}
	port, err := chooseListenPort(dataDir)
	if err != nil {
		return "", fmt.Errorf("mobile: find a free port: %w", err)
	}
	// ut-docs#3290: the port is probed free and then bound later by
	// app.Run, so something can take it in between (another package's test
	// on CI, another app on a phone). The server then falls back to a
	// loopback-only address on another port (internal/server,
	// ut-docs#1169), which is neither LAN-reachable nor the port being
	// polled. runOnce notices the moved bind at once; retry on a fresh
	// OS-chosen port instead of waiting out the 30s timeout.
	for attempt := 1; ; attempt++ {
		afterPortChosen(port)
		newInst, err := runOnce(dataDir, port)
		if err == nil {
			// ut-docs#2722: remember the port we actually served on, so the
			// next launch comes back on it and paired replicas keep reaching
			// this till. Best-effort: failing to persist only costs
			// stability, never startup.
			if p, perr := strconv.Atoi(port); perr == nil {
				if err := listenport.Save(dataDir, p); err != nil {
					fmt.Fprintf(os.Stderr, "mobile: could not persist listen port %d: %v\n", p, err)
				}
			}
			mu.Lock()
			inst = newInst
			mu.Unlock()
			return newInst.addr, nil
		}
		var moved *bindMovedError
		if !errors.As(err, &moved) {
			return "", err
		}
		if attempt >= maxBindAttempts {
			return "", fmt.Errorf("mobile: gave up after %d ports were each taken before the bind: %w", maxBindAttempts, err)
		}
		if err := waitForEnding(); err != nil {
			return "", err
		}
		if port, err = freePortOn(listenHost(dataDir)); err != nil {
			return "", fmt.Errorf("mobile: find a free port: %w", err)
		}
	}
}

// waitForEnding waits endGrace for a failed start that had not ended yet, so
// that two never run at once. The caller owns `starting`.
func waitForEnding() error {
	mu.Lock()
	previous := ending
	mu.Unlock()
	if previous == nil {
		return nil
	}
	select {
	case <-previous:
		mu.Lock()
		ending = nil
		mu.Unlock()
		return nil
	case <-time.After(endGrace):
		return errors.New("mobile: the previous start has not ended yet")
	}
}

// androidRules reports whether the Android LAN rules (ADR-0228) apply: the
// gomobile Android build only. A var as a test seam (the tests run on the
// host, not on Android).
var androidRules = func() bool { return runtime.GOOS == "android" }

// maxBindAttempts caps how many ports start tries when each one is taken
// between choosing it and binding it (ut-docs#3290).
const maxBindAttempts = 3

// afterPortChosen runs between choosing a port and app.Run binding it. A
// test seam only: tests take the port here to reproduce ut-docs#3290.
var afterPortChosen = func(port string) {}

// runApp is app.Run. A test seam only: tests swap in a func that panics to
// prove the goroutine recovers and still closes done (ut-docs#3313).
var runApp = app.Run

// readyLimit is the identity. A test seam only: tests shorten the wait.
var readyLimit = func(d time.Duration) time.Duration { return d }

// endGrace is how long a failed start may take to end before Start reports
// the failure anyway, and how long the next Start waits for it (ut-docs#8855).
var endGrace = 10 * time.Second

// bindMovedError is runOnce's report that the server bound somewhere other
// than the address it asked for (listenHost:<port>) — start retries on a
// fresh port.
type bindMovedError struct{ want, got string }

func (e *bindMovedError) Error() string {
	return fmt.Sprintf("mobile: port taken before the server bound it: asked for %s, bind moved to %s", e.want, e.got)
}

// runOnce boots app.Run on port and waits until it is ready. On any error
// the instance is already torn down.
func runOnce(dataDir, port string) (*instance, error) {
	// Two addresses, one port (ut-docs#1256): listenAddr is what the server
	// binds, localAddr is the loopback view of the same port: what
	// waitUntilReady polls and what the native shell gets back for its
	// WebView. ADR-0228 (ut-docs#7327): the bind is loopback unless the LAN
	// setting's marker says ON (all interfaces, so other tills can pair);
	// nothing off-device can open a socket while it is OFF.
	host := listenHost(dataDir)
	listenAddr := host + ":" + port
	localAddr := "127.0.0.1:" + port
	// On Android the connection gate and the Android policy are installed on
	// EVERY start, ON or OFF: a bind regression alone must never expose the
	// till. Elsewhere (iOS) there never was a gate and there is none now.
	if androidRules() {
		if err := os.Setenv("UT_LAN_GATE", "1"); err != nil {
			return nil, fmt.Errorf("mobile: set UT_LAN_GATE: %w", err)
		}
	}
	if err := os.Setenv("UT_LISTEN_ADDR", listenAddr); err != nil {
		return nil, fmt.Errorf("mobile: set UT_LISTEN_ADDR: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	newInst := &instance{dataDir: dataDir, addr: localAddr, listenAddr: listenAddr, cancel: cancel, done: make(chan struct{}), bound: make(chan bindReport, 1)}
	ctx = server.WithBoundAddr(ctx, func(actual string, moved bool) {
		select {
		case newInst.bound <- bindReport{addr: actual, moved: moved}:
		default: // one bind per app.Run; never block the server on it
		}
	})

	ctx = context.WithValue(ctx, app.BootProgressKey{}, app.BootProgress(newInst))

	go func() {
		defer logging.RecoverAndLog("mobile.run")
		defer close(newInst.done) // runs first on unwind, so waiters never hang on a panic
		newInst.err = runApp(ctx)
	}()

	// 10s was too tight in practice: a real low/mid-range Android phone's
	// first boot (fresh install: 18 migrations against a cold SQLite file,
	// plus wazero compiling any bundled plugins' WASM with no cache yet)
	// missed it and surfaced as "server did not become ready within 10s"
	// (reported 2026-07-28, real device). Desktop's equivalent wait
	// (cmd/unitill-desktop/desktop.go) made the same ~10s assumption, but
	// phone hardware skews weaker and more variable than desktop/POS
	// terminal hardware, so mobile gets more headroom than desktop rather
	// than copying its number.
	if err := waitUntilReady(localAddr, readyTimeout, newInst); err != nil {
		cancel()
		// Wait for the full teardown before reporting failure, but not
		// forever: a hung start still owes the operator an error to act on.
		select {
		case <-newInst.done:
		case <-time.After(endGrace):
			mu.Lock()
			ending = newInst.done
			mu.Unlock()
		}
		return nil, err
	}
	return newInst, nil
}

// waitForRestartLocked blocks, with mu held on entry and on return, until
// no in-process restart is running.
func waitForRestartLocked() {
	for restarting != nil {
		ch := restarting
		mu.Unlock()
		<-ch
		mu.Lock()
	}
}

// The app can't re-exec itself (iOS forbids exec; on Android it would
// replace the whole app process), so "Restart now" after joining a shop or
// staging a backup restore restarts the server in-process instead
// (ut-docs#3220): procrestart calls restartInProcess in place of its
// re-exec, and Supported() is true only because of this registration.
func init() {
	// restartReady: a restart requested during boot (the Android LAN setting's
	// startup reconcile asks for one) waits for the server to be up instead of
	// failing with "not running" and being dropped (ut-docs#7327 review I2).
	procrestart.SetRestarter(restartInProcess, restartReady)
	// ADR-0194 §2.3: the AAR is one build for every flavor and carries no
	// linker stamp, so the install channel comes only from SetInstallChannel.
	// A shell that never calls it fails closed to "appstore".
	buildinfo.RequireExplicitChannel()
}

// restartReady reports whether restartInProcess can run now: a server
// instance exists (Start has returned). False while Start is still booting.
func restartReady() bool {
	mu.Lock()
	defer mu.Unlock()
	return inst != nil
}

// restartInProcess stops the running server and starts it again on the
// same data dir. Start reuses the persisted port (just released by Stop)
// and runs app.Run's startup path again, which applies a staged restore
// (db.ApplyPendingRestore) — so the WebView's /healthz poll on the same
// address reloads straight into the restored till.
func restartInProcess() error {
	mu.Lock()
	if restarting != nil {
		mu.Unlock()
		return errors.New("mobile: a restart is already in progress")
	}
	cur := inst
	if cur == nil {
		mu.Unlock()
		return errors.New("mobile: restart requested but the till server is not running")
	}
	done := make(chan struct{})
	restarting = done
	mu.Unlock()
	defer func() {
		mu.Lock()
		restarting = nil
		close(done)
		mu.Unlock()
	}()
	stop()
	if _, err := start(cur.dataDir); err != nil {
		return fmt.Errorf("mobile: restart: %w", err)
	}
	return nil
}

// Stop gracefully shuts the server down and BLOCKS until it has actually
// finished — including internal/server.Start's own shutdown drain and
// internal/app.Run's deferred database.Close() — not just until the
// shutdown signal has been sent. This matters: a native shell that calls
// Stop() and then quickly Start()s again against the SAME on-device
// dataDir (e.g. an app backgrounded then rapidly foregrounded) must not
// race the old instance's in-flight teardown against the new instance's
// db.Open() on the same SQLite file. Safe to call when not running
// (no-op). A caller wanting non-blocking behavior should call this from
// its own background thread/coroutine, same as any blocking mobile API.
func Stop() {
	mu.Lock()
	waitForRestartLocked()
	mu.Unlock()
	stop()
}

// stop is Stop without waiting for an in-process restart.
func stop() {
	mu.Lock()
	cur := inst
	inst = nil
	mu.Unlock()
	if cur == nil {
		return
	}
	cur.cancel()
	<-cur.done
}

// Resume tells the till the app is in the foreground again (iOS scene
// active, Android Activity resumed). A suspended phone app runs no timers, so
// the cloud credential self-heal (ADR-0222) would otherwise notice a dead
// credential, or run an overdue wake, only at the next tick: Resume makes it
// ask the cloud once now and heal in the background. It never blocks, never
// restarts or touches the server (a sale may be open) and is a no-op when the
// server is not running. Safe to call on every foreground.
func Resume() {
	credheal.Resume()
}

// IsRunning reports whether a Start'd server is genuinely still up — not
// just whether Start was last called without a matching Stop. If the
// server died on its own (closed done channel, no Stop() call), this
// notices and corrects the tracked state instead of reporting stale
// success.
func IsRunning() bool {
	mu.Lock()
	defer mu.Unlock()
	if restarting != nil {
		return true // coming straight back; a native restart now would race it
	}
	if inst == nil {
		return false
	}
	select {
	case <-inst.done:
		inst = nil
		return false
	default:
		return true
	}
}

// WindowMode returns the current persisted display.window_mode through the
// local server's loopback-only shell endpoint. Empty means unavailable and
// callers must keep system bars visible.
func WindowMode() string {
	mu.Lock()
	cur := inst
	mu.Unlock()
	if cur == nil || cur.addr == "" {
		return ""
	}
	client := http.Client{Timeout: 800 * time.Millisecond}
	resp, err := client.Get("http://" + cur.addr + "/api/window-mode?control=android")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var body struct {
		Data struct {
			WindowMode string `json:"window_mode"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&body) != nil {
		return ""
	}
	return body.Data.WindowMode
}

// BluetoothBridge is the gomobile-bind-visible mirror of
// bluetooth.AndroidBridge, declared HERE rather than referenced from
// internal/bluetooth (ADR-0080 amendment, review finding on ut-docs#1721:
// an earlier draft declared only bluetooth.AndroidBridge and referenced it
// from this package's SetBluetoothBridge signature — that compiled, bound,
// and built a green .aar, but gobind only generates Java/Kotlin bindings
// for types declared in the package named on its `gomobile bind` command
// line (`./mobile`, per android/app/build.gradle.kts's generateAar task);
// a parameter type from an unbound package is silently dropped — verified
// empirically: gobind emits "skipped function SetBluetoothBridge with
// unsupported parameter or return types" and still exits 0, so every gate
// stayed green while the method Kotlin needed simply didn't exist).
//
// Kept structurally identical to bluetooth.AndroidBridge on purpose: Go
// interface satisfaction is structural, so SetBluetoothBridge below passes
// its argument straight to bluetooth.SetAndroidBridge with no adapter, and
// the two types staying in lockstep is enforced by internal/bluetooth's own
// androidBridgeClient tests (which use bluetooth.AndroidBridge directly) —
// a mismatch between the two shapes is a compile error at that call site,
// not a runtime surprise.
type BluetoothBridge interface {
	// ListDevices returns the devices currently bonded with this device's
	// adapter, JSON-encoded as a []Device (see bluetooth.Device).
	ListDevices() (devicesJSON string, err error)
	// Scan runs one bounded discovery of at most timeoutMillis and returns
	// the not-yet-bonded devices seen, JSON-encoded as a []Device.
	Scan(timeoutMillis int64) (devicesJSON string, err error)
	// Pair bonds (and connects) the device with this address.
	Pair(address string) error
	// Forget removes the bond for the device with this address.
	Forget(address string) error
}

// SetBluetoothBridge registers Android's own Bluetooth stack with
// internal/bluetooth (ADR-0080, ut-docs#1721). Kotlin calls it exactly once,
// from TillService.kt, right after Mobile.start() succeeds, passing an
// object implementing the gomobile-generated Java/Kotlin binding of
// BluetoothBridge above (BluetoothAdapter/BluetoothLeScanner behind it).
// From then on the Bluetooth devices page's bluetooth.NewDBusClient hands
// out a Client that forwards to that bridge on Android, instead of the
// ErrUnsupportedPlatform it returns while no bridge is registered
// (ut-docs#1643). Passing nil un-registers, restoring that default.
//
// The Kotlin implementation now calls this with a real implementation
// (TillService.kt:115, Mobile.setBluetoothBridge(BluetoothBridgeImpl(...)));
// its BLUETOOTH_SCAN/BLUETOOTH_CONNECT permission flow and on-device
// verification were the separate follow-up ut-docs#1731.
func SetBluetoothBridge(b BluetoothBridge) {
	bluetooth.SetAndroidBridge(b)
}

// DiscoveryBridge is the gomobile-bind-visible mirror of
// discovery.NativeBridge (ut-docs#3218), declared here for the same reason as
// BluetoothBridge above: gobind binds only types declared in ./mobile. The
// iOS shell implements it in Swift (BonjourBridge.swift: NWBrowser to browse,
// DNSServiceRegister to advertise), because hashicorp/mdns's raw multicast
// sockets need an Apple entitlement the app does not have. Kept structurally
// identical to discovery.NativeBridge, so SetDiscoveryBridge passes its
// argument straight through; a mismatch is a compile error there.
type DiscoveryBridge interface {
	// Browse runs one bounded browse for serviceType and returns JSON:
	// {"entries":[{"name","host","port","txt":["k=v",…]}],"error":""}.
	// error is "local_network_denied" when the Local Network permission
	// was refused.
	Browse(serviceType string, timeoutMillis int64) string
	// Advertise publishes instance under serviceType on port; txtJSON is a
	// JSON array of "key=value" strings. Returns "" on success.
	Advertise(instance, serviceType string, port int64, txtJSON string) string
	// StopAdvertising withdraws the advertisement, if any.
	StopAdvertising()
}

// SetDiscoveryBridge registers the platform's own service-discovery API with
// internal/discovery (ut-docs#3218). The iOS shell calls it once, before
// MobileStart, so the first advertisement already goes through Bonjour.
// Passing nil un-registers, restoring the hashicorp/mdns default.
func SetDiscoveryBridge(b DiscoveryBridge) {
	discovery.SetNativeBridge(b) // a nil DiscoveryBridge converts to a nil NativeBridge
}

// SetInstallChannel hands the build's install channel (ADR-0194 §2.3:
// sideload | play | appstore | direct) to the till. The Kotlin shell passes
// BuildConfig.INSTALL_CHANNEL exactly once, from TillService.kt, BEFORE
// Mobile.start(). The first call wins and later calls change nothing; an
// unknown value is stored as "appstore" (fail closed). Nothing else (settings,
// env, a synced directive, request input) can set or change the channel.
func SetInstallChannel(channel string) {
	buildinfo.SetChannelOnce(channel)
}

// ReportedInstallChannel is the channel Go resolved (after SetInstallChannel).
// The on-reader shell asserts it equals "reader" before it starts the server:
// if it resolved to the fail-closed "appstore" the loopback force, the shell
// cookie and the LAN refusal would silently switch off (ADR-0235 Decision 3).
func ReportedInstallChannel() string { return string(buildinfo.CurrentChannel()) }

// ShellCookie is the per-process secret the on-reader shell installs in its
// WebView's CookieManager as ut_shell for http://127.0.0.1:<port> (HttpOnly,
// SameSite=Strict). Without it every loopback request except GET /healthz is
// refused (ADR-0235 Decision 5). It is "" on every other channel: those
// builds do not use a cookie. Never log it or put it in a URL.
func ShellCookie() string {
	if !buildinfo.OnReaderApp() {
		return ""
	}
	return shellguard.Value()
}

// SetDeviceModel registers the on-device hardware model string (Android's
// Build.MODEL) with internal/diagnostics (ut-docs#2235), mirroring
// SetBluetoothBridge's shape above. Kotlin calls it exactly once, from
// TillService.kt, before Mobile.start(), so the very first diagnostics
// inventory event this boot already carries the real model instead of the
// "" every build reported before this existed. Passing "" clears it,
// restoring that default.
func SetDeviceModel(model string) {
	diagnostics.SetDeviceModel(model)
}

// KioskBridge is the gomobile-bind-visible mirror of kiosk.Bridge
// (ut-docs#3466, ADR-0142 D3), declared HERE for the same reason as
// BluetoothBridge above: gobind binds only types declared in the package
// named on its command line (./mobile), and a parameter type from an
// unbound package makes it silently skip the whole function — exit 0, a
// green .aar, and no setKioskBridge for Kotlin to call
// (scripts/ci/guard-gobind-skip.sh is the guard for that class). Kept
// structurally identical to kiosk.Bridge, so SetKioskBridge passes its
// argument straight through; a mismatch is a compile error there.
//
// It is the Go→native half of the remote kiosk_unlock directive: the Go
// cloudsync loop, not the WebView, calls it, so it works while the page the
// kiosk shows is broken. Unlike BluetoothBridge (registered once by
// TillService), MainActivity owns it — Lock Task, the release window and
// loadUrl are Activity state — registering it in onResume and clearing it
// (null) in onPause. The call arrives on a Go goroutine; the
// implementation switches to the UI thread itself.
type KioskBridge interface {
	// ReleaseKiosk releases the self-order Lock Task pin, opens the
	// release window and loads /login. A returned error is the
	// directive's failure reason.
	ReleaseKiosk() error
}

// SetKioskBridge registers MainActivity's KioskBridge with internal/kiosk,
// where AndroidNativeWindowController.ReleaseKiosk reads it (that package
// cannot import this one: mobile → app → pages). Passing nil (Kotlin null,
// from onPause) un-registers it; a kiosk_unlock arriving then fails with
// reason no_shell.
func SetKioskBridge(b KioskBridge) {
	kiosk.SetBridge(b) // a nil KioskBridge converts to a nil kiosk.Bridge
}

// PowerBridge is the gobind-visible mirror of powerctl.CloseBridge: the
// native half of the Power panel's "Close app" (declared HERE for
// BluetoothBridge's reason; kept structurally identical so SetPowerBridge
// passes its argument straight through). CloseApp hands the close to
// MainActivity and returns at once — the Activity stops the till, finishes
// its task and ends the process a moment later. It cannot turn the tablet
// off: Android allows that only to a device owner.
type PowerBridge interface {
	CloseApp() error
}

// SetPowerBridge registers MainActivity's PowerBridge in onResume and clears
// it (null) in onPause, like SetKioskBridge: a backgrounded Activity cannot
// close itself, so Close app is not offered while none is registered.
func SetPowerBridge(b PowerBridge) {
	if b == nil {
		powerctl.NativeClose.Store(nil)
		return
	}
	var c powerctl.CloseBridge = b
	powerctl.NativeClose.Store(&c)
}

// UpdateBridge is the gobind-visible mirror of apkprefetch.Prefetcher
// (ut-docs#6551) — declared here for BluetoothBridge's reason; kept
// structurally identical so SetUpdateBridge passes it straight through.
type UpdateBridge interface {
	// PrefetchUpdate downloads and verifies the update APK without
	// launching the installer; it returns once the work is handed over.
	PrefetchUpdate() error
	// PrepareNightInstall is true when a verified APK at least as new as version is copied into an install session and only the commit is missing. Starts that work in the background when it is not there yet, and answers false until then. Always false when the device cannot install without a tap or cannot open the app again by itself. Returns false when the downloaded APK is older than version.
	PrepareNightInstall(version string) bool
	// CommitNightInstall commits the prepared session; Android then replaces the app and ends this process.
	CommitNightInstall() error
}

// SetUpdateBridge registers SelfUpdateActivity's prefetch bridge (sideload
// flavours only; onResume) and clears it with nil (onPause). The nightly
// scheduler keeps the day's slot unspent while none is registered.
func SetUpdateBridge(b UpdateBridge) {
	if b == nil {
		apkprefetch.Current.Store(nil)
		return
	}
	var p apkprefetch.Prefetcher = b
	apkprefetch.Current.Store(&p)
}

// SetKioskPinned records the self-order pin state MainActivity now intends
// (ut-docs#3466, ADR-0142 D5), mirroring SetDeviceModel's shape: Kotlin
// calls it from engageKioskLock (true) and releaseKioskLock (false), and
// the check-in reports it as DeviceExtra's kiosk_pinned.
func SetKioskPinned(pinned bool) {
	kiosk.SetKioskPinned(pinned)
}

// KioskPinReady reports whether the shell may request the self-order
// screen pin: setup finished and an active manager/admin has a PIN
// (ut-docs#8000). False before the server is up, and on any read error.
// Kotlin: Mobile.kioskPinReady(). Cheap (two local SQLite reads); fine on
// the UI thread.
func KioskPinReady() bool {
	f := kiosk.PinReadyProvider.Load()
	if f == nil {
		return false
	}
	return (*f)()
}

// ReportAndroidUpdateRefused tells the fleet roster that MainActivity refused
// a downloaded update APK (ut-docs#5446, ADR-0179). Kotlin passes only the
// closed reason class (UpdateLogic.RefuseClass.wire), never the detailed
// reason; internal/androidupdate validates it and raises the keyed problem
// that rides the heartbeat. It needs no running server.
func ReportAndroidUpdateRefused(reasonClass string) {
	androidupdate.ReportRefused(reasonClass)
}

// ReportAndroidUpdateAccepted resolves an earlier ReportAndroidUpdateRefused:
// a later update APK passed the signer check.
func ReportAndroidUpdateAccepted() {
	androidupdate.ReportAccepted()
}

// ClaimUpdateInstall asks the till right before an update replaces the app: true
// when no sale, order or payment is open, and from then on none can start until
// ReleaseUpdateInstall (or the restart deadline). False while the till is busy.
func ClaimUpdateInstall() bool {
	g := installgate.Current.Load()
	return g != nil && g.Claim()
}

// ReleaseUpdateInstall: the install did not happen, the till sells again.
func ReleaseUpdateInstall() {
	if g := installgate.Current.Load(); g != nil {
		g.Release()
	}
}

// NewestUpdateVersion is the newest version the till knows of, "" when unknown.
// The shell uses it to drop a downloaded file that has become too old.
func NewestUpdateVersion() string {
	if g := installgate.Current.Load(); g != nil {
		return g.Newest()
	}
	return ""
}

// TapToPayBridge is the gomobile-bind-visible mirror of devicepay.Bridge
// (ut-docs#3049, ADR-0125 §3): the iOS shell's Tap to Pay on iPhone side,
// implemented in Swift (ios/UniversalTill/TapToPay/TapToPayBridge.swift).
// Declared here, not referenced from internal/devicepay, for the reason
// BluetoothBridge documents — gobind binds only this package's types — and
// kept structurally identical to devicepay.Bridge (mobile_test.go asserts
// both directions) so SetTapToPayBridge passes it straight through. Every
// method takes and returns strings only (JSON across the boundary).
//
// The web page never starts a payment or sees a result through this: the
// chain is plugin → host fn (#6455) → devicepay → this bridge → Swift, so
// the approval verdict never lives in JS (ADR-0125's rejected alternative).
type TapToPayBridge interface {
	Capabilities() string
	Collect(requestJSON string) string
	Cancel(idempotencyKey string)
	Setup(provider string) string
	ShowEducation(provider string) string
}

// SetTapToPayBridge registers the Swift Tap to Pay bridge with
// internal/devicepay; nil un-registers it. The shell calls it only when the
// build's UT_TAP_TO_PAY flag is on: with the scene .active, and nil on
// .background (ADR-0125 §3e) — never on .inactive, which Apple's own
// sheets cause mid-payment.
func SetTapToPayBridge(b TapToPayBridge) {
	devicepay.SetBridge(b) // a nil TapToPayBridge converts to a nil devicepay.Bridge
	// ut-docs#6566: the card reader registry offers a tap_to_pay reader only
	// while a bridge is registered; core never imports devicepay itself.
	cardreaders.TapToPayAvailable = func() bool { return devicepay.RegisteredBridge() != nil }
}

// TapToPayResolver is the gomobile-bind-visible mirror of
// devicepay.Resolver (ut-docs#6533): the Android shell's "the operator says
// the earlier payment was / was not charged". Separate from TapToPayBridge so
// the iOS protocol is unchanged. outcome is "not_charged" or "charged"
// (devicepay.OutcomeNotCharged / OutcomeCharged); a JSON SetupResult comes back.
type TapToPayResolver interface {
	Resolve(idempotencyKey, outcome string) string
}

// SetTapToPayResolver registers the Android resolver with internal/devicepay;
// nil un-registers it. Registered and cleared together with the bridge.
func SetTapToPayResolver(r TapToPayResolver) {
	devicepay.SetResolver(r) // a nil TapToPayResolver converts to a nil devicepay.Resolver
}

// TapToPayCloud forwards one payment-broker call to ut-cloud
// (internal/paybroker.Call: fixed op allow-list, this till's ADR-0116
// device credential, 15 s bound) and returns the response body. It is an
// in-process call from Swift only, never an HTTP route, so the
// (iOS: 0.0.0.0-bound) server exposes nothing new; the credential never leaves Go.
//
// A failure's error text is a stable code Swift maps to a capability or
// decline reason: the cloud's own error code (e.g. not_onboarded,
// invalid_request, provider_unavailable), else http_<status>, or one of
// op_not_allowed (the shell may not refund), no_attempt (a session_create
// that is not core's in-flight attempt), not_enrolled, offline,
// response_too_large, request_too_large, insecure_endpoint, failed.
func TapToPayCloud(provider, op, bodyJSON string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), paybroker.Timeout)
	defer cancel()
	out, err := paybroker.Call(ctx, paybroker.CallerNative, provider, op, []byte(bodyJSON))
	if err != nil {
		return "", errors.New(tapToPayErrorCode(err))
	}
	return string(out), nil
}

func tapToPayErrorCode(err error) string {
	var he *paybroker.HTTPError
	switch {
	case errors.As(err, &he):
		if he.Code != "" {
			return he.Code
		}
		return "http_" + strconv.Itoa(he.Status)
	case errors.Is(err, paybroker.ErrNotAllowed):
		return "op_not_allowed"
	case errors.Is(err, paybroker.ErrNotEnrolled):
		return "not_enrolled"
	case errors.Is(err, paybroker.ErrOffline):
		return "offline"
	case errors.Is(err, paybroker.ErrResponseTooLarge):
		return "response_too_large"
	case errors.Is(err, paybroker.ErrRequestTooLarge):
		return "request_too_large"
	case errors.Is(err, paybroker.ErrInsecureEndpoint):
		return "insecure_endpoint"
	case errors.Is(err, paybroker.ErrNoAttempt):
		return "no_attempt"
	default:
		return "failed"
	}
}

// defaultListenPort is the port a till with nothing persisted asks for
// first. A var only so tests can point it at a port that is free on the
// machine running them.
var defaultListenPort = listenport.DefaultPort

// readerListenPort is where the on-reader app starts looking (ADR-0235). Not 8080: the
// terminal vendor's own reader app listens there.
const readerListenPort = 18480

// chooseListenPort picks a STABLE port (ut-docs#2722): the port this till
// served on last launch, else the well-known default, moving up only when
// that one is genuinely busy — and only letting the OS pick a random port
// as the very last resort. Before #2722 this was always freePort(), a fresh
// ephemeral port per launch, and every restart of an Android main till left
// its paired replicas knocking on a dead port.
func chooseListenPort(dataDir string) (string, error) {
	def := defaultListenPort
	if buildinfo.OnReaderApp() {
		// ut-docs#7093: the terminal vendor's reader app serves on 8080; sharing it crashed
		// that app in a loop. Stay in our own range, and move a port an earlier version saved.
		def = readerListenPort
		if saved := listenport.Saved(dataDir); saved != 0 && saved < readerListenPort {
			_ = listenport.Save(dataDir, readerListenPort)
		}
	}
	if p := listenport.Choose(dataDir, def, listenport.Bindable); p != 0 {
		return strconv.Itoa(p), nil
	}
	return freePortOn(listenHost(dataDir))
}

// listenHost is the interface the embedded server binds (ADR-0228 Decision 2):
// 0.0.0.0 only when the LAN setting's marker file says ON, else loopback. It
// reads only the marker because that is all that exists before the database
// opens; the till compares it with the database value once it is open and any
// disagreement closes (internal/pages lanAndroidStartup). An absent or
// unreadable marker is loopback.
func listenHost(dataDir string) string {
	// ADR-0235: the on-reader app has no LAN role. Loopback before the marker
	// is even read; a stale marker (a restored backup) is removed, never obeyed.
	if buildinfo.OnReaderApp() {
		if lanandroid.MarkerOn(dataDir) {
			_ = lanandroid.SetMarker(dataDir, false)
		}
		return "127.0.0.1"
	}
	if !androidRules() {
		return "0.0.0.0" // iOS and any other embedding: the bind it always had
	}
	if lanandroid.MarkerOn(dataDir) {
		return "0.0.0.0"
	}
	return "127.0.0.1"
}

// freePort asks the OS for an unused port, probed on ALL interfaces
// (0.0.0.0), matching exactly what Start binds it on (ut-docs#1256 review
// finding: probing loopback-only while binding 0.0.0.0 elsewhere meant a
// port merely free on loopback but already held on some other interface
// would pass this probe and then reliably fail the real bind — not the
// harmless microsecond TOCTOU race this comment used to describe. That
// failure is worse than a retry: internal/server.listenWithFallback
// deliberately degrades a wildcard bind failure to 127.0.0.1 (ut-docs#1169),
// silently undoing this whole feature, on a different port than
// waitUntilReady is polling). Probing 0.0.0.0:0 instead makes the probed
// port free on every interface, which is exactly what the real bind needs,
// closing the mismatch. The probe-then-bind gap itself remains: start
// detects a bind that moved anyway and retries (ut-docs#3290).
func freePort() (string, error) { return freePortOn("0.0.0.0") }

// freePortOn probes the same host the server will bind (ADR-0228).
func freePortOn(host string) (string, error) {
	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		return "", err
	}
	defer ln.Close()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	return port, err
}

// waitUntilReady polls addr's /healthz until a listener the operator can
// act on is up, timeout elapses (not counting database work, see
// readyDeadline), or app.Run itself already exited (a fast,
// fatal startup failure — e.g. a bad config — shouldn't make the caller
// wait out the full timeout to find out).
//
// "Ready" here is deliberately NOT the same thing as "healthy" (ut-docs#1437):
// a healthy till answers /healthz 200, but internal/app.Run can also boot
// straight into recovery mode (ADR-0075) on a startup failure an operator
// can plausibly fix — migrations, a corrupt DB file, disk full — and
// internal/recovery's healthHandler deliberately keeps answering 503 for
// the entire time recovery mode is serving, so every shell's
// healthy-vs-unhealthy lock/exit-gating logic (ut-docs#1437, #1438) stays
// unchanged. Before this fix, waitUntilReady only accepted a 200, so a real
// boot-failure recovery mode on Android timed out after the full 30s
// ("mobile: server did not become ready within 30s") and the WebView never
// navigated — the operator saw a white page instead of the recovery
// screen's reference code, Retry and safe-mode buttons (seen on a real
// tablet, ut-docs#1437). A response is now also treated as ready when it's
// a 503 carrying recovery.HeaderMode: recovery.ModeRecovery — recovery
// mode's own signal that a listener is up and actionable, distinct from
// /healthz's unchanged health signal. Any other response (a bare 503,
// connection refused, etc.) keeps polling until the timeout, same as
// today.
//
// Start polls the loopback address even though the server binds 0.0.0.0
// (ut-docs#1256): a wildcard bind answers on loopback, and 0.0.0.0 is not a
// portable DIAL target.
//
// A bind report on inst.bound that says the bind moved off 0.0.0.0:<port>
// ends the wait at once with a *bindMovedError (ut-docs#3290): nothing will
// ever answer on addr, and start retries on a fresh port.
func waitUntilReady(addr string, timeout time.Duration, inst *instance) error {
	timeout = readyLimit(timeout)
	client := &http.Client{Timeout: 500 * time.Millisecond}
	began := time.Now()
	sawBind := false
	for time.Now().Before(inst.readyDeadline(began, timeout)) {
		select {
		case <-inst.done:
			if inst.err != nil {
				return fmt.Errorf("mobile: server failed to start: %w", inst.err)
			}
			return fmt.Errorf("mobile: server exited before becoming ready")
		case b := <-inst.bound:
			if b.moved {
				return &bindMovedError{want: inst.listenAddr, got: b.addr}
			}
			sawBind = true
		default:
		}
		if resp, err := client.Get("http://" + addr + "/healthz"); err == nil {
			// A 200 counts only after our own server reported its bind: it
			// reports before it serves, so a 200 before that came from
			// whatever holds the port (ut-docs#3290 review). Recovery mode
			// never reports a bind; its header is its own proof.
			ready := (resp.StatusCode == http.StatusOK && sawBind) ||
				(resp.StatusCode == http.StatusServiceUnavailable && resp.Header.Get(recovery.HeaderMode) == recovery.ModeRecovery)
			resp.Body.Close()
			if ready {
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("mobile: server did not become ready within %s", timeout)
}

// isDir reports whether path exists and is a directory — the TMPDIR
// validity check Start uses to treat a stale export as unset.
func isDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// KeepAwakeBridge is the gomobile-bind-visible mirror of
// lanandroid.KeepAwake (ADR-0228 Decision 4, ut-docs#7327), declared here for
// BluetoothBridge's reason (gobind binds only this package's types). Kotlin's
// TillService implements it: it holds the locks and reads the platform.
type KeepAwakeBridge interface {
	// SetLanMode is called after every server start and restart with Go's
	// answer (the marker AND the database value).
	SetLanMode(on bool)
	// SleepProtection answers "protected", "partial:<n>", "unknown" or
	// "not_applicable"; anything else is read as unknown.
	SleepProtection() string
	// OpenBatterySettings opens the system battery-optimisation screen.
	OpenBatterySettings() error
	// DiagnosticsLine is one line of lock and battery state.
	DiagnosticsLine() string
}

// SetKeepAwakeBridge registers the shell's KeepAwakeBridge; call it before
// Start so the first start already reaches it. nil clears it.
func SetKeepAwakeBridge(b KeepAwakeBridge) {
	if b == nil {
		lanandroid.Shell.Store(nil)
		return
	}
	var k lanandroid.KeepAwake = b
	lanandroid.Shell.Store(&k)
}

// LanServerOn reports whether the LAN server role is ON right now (marker
// and database agree). Named LanServerOn, not LANServerOn, so gobind emits
// lanServerOn for Kotlin.
func LanServerOn() bool { return lanandroid.EffectiveNow() }

// TseShellBridge is the gomobile-bind-visible mirror of tseshell.PathProvider
// (ADR-0229 Decision 3, still Proposed; ships dark behind SetTseShellEnabled).
type TseShellBridge interface {
	// ResolveTseVolume returns the app-specific directory on the removable
	// volume, or "" when there is none.
	ResolveTseVolume() string
}

// SetTseShellBridge registers the Kotlin path provider (nil clears it).
func SetTseShellBridge(b TseShellBridge) {
	if b == nil {
		tseshell.SetProvider(nil)
		return
	}
	tseshell.SetProvider(b)
}

// SetTseShellEnabled flips the TSE shell flag. Default OFF; while OFF every
// event below is ignored.
func SetTseShellEnabled(on bool) { tseshell.SetEnabled(on) }

// TseVolumeChanged is the shell's mount/unmount/USB attach event: Go
// re-resolves the path through the bridge. Call it off the main thread.
func TseVolumeChanged() { tseshell.VolumeChanged() }

// TseCardRemoved is the shell's card_removed event: fail closed at once.
// Call it off the main thread (the driver may hold its lock for an I/O).
func TseCardRemoved() { tseshell.CardRemoved() }

// TseShellDiagnostics is the single diagnostics line for the shell.
func TseShellDiagnostics() string { return tseshell.DiagnosticsLine() }
