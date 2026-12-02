//go:build tsecryptovision

package cryptovision

// OS-independent half of the Windows volume discovery and error mapping. It
// has no windows build tag so the logic is unit-tested on any host; the real
// Win32 calls live in volume_windows.go behind winDriveAPI.

import (
	"context"
	"errors"
	"strings"
	"syscall"

	"github.com/universaltill/universal-till/internal/fiscal/tse"
)

// GetDriveType results (winbase.h).
const (
	winDriveRemovable = 2
	winDriveFixed     = 3
)

// Win32 error numbers (winerror.h) used by the file layer.
const (
	winErrFileNotFound       = 2
	winErrPathNotFound       = 3
	winErrSharingViolation   = 32
	winErrNotReady           = 21
	winErrNoSuchDevice       = 433
	winErrDeviceNotConnected = 1167
)

// winDriveAPI is the Win32 surface discovery needs, as func fields so tests
// inject fakes.
type winDriveAPI struct {
	// LogicalDrives is the GetLogicalDrives bitmask (bit 0 = A:).
	LogicalDrives func() (uint32, error)
	// DriveType is GetDriveType for a root such as `E:\`.
	DriveType func(root string) uint32
	// VolumeInfo is GetVolumeInformation: label, filesystem name, serial.
	VolumeInfo func(root string) (label, fs string, serial uint32, err error)
	// SystemDrive is the letter-and-colon of the Windows system volume
	// ("C:"); it is never a candidate.
	SystemDrive string
}

type winSource struct{ api winDriveAPI }

func (s winSource) Volumes(ctx context.Context) ([]Volume, error) {
	return windowsVolumes(ctx, s.api)
}

// windowsVolumes lists candidate card volumes: DRIVE_REMOVABLE of any
// filesystem the card could carry (FAT/exFAT), plus DRIVE_FIXED non-system
// FAT/exFAT (some USB readers report fixed: UNVERIFIED per reader). ID is the
// volume serial number, so a replug that changes the letter is found again.
// Drives that fail GetVolumeInformation (no media, locked) are skipped.
func windowsVolumes(ctx context.Context, api winDriveAPI) ([]Volume, error) {
	mask, err := api.LogicalDrives()
	if err != nil {
		return nil, err
	}
	var out []Volume
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		letter := string(rune('A' + i))
		if strings.EqualFold(letter+":", api.SystemDrive) {
			continue
		}
		root := letter + `:\`
		dt := api.DriveType(root)
		if dt != winDriveRemovable && dt != winDriveFixed {
			continue
		}
		label, fsName, serial, err := api.VolumeInfo(root)
		if err != nil {
			continue
		}
		fat := isFATFamily(fsName)
		if !fat {
			continue // the card ships FAT/exFAT; NTFS etc. is never the card
		}
		out = append(out, Volume{
			ID: winSerialID(serial), Path: root, FS: fsName, Label: label,
			Removable: dt == winDriveRemovable,
		})
	}
	return out, nil
}

func isFATFamily(fs string) bool {
	switch strings.ToUpper(fs) {
	case "FAT", "FAT16", "FAT32", "EXFAT":
		return true
	}
	return false
}

// winSerialID renders a volume serial the way Windows shows it (XXXX-XXXX).
func winSerialID(serial uint32) string {
	const hex = "0123456789ABCDEF"
	b := []byte("0000-0000")
	for i := 0; i < 4; i++ {
		b[8-i] = hex[(serial>>(4*uint(i)))&0xF]
		b[3-i] = hex[(serial>>(16+4*uint(i)))&0xF]
	}
	return string(b)
}

// winErrno extracts the Win32 error number from err, if it is one.
func winErrno(err error) (syscall.Errno, bool) {
	var en syscall.Errno
	if errors.As(err, &en) {
		return en, true
	}
	return 0, false
}

// winIsSharingViolation: ERROR_SHARING_VIOLATION, the exclusive open refused.
func winIsSharingViolation(err error) bool {
	en, ok := winErrno(err)
	return ok && uintptr(en) == winErrSharingViolation
}

// winClassify maps a Win32 error to a fail-closed Kind. A missing or
// not-ready device is `disconnected`; anything else is left to classifyIO.
func winClassify(err error) (tse.Kind, bool) {
	en, ok := winErrno(err)
	if !ok {
		return "", false
	}
	switch uintptr(en) {
	case winErrNotReady, winErrDeviceNotConnected, winErrNoSuchDevice,
		winErrFileNotFound, winErrPathNotFound:
		return tse.KindDisconnected, true
	}
	return "", false
}
