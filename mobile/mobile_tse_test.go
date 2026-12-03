package mobile

import (
	"testing"

	"github.com/universaltill/universal-till/internal/tseshell"
)

type fakeVolumeBridge struct {
	id, choices, picked string
}

func (f *fakeVolumeBridge) ResolveTseVolumeId() string { return f.id }
func (f *fakeVolumeBridge) TseVolumeChoices() string   { return f.choices }
func (f *fakeVolumeBridge) ChooseTseVolume(id string)  { f.picked = id }

type fakeWanted struct{ got []bool }

func (f *fakeWanted) OnTseWanted(b bool) { f.got = append(f.got, b) }

func TestTSEVolumeBridge_IDChoiceAndNil(t *testing.T) {
	tseshell.Reset()
	t.Cleanup(tseshell.Reset)
	SetTseShellBridge(&fakeTSEProvider{p: "/storage/AB/Android/data/x/files"})
	fb := &fakeVolumeBridge{id: "ABCD-1234", choices: "A-1\nB-2"}
	SetTseVolumeBridge(fb)
	if TseVolumeChoicesNow() != "" || TseChooseVolume("A-1") {
		t.Fatal("OFF: nothing offered, nothing stored")
	}
	SetTseShellEnabled(true)
	TseVolumeChanged()
	if got := tseshell.CardID(); got != "ABCD-1234" {
		t.Fatalf("id %q", got)
	}
	if TseVolumeChoicesNow() != "A-1\nB-2" {
		t.Fatalf("choices %q", TseVolumeChoicesNow())
	}
	if TseChooseVolume("Z-9") || fb.picked != "" {
		t.Fatal("an unoffered id is refused")
	}
	if !TseChooseVolume("B-2") || fb.picked != "B-2" {
		t.Fatal("offered pick stored")
	}
	SetTseVolumeBridge(nil)
	if TseVolumeChoicesNow() != "" {
		t.Fatal("nil clears the bridge")
	}
}

func TestTSEWanted_DefaultOffAndListener(t *testing.T) {
	tseshell.Reset()
	t.Cleanup(tseshell.Reset)
	if TseShellWanted() {
		t.Fatal("default OFF")
	}
	l := &fakeWanted{}
	SetTseWantedListener(l)
	tseshell.SetWanted(true)
	if !TseShellWanted() || len(l.got) != 1 || !l.got[0] {
		t.Fatalf("wanted %v %v", TseShellWanted(), l.got)
	}
	SetTseWantedListener(nil)
	tseshell.SetWanted(false)
	if len(l.got) != 1 {
		t.Fatal("cleared listener must not be called")
	}
}
