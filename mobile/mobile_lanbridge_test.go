package mobile

import (
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/lanandroid"
	"github.com/universaltill/universal-till/internal/tseshell"
)

type fakeKeepAwake struct {
	modes []bool
	state string
}

func (f *fakeKeepAwake) SetLanMode(on bool)         { f.modes = append(f.modes, on) }
func (f *fakeKeepAwake) SleepProtection() string    { return f.state }
func (f *fakeKeepAwake) OpenBatterySettings() error { return nil }
func (f *fakeKeepAwake) DiagnosticsLine() string    { return "fake" }

// ADR-0228 Decision 4: after Mobile.start the shell is told Go's answer
// (OFF by default), so the locks are not held until the owner turns it on.
func TestStart_TellsTheShellTheLanModeAfterStart(t *testing.T) {
	dataDir := mobileTestEnv(t)
	t.Setenv("UT_LISTEN_ADDR", "")
	f := &fakeKeepAwake{}
	SetKeepAwakeBridge(f)
	t.Cleanup(func() { SetKeepAwakeBridge(nil) })
	if _, err := Start(dataDir); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if len(f.modes) == 0 {
		t.Fatal("the shell was never told the LAN mode after start")
	}
	if f.modes[len(f.modes)-1] {
		t.Fatal("default OFF must tell the shell OFF")
	}
	if LanServerOn() {
		t.Fatal("LanServerOn must be false by default")
	}
}

func TestSetKeepAwakeBridge_NilClearsAndKotlinNullIsNotATypedNil(t *testing.T) {
	f := &fakeKeepAwake{state: "protected"}
	SetKeepAwakeBridge(f)
	if got := lanandroid.KeepAwakeDiagnosticsLine(); got != "fake" {
		t.Fatalf("not registered: %q", got)
	}
	SetKeepAwakeBridge(nil)
	if got := lanandroid.KeepAwakeDiagnosticsLine(); !strings.Contains(got, "no shell") {
		t.Fatalf("nil must clear, got %q", got)
	}
}

type fakeTSEProvider struct{ p string }

func (f *fakeTSEProvider) ResolveTseVolume() string { return f.p }

func TestTSEShell_DefaultOffThenEventsFlow(t *testing.T) {
	tseshell.Reset()
	t.Cleanup(tseshell.Reset)
	SetTseShellBridge(&fakeTSEProvider{p: "/storage/AB/Android/data/x/files"})
	TseVolumeChanged()
	if _, ok := tseshell.CardPath(); ok {
		t.Fatal("flag default OFF: no path")
	}
	if got := TseShellDiagnostics(); got != "tseshell enabled=false" {
		t.Fatalf("got %q", got)
	}
	SetTseShellEnabled(true)
	TseVolumeChanged()
	if _, ok := tseshell.CardPath(); !ok {
		t.Fatal("enabled: path recorded")
	}
	TseCardRemoved()
	if _, ok := tseshell.CardPath(); ok {
		t.Fatal("removed")
	}
	SetTseShellBridge(nil)
	TseVolumeChanged()
	if _, ok := tseshell.CardPath(); ok {
		t.Fatal("cleared provider: no card")
	}
}
