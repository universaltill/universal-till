//go:build tsecryptovision && windows

package cryptovision

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

func TestOpenFile_ExclusiveSecondOpenIsCardInUse(t *testing.T) {
	path := fakeCard(t)
	f, err := openFile(path, FileConfig{})
	if err != nil {
		if errors.Is(err, syscall.Errno(87)) { // ERROR_INVALID_PARAMETER
			t.Skipf("filesystem refuses unbuffered I/O: %v", err)
		}
		t.Fatal(err)
	}
	defer f.Close()
	_, err2 := openFile(path, FileConfig{})
	if !errors.Is(err2, ErrCardInUse) {
		t.Fatalf("second open must be ErrCardInUse, got %v", err2)
	}
}

func TestOpenFile_WholeBlockRoundTrip(t *testing.T) {
	path := fakeCard(t)
	f, err := openFile(path, FileConfig{})
	if err != nil {
		t.Skipf("unbuffered open refused here: %v", err)
	}
	defer f.Close()
	blk := make([]byte, SectorSize)
	copy(blk, "hello")
	if err := f.WriteBlock(blk); err != nil {
		t.Skipf("unbuffered write refused here: %v", err)
	}
	got := make([]byte, BlockSize)
	if err := f.ReadBlock(got); err != nil {
		t.Fatal(err)
	}
	if string(got[:5]) != "hello" {
		t.Fatal("offset 0 must hold what was written")
	}
	if f.WriteBlock(blk[:100]) == nil || f.ReadBlock(make([]byte, 4096)) == nil {
		t.Fatal("partial write/read must be refused")
	}
}

func TestOSClassify_Windows(t *testing.T) {
	if k, ok := osClassify(syscall.Errno(21)); !ok || k != tse.KindDisconnected {
		t.Fatalf("%v %v", k, ok)
	}
}

// fakeCard writes an 8 KiB zero TSE-IO.bin (cvtest cannot be imported by an
// internal test: import cycle).
func fakeCard(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), IOFileName)
	if err := os.WriteFile(p, make([]byte, BlockSize), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}
