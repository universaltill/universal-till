package lanandroid

import (
	"errors"
	"testing"

	"github.com/universaltill/universal-till/internal/paths"
)

type fakeKA struct {
	modes   []bool
	state   string
	opened  int
	openErr error
	panics  bool
	line    string
}

func (f *fakeKA) SetLanMode(on bool) {
	if f.panics {
		panic("boom")
	}
	f.modes = append(f.modes, on)
}
func (f *fakeKA) SleepProtection() string {
	if f.panics {
		panic("boom")
	}
	return f.state
}
func (f *fakeKA) OpenBatterySettings() error { f.opened++; return f.openErr }
func (f *fakeKA) DiagnosticsLine() string    { return f.line }

// withLAN makes EffectiveNow answer on/off for the test.
func withLAN(t *testing.T, on bool) {
	t.Helper()
	dir := t.TempDir()
	if err := SetMarker(dir, on); err != nil {
		t.Fatal(err)
	}
	paths.Init(dir)
	SetEnabled(true)
	v := "off"
	if on {
		v = "on"
	}
	SetDBValue(func() string { return v })
	t.Cleanup(func() { paths.Init(""); SetEnabled(false); SetDBValue(nil); SetKeepAwake(nil) })
}

func TestSyncLanMode_PushesTheGoAnswer(t *testing.T) {
	f := &fakeKA{}
	SetKeepAwake(f)
	withLAN(t, true)
	SyncLanMode()
	withLAN(t, false)
	SetKeepAwake(f)
	SyncLanMode()
	if len(f.modes) != 2 || !f.modes[0] || f.modes[1] {
		t.Fatalf("pushed %v, want [true false]", f.modes)
	}
}

func TestSyncLanMode_NoBridgeOrPanicingBridgeIsHarmless(t *testing.T) {
	withLAN(t, true)
	SyncLanMode() // no bridge: must not panic
	SetKeepAwake(&fakeKA{panics: true})
	SyncLanMode() // a throwing shell must not break start
}

func TestKeepAwakeState_Honest(t *testing.T) {
	cases := []struct {
		name  string
		lan   bool
		raw   string
		bound bool
		want  Protection
		n     int
	}{
		{"off hides the card", false, "protected", true, ProtectionNotApplicable, 0},
		{"protected", true, "protected", true, ProtectionProtected, 0},
		{"partial with count", true, "partial:2", true, ProtectionPartial, 2},
		{"partial without count", true, "partial", true, ProtectionPartial, 1},
		{"unknown", true, "unknown", true, ProtectionUnknown, 0},
		{"junk is unknown, never protected", true, "PROTECTED!", true, ProtectionUnknown, 0},
		{"empty is unknown", true, "", true, ProtectionUnknown, 0},
		{"bad count is unknown", true, "partial:x", true, ProtectionUnknown, 0},
		{"no bridge is unknown", true, "", false, ProtectionUnknown, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			withLAN(t, c.lan)
			if c.bound {
				SetKeepAwake(&fakeKA{state: c.raw})
			}
			got := KeepAwakeState()
			if got.Status != c.want || got.NeedsAction != c.n {
				t.Fatalf("got %+v, want %v/%d", got, c.want, c.n)
			}
		})
	}
}

func TestKeepAwakeState_PanicIsUnknown(t *testing.T) {
	withLAN(t, true)
	SetKeepAwake(&fakeKA{panics: true})
	if got := KeepAwakeState(); got.Status != ProtectionUnknown {
		t.Fatalf("got %+v", got)
	}
}

func TestOpenBatterySettings(t *testing.T) {
	if err := OpenBatterySettings(); err == nil {
		t.Fatal("no bridge must be an error, not a silent success")
	}
	f := &fakeKA{openErr: errors.New("no activity")}
	SetKeepAwake(f)
	t.Cleanup(func() { SetKeepAwake(nil) })
	if err := OpenBatterySettings(); err == nil || f.opened != 1 {
		t.Fatalf("err=%v opened=%d", err, f.opened)
	}
}

func TestKeepAwakeDiagnosticsLine(t *testing.T) {
	if got := KeepAwakeDiagnosticsLine(); got != "keepawake: no shell" {
		t.Fatalf("got %q", got)
	}
	SetKeepAwake(&fakeKA{line: "keepawake lan=true wake=true"})
	t.Cleanup(func() { SetKeepAwake(nil) })
	if got := KeepAwakeDiagnosticsLine(); got != "keepawake lan=true wake=true" {
		t.Fatalf("got %q", got)
	}
}

// SetKeepAwake registers (or, with nil, clears) a shell for the tests.
func SetKeepAwake(k KeepAwake) {
	if k == nil {
		Shell.Store(nil)
		return
	}
	Shell.Store(&k)
}
