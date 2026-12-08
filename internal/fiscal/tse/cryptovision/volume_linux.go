//go:build tsecryptovision && linux && !android

package cryptovision

import (
	"bufio"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// The card is a FAT/exFAT volume the OS has already mounted; nothing here
// needs root, udev or D-Bus. Candidates come from /proc/self/mountinfo.

// cardFSTypes are the file systems the vendor tested (Ubuntu 18.04 and
// Debian 11). Other types are never candidates.
var cardFSTypes = map[string]bool{"vfat": true, "exfat": true, "msdos": true}

const byUUIDDir = "/dev/disk/by-uuid"

// mountinfoSource lists candidate volumes from a mountinfo reader. Every
// dependency is injectable for tests.
type mountinfoSource struct {
	open    func() (io.ReadCloser, error)
	uuidDir string
}

func platformSource() VolumeSource {
	return mountinfoSource{
		open:    func() (io.ReadCloser, error) { return os.Open("/proc/self/mountinfo") },
		uuidDir: byUUIDDir,
	}
}

// PlatformDefaults returns the per-OS Config defaults (direct unbuffered I/O).
func PlatformDefaults() Config { return Config{IOMode: IODirect} }

// ManualSource is the headless-Pi override (setting fiscal.signing_device.path):
// exactly one volume at path, ID = path, no discovery. Discover still checks
// that TSE-IO.bin is there.
func ManualSource(path string) VolumeSource { return manualSource(path) }

type manualSource string

func (m manualSource) Volumes(context.Context) ([]Volume, error) {
	p := strings.TrimSpace(string(m))
	if p == "" {
		return nil, nil
	}
	p = filepath.Clean(p)
	if filepath.Base(p) == IOFileName { // the vendor accepts the file path too
		p = filepath.Dir(p)
	}
	return []Volume{{ID: p, Path: p}}, nil
}

func (s mountinfoSource) Volumes(ctx context.Context) ([]Volume, error) {
	r, err := s.open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []Volume
	idx := map[string]int{} // mount point -> index, a later mount hides an earlier one
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		m, ok := parseMountinfoLine(sc.Text())
		if !ok || !cardFSTypes[m.fs] || m.root != "/" {
			continue
		}
		v := Volume{ID: m.mountPoint, Path: m.mountPoint, FS: m.fs}
		if u := uuidOf(s.uuidDir, m.source); u != "" {
			v.ID = u
		}
		if i, dup := idx[m.mountPoint]; dup {
			out[i] = v
			continue
		}
		idx[m.mountPoint] = len(out)
		out = append(out, v)
	}
	return out, sc.Err()
}

type mountEntry struct{ root, mountPoint, fs, source string }

// parseMountinfoLine reads one proc(5) mountinfo line:
// id parent major:minor root mountpoint opts [optional...] - fstype source superopts
func parseMountinfoLine(line string) (mountEntry, bool) {
	f := strings.Fields(line)
	if len(f) < 10 {
		return mountEntry{}, false
	}
	sep := -1
	for i := 6; i < len(f); i++ {
		if f[i] == "-" {
			sep = i
			break
		}
	}
	if sep < 0 || len(f) < sep+3 {
		return mountEntry{}, false
	}
	return mountEntry{
		root:       unescapeMount(f[3]),
		mountPoint: unescapeMount(f[4]),
		fs:         f[sep+1],
		source:     unescapeMount(f[sep+2]),
	}, true
}

// unescapeMount undoes the kernel's octal escapes (\040 space, \011 tab,
// \012 newline, \134 backslash).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if n, ok := octal3(s[i+1 : i+4]); ok {
				b.WriteByte(n)
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func octal3(s string) (byte, bool) {
	if len(s) != 3 {
		return 0, false
	}
	var v int
	for _, c := range []byte(s) {
		if c < '0' || c > '7' {
			return 0, false
		}
		v = v*8 + int(c-'0')
	}
	if v > 255 {
		return 0, false
	}
	return byte(v), true
}

// uuidOf returns the file system UUID of the block device source, found as a
// symlink in dir (/dev/disk/by-uuid) that resolves to the same device, or "".
func uuidOf(dir, source string) string {
	if !strings.HasPrefix(source, "/") {
		return ""
	}
	want, err := filepath.EvalSymlinks(source)
	if err != nil {
		want = source
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range ents {
		got, err := filepath.EvalSymlinks(filepath.Join(dir, e.Name()))
		if err == nil && got == want {
			return e.Name()
		}
	}
	return ""
}
