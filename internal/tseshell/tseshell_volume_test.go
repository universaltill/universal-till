package tseshell

import (
	"reflect"
	"testing"
)

type fakeExtras struct {
	id      string
	choices string
	picked  string
	onPick  func(string)
}

func (f *fakeExtras) ResolveTseVolumeId() string { return f.id }
func (f *fakeExtras) TseVolumeChoices() string   { return f.choices }
func (f *fakeExtras) ChooseTseVolume(id string) {
	f.picked = id
	if f.onPick != nil {
		f.onPick(id)
	}
}

const cardDir = "/storage/ABCD-1234/Android/data/com.universaltill.pos/files"

func TestCardIDFollowsThePresentCard(t *testing.T) {
	reset(t)
	p := &fakeProvider{path: cardDir}
	SetProvider(p)
	SetVolumeExtras(&fakeExtras{id: "ABCD-1234"})
	SetEnabled(true)
	if CardID() != "" {
		t.Fatal("no id before a card is present")
	}
	VolumeChanged()
	if got := CardID(); got != "ABCD-1234" {
		t.Fatalf("id %q", got)
	}
	CardRemoved()
	if CardID() != "" {
		t.Fatal("id must clear on removal")
	}
}

func TestCardIDEmptyWithoutExtrasOrWhileOff(t *testing.T) {
	reset(t)
	SetProvider(&fakeProvider{path: cardDir})
	SetEnabled(true)
	VolumeChanged()
	if _, ok := CardPath(); !ok || CardID() != "" {
		t.Fatal("a provider without extras still works, with no id")
	}
	SetEnabled(false)
	if CardID() != "" {
		t.Fatal("OFF exposes nothing")
	}
}

func TestOwnerPickMustBeOneOfTheOfferedVolumes(t *testing.T) {
	reset(t)
	p := &fakeProvider{}
	ex := &fakeExtras{choices: "AAAA-1111\n BBBB-2222 \n\n"}
	ex.onPick = func(id string) {
		if id == "BBBB-2222" {
			p.set(cardDir)
			ex.id = id
		}
	}
	SetProvider(p)
	SetVolumeExtras(ex)
	if len(Choices()) != 0 {
		t.Fatal("OFF: nothing to choose")
	}
	SetEnabled(true)
	if got := Choices(); !reflect.DeepEqual(got, []string{"AAAA-1111", "BBBB-2222"}) {
		t.Fatalf("choices %v", got)
	}
	if Choose("CCCC-3333") || ex.picked != "" {
		t.Fatal("an id that was not offered must be refused and not stored")
	}
	if !Choose("BBBB-2222") || ex.picked != "BBBB-2222" {
		t.Fatal("offered pick must be stored")
	}
	if path, ok := CardPath(); !ok || path != cardDir || CardID() != "BBBB-2222" {
		t.Fatalf("pick must re-resolve: %q %v %q", path, ok, CardID())
	}
}

func TestChooseWithoutExtras(t *testing.T) {
	reset(t)
	SetEnabled(true)
	if Choose("x") || Choices() != nil {
		t.Fatal("no extras: nothing offered")
	}
}

type panicExtras struct{ fakeExtras }

func (*panicExtras) ResolveTseVolumeId() string { panic("boom") }
func (*panicExtras) TseVolumeChoices() string   { panic("boom") }

func TestExtrasPanicsAreContained(t *testing.T) {
	reset(t)
	SetProvider(&fakeProvider{path: cardDir})
	SetVolumeExtras(&panicExtras{})
	SetEnabled(true)
	VolumeChanged()
	if _, ok := CardPath(); !ok || CardID() != "" || Choices() != nil {
		t.Fatal("a panicking bridge must degrade to no id / no choices")
	}
}

func TestAnnounceBindsAndNotifiesObservers(t *testing.T) {
	reset(t)
	var seen []CardDevice
	OnDevice(func(d CardDevice) { seen = append(seen, d) })
	OnDevice(nil)
	SetProvider(&fakeProvider{path: cardDir})
	SetEnabled(true)
	VolumeChanged()
	d := &fakeDev{}
	Announce(d)
	if len(seen) != 1 || seen[0] != CardDevice(d) {
		t.Fatalf("observer got %v", seen)
	}
	CardRemoved()
	if d.removed != 1 {
		t.Fatal("announced device must be bound for removal")
	}
	Announce(nil)
	CardRemoved()
	if d.removed != 1 || len(seen) != 1 {
		t.Fatal("Announce(nil) unbinds and notifies nobody")
	}
}

func TestWantedDefaultsOffAndPushesChanges(t *testing.T) {
	reset(t)
	if Wanted() {
		t.Fatal("default OFF")
	}
	var got []bool
	OnWantedChange(func(b bool) { got = append(got, b) })
	SetWanted(false)
	SetWanted(true)
	SetWanted(true)
	SetWanted(false)
	if !reflect.DeepEqual(got, []bool{true, false}) {
		t.Fatalf("listener got %v (only changes)", got)
	}
	Reset()
	if Wanted() {
		t.Fatal("Reset clears it")
	}
}
