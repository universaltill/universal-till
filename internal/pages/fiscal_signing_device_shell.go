//go:build tsecryptovision

package pages

import (
	"github.com/universaltill/universal-till/internal/fiscal/tse"
	"github.com/universaltill/universal-till/internal/tseshell"
)

// The Android shell contract (internal/tseshell) is linked only into a build
// that carries the cryptovision driver; every other build has no card to tell
// the shell about (ADR-0229 Decision 3).

// announceShellDevice tells the shell which driver to drive on card removal.
func announceShellDevice(dev tse.Device) {
	if cd, ok := dev.(tseshell.CardDevice); ok {
		tseshell.Announce(cd)
	}
}

// setShellWanted is the shell's runtime wish: on only while all switches are on.
func setShellWanted(want bool) { tseshell.SetWanted(want) }
