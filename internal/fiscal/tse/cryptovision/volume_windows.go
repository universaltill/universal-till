//go:build tsecryptovision && windows

package cryptovision

import (
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32                = syscall.NewLazyDLL("kernel32.dll")
	procGetLogicalDrives    = kernel32.NewProc("GetLogicalDrives")
	procGetDriveTypeW       = kernel32.NewProc("GetDriveTypeW")
	procGetVolumeInfoW      = kernel32.NewProc("GetVolumeInformationW")
	errGetLogicalDrivesFail = syscall.Errno(1) // ERROR_INVALID_FUNCTION stand-in when the call returns 0
)

func realDriveAPI() winDriveAPI {
	return winDriveAPI{
		LogicalDrives: func() (uint32, error) {
			r, _, e := procGetLogicalDrives.Call()
			if r == 0 {
				if en, ok := e.(syscall.Errno); ok && en != 0 {
					return 0, en
				}
				return 0, errGetLogicalDrivesFail
			}
			return uint32(r), nil
		},
		DriveType: func(root string) uint32 {
			p, err := syscall.UTF16PtrFromString(root)
			if err != nil {
				return 0
			}
			r, _, _ := procGetDriveTypeW.Call(uintptr(unsafe.Pointer(p)))
			return uint32(r)
		},
		VolumeInfo: func(root string) (string, string, uint32, error) {
			p, err := syscall.UTF16PtrFromString(root)
			if err != nil {
				return "", "", 0, err
			}
			var label [261]uint16
			var fsName [261]uint16
			var serial uint32
			r, _, e := procGetVolumeInfoW.Call(uintptr(unsafe.Pointer(p)),
				uintptr(unsafe.Pointer(&label[0])), uintptr(len(label)),
				uintptr(unsafe.Pointer(&serial)), 0, 0,
				uintptr(unsafe.Pointer(&fsName[0])), uintptr(len(fsName)))
			if r == 0 {
				return "", "", 0, e
			}
			return syscall.UTF16ToString(label[:]), syscall.UTF16ToString(fsName[:]), serial, nil
		},
		SystemDrive: os.Getenv("SystemDrive"),
	}
}

func platformSource() VolumeSource { return winSource{api: realDriveAPI()} }

// PlatformDefaults returns the per-OS Config defaults: direct I/O, nothing
// Windows-specific to override.
func PlatformDefaults() Config { return Config{} }
