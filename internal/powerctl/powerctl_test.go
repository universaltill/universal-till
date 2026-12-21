package powerctl

import (
	"context"
	"errors"
	"os/exec"
	"reflect"
	"testing"
	"time"
)

type fakeBridge struct{ n int }

func (f *fakeBridge) CloseApp() error { f.n++; return nil }

func reset(t *testing.T) {
	t.Helper()
	oGoos, oEnv, oEuid, oExec, oGrant, oRun, oNow := goos, getenv, geteuid, isExecutable, grantExists, runCommand, now
	t.Cleanup(func() {
		goos, getenv, geteuid, isExecutable, grantExists, runCommand, now = oGoos, oEnv, oEuid, oExec, oGrant, oRun, oNow
		NativeClose.Store(nil)
		SetQuit(nil)
		resetProbe()
	})
	NativeClose.Store(nil)
	SetQuit(nil)
	resetProbe()
	getenv = func(string) string { return "" }
	geteuid = func() int { return 1000 }
	// Both binaries present in /usr/bin, and the kiosk setup's grant file.
	isExecutable = func(p string) bool { return p == "/usr/bin/systemctl" || p == "/usr/bin/sudo" }
	grantExists = func() bool { return true }
}

func TestClose_Kinds(t *testing.T) {
	reset(t)
	if Close() != CloseNone {
		t.Fatal("nothing registered must offer nothing")
	}
	quit := 0
	SetQuit(func() { quit++ })
	goos = "darwin"
	if Close() != CloseProcess {
		t.Fatal("desktop with a quit hook must be process close")
	}
	if err := CloseApp(); err != nil || quit != 1 {
		t.Fatalf("CloseApp: %v quit=%d", err, quit)
	}
	goos = "windows"
	if Close() != CloseProcess {
		t.Fatal("windows must be process close")
	}
	goos = "linux"
	getenv = func(k string) string {
		if k == "INVOCATION_ID" {
			return "abc"
		}
		return ""
	}
	if Close() != CloseNone {
		t.Fatal("under systemd (Restart=always) close would only restart: not offered")
	}
	goos = "android"
	getenv = func(string) string { return "" }
	if Close() != CloseNone {
		t.Fatal("android without a native bridge must not fake a close")
	}
	b := &fakeBridge{}
	NativeClose.Store(func() *CloseBridge { var c CloseBridge = b; return &c }())
	if Close() != CloseNative {
		t.Fatal("bridge registered must be native")
	}
	if err := CloseApp(); err != nil || b.n != 1 || quit != 1 {
		t.Fatalf("native CloseApp: err=%v bridge=%d quit=%d", err, b.n, quit)
	}
	NativeClose.Store(nil)
	SetQuit(nil)
	if err := CloseApp(); !errors.Is(err, ErrNotSupported) {
		t.Fatalf("unsupported close = %v", err)
	}
}

func TestPowerOffSupported_OnlyLinuxWithTheExactGrant(t *testing.T) {
	for _, os := range []string{"android", "windows", "darwin", "ios", "freebsd"} {
		reset(t)
		goos = os
		runCommand = func(context.Context, string, ...string) ([]byte, error) {
			t.Fatalf("probe ran on %s", os)
			return nil, nil
		}
		if PowerOffSupported() {
			t.Fatalf("%s must never offer power off", os)
		}
	}
	reset(t)
	goos = "linux"
	var got [][]string
	runCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
		got = append(got, append([]string{name}, args...))
		return nil, nil
	}
	if !PowerOffSupported() {
		t.Fatal("linux with the sudo grant must be supported")
	}
	want := []string{"/usr/bin/sudo", "-n", "-l", "/usr/bin/systemctl", "poweroff"}
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("probe argv = %v, want %v (a probe must not run the command)", got, want)
	}
	PowerOffSupported() // cached: no second probe
	if len(got) != 1 {
		t.Fatal("probe not cached")
	}
	reset(t)
	goos = "linux"
	runCommand = func(context.Context, string, ...string) ([]byte, error) { return nil, &exec.ExitError{} }
	if PowerOffSupported() {
		t.Fatal("no grant must hide the option")
	}
	reset(t)
	goos = "linux"
	isExecutable = func(p string) bool { return p == "/usr/bin/sudo" }
	if PowerOffSupported() {
		t.Fatal("no systemctl must hide the option")
	}
	reset(t)
	goos = "linux"
	geteuid = func() int { return 0 }
	runCommand = func(context.Context, string, ...string) ([]byte, error) {
		t.Fatal("root needs no probe")
		return nil, nil
	}
	if !PowerOffSupported() {
		t.Fatal("root with systemctl must be supported")
	}
}

func TestPowerOff_RunsOneFixedArgv(t *testing.T) {
	reset(t)
	goos = "linux"
	var got [][]string
	runCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
		got = append(got, append([]string{name}, args...))
		return nil, nil
	}
	if err := PowerOff(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !reflect.DeepEqual(got[1], []string{"/usr/bin/sudo", "-n", "/usr/bin/systemctl", "poweroff"}) {
		t.Fatalf("argv = %v", got)
	}
	// As root: no sudo.
	reset(t)
	goos = "linux"
	geteuid = func() int { return 0 }
	got = nil
	runCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
		got = append(got, append([]string{name}, args...))
		return nil, nil
	}
	if err := PowerOff(); err != nil || len(got) != 1 || !reflect.DeepEqual(got[0], []string{"/usr/bin/systemctl", "poweroff"}) {
		t.Fatalf("root argv = %v err=%v", got, err)
	}
}

func TestPowerOff_FailureReprobes(t *testing.T) {
	reset(t)
	goos = "linux"
	calls := 0
	runCommand = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		calls++
		if len(args) > 1 && args[1] == "/usr/bin/systemctl" { // the real run
			return []byte("denied"), errors.New("exit 1")
		}
		return nil, nil
	}
	if err := PowerOff(); err == nil {
		t.Fatal("want error")
	}
	before := calls
	PowerOffSupported()
	if calls == before {
		t.Fatal("cache not dropped after a failed poweroff")
	}
}

func TestPowerOff_UnsupportedRunsNothing(t *testing.T) {
	reset(t)
	goos = "darwin"
	runCommand = func(context.Context, string, ...string) ([]byte, error) { t.Fatal("ran"); return nil, nil }
	if err := PowerOff(); !errors.Is(err, ErrNotSupported) {
		t.Fatalf("= %v", err)
	}
}

func TestProbeTTL(t *testing.T) {
	reset(t)
	goos = "linux"
	calls := 0
	runCommand = func(context.Context, string, ...string) ([]byte, error) { calls++; return nil, nil }
	t0 := time.Now()
	now = func() time.Time { return t0 }
	PowerOffSupported()
	now = func() time.Time { return t0.Add(probeTTL + time.Second) }
	PowerOffSupported()
	if calls != 2 {
		t.Fatalf("probe calls = %d, want 2 after the TTL", calls)
	}
}

// Review 2026-12-21 #7: without the kiosk setup's grant file there is no
// grant to find, so the till never asks sudo (a `sudo -l` on a box with no
// rule for this user is noise in the auth log and can mail the admin).
func TestPowerOffSupported_NoGrantFileNoSudoProbe(t *testing.T) {
	reset(t)
	goos = "linux"
	grantExists = func() bool { return false }
	runCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
		t.Fatalf("probed sudo without the grant file: %s %v", name, args)
		return nil, nil
	}
	if PowerOffSupported() {
		t.Fatal("no grant file must hide the option")
	}
	// Root needs no grant at all.
	reset(t)
	goos = "linux"
	geteuid = func() int { return 0 }
	grantExists = func() bool { return false }
	if !PowerOffSupported() {
		t.Fatal("root with systemctl must be supported without the grant file")
	}
}

// The grant ships OFF (ut-docs#8118): a Linux till without it tells the
// operator why Turn off is missing, instead of silently not offering it.
// Only that case: root, a working grant, no trusted systemctl and other OSes
// are not "not enabled".
func TestPowerOffNotEnabled_OnlyLinuxWithoutTheGrantFile(t *testing.T) {
	cases := []struct {
		name  string
		setup func()
		want  bool
	}{
		{"linux, no grant file", func() { goos = "linux"; grantExists = func() bool { return false } }, true},
		{"linux, grant file present", func() { goos = "linux" }, false},
		{"linux root", func() { goos = "linux"; geteuid = func() int { return 0 }; grantExists = func() bool { return false } }, false},
		{"linux, no trusted systemctl", func() {
			goos = "linux"
			grantExists = func() bool { return false }
			isExecutable = func(string) bool { return false }
		}, false},
		{"android", func() { goos = "android"; grantExists = func() bool { return false } }, false},
		{"windows", func() { goos = "windows"; grantExists = func() bool { return false } }, false},
	}
	for _, c := range cases {
		reset(t)
		c.setup()
		if got := PowerOffNotEnabled(); got != c.want {
			t.Errorf("%s: PowerOffNotEnabled() = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestPowerGrantPathIsTheKioskSetupDropIn(t *testing.T) {
	if powerGrantPath != "/etc/sudoers.d/unitill-power" {
		t.Fatalf("powerGrantPath = %q", powerGrantPath)
	}
}

// Review 2026-12-21 #8: sudo and systemctl come only from /usr/bin or /bin,
// never from PATH: a writable directory early in the service's PATH must not
// be able to plant a `sudo` that receives the poweroff.
func TestBinaries_OnlyFromUsrBinOrBin(t *testing.T) {
	reset(t)
	goos = "linux"
	t.Setenv("PATH", t.TempDir())
	var checked []string
	isExecutable = func(p string) bool {
		checked = append(checked, p)
		return p == "/usr/local/bin/systemctl" || p == "/usr/local/bin/sudo"
	}
	runCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
		t.Fatalf("ran %s %v with no trusted binary", name, args)
		return nil, nil
	}
	if PowerOffSupported() {
		t.Fatal("binaries outside /usr/bin and /bin must not count")
	}
	for _, p := range checked {
		if p != "/usr/bin/systemctl" && p != "/bin/systemctl" && p != "/usr/bin/sudo" && p != "/bin/sudo" {
			t.Errorf("looked for a binary at %q", p)
		}
	}
	if len(checked) == 0 {
		t.Fatal("never looked for systemctl")
	}
	// /bin is the fallback when /usr/bin lacks it.
	reset(t)
	goos = "linux"
	isExecutable = func(p string) bool { return p == "/bin/systemctl" || p == "/bin/sudo" }
	var got [][]string
	runCommand = func(_ context.Context, name string, args ...string) ([]byte, error) {
		got = append(got, append([]string{name}, args...))
		return nil, nil
	}
	if err := PowerOff(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !reflect.DeepEqual(got[1], []string{"/bin/sudo", "-n", "/bin/systemctl", "poweroff"}) {
		t.Fatalf("argv = %v", got)
	}
}

func TestIsExecutableDefault(t *testing.T) {
	dir := t.TempDir()
	if isExecutable(dir) {
		t.Error("a directory is not an executable")
	}
	if isExecutable(dir + "/missing") {
		t.Error("a missing file is not an executable")
	}
}
