//go:build tsecryptovision && darwin

package cryptovision_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
	cv "github.com/universaltill/universal-till/internal/fiscal/tse/cryptovision"
	"github.com/universaltill/universal-till/internal/fiscal/tse/cryptovision/cvtest"
)

// Real darwin file layer through the driver, on a fake volume (a plain 8 KiB
// zero file: no TSE answers, so the first exchange says device_not_found).
func TestDarwin_DriverOnFakeVolume_NoTSEAnswers(t *testing.T) {
	dir := cvtest.FakeVolume(t)
	d := cv.New(cv.PlatformDefaults())
	err := d.Open(context.Background(), dir)
	if k := tse.KindOf(err); k != tse.KindDeviceNotFound {
		t.Fatalf("got %v (kind %q), want device_not_found", err, k)
	}
}

func TestDarwin_SecondDriverOnSameVolumeIsBusy(t *testing.T) {
	dir := cvtest.FakeVolume(t)
	f, err := os.OpenFile(filepath.Join(dir, cv.IOFileName), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := flockEx(f); err != nil {
		t.Fatal(err)
	}
	err = cv.New(cv.PlatformDefaults()).Open(context.Background(), dir)
	if k := tse.KindOf(err); k != tse.KindBusy || !errors.Is(err, cv.ErrCardInUse) {
		t.Fatalf("got %v (kind %q), want busy wrapping ErrCardInUse", err, k)
	}
}

// With no card plugged in, the real locator finds no TSE volume.
func TestDarwin_LocatorWithoutCardIsDeviceNotFound(t *testing.T) {
	_, err := cv.Locator().Locate(context.Background(), "")
	if err == nil {
		t.Skip("a TSE volume is mounted on this machine")
	}
	if k := tse.KindOf(err); k != tse.KindDeviceNotFound {
		t.Fatalf("got %v, want device_not_found", err)
	}
}
