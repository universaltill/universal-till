//go:build tsecryptovision

// Package cvtest holds test fixtures shared by the per-OS file layers.
package cvtest

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal/tse/cryptovision" // core-neutral:allow driver moves to the fiscal module repo with #7471
)

// FakeVolume returns a temp dir holding an 8 KiB zero TSE-IO.bin.
func FakeVolume(t testing.TB) (dir string) {
	t.Helper()
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, cryptovision.IOFileName), make([]byte, cryptovision.BlockSize), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

type fakeSource []cryptovision.Volume

func (s fakeSource) Volumes(context.Context) ([]cryptovision.Volume, error) {
	return append([]cryptovision.Volume(nil), s...), nil
}

// FakeSource is a VolumeSource returning vols as-is.
func FakeSource(vols ...cryptovision.Volume) cryptovision.VolumeSource { return fakeSource(vols) }
