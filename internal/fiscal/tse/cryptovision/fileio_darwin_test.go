//go:build tsecryptovision && darwin

package cryptovision

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func fakeCard(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), IOFileName)
	if err := os.WriteFile(p, make([]byte, BlockSize), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDarwinOpen_AppliesNoCacheAndSetsCloexec(t *testing.T) {
	f := openOrSkip(t, fakeCard(t), IODirect).(*directFile)
	// macOS has no F_GETNOCACHE: the open itself failing on F_NOCACHE (it
	// returns an error and closes the fd) is the check that it was applied.
	fl, _, e := syscall.Syscall(syscall.SYS_FCNTL, uintptr(f.fd), syscall.F_GETFD, 0)
	if e != 0 || fl&syscall.FD_CLOEXEC == 0 {
		t.Fatalf("FD_CLOEXEC not set: %d %v", fl, e)
	}
}

func TestDarwinOpen_SecondOpenIsCardInUseThenReleases(t *testing.T) {
	p := fakeCard(t)
	first := openOrSkip(t, p, IODirect)
	for _, mode := range []IOMode{IODirect, IOCreate} {
		_, err := openFile(p, FileConfig{Mode: mode})
		if !errors.Is(err, ErrCardInUse) {
			t.Fatalf("mode %d: second open = %v, want ErrCardInUse", mode, err)
		}
	}
	// create mode must not have removed the file the first holder has open.
	if fi, err := os.Stat(p); err != nil || fi.Size() != BlockSize {
		t.Fatalf("held file was disturbed: %v %v", fi, err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := openFile(p, FileConfig{Mode: IODirect})
	if err != nil {
		t.Fatalf("after close the card must be openable: %v", err)
	}
	_ = again.Close()
}

func TestDarwinOpen_RefusesBadSizesAndRoundTrips(t *testing.T) {
	f := openOrSkip(t, fakeCard(t), IODirect)
	blk, _ := EncodeBlock(vendorToken, modeNormal, cmdStartAlt())
	if err := f.WriteBlock(blk); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, BlockSize)
	if err := f.ReadBlock(got); err != nil || !bytes.HasPrefix(got, blk) {
		t.Fatalf("round trip failed: %v", err)
	}
	if err := f.WriteBlock(blk[:100]); !errors.Is(err, syscall.EINVAL) {
		t.Fatalf("short write = %v", err)
	}
	if err := f.ReadBlock(got[:4096]); !errors.Is(err, syscall.EINVAL) {
		t.Fatalf("short read = %v", err)
	}
}

func TestDarwinOpen_MissingFileIsNotExist(t *testing.T) {
	_, err := openFile(filepath.Join(t.TempDir(), IOFileName), FileConfig{})
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("got %v", err)
	}
}
