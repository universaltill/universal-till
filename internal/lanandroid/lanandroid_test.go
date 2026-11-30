package lanandroid

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestMarkerOn_BindChoice(t *testing.T) {
	dir := t.TempDir()
	if MarkerOn(dir) {
		t.Fatal("marker absent must read OFF (loopback)")
	}
	if err := SetMarker(dir, true); err != nil {
		t.Fatal(err)
	}
	if !MarkerOn(dir) {
		t.Fatal("marker present must read ON")
	}
	if err := SetMarker(dir, false); err != nil {
		t.Fatal(err)
	}
	if MarkerOn(dir) {
		t.Fatal("marker removed must read OFF")
	}
	if err := SetMarker(dir, false); err != nil {
		t.Fatalf("removing an absent marker is not an error: %v", err)
	}
}

func TestMarkerOn_UnreadableOrWrongIsOff(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, MarkerName)
	// A directory where the file should be: unreadable.
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	if MarkerOn(dir) {
		t.Fatal("unreadable marker must be OFF")
	}
	_ = os.Remove(p)
	if err := os.WriteFile(p, []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if MarkerOn(dir) {
		t.Fatal("a marker without the exact content must be OFF")
	}
	if MarkerOn(filepath.Join(dir, "no", "such", "dir")) {
		t.Fatal("missing directory must be OFF")
	}
}

func TestSetMarker_CreatesDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fresh", "data")
	if err := SetMarker(dir, true); err != nil {
		t.Fatal(err)
	}
	if !MarkerOn(dir) {
		t.Fatal("marker written into a created directory must read ON")
	}
}

func TestMode_AndroidReadsOnlyOnAsOn(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		ok   bool
		err  error
		want string
	}{
		{"on", true, nil, "on"},
		{"off", true, nil, "off"},
		{"auto", true, nil, "off"},
		{"", false, nil, "off"},
		{"on", true, os.ErrPermission, "off"},
		{"bogus", true, nil, "off"},
	} {
		if got := Mode(tc.raw, tc.ok, tc.err); got != tc.want {
			t.Errorf("Mode(%q,%v,%v)=%q want %q", tc.raw, tc.ok, tc.err, got, tc.want)
		}
	}
}

func TestEffective_BothMustAgree(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		marker bool
		db     string
		want   bool
	}{
		{false, "off", false},
		{false, "on", false}, // restored database with on and no marker
		{true, "off", false}, // marker left behind by a restore carrying off
		{true, "on", true},
		{true, "auto", false},
	} {
		if err := SetMarker(dir, tc.marker); err != nil {
			t.Fatal(err)
		}
		if got := Effective(dir, func() string { return tc.db }); got != tc.want {
			t.Errorf("marker=%v db=%q: Effective=%v want %v", tc.marker, tc.db, got, tc.want)
		}
	}
	if err := SetMarker(dir, true); err != nil {
		t.Fatal(err)
	}
	if Effective(dir, nil) {
		t.Fatal("no database reader yet must be OFF")
	}
}

func TestPrivateSource(t *testing.T) {
	for addr, want := range map[string]bool{
		"10.1.2.3:5000":           true,
		"172.16.0.9:1":            true,
		"172.31.255.1:1":          true,
		"192.168.1.20:5000":       true,
		"169.254.10.10:80":        true,
		"[::ffff:192.168.1.5]:80": true,
		"172.32.0.1:1":            false,
		"172.15.0.1:1":            false,
		"8.8.8.8:443":             false,
		"100.64.0.1:1":            false, // carrier-grade NAT: mobile data
		"203.0.113.9:1":           false,
		"[2001:db8::1]:1":         false,
		"[fe80::1]:1":             false, // IPv4 only, by decision
		"garbage":                 false,
	} {
		a, err := net.ResolveTCPAddr("tcp", addr)
		var na net.Addr = strAddr(addr)
		if err == nil {
			na = a
		}
		if got := PrivateSource(na); got != want {
			t.Errorf("PrivateSource(%q)=%v want %v", addr, got, want)
		}
	}
}

type strAddr string

func (s strAddr) Network() string { return "tcp" }
func (s strAddr) String() string  { return string(s) }
