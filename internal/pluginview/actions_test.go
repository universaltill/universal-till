package pluginview

import (
	"strings"
	"testing"
)

// Compact action row, menu and confirm step (ut-docs#8451): one primary,
// secondary buttons, icons from core's own set, a More menu whose
// destructive items ask a confirm step; a heading with a colour dot, a
// muted subtitle and a status chip; a list without bullets; a grid panel's
// round close.
func TestDecode_ActionsMenuHeadingChip(t *testing.T) {
	ok := `{"type":"actions","items":[{"action":"go","label":{"literal":"Check in"},"style":"primary","icon":"check"},{"action":"mv","label":{"literal":"Move"},"icon":"clock"}],
	 "menu":{"label":{"literal":"More"},"items":[{"action":"cx","label":{"literal":"Cancel"},"confirm":{"text":{"literal":"Cancel this?"},"ok":{"literal":"Cancel booking"}}},{"action":"nb","label":{"literal":"No-show"}}]}}`
	head := `{"type":"heading","text":{"literal":"Mia"},"subtitle":{"literal":"Skin fade · 30 min"},"tone":3,"chip":{"literal":"Booked"}}`
	list := `{"type":"list","plain":true,"items":[{"literal":"10:00–10:30"}]}`
	d, err := DecodeViewAnswer([]byte(doc(head+","+ok+","+list)), testCtx)
	if err != nil {
		t.Fatalf("valid actions refused: %v", err)
	}
	h := d.Components[0].Heading
	if h.Tone != 3 || h.Subtitle == nil || h.Chip == nil {
		t.Fatalf("heading %+v", h)
	}
	a := d.Components[1].Actions
	if len(a.Items) != 2 || a.Menu == nil || a.Menu.Items[0].Confirm == nil {
		t.Fatalf("actions %+v", a)
	}
	if !d.Components[2].List.Plain {
		t.Fatal("plain list lost")
	}
	bad := map[string]string{
		"two primaries":  strings.Replace(ok, `"icon":"clock"`, `"icon":"clock","style":"primary"`, 1),
		"danger in row":  strings.Replace(ok, `"icon":"clock"`, `"icon":"clock","style":"danger"`, 1),
		"unknown icon":   strings.Replace(ok, `"icon":"clock"`, `"icon":"rocket"`, 1),
		"bad action":     strings.Replace(ok, `"action":"go"`, `"action":"Go!"`, 1),
		"empty row":      `{"type":"actions","items":[]}`,
		"confirm no ok":  strings.Replace(ok, `,"ok":{"literal":"Cancel booking"}`, ``, 1),
		"tone out":       strings.Replace(head, `"tone":3`, `"tone":9`, 1),
		"too many items": `{"type":"actions","items":[` + strings.Repeat(`{"action":"a","label":{"literal":"A"}},`, MaxActionItems) + `{"action":"a","label":{"literal":"A"}}]}`,
	}
	for name, raw := range bad {
		if _, err := DecodeViewAnswer([]byte(doc(raw)), testCtx); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// a row of only More (nothing but destructive steps left, e.g. a done
	// visit's Erase the name): no loose destructive button is forced out
	menuOnly := `{"type":"actions","items":[],"menu":{"label":{"literal":"More"},"items":[{"action":"er","label":{"literal":"Erase the name"}}]}}`
	if _, err := DecodeViewAnswer([]byte(doc(menuOnly)), testCtx); err != nil {
		t.Errorf("a menu-only row refused: %v", err)
	}
}

func TestDecode_TimeGridCloseAction(t *testing.T) {
	g := `{"type":"time_grid","label":{"literal":"C"},"minutes":600,"step_min":15,"columns":[{"label":{"literal":"A"}}],"side_panel":true,"close_action":{"action":"shut","label":{"literal":"Close"}}}`
	d, err := DecodeViewAnswer([]byte(doc(g+`,{"type":"text","text":{"literal":"x"}}`)), testCtx)
	if err != nil {
		t.Fatalf("close_action refused: %v", err)
	}
	v := prepareTimeGrid(d.Components[0].TimeGrid, func(x Text) string { return *x.Literal }, true)
	if v.CloseAction == nil || v.CloseAction.Action != "shut" {
		t.Fatalf("close %+v", v.CloseAction)
	}
	if _, err := DecodeViewAnswer([]byte(doc(strings.Replace(g, `"action":"shut"`, `"action":"Shut!"`, 1))), testCtx); err == nil {
		t.Fatal("bad close action accepted")
	}
}

// A plain list may give each row an icon from core's set (detail rows such
// as a clock beside the time, a person beside the name): one per item, only
// on a plain list, and drawn by core.
func TestDecode_PlainListIcons(t *testing.T) {
	ok := `{"type":"list","plain":true,"items":[{"literal":"Wed 16 Dec, 10:00–10:30"},{"literal":"Sam"},{"literal":"Haircut · 30 min"},{"literal":"£19.00"}],"icons":["clock","user","tag","banknote"]}`
	d, err := DecodeViewAnswer([]byte(doc(ok)), testCtx)
	if err != nil {
		t.Fatalf("icon rows refused: %v", err)
	}
	v := d.Prepare("en")
	if got := strings.Join(v.Components[0].Icons, ","); got != "clock,user,tag,banknote" {
		t.Fatalf("prepared icons %q", got)
	}
	bad := map[string]string{
		"too few icons":   strings.Replace(ok, `,"banknote"]`, `]`, 1),
		"unknown icon":    strings.Replace(ok, `"banknote"`, `"rocket"`, 1),
		"icons not plain": strings.Replace(ok, `"plain":true,`, ``, 1),
	}
	for name, raw := range bad {
		if _, err := DecodeViewAnswer([]byte(doc(raw)), testCtx); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
