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
	oGoos, oEnv, oEuid, oLook, oRun, oNow := goos, getenv, geteuid, lookPath, runCommand, now
	t.Cleanup(func() {
		goos, getenv, geteuid, lookPath, runCommand, now = oGoos, oEnv, oEuid, oLook, oRun, oNow
		NativeClose.Store(nil)
		SetQuit(nil)
		resetProbe()
	})
	NativeClose.Store(nil)
	SetQuit(nil)
	resetProbe()
	getenv = func(string) string { return "" }
	geteuid = func() int { return 1000 }
	lookPath = func(s string) (string, error) { return "/usr/bin/" + s, nil }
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
	want := []string{"sudo", "-n", "-l", "systemctl", "poweroff"}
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
	lookPath = func(s string) (string, error) {
		if s == "systemctl" {
			return "", errors.New("missing")
		}
		return "/x", nil
	}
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
	if len(got) != 2 || !reflect.DeepEqual(got[1], []string{"sudo", "-n", "systemctl", "poweroff"}) {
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
	if err := PowerOff(); err != nil || len(got) != 1 || !reflect.DeepEqual(got[0], []string{"systemctl", "poweroff"}) {
		t.Fatalf("root argv = %v err=%v", got, err)
	}
}

func TestPowerOff_FailureReprobes(t *testing.T) {
	reset(t)
	goos = "linux"
	calls := 0
	runCommand = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		calls++
		if len(args) > 1 && args[1] == "systemctl" { // the real run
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
