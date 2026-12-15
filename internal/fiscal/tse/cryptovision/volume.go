//go:build tsecryptovision

package cryptovision

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/universaltill/universal-till/internal/fiscal/signingdevice"
	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// IOFileName is the card's single working file.
const IOFileName = "TSE-IO.bin"

// Volume is one mounted candidate. Path is the directory that holds TSE-IO.bin.
type Volume struct {
	ID, Path, FS, Label string
	Removable           bool
}

// VolumeSource lists candidate volumes; each OS file set provides one.
type VolumeSource interface {
	Volumes(ctx context.Context) ([]Volume, error)
}

// ErrCardInUse: another process holds TSE-IO.bin (exclusive open refused).
var ErrCardInUse = errors.New("cryptovision: TSE-IO.bin is held by another process") // core-neutral:allow driver moves to the fiscal module repo with #7471

// ErrAmbiguous: several cards and none named; never guessed.
var ErrAmbiguous = signingdevice.ErrAmbiguousVolume

// probeSkipper is implemented by a source whose working file does not exist
// before create mode makes it (Android): Discover must not look for it.
type probeSkipper interface{ SkipProbe() bool }

// Discover keeps the volumes whose Path holds a regular TSE-IO.bin of at
// least BlockSize bytes (no probe for a source reporting SkipProbe).
func Discover(ctx context.Context, src VolumeSource) ([]Volume, error) {
	all, err := src.Volumes(ctx)
	if err != nil {
		return nil, err
	}
	if ps, ok := src.(probeSkipper); ok && ps.SkipProbe() {
		return all, nil
	}
	var out []Volume
	for _, v := range all {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fi, err := os.Stat(filepath.Join(v.Path, IOFileName))
		if err != nil || !fi.Mode().IsRegular() || fi.Size() < BlockSize {
			continue
		}
		out = append(out, v)
	}
	return out, nil
}

// Pick: 0 volumes -> device_not_found; 1 -> it; more -> the one whose ID is
// want, else ErrAmbiguous.
func Pick(vols []Volume, want string) (Volume, error) {
	switch len(vols) {
	case 0:
		return Volume{}, &tse.Error{Kind: tse.KindDeviceNotFound, Op: "discover", RemainingTries: -1, Detail: "no TSE volume found"}
	case 1:
		return vols[0], nil
	}
	if want != "" {
		for _, v := range vols {
			if v.ID == want {
				return v, nil
			}
		}
	}
	return Volume{}, ErrAmbiguous
}

type locator struct{ src VolumeSource }

// Locate discovers and picks the card volume.
func (l locator) Locate(ctx context.Context, want string) (signingdevice.Volume, error) {
	vols, err := Discover(ctx, l.src)
	if err != nil {
		return signingdevice.Volume{}, err
	}
	v, err := Pick(vols, want)
	if err != nil {
		return signingdevice.Volume{}, err
	}
	return signingdevice.Volume{ID: v.ID, Path: v.Path}, nil
}

// Locator returns the platform's volume locator.
func Locator() signingdevice.VolumeLocator { return locator{src: platformSource()} }
