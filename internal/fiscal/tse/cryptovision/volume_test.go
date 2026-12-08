//go:build tsecryptovision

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

func TestFakeVolume_HasAn8KiBZeroFile(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(cvtest.FakeVolume(t), cv.IOFileName))
	if err != nil || len(b) != 8192 {
		t.Fatalf("len=%d err=%v, want 8192 bytes", len(b), err)
	}
	for _, c := range b {
		if c != 0 {
			t.Fatal("file must be all zero")
		}
	}
}

func TestDiscover_KeepsOnlyRegularFilesOfAtLeast8192Bytes(t *testing.T) {
	good := cvtest.FakeVolume(t)
	small, missing, asDir := t.TempDir(), t.TempDir(), t.TempDir()
	_ = os.WriteFile(filepath.Join(small, cv.IOFileName), make([]byte, 8191), 0o600)
	_ = os.Mkdir(filepath.Join(asDir, cv.IOFileName), 0o700)
	big := t.TempDir()
	_ = os.WriteFile(filepath.Join(big, cv.IOFileName), make([]byte, 16384), 0o600)
	got, err := cv.Discover(context.Background(), cvtest.FakeSource(
		cv.Volume{ID: "good", Path: good}, cv.Volume{ID: "small", Path: small},
		cv.Volume{ID: "none", Path: missing}, cv.Volume{ID: "dir", Path: asDir}, cv.Volume{ID: "big", Path: big}))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "good" || got[1].ID != "big" {
		t.Fatalf("got %+v, want [good big]", got)
	}
}

func TestPick(t *testing.T) {
	a, b := cv.Volume{ID: "a"}, cv.Volume{ID: "b"}
	var te *tse.Error
	if _, err := cv.Pick(nil, ""); !errors.As(err, &te) || te.Kind != tse.KindDeviceNotFound {
		t.Fatalf("0 volumes: %v, want device_not_found", err)
	}
	if v, err := cv.Pick([]cv.Volume{a}, "zzz"); err != nil || v.ID != "a" {
		t.Fatalf("1 volume: %v %v", v, err)
	}
	if v, err := cv.Pick([]cv.Volume{a, b}, "b"); err != nil || v.ID != "b" {
		t.Fatalf("want b: %v %v", v, err)
	}
	for _, want := range []string{"", "c"} {
		if _, err := cv.Pick([]cv.Volume{a, b}, want); !errors.Is(err, cv.ErrAmbiguous) {
			t.Fatalf("want=%q: %v, want ErrAmbiguous", want, err)
		}
	}
}

type skipProbeSource struct{ vols []cv.Volume }

func (s skipProbeSource) Volumes(context.Context) ([]cv.Volume, error) { return s.vols, nil }
func (skipProbeSource) SkipProbe() bool                                { return true }

// Android: the working file does not exist before create mode makes it.
func TestDiscover_SkipProbeSourceKeepsVolumesWithoutTheFile(t *testing.T) {
	got, err := cv.Discover(context.Background(), skipProbeSource{[]cv.Volume{{ID: "u", Path: t.TempDir()}}})
	if err != nil || len(got) != 1 {
		t.Fatalf("got %v, %v; want the volume kept without a file probe", got, err)
	}
}

// A card held by another process opens as busy (-> in_use), not as a transport failure.
func TestDriverOpen_CardInUseIsBusy(t *testing.T) {
	d := cv.New(cv.Config{Opener: func(string, cv.FileConfig) (cv.BlockIO, error) {
		return nil, &os.PathError{Op: "open", Path: "x", Err: cv.ErrCardInUse}
	}})
	if err := d.Open(context.Background(), t.TempDir()); tse.KindOf(err) != tse.KindBusy {
		t.Fatalf("want busy, got %v", err)
	}
}
