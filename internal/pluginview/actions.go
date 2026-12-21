package pluginview

import "fmt"

// Compact actions (ut-docs#8451): a row of at most MaxActionItems buttons
// (none when it is only a More menu),
// at most one of them primary, with an optional "More" menu. Destructive
// steps live in the menu; a menu item with a confirm step asks first (core's
// own confirm dialog), and only that step is drawn red. Icons come from
// core's own set, never from the plugin.
const (
	MaxActionItems = 4
	MaxMenuItems   = 8
)

// actionIcons is the subset of core's icon set a plugin may name (action
// buttons, menu items and plain list rows).
var actionIcons = map[string]bool{
	"check": true, "clock": true, "pencil": true, "x": true, "user": true,
	"receipt": true, "rotate-ccw": true, "eye-off": true, "plus": true,
	"arrow-left": true, "ellipsis": true, "key": true, "users": true,
	"tag": true, "banknote": true, "calendar": true, "scissors": true, "map-pin": true,
}

type Actions struct {
	Type  string       `json:"type"`
	Items []ActionItem `json:"items"`
	Menu  *ActionMenu  `json:"menu,omitempty"`
}

type ActionItem struct {
	Action string `json:"action"`
	Label  Text   `json:"label"`
	Style  string `json:"style,omitempty"` // primary | secondary (default)
	Icon   string `json:"icon,omitempty"`
}

type ActionMenu struct {
	Label Text       `json:"label"`
	Items []MenuItem `json:"items"`
}

type MenuItem struct {
	Action  string       `json:"action"`
	Label   Text         `json:"label"`
	Icon    string       `json:"icon,omitempty"`
	Confirm *ConfirmStep `json:"confirm,omitempty"`
}

// ConfirmStep is the question and the (red) verb of a destructive item.
type ConfirmStep struct {
	Text Text `json:"text"`
	OK   Text `json:"ok"`
}

func (v *validator) actions(where string, a *Actions) {
	// at least one button, or a More menu alone (only menu steps left)
	if (len(a.Items) == 0 && a.Menu == nil) || len(a.Items) > MaxActionItems {
		v.fail("%s has %d items (1..%d, or 0 with a menu)", where, len(a.Items), MaxActionItems)
	}
	primaries := 0
	for i, it := range a.Items {
		w := fmt.Sprintf("%s.items[%d]", where, i)
		v.name(w, "action", it.Action)
		v.text(w+".label", it.Label)
		v.actionIcon(w, it.Icon)
		switch it.Style {
		case "", "secondary":
		case "primary":
			primaries++
		default:
			v.fail("%s style %q must be primary or secondary (destructive steps go in the menu)", w, it.Style)
		}
	}
	if primaries > 1 {
		v.fail("%s has %d primary items (at most 1)", where, primaries)
	}
	if m := a.Menu; m != nil {
		v.text(where+".menu.label", m.Label)
		if len(m.Items) == 0 || len(m.Items) > MaxMenuItems {
			v.fail("%s.menu has %d items (1..%d)", where, len(m.Items), MaxMenuItems)
		}
		for i, it := range m.Items {
			w := fmt.Sprintf("%s.menu.items[%d]", where, i)
			v.name(w, "action", it.Action)
			v.text(w+".label", it.Label)
			v.actionIcon(w, it.Icon)
			if c := it.Confirm; c != nil {
				v.text(w+".confirm.text", c.Text)
				v.text(w+".confirm.ok", c.OK)
			}
		}
	}
}

func (v *validator) actionIcon(where, icon string) {
	if icon != "" && !actionIcons[icon] {
		v.fail("%s icon %q is not one of core's action icons", where, icon)
	}
}

// heading's optional colour dot, muted subtitle and status chip.
func (v *validator) heading(where string, h *Heading) {
	v.text(where+".text", h.Text)
	if h.Subtitle != nil {
		v.text(where+".subtitle", *h.Subtitle)
	}
	if h.Chip != nil {
		v.text(where+".chip", *h.Chip)
	}
	if h.Tone < 0 || h.Tone > 8 {
		v.fail("%s tone %d must be 0..8", where, h.Tone)
	}
}

// ViewActions is the drawn action row.
type ViewActions struct {
	Items []ViewActionItem
	Menu  *ViewActionMenu
}

type ViewActionItem struct {
	Action, Label, Style, Icon string
	Confirm, ConfirmOK         string // menu items only ("" = no confirm step)
}

type ViewActionMenu struct {
	Label string
	Items []ViewActionItem
}

func prepareActions(a *Actions, t func(Text) string) *ViewActions {
	out := &ViewActions{}
	for _, it := range a.Items {
		st := it.Style
		if st == "" {
			st = "secondary"
		}
		out.Items = append(out.Items, ViewActionItem{Action: it.Action, Label: t(it.Label), Style: st, Icon: it.Icon})
	}
	if m := a.Menu; m != nil {
		vm := &ViewActionMenu{Label: t(m.Label)}
		for _, it := range m.Items {
			vi := ViewActionItem{Action: it.Action, Label: t(it.Label), Icon: it.Icon}
			if c := it.Confirm; c != nil {
				vi.Confirm, vi.ConfirmOK = t(c.Text), t(c.OK)
			}
			vm.Items = append(vm.Items, vi)
		}
		out.Menu = vm
	}
	return out
}
