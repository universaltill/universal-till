//go:build tsecryptovision

package cryptovision

import (
	"context"
	"errors"
	"syscall"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

type fakeDrive struct {
	dt     uint32
	label  string
	fs     string
	serial uint32
	err    error
}

func fakeAPI(sys string, drives map[rune]fakeDrive) winDriveAPI {
	var mask uint32
	for l := range drives {
		mask |= 1 << uint(l-'A')
	}
	return winDriveAPI{
		SystemDrive:   sys,
		LogicalDrives: func() (uint32, error) { return mask, nil },
		DriveType:     func(r string) uint32 { return drives[rune(r[0])].dt },
		VolumeInfo: func(r string) (string, string, uint32, error) {
			d := drives[rune(r[0])]
			return d.label, d.fs, d.serial, d.err
		},
	}
}

func TestWindowsVolumes_CandidatesAndFields(t *testing.T) {
	api := fakeAPI("C:", map[rune]fakeDrive{
		'C': {dt: winDriveFixed, fs: "NTFS", serial: 1},
		'D': {dt: winDriveFixed, fs: "exFAT", label: "DATA", serial: 0xAABBCCDD}, // fixed FAT reader
		'E': {dt: winDriveRemovable, fs: "FAT32", label: "cv TSE", serial: 0x1234ABCD},
		'F': {dt: winDriveRemovable, fs: "NTFS", serial: 3},        // never the card
		'G': {dt: 5 /* CDROM */, fs: "FAT", serial: 4},             // wrong type
		'H': {dt: winDriveRemovable, err: errors.New("not ready")}, // no media
		'I': {dt: winDriveFixed, fs: "FAT32", serial: 5},           // fixed FAT too
		'Z': {dt: 4 /* remote */, fs: "FAT", serial: 6},
	})
	got, err := windowsVolumes(context.Background(), api)
	if err != nil {
		t.Fatal(err)
	}
	want := []Volume{
		{ID: "AABB-CCDD", Path: `D:\`, FS: "exFAT", Label: "DATA", Removable: false},
		{ID: "1234-ABCD", Path: `E:\`, FS: "FAT32", Label: "cv TSE", Removable: true},
		{ID: "0000-0005", Path: `I:\`, FS: "FAT32", Removable: false},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("[%d] got %+v want %+v", i, got[i], want[i])
		}
	}
}

func TestWindowsVolumes_SystemDriveNeverACandidate(t *testing.T) {
	api := fakeAPI("c:", map[rune]fakeDrive{'C': {dt: winDriveFixed, fs: "FAT32", serial: 9}})
	got, _ := windowsVolumes(context.Background(), api)
	if len(got) != 0 {
		t.Fatalf("system drive offered: %+v", got)
	}
}

func TestWindowsVolumes_IDSurvivesLetterChange(t *testing.T) {
	a, _ := windowsVolumes(context.Background(), fakeAPI("C:", map[rune]fakeDrive{'E': {dt: winDriveRemovable, fs: "FAT32", serial: 0xCAFE0001}}))
	b, _ := windowsVolumes(context.Background(), fakeAPI("C:", map[rune]fakeDrive{'G': {dt: winDriveRemovable, fs: "FAT32", serial: 0xCAFE0001}}))
	if a[0].ID != b[0].ID || a[0].Path == b[0].Path {
		t.Fatalf("ID must be stable, Path must follow the letter: %+v %+v", a, b)
	}
	if _, err := Pick(append(a, Volume{ID: "x"}), b[0].ID); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsVolumes_ErrorsAndCancel(t *testing.T) {
	api := fakeAPI("C:", nil)
	api.LogicalDrives = func() (uint32, error) { return 0, syscall.Errno(5) }
	if _, err := windowsVolumes(context.Background(), api); err == nil {
		t.Fatal("GetLogicalDrives failure must surface")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	api2 := fakeAPI("C:", map[rune]fakeDrive{'E': {dt: winDriveRemovable, fs: "FAT32"}})
	if _, err := windowsVolumes(ctx, api2); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestWinSerialID(t *testing.T) {
	if g := winSerialID(0); g != "0000-0000" {
		t.Fatal(g)
	}
	if g := winSerialID(0xDEADBEEF); g != "DEAD-BEEF" {
		t.Fatal(g)
	}
}

func TestWinClassify(t *testing.T) {
	for _, code := range []uintptr{21, 1167, 433, 2, 3} {
		k, ok := winClassify(&pathErr{syscall.Errno(code)})
		if !ok || k != tse.KindDisconnected {
			t.Errorf("code %d: %v %v", code, k, ok)
		}
	}
	for _, code := range []uintptr{32, 5, 87} {
		if _, ok := winClassify(syscall.Errno(code)); ok {
			t.Errorf("code %d must be left to classifyIO", code)
		}
	}
	if _, ok := winClassify(errors.New("plain")); ok {
		t.Error("non-errno must not classify")
	}
	if !winIsSharingViolation(syscall.Errno(32)) || winIsSharingViolation(syscall.Errno(33)) {
		t.Error("sharing violation is exactly 32")
	}
}

type pathErr struct{ e error }

func (p *pathErr) Error() string { return p.e.Error() }
func (p *pathErr) Unwrap() error { return p.e }
