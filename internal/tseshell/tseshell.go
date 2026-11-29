// Package tseshell is the Go half of the Android TSE shell contract of
// ADR-0229 Decision 3 (ut-docs#7327): the Kotlin shell resolves where the
// removable volume's app-specific directory is and reports attach/detach
// events; this package records the path and, on removal, drives the TSE
// device's fail-closed path.
//
// ADR-0229 Decision 3 is still Proposed, so everything here is behind a flag
// that defaults OFF and is wired into no sale or fiscal path. Nothing here
// says a card works: the iMin port and Android 11+ O_DIRECT behaviour are
// unverified hardware gates.
package tseshell

import (
	"path/filepath"
	"strings"
	"sync"
)

// PathProvider is implemented by the Kotlin shell (mirrored by the gomobile
// interface in package mobile).
type PathProvider interface {
	// ResolveTseVolume returns the absolute app-specific directory on the
	// removable volume, or "" when there is none (or more than one and the
	// owner has not chosen).
	ResolveTseVolume() string
}

// CardDevice is the part of a TSE driver the shell drives on removal
// (cryptovision.Driver implements it: next call fails with `disconnected`).
type CardDevice interface {
	NotifyCardRemoved()
}

type state int

const (
	none state = iota
	present
	removed
)

var (
	mu       sync.Mutex
	enabled  bool
	provider PathProvider
	device   CardDevice
	path     string
	st       state
)

// Reset returns the package to its default (OFF, nothing registered); tests.
func Reset() {
	mu.Lock()
	enabled, provider, device, path, st = false, nil, nil, "", none
	mu.Unlock()
}

// SetEnabled flips the flag. Default OFF.
func SetEnabled(on bool) {
	mu.Lock()
	enabled = on
	if !on {
		path, st = "", none
	}
	mu.Unlock()
}

// Enabled reports the flag.
func Enabled() bool { mu.Lock(); defer mu.Unlock(); return enabled }

// SetProvider registers the shell's path provider (nil clears it).
func SetProvider(p PathProvider) { mu.Lock(); provider = p; mu.Unlock() }

// Bind registers the device a removal event must fail closed (nil unbinds).
func Bind(d CardDevice) { mu.Lock(); device = d; mu.Unlock() }

// CardPath is the validated card directory, only while enabled and present.
func CardPath() (string, bool) {
	mu.Lock()
	defer mu.Unlock()
	if !enabled || st != present || path == "" {
		return "", false
	}
	return path, true
}

// valid: absolute, already clean, no NUL. The shell supplies the path; Go
// does the I/O, so a path that is not exactly itself cleaned is refused.
func valid(p string) bool {
	return p != "" && filepath.IsAbs(p) && !strings.ContainsRune(p, 0) && filepath.Clean(p) == p
}

// VolumeChanged is the shell's volume_changed event: re-resolve the path.
// A path that disappears or changes means the old card is gone, so the device
// is failed closed before anything else is recorded.
func VolumeChanged() {
	mu.Lock()
	if !enabled {
		mu.Unlock()
		return
	}
	p := provider
	mu.Unlock()
	next := ""
	if p != nil {
		next = safeResolve(p)
	}
	if !valid(next) {
		next = ""
	}
	mu.Lock()
	if !enabled {
		mu.Unlock()
		return
	}
	var notify CardDevice
	if st == present && next != path {
		notify = device
	}
	switch {
	case next != "":
		path, st = next, present
	case st == present:
		path, st = "", removed
	}
	mu.Unlock()
	if notify != nil {
		notify.NotifyCardRemoved() // outside mu: the driver may block on its own lock
	}
}

func safeResolve(p PathProvider) (s string) {
	defer func() {
		if recover() != nil {
			s = ""
		}
	}()
	return p.ResolveTseVolume()
}

// CardRemoved is the shell's card_removed event: fail closed at once.
func CardRemoved() {
	mu.Lock()
	if !enabled {
		mu.Unlock()
		return
	}
	d := device
	path, st = "", removed
	mu.Unlock()
	if d != nil {
		d.NotifyCardRemoved()
	}
}

// DiagnosticsLine is the one diagnostics line: the flag and the card state.
// It never carries the path and never claims readiness.
func DiagnosticsLine() string {
	mu.Lock()
	defer mu.Unlock()
	if !enabled {
		return "tseshell enabled=false"
	}
	s := "none"
	switch st {
	case present:
		s = "present"
	case removed:
		s = "removed"
	}
	return "tseshell enabled=true card=" + s
}
