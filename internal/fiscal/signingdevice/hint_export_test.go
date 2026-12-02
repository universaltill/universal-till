//go:build tsecryptovision && tsesim

package signingdevice

import (
	"errors"
	"syscall"
)

// ForceMacPermissionHint lets the external tests exercise the EPERM hint on
// any host OS; the returned func restores the real check.
func ForceMacPermissionHint() func() {
	old := macPermissionDenied
	macPermissionDenied = func(err error) bool { return errors.Is(err, syscall.EPERM) }
	return func() { macPermissionDenied = old }
}
