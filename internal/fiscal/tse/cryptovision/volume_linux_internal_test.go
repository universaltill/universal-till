//go:build tsecryptovision && linux && !android

package cryptovision

import "testing"

func TestParseMountinfoLine(t *testing.T) {
	cases := []struct {
		name, line string
		want       mountEntry
		ok         bool
	}{
		{"vfat with optional fields",
			`36 35 8:17 / /media/pos/CV\040TSE rw,nosuid shared:5 master:2 - vfat /dev/sdb1 rw,fmask=0077`,
			mountEntry{"/", "/media/pos/CV TSE", "vfat", "/dev/sdb1"}, true},
		{"no optional fields",
			`40 1 179:2 / /mnt/tse rw,noatime - exfat /dev/mmcblk0p2 rw`,
			mountEntry{"/", "/mnt/tse", "exfat", "/dev/mmcblk0p2"}, true},
		{"bind of a subdirectory keeps its root",
			`41 1 8:1 /sub /mnt/x rw - vfat /dev/sda1 rw`,
			mountEntry{"/sub", "/mnt/x", "vfat", "/dev/sda1"}, true},
		{"too short", `1 2 3:4 / /x`, mountEntry{}, false},
		{"no separator", `1 2 3:4 / /x rw a b c d e f`, mountEntry{}, false},
		{"truncated after separator", `1 2 3:4 / /x rw shared:1 - vfat`, mountEntry{}, false},
	}
	for _, c := range cases {
		got, ok := parseMountinfoLine(c.line)
		if ok != c.ok || got != c.want {
			t.Errorf("%s: got %+v %v, want %+v %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestUnescapeMount(t *testing.T) {
	for in, want := range map[string]string{
		`/plain`:         "/plain",
		`/a\040b`:        "/a b",
		`/t\011ab\012nl`: "/t\tab\nnl",
		`/back\134slash`: `/back\slash`,
		`/bad\9zz`:       `/bad\9zz`,
		`/short\04`:      `/short\04`,
		`/end\`:          `/end\`,
		`/\040\040`:      "/  ",
	} {
		if got := unescapeMount(in); got != want {
			t.Errorf("unescapeMount(%q) = %q, want %q", in, got, want)
		}
	}
}
