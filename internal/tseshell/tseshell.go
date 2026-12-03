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
	id       string
	st       state

	extras   VolumeExtras
	wanted   bool
	wantedFn func(bool)
	onDevice []func(CardDevice)
)

// Reset returns the package to its default (OFF, nothing registered); tests.
func Reset() {
	mu.Lock()
	enabled, provider, device, path, id, st = false, nil, nil, "", "", none
	extras, wanted, wantedFn, onDevice = nil, false, nil, nil
	mu.Unlock()
}

// SetEnabled flips the flag. Default OFF.
func SetEnabled(on bool) {
	mu.Lock()
	enabled = on
	if !on {
		path, id, st = "", "", none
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

// CardID is the storage volume UUID of the present card ("" when unknown or
// not present). It identifies the card in the owner's choice; it is not a path.
func CardID() string {
	mu.Lock()
	defer mu.Unlock()
	if !enabled || st != present {
		return ""
	}
	return id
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
	next, nextID := "", ""
	if p != nil {
		next = safeResolve(p)
	}
	if !valid(next) {
		next = ""
	} else {
		nextID = safeID()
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
		path, id, st = next, nextID, present
	case st == present:
		path, id, st = "", "", removed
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
	path, id, st = "", "", removed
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

// VolumeExtras is the optional second half of the Kotlin bridge (mobile
// TseVolumeBridge): the storage volume UUID of the resolved directory and the
// owner's pick between two removable volumes. Kept separate from PathProvider
// so a provider without it (older shell, tests) still works.
type VolumeExtras interface {
	// ResolveTseVolumeId is the storage volume UUID of what ResolveTseVolume
	// last returned, or "".
	ResolveTseVolumeId() string
	// TseVolumeChoices lists the ids of removable volumes when the shell
	// cannot decide (two or more and no stored pick), newline-separated;
	// "" when nothing needs choosing.
	TseVolumeChoices() string
	// ChooseTseVolume stores the owner's pick (persisted by the shell,
	// device-local, never synced to the shop).
	ChooseTseVolume(id string)
}

// SetVolumeExtras registers the optional extras (nil clears).
func SetVolumeExtras(e VolumeExtras) { mu.Lock(); extras = e; mu.Unlock() }

func currentExtras() VolumeExtras { mu.Lock(); defer mu.Unlock(); return extras }

func safeID() (s string) {
	e := currentExtras()
	if e == nil {
		return ""
	}
	defer func() {
		if recover() != nil {
			s = ""
		}
	}()
	return e.ResolveTseVolumeId()
}

// Choices returns the volume ids the owner has to choose between, empty when
// nothing needs choosing. The owner picks; the shell never guesses.
func Choices() []string {
	e := currentExtras()
	if e == nil || !Enabled() {
		return nil
	}
	var raw string
	func() {
		defer func() { _ = recover() }()
		raw = e.TseVolumeChoices()
	}()
	var out []string
	for _, f := range strings.Split(raw, "\n") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// Choose stores the owner's pick, which must be one of Choices(), then
// re-resolves. It returns false for an id that was not offered.
func Choose(pick string) bool {
	e := currentExtras()
	if e == nil {
		return false
	}
	ok := false
	for _, c := range Choices() {
		if c == pick {
			ok = true
		}
	}
	if !ok {
		return false
	}
	func() {
		defer func() { _ = recover() }()
		e.ChooseTseVolume(pick)
	}()
	VolumeChanged()
	return true
}

// OnDevice registers an observer of announced devices. The neutral hook
// between the cryptovision registration (core) and this shell: core calls
// Announce(driver) once it has built the driver; the shell binds it for
// card-removal events and tells every observer. Observers run in
// registration order, outside the package lock.
func OnDevice(fn func(CardDevice)) {
	if fn == nil {
		return
	}
	mu.Lock()
	onDevice = append(onDevice, fn)
	mu.Unlock()
}

// Announce is called by whoever creates the card driver: it Binds d and
// notifies the OnDevice observers. Announce(nil) unbinds.
func Announce(d CardDevice) {
	mu.Lock()
	device = d
	obs := append([]func(CardDevice){}, onDevice...)
	mu.Unlock()
	if d == nil {
		return
	}
	for _, fn := range obs {
		fn(d)
	}
}

// SetWanted is the runtime wish pushed from Go: the setting is on AND the
// provider is the hardware card AND this build has a driver. Default false.
// The shell reads it (mobile TseShellWanted) to register or drop its receivers
// and the wake lock; a change is pushed to the listener at once.
func SetWanted(on bool) {
	mu.Lock()
	changed := wanted != on
	wanted = on
	fn := wantedFn
	mu.Unlock()
	if changed && fn != nil {
		fn(on)
	}
}

// Wanted reports the wish.
func Wanted() bool { mu.Lock(); defer mu.Unlock(); return wanted }

// OnWantedChange registers the single listener of Wanted changes (nil clears).
func OnWantedChange(fn func(bool)) { mu.Lock(); wantedFn = fn; mu.Unlock() }
