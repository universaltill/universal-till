//go:build tsecryptovision && android

package cryptovision

import (
	"context"

	"github.com/universaltill/universal-till/internal/tseshell"
)

// androidSource returns the single app-specific directory the Kotlin shell
// resolved (tseshell.CardPath) with the storage volume UUID as its ID.
type androidSource struct{}

func (androidSource) Volumes(context.Context) ([]Volume, error) {
	p, ok := tseshell.CardPath()
	return androidVolumes(p, tseshell.CardID(), ok), nil
}

// SkipProbe: Android 11+ hides the card root, and create mode makes the
// working file itself, so Discover must not look for TSE-IO.bin here.
func (androidSource) SkipProbe() bool { return true }

func platformSource() VolumeSource { return androidSource{} }

// PlatformDefaults returns the per-OS Config defaults: create mode, maxresult
// 4096 (vendor Android guidance).
func PlatformDefaults() Config { return androidDefaults() }
