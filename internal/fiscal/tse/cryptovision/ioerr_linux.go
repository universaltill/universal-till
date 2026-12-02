//go:build tsecryptovision && linux && !android

package cryptovision

import (
	"errors"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// osClassify maps Linux file-layer errors that classifyIO's generic list does
// not cover. Another process holding the flock is `busy` (the card itself is
// fine, a second owner is not allowed). The card-pull errno list in
// classifyIO (EIO, ENODEV, ENXIO, ESTALE) is a guess until hardware gate H5.
func osClassify(err error) (tse.Kind, bool) {
	if errors.Is(err, ErrCardInUse) {
		return tse.KindBusy, true
	}
	return "", false
}
