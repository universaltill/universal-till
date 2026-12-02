//go:build tsecryptovision && darwin

package cryptovision

import (
	"errors"
	"syscall"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// osClassify maps macOS file-layer errors ahead of the shared table.
//
//   - ErrCardInUse (flock refused): busy, which the service shows as in_use.
//   - EPERM / EACCES: on current macOS a denied "Removable Volumes" consent
//     is an open/read refusal. The card cannot be reached, so the kind is
//     device_not_found (state no_card). The caller recognises the fixable
//     case with errors.Is(err, syscall.EPERM) on the wrapped error and shows
//     fiscal.device.fix.mac_permission. UNVERIFIED for our packaging form.
//   - EINVAL from F_NOCACHE or a refused unbuffered access stays
//     transport_failure (shared default): never a silent buffered fallback.
func osClassify(err error) (tse.Kind, bool) {
	switch {
	case errors.Is(err, ErrCardInUse):
		return tse.KindBusy, true
	case errors.Is(err, syscall.EPERM), errors.Is(err, syscall.EACCES):
		return tse.KindDeviceNotFound, true
	}
	return "", false
}
