package lanandroid

import (
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
)

// KeepAwake is the Kotlin shell's side of ADR-0228 Decision 4 (locks, screen,
// battery optimisation). The shell holds the locks; Go only tells it whether
// the LAN role is on and asks what it can read. It mirrors the gomobile
// interface in package mobile (structural typing).
type KeepAwake interface {
	// SetLanMode is called after every server (re)start with Go's answer.
	SetLanMode(on bool)
	// SleepProtection is "protected", "partial:<n>", "unknown" or
	// "not_applicable". Anything else is read as unknown.
	SleepProtection() string
	// OpenBatterySettings starts the system battery-optimisation screen.
	OpenBatterySettings() error
	// DiagnosticsLine is one line of lock / battery state.
	DiagnosticsLine() string
}

// Shell is the registered Kotlin shell. The gomobile package stores it
// (Shell.Store(&k), or Shell.Store(nil) to clear it) before Start. It is a
// value, not a setter function, so the whole-program deadcode analysis (which
// has no gomobile root) does not see a registration that is only ever made
// from the gomobile entry point as dead code.
var Shell atomic.Pointer[KeepAwake]

func keepAwake() KeepAwake {
	if p := Shell.Load(); p != nil {
		return *p
	}
	return nil
}

// SyncLanMode pushes EffectiveNow to the shell. mobile calls it after every
// successful start, including the in-process restart a flip causes, so the
// locks always follow Go's answer. A missing or throwing shell never breaks
// start.
func SyncLanMode() {
	k := keepAwake()
	if k == nil {
		return
	}
	on := EffectiveNow()
	defer func() { _ = recover() }()
	k.SetLanMode(on)
}

// Protection is the card's single status (ux.md section 2).
type Protection string

const (
	ProtectionNotApplicable Protection = "not_applicable" // LAN role off: the card is not shown
	ProtectionProtected     Protection = "protected"
	ProtectionPartial       Protection = "partial"
	ProtectionUnknown       Protection = "unknown" // "Cannot check"; never rendered as protected
)

// ProtectionState is what the keep-awake card renders.
type ProtectionState struct {
	Status      Protection
	NeedsAction int // rows to fix, only for ProtectionPartial
}

// KeepAwakeState reads the shell, honestly: off => not applicable; no shell,
// a throwing shell, an empty or unrecognised answer => unknown. "Protected"
// only ever comes from an exact "protected" from the shell while ON.
func KeepAwakeState() (st ProtectionState) {
	if !EffectiveNow() {
		return ProtectionState{Status: ProtectionNotApplicable}
	}
	st = ProtectionState{Status: ProtectionUnknown}
	k := keepAwake()
	if k == nil {
		return st
	}
	defer func() {
		if recover() != nil {
			st = ProtectionState{Status: ProtectionUnknown}
		}
	}()
	raw := strings.TrimSpace(k.SleepProtection())
	switch {
	case raw == "protected":
		return ProtectionState{Status: ProtectionProtected}
	case raw == "partial":
		return ProtectionState{Status: ProtectionPartial, NeedsAction: 1}
	case strings.HasPrefix(raw, "partial:"):
		n, err := strconv.Atoi(strings.TrimPrefix(raw, "partial:"))
		if err != nil || n < 1 {
			return st
		}
		return ProtectionState{Status: ProtectionPartial, NeedsAction: n}
	}
	return st
}

// OpenBatterySettings asks the shell to open the battery screen ("Open
// battery settings" action). No shell is an error, never a silent success.
func OpenBatterySettings() (err error) {
	k := keepAwake()
	if k == nil {
		return errors.New("lanandroid: no Android shell registered")
	}
	defer func() {
		if recover() != nil {
			err = errors.New("lanandroid: shell failed")
		}
	}()
	return k.OpenBatterySettings()
}

// KeepAwakeDiagnosticsLine is the one diagnostics line for the lock state.
func KeepAwakeDiagnosticsLine() (line string) {
	k := keepAwake()
	if k == nil {
		return "keepawake: no shell"
	}
	defer func() {
		if recover() != nil {
			line = "keepawake: shell failed"
		}
	}()
	return k.DiagnosticsLine()
}
