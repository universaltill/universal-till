//go:build tsecryptovision && linux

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

func TestAndroidVolumes(t *testing.T) {
	if v := androidVolumes("", "AB", true); v != nil {
		t.Fatalf("no path = no card: %v", v)
	}
	if v := androidVolumes("/storage/AB/Android/data/x/files", "AB", false); v != nil {
		t.Fatalf("not present = no card: %v", v)
	}
	v := androidVolumes("/storage/AB/Android/data/x/files", "ABCD-1234", true)
	if len(v) != 1 || v[0].ID != "ABCD-1234" || v[0].Path != "/storage/AB/Android/data/x/files" || !v[0].Removable {
		t.Fatalf("got %+v", v)
	}
	if v := androidVolumes("/p", "", true); v[0].ID != "/p" {
		t.Fatalf("missing UUID falls back to the path, got %q", v[0].ID)
	}
}

func TestAndroidDefaults(t *testing.T) {
	c := androidDefaults()
	if c.IOMode != IOCreate || c.MaxResult != 4096 || c.IOSize != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestApplyIOProfile(t *testing.T) {
	for p, want := range map[IOProfile]FileConfig{
		ProfileDirect:     {Mode: IODirect},
		ProfileCreate:     {Mode: IOCreate},
		ProfileCreate7680: {Mode: IOCreate, IOSize: 7680},
	} {
		c, err := ApplyIOProfile(Config{}, p)
		if err != nil || c.IOMode != want.Mode || c.IOSize != want.IOSize {
			t.Errorf("%s: %+v %v", p, c, err)
		}
	}
	if _, err := ApplyIOProfile(Config{}, "bogus"); err == nil {
		t.Fatal("unknown profile must be refused")
	}
}

func TestAndroidErrnoKind(t *testing.T) {
	for _, tc := range []struct {
		err  error
		kind tse.Kind
		ok   bool
	}{
		{syscall.EBUSY, tse.KindIOBlocked, true},
		{syscall.EROFS, tse.KindDisconnected, true},
		{syscall.ENOTCONN, tse.KindDisconnected, true},
		{syscall.Errno(123), tse.KindDisconnected, true},
		{&os.PathError{Op: "read", Err: syscall.ESHUTDOWN}, tse.KindDisconnected, true},
		{syscall.EACCES, "", false},
		{errors.New("x"), "", false},
	} {
		k, ok := androidErrnoKind(tc.err)
		if k != tc.kind || ok != tc.ok {
			t.Errorf("%v: got %q %v", tc.err, k, ok)
		}
	}
}

func TestEffectiveIOSize(t *testing.T) {
	for in, want := range map[int]int{0: 8192, 7680: 7680, 512: 512, 8192: 8192} {
		if got, err := effectiveIOSize(in); err != nil || got != want {
			t.Errorf("%d: %d %v", in, got, err)
		}
	}
	for _, bad := range []int{-512, 100, 7681, 8704, 256} {
		if _, err := effectiveIOSize(bad); err == nil {
			t.Errorf("%d must be refused", bad)
		}
	}
}

func TestCreateWriteLen(t *testing.T) {
	enc, _ := EncodeBlock(vendorToken, modeNormal, cmdStartAlt())
	blk := make([]byte, BlockSize) // a whole 8 KiB block, data at the front
	copy(blk, enc)
	if n, err := createWriteLen(blk, 7680); err != nil || n != 7680 {
		t.Fatalf("zero tail trims to ioSize: %d %v", n, err)
	}
	if n, err := createWriteLen(blk[:512], 7680); err != nil || n != 7680 {
		t.Fatalf("a short block is padded up: %d %v", n, err)
	}
	if n, err := createWriteLen(blk, BlockSize); err != nil || n != BlockSize {
		t.Fatalf("default: %d %v", n, err)
	}
	dirty := append([]byte(nil), blk...)
	dirty[7700] = 1
	if _, err := createWriteLen(dirty, 7680); err == nil {
		t.Fatal("data beyond ioSize must be refused (vendor: ErrorBufferTooSmall)")
	}
	if _, err := createWriteLen(blk[:100], 7680); err == nil {
		t.Fatal("not a sector multiple")
	}
}

func TestCreateMode_IOSize7680_FileAndReadLength(t *testing.T) {
	path := filepath.Join(t.TempDir(), "TSE-IO.bin")
	f, err := openFile(path, FileConfig{Mode: IOCreate, IOSize: 7680})
	if err != nil {
		if errors.Is(err, syscall.EINVAL) {
			t.Skipf("filesystem refuses unbuffered I/O: %v", err)
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	enc, _ := EncodeBlock(vendorToken, modeNormal, cmdStartAlt())
	blk := make([]byte, BlockSize)
	copy(blk, enc)
	if err := f.WriteBlock(blk); err != nil {
		t.Skipf("unbuffered write refused here: %v", err)
	}
	b, _ := os.ReadFile(path)
	if len(b) != 7680 || !bytes.HasPrefix(b, enc) {
		t.Fatalf("file must be exactly ioSize bytes, got %d", len(b))
	}
	got := bytes.Repeat([]byte{0xAA}, BlockSize)
	if err := f.ReadBlock(got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got[:7680], blk[:7680]) || !bytes.Equal(got[7680:], make([]byte, BlockSize-7680)) {
		t.Fatal("read returns ioSize bytes, the rest of the 8 KiB zero")
	}
	if _, err := openFile(filepath.Join(t.TempDir(), "x"), FileConfig{Mode: IOCreate, IOSize: 7000}); err == nil {
		t.Fatal("an ioSize that is not a sector multiple must be refused at open")
	}
}
