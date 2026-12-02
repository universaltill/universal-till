//go:build tsecryptovision && linux

package cryptovision

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

func card(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), IOFileName)
	if err := os.WriteFile(p, make([]byte, BlockSize), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFileIO_SecondOpenIsRefusedAsCardInUseUntilTheFirstCloses(t *testing.T) {
	p := card(t)
	first := openOrSkip(t, p, IODirect)
	_, err := openFile(p, FileConfig{Mode: IODirect})
	if !errors.Is(err, ErrCardInUse) {
		t.Fatalf("second open: %v, want ErrCardInUse", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := openFile(p, FileConfig{Mode: IODirect})
	if err != nil {
		t.Fatalf("open after the holder closed: %v", err)
	}
	_ = again.Close()
}

func TestFileIO_ForeignFlockHolderIsCardInUse(t *testing.T) {
	p := card(t)
	fd, err := syscall.Open(p, syscall.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Skipf("flock unsupported here: %v", err)
	}
	if _, err := openFile(p, FileConfig{Mode: IODirect}); errors.Is(err, syscall.EINVAL) {
		t.Skipf("filesystem refuses O_DIRECT: %v", err)
	} else if !errors.Is(err, ErrCardInUse) {
		t.Fatalf("got %v, want ErrCardInUse", err)
	}
}

func TestFileIO_FailedLockDoesNotLeakTheDescriptor(t *testing.T) {
	p := card(t)
	first := openOrSkip(t, p, IODirect)
	defer first.Close()
	before := countFDs(t)
	for i := 0; i < 50; i++ {
		if _, err := openFile(p, FileConfig{Mode: IODirect}); !errors.Is(err, ErrCardInUse) {
			t.Fatal(err)
		}
	}
	if after := countFDs(t); after != before {
		t.Fatalf("descriptors went from %d to %d", before, after)
	}
}

func countFDs(t *testing.T) int {
	t.Helper()
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skip("no /proc")
	}
	return len(ents)
}

func TestClassify_CardInUseIsBusyAndWrappedErrorsStillMatch(t *testing.T) {
	e := classifyIO("Open", &os.PathError{Op: "x", Path: "y", Err: ErrCardInUse})
	if e.Kind != tse.KindBusy {
		t.Fatalf("kind %q, want busy", e.Kind)
	}
	if k, ok := osClassify(syscall.EIO); ok {
		t.Fatalf("EIO must stay with the generic list, got %q", k)
	}
	if e := classifyIO("Read", syscall.EIO); e.Kind != tse.KindDisconnected {
		t.Fatalf("EIO kind %q, want disconnected (card pull)", e.Kind)
	}
}

func TestDriverOpen_HeldCardIsBusyNotDeviceNotFound(t *testing.T) {
	p := card(t)
	holder := openOrSkip(t, p, IODirect)
	defer holder.Close()
	d := New(Config{})
	err := d.Open(t.Context(), filepath.Dir(p))
	if tse.KindOf(err) != tse.KindBusy {
		t.Fatalf("got %v, want busy", err)
	}
}

// Review ut-docs#7349 R2: create mode removes and re-creates the working file.
// It must never do that to a file another process holds, in either mode, and
// a create-mode holder must itself be seen as holding the card.
func TestFileIO_CreateModeNeverRemovesAHeldCardFile(t *testing.T) {
	for _, holderMode := range []IOMode{IODirect, IOCreate} {
		p := card(t)
		holder := openOrSkip(t, p, holderMode)
		blk, _ := EncodeBlock(vendorToken, modeNormal, cmdStartAlt())
		if err := holder.WriteBlock(blk); err != nil {
			t.Skipf("unbuffered write refused here: %v", err)
		}
		before, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, mode := range []IOMode{IOCreate, IODirect} {
			if _, err := openFile(p, FileConfig{Mode: mode}); !errors.Is(err, ErrCardInUse) {
				t.Fatalf("holder mode %d, second open mode %d: %v, want ErrCardInUse", holderMode, mode, err)
			}
		}
		after, err := os.Stat(p)
		if err != nil || !os.SameFile(before, after) {
			t.Fatalf("holder mode %d: the held file was removed or replaced (%v)", holderMode, err)
		}
		// The holder still talks to the file on disk, not to an unlinked inode.
		got := make([]byte, BlockSize)
		if err := holder.ReadBlock(got); err != nil || got[0] != blk[0] {
			t.Fatalf("holder mode %d: holder lost its file: %v", holderMode, err)
		}
		if err := holder.Close(); err != nil {
			t.Fatal(err)
		}
		again, err := openFile(p, FileConfig{Mode: IOCreate})
		if err != nil {
			t.Fatalf("holder mode %d: create mode after the holder closed: %v", holderMode, err)
		}
		_ = again.Close()
	}
}
