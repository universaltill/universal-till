//go:build tsecryptovision && (linux || darwin)

package cryptovision

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

func openOrSkip(t *testing.T, path string, mode IOMode) BlockIO {
	t.Helper()
	f, err := openFile(path, FileConfig{Mode: mode})
	if err != nil {
		if errors.Is(err, syscall.EINVAL) { // e.g. tmpfs has no O_DIRECT
			t.Skipf("filesystem refuses unbuffered I/O: %v", err)
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestFileIO_WholeBlockWriteThenExact8KiBRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "TSE-IO.bin")
	if err := os.WriteFile(path, make([]byte, BlockSize), 0o600); err != nil {
		t.Fatal(err)
	}
	f := openOrSkip(t, path, IODirect)
	blk, _ := EncodeBlock(vendorToken, modeNormal, cmdStartAlt())
	if err := f.WriteBlock(blk); err != nil {
		t.Skipf("unbuffered write refused here: %v", err)
	}
	got := make([]byte, BlockSize)
	if err := f.ReadBlock(got); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(got, blk) {
		t.Fatal("a plain file must hand back what was written at offset 0")
	}
	if err := f.WriteBlock(blk[:100]); err == nil {
		t.Fatal("a write that is not a whole 512-byte multiple must be refused")
	}
	if err := f.ReadBlock(make([]byte, 4096)); err == nil {
		t.Fatal("a read that is not exactly 8 KiB must be refused")
	}
}

func TestFileIO_CreateModeRecreatesFileAndPadsEveryWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "TSE-IO.bin")
	if err := os.WriteFile(path, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := openOrSkip(t, path, IOCreate)
	blk, _ := EncodeBlock(vendorToken, modeNormal, cmdStartAlt())
	if err := f.WriteBlock(blk); err != nil {
		t.Skipf("unbuffered write refused here: %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) != BlockSize {
		t.Fatalf("create mode must leave an 8 KiB file, got %d", len(b))
	}
	if bytes.Contains(b, []byte("stale")) {
		t.Fatal("create mode must re-create the file")
	}
	if !bytes.Equal(b[len(blk):], make([]byte, BlockSize-len(blk))) {
		t.Fatal("the rest of the 8 KiB must be zero padding")
	}
}

func TestFileIO_MissingFileIsDeviceNotFound(t *testing.T) {
	d := New(Config{})
	err := d.Open(t.Context(), t.TempDir()) // directory without TSE-IO.bin
	if err == nil || kindOf(err) != "device_not_found" {
		t.Fatalf("got %v", err)
	}
}

func kindOf(err error) string { return string(tse.KindOf(err)) }
