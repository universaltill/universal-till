// Package powerctl is the till's "Power" capability layer: what the Power
// panel (left rail, next to Lock) may offer on THIS device, and the narrow
// actions behind it. The HTTP handlers (internal/pages/power_api.go) own the
// manager-PIN gate and the "nothing in progress" refusals; this package only
// answers "can this device do X" and does X.
//
// Three actions, each offered only where it really works:
//
//   - Restart the app: internal/procrestart (not here).
//   - Close the app: Android hands off to the native shell through a
//     registered CloseBridge (finish the activity, stop the till cleanly);
//     elsewhere the process asks Run to stop (the same context cancel Ctrl-C
//     and SIGTERM use, so background work drains and SQLite closes) — except
//     under a supervisor that restarts it (systemd Restart=always), where
//     "close" would silently become "restart" and is therefore not offered.
//   - Turn off the device: Linux only, through one fixed argv
//     (`systemctl poweroff`, via `sudo -n` unless already root). There is no
//     shell, no caller-supplied string and no other verb. The capability is
//     probed with `sudo -n -l` (asks sudo whether that exact command is
//     allowed without running it), so a till without the grant never shows
//     the option. Android, Windows and macOS never offer it.
//
// Core neutral: nothing here knows a vendor, a country or a plugin.
package powerctl

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// CloseBridge is the native half of "Close app" on Android (registered by
// mobile.SetPowerBridge from MainActivity). CloseApp returns once the close
// is handed over; it must not block until the process is gone.
type CloseBridge interface {
	CloseApp() error
}

// NativeClose holds the registered native close hook (nil pointer: none). A
// plain exported slot, not a setter func: its one production writer is
// mobile.SetPowerBridge (gomobile-bind package, no main), which the
// whole-program deadcode guard does not root, so a setter would be reported
// as dead code (same reason as internal/kiosk's baseline entries).
var NativeClose atomic.Pointer[CloseBridge]

var (
	closeBridge = &NativeClose
	quitFn      atomic.Pointer[func()]
)

// SetQuit registers the function that asks the running server to stop
// gracefully (internal/app.Run registers its context cancel). nil clears it.
func SetQuit(fn func()) {
	if fn == nil {
		quitFn.Store(nil)
		return
	}
	quitFn.Store(&fn)
}

// Test seams.
var (
	goos       = runtime.GOOS
	getenv     = os.Getenv
	geteuid    = os.Geteuid
	lookPath   = exec.LookPath
	runCommand = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return exec.CommandContext(ctx, name, args...).CombinedOutput()
	}
	now         = time.Now
	probeTTL    = 60 * time.Second
	execTimeout = 15 * time.Second
)

// CloseKind says how Close app works here.
type CloseKind string

const (
	CloseNone    CloseKind = ""        // not offered
	CloseNative  CloseKind = "native"  // Android: the shell finishes the app
	CloseProcess CloseKind = "process" // the process stops itself
)

// Close reports how (and whether) Close app works on this device.
func Close() CloseKind {
	if closeBridge.Load() != nil {
		return CloseNative
	}
	if quitFn.Load() == nil {
		return CloseNone
	}
	switch goos {
	case "android", "ios":
		return CloseNone // no native bridge registered: never fake it
	case "linux":
		// systemd sets INVOCATION_ID for every unit it runs. Our unit has
		// Restart=always, so a clean exit would be a restart in 3 seconds.
		if getenv("INVOCATION_ID") != "" {
			return CloseNone
		}
	}
	return CloseProcess
}

// ErrNotSupported is returned by an action this device cannot do.
var ErrNotSupported = errors.New("powerctl: not supported on this device")

// CloseApp performs Close app per Close(). It returns after the request is
// handed over (the process or shell stops a moment later, so the HTTP
// response can still reach the browser).
func CloseApp() error {
	switch Close() {
	case CloseNative:
		return (*closeBridge.Load()).CloseApp()
	case CloseProcess:
		(*quitFn.Load())()
		return nil
	}
	return ErrNotSupported
}

// poweroffArgv is the ONLY command this package ever runs to turn the device
// off. A constant: nothing a caller or request supplies reaches it.
var poweroffArgv = []string{"systemctl", "poweroff"}

var (
	probeMu     sync.Mutex
	probeAt     time.Time
	probeResult bool
)

// PowerOffSupported reports whether "Turn off the device" can work now:
// Linux, and either root or a sudo grant that allows exactly
// `systemctl poweroff` without a password. Cached for a minute.
func PowerOffSupported() bool {
	if goos != "linux" {
		return false
	}
	probeMu.Lock()
	defer probeMu.Unlock()
	if !probeAt.IsZero() && now().Sub(probeAt) < probeTTL {
		return probeResult
	}
	probeResult = probePowerOff()
	probeAt = now()
	return probeResult
}

func resetProbe() { probeMu.Lock(); probeAt = time.Time{}; probeMu.Unlock() }

func probePowerOff() bool {
	if _, err := lookPath("systemctl"); err != nil {
		return false
	}
	if geteuid() == 0 {
		return true
	}
	if _, err := lookPath("sudo"); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// -n never prompts; -l <command> exits 0 only when that exact command is
	// allowed for this user, and does not run it.
	_, err := runCommand(ctx, "sudo", append([]string{"-n", "-l"}, poweroffArgv...)...)
	return err == nil
}

// PowerOff asks the OS to power the device off. The caller has already
// checked the PIN and that nothing is in progress. It returns once the OS
// accepted the request; the OS then stops this service with SIGTERM, which is
// the same graceful shutdown (drain, SQLite close) as Ctrl-C.
func PowerOff() error {
	if !PowerOffSupported() {
		return ErrNotSupported
	}
	ctx, cancel := context.WithTimeout(context.Background(), execTimeout)
	defer cancel()
	name, args := poweroffArgv[0], poweroffArgv[1:]
	if geteuid() != 0 {
		args = append([]string{"-n", name}, args...)
		name = "sudo"
	}
	if out, err := runCommand(ctx, name, args...); err != nil {
		resetProbe() // the grant may have been removed: re-probe next time
		return fmt.Errorf("poweroff: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
