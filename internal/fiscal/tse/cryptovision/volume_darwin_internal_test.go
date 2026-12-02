//go:build tsecryptovision && darwin

package cryptovision

import (
	"context"
	"errors"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func mkStatfs(fstype, mnt, from string, flags uint32) syscall.Statfs_t {
	var s syscall.Statfs_t
	put := func(dst []int8, v string) {
		for i := 0; i < len(v); i++ {
			dst[i] = int8(v[i])
		}
	}
	put(s.Fstypename[:], fstype)
	put(s.Mntonname[:], mnt)
	put(s.Mntfromname[:], from)
	s.Flags = flags
	return s
}

func TestDarwinSource_KeepsOnlyLocalMsdosExfatUnderVolumes(t *testing.T) {
	local := uint32(unix.MNT_LOCAL)
	list := []syscall.Statfs_t{
		mkStatfs("apfs", "/", "/dev/disk3s1s1", local),
		mkStatfs("apfs", "/Volumes/Macintosh HD - Data", "/dev/disk3s5", local),
		mkStatfs("msdos", "/Volumes/TSE", "/dev/disk4s1", local),
		mkStatfs("exfat", "/Volumes/TSE 1", "/dev/disk5s1", local),
		mkStatfs("msdos", "/Volumes/NOLOCAL", "/dev/disk6s1", 0),
		mkStatfs("msdos", "/mnt/elsewhere", "/dev/disk7s1", local),
		mkStatfs("msdos", "/Volumes/", "/dev/disk8s1", local),
		mkStatfs("smbfs", "/Volumes/share", "//host/share", 0),
		mkStatfs("hfs", "/Volumes/Old", "/dev/disk9s1", local),
	}
	uuids := map[string]string{"/Volumes/TSE": "AAAA"}
	src := darwinSource{
		list: func() ([]syscall.Statfs_t, error) { return list, nil },
		uuid: func(m string) (string, bool) { u, ok := uuids[m]; return u, ok },
	}
	got, err := src.Volumes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %+v, want 2 volumes", got)
	}
	if got[0].Path != "/Volumes/TSE" || got[0].FS != "msdos" || got[0].ID != "uuid:AAAA" || got[0].Label != "TSE" || !got[0].Removable {
		t.Fatalf("first volume wrong: %+v", got[0])
	}
	if got[1].Path != "/Volumes/TSE 1" || got[1].ID != "dev:/dev/disk5s1|TSE 1" {
		t.Fatalf("no UUID must fall back to device+label: %+v", got[1])
	}
}

func TestDarwinSource_ListErrorAndCancel(t *testing.T) {
	boom := errors.New("boom")
	_, err := darwinSource{list: func() ([]syscall.Statfs_t, error) { return nil, boom }}.Volumes(context.Background())
	if !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = darwinSource{list: func() ([]syscall.Statfs_t, error) {
		return []syscall.Statfs_t{mkStatfs("msdos", "/Volumes/X", "/dev/d", unix.MNT_LOCAL)}, nil
	}}.Volumes(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
}

func TestRealGetfsstatAndUUID_ReadOnly(t *testing.T) {
	fss, err := getfsstat()
	if err != nil || len(fss) == 0 {
		t.Fatalf("getfsstat: n=%d err=%v", len(fss), err)
	}
	found := false
	for i := range fss {
		if cString(fss[i].Mntonname[:]) == "/" {
			found = true
		}
	}
	if !found {
		t.Fatal("root mount missing from getfsstat")
	}
	u, ok := volumeUUID("/")
	if !ok || len(u) != 36 || strings.Count(u, "-") != 4 {
		t.Fatalf("volumeUUID(/) = %q, %v; want a 36-char UUID", u, ok)
	}
	if _, ok := volumeUUID("/nonexistent-path-xyz"); ok {
		t.Fatal("a missing path has no UUID")
	}
	// the real source on this machine lists only msdos/exfat under /Volumes.
	vols, err := platformSource().Volumes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vols {
		if (v.FS != "msdos" && v.FS != "exfat") || !strings.HasPrefix(v.Path, "/Volumes/") {
			t.Fatalf("unexpected volume %+v", v)
		}
	}
}

func TestOsClassify_Darwin(t *testing.T) {
	cases := []struct {
		err  error
		kind string
		ok   bool
	}{
		{&wrapped{ErrCardInUse}, "busy", true},
		{syscall.EPERM, "device_not_found", true},
		{syscall.EACCES, "device_not_found", true},
		{syscall.EIO, "", false},
		{syscall.EINVAL, "", false},
	}
	for _, c := range cases {
		k, ok := osClassify(c.err)
		if string(k) != c.kind || ok != c.ok {
			t.Errorf("osClassify(%v) = %q,%v want %q,%v", c.err, k, ok, c.kind, c.ok)
		}
	}
	// through classifyIO the permission errno stays reachable for the fix hint.
	e := classifyIO("read", syscall.EPERM)
	if !errors.Is(e, syscall.EPERM) || string(e.Kind) != "device_not_found" {
		t.Fatalf("classifyIO(EPERM) = %v", e)
	}
}

type wrapped struct{ e error }

func (w *wrapped) Error() string { return w.e.Error() }
func (w *wrapped) Unwrap() error { return w.e }
