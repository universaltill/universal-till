//go:build tsecryptovision && darwin

package cryptovision

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// macOS volume discovery: getfsstat(2) lists the mounts; the candidates are
// local msdos/exfat mounts under /Volumes/ (a card the Finder mounted for the
// logged-in user). Nothing is mounted, unmounted or written.

type statfsLister func() ([]syscall.Statfs_t, error)
type uuidFunc func(mountPoint string) (string, bool)

type darwinSource struct {
	list statfsLister
	uuid uuidFunc
}

func platformSource() VolumeSource { return darwinSource{list: getfsstat, uuid: volumeUUID} }

// PlatformDefaults returns the per-OS Config defaults.
func PlatformDefaults() Config { return Config{} }

func (s darwinSource) Volumes(ctx context.Context) ([]Volume, error) {
	fss, err := s.list()
	if err != nil {
		return nil, err
	}
	var out []Volume
	for i := range fss {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		fs := cString(fss[i].Fstypename[:])
		if fs != "msdos" && fs != "exfat" {
			continue
		}
		if fss[i].Flags&unix.MNT_LOCAL == 0 {
			continue
		}
		mnt := cString(fss[i].Mntonname[:])
		if !strings.HasPrefix(mnt, "/Volumes/") || len(mnt) == len("/Volumes/") {
			continue
		}
		dev := cString(fss[i].Mntfromname[:])
		label := filepath.Base(mnt)
		id := ""
		if s.uuid != nil {
			if u, ok := s.uuid(mnt); ok {
				id = "uuid:" + u
			}
		}
		if id == "" {
			id = "dev:" + dev + "|" + label
		}
		out = append(out, Volume{ID: id, Path: mnt, FS: fs, Label: label, Removable: true})
	}
	return out, nil
}

func cString(b []int8) string {
	n := 0
	for n < len(b) && b[n] != 0 {
		n++
	}
	buf := make([]byte, n)
	for i := 0; i < n; i++ {
		buf[i] = byte(b[i])
	}
	return string(buf)
}

func getfsstat() ([]syscall.Statfs_t, error) {
	n, err := syscall.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil {
		return nil, err
	}
	for try := 0; try < 3; try++ {
		buf := make([]syscall.Statfs_t, n+4)
		m, err := syscall.Getfsstat(buf, unix.MNT_NOWAIT)
		if err != nil {
			return nil, err
		}
		if m < len(buf) {
			return buf[:m], nil
		}
		n = m * 2
	}
	return nil, syscall.EAGAIN
}

// volumeUUID reads ATTR_VOL_UUID with getattrlist(2); cheap, no subprocess.
func volumeUUID(mount string) (string, bool) {
	p, err := syscall.BytePtrFromString(mount)
	if err != nil {
		return "", false
	}
	al := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Volattr: 0x80000000 | unix.ATTR_VOL_UUID} // ATTR_VOL_INFO | ATTR_VOL_UUID
	var buf [4 + 16]byte
	_, _, e := syscall.Syscall6(syscall.SYS_GETATTRLIST, uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&al)),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0, 0)
	if e != 0 {
		return "", false
	}
	u := buf[4:]
	return fmt.Sprintf("%x-%x-%x-%x-%x", u[0:4], u[4:6], u[6:8], u[8:10], u[10:16]), true
}
