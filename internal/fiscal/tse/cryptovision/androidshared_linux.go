//go:build tsecryptovision && linux

package cryptovision

import (
	"errors"
	"syscall"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// Pure logic of the Android file set. It lives in a linux-tagged file (not
// *_android.go) so CI on a desktop Linux runner can test it; the android files
// only bind it to internal/tseshell and the real errno values.

// androidVolumes is the Android volume source's answer. The Kotlin shell
// resolves the app-specific directory on the one removable volume; on
// Android 11+ the card root is out of reach, so there is no file probe (the
// driver's first exchange decides device_not_found). id is the storage volume
// UUID; with no id the directory path stands in. No path = no card.
func androidVolumes(path, id string, ok bool) []Volume {
	if !ok || path == "" {
		return nil
	}
	if id == "" {
		id = path
	}
	return []Volume{{ID: id, Path: path, Removable: true}}
}

// androidDefaults is the Config for a tablet: create mode, maxresult 4096.
// IOSize stays 0 (whole block): 7680 is a per-model setting
// (fiscal.signing_device.io_mode) that real hardware has to confirm.
func androidDefaults() Config { return Config{IOMode: IOCreate, MaxResult: 4096} }

// IOProfile is one of the three modes a tablet may need.
type IOProfile string

const (
	ProfileDirect       IOProfile = "direct"
	ProfileCreate       IOProfile = "create"
	ProfileCreate7680   IOProfile = "create+7680"
	androidChunkedBytes           = 7680
)

// ApplyIOProfile sets IOMode/IOSize on c from the io_mode setting value.
// An unknown value is an error; callers keep the default (never guess).
func ApplyIOProfile(c Config, p IOProfile) (Config, error) {
	switch p {
	case ProfileDirect:
		c.IOMode, c.IOSize = IODirect, 0
	case ProfileCreate:
		c.IOMode, c.IOSize = IOCreate, 0
	case ProfileCreate7680:
		c.IOMode, c.IOSize = IOCreate, androidChunkedBytes
	default:
		return c, errors.New("cryptovision: unknown io_mode " + string(p)) // core-neutral:allow driver moves to the fiscal module repo with #7471
	}
	return c, nil
}

// androidErrnoKind classifies the errno values an unmounted, ejected or
// read-only-remounted Android volume produces, beyond the shared list in
// classifyIO. EBUSY (a clogged storage layer) is io_blocked; the rest mean the
// card is no longer reachable. UNVERIFIED on hardware (gates H3/H5).
func androidErrnoKind(err error) (tse.Kind, bool) {
	switch {
	case errors.Is(err, syscall.EBUSY):
		return tse.KindIOBlocked, true
	case errors.Is(err, syscall.EROFS), errors.Is(err, syscall.ENOTCONN),
		errors.Is(err, syscall.ESHUTDOWN), errors.Is(err, syscall.Errno(123)), // ENOMEDIUM
		errors.Is(err, syscall.Errno(121)): // EREMOTEIO
		return tse.KindDisconnected, true
	}
	return "", false
}
