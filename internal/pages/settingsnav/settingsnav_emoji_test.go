package settingsnav

import (
	"testing"

	"github.com/universaltill/universal-till/internal/uislot"
)

// containsEmoji reports the first emoji-class rune in s (ut-docs#7646).
// Go's unicode package has no Extended_Pictographic table, so these explicit
// ranges are the spec. Arrows (U+2190-U+21FF) are deliberately NOT included.
func containsEmoji(s string) (rune, bool) {
	for _, r := range s {
		switch {
		case r >= 0x1F000 && r <= 0x1FAFF: // pictographs, emoticons, transport, flags
		case r >= 0x2600 && r <= 0x27BF: // misc symbols + dingbats
		case r >= 0x2300 && r <= 0x23FF: // misc technical (pause, keyboard)
		case r >= 0x2B00 && r <= 0x2BFF: // misc symbols and arrows (up arrow, star)
		case r == 0xFE0F: // variation selector-16
		case r == 0x200D: // zero-width joiner
		default:
			continue
		}
		return r, true
	}
	return 0, false
}

func TestContainsEmoji_Controls(t *testing.T) {
	for _, s := range []string{"🧹 Data", "🗄️ x", "🧾", "✅", "️", "⏸", "⬆"} {
		if _, ok := containsEmoji(s); !ok {
			t.Errorf("containsEmoji(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"Back ←", "Ölçü", "گزارش", "Größe", "Plain"} {
		if r, ok := containsEmoji(s); ok {
			t.Errorf("containsEmoji(%q) = true (%U), want false", s, r)
		}
	}
}

func TestNoEmojiInSettingsNavLabels(t *testing.T) {
	initRealI18n(t)
	for _, r := range ResolveClassed("en", nil, nil) {
		if e, ok := containsEmoji(r.Label); ok {
			t.Errorf("row %s label %q has emoji %U", r.Key, r.Label, e)
		}
		if e, ok := containsEmoji(r.Group); ok {
			t.Errorf("row %s group %q has emoji %U", r.Key, r.Group, e)
		}
	}
}

func TestEveryCoreSettingsRowHasKnownIcon(t *testing.T) {
	initRealI18n(t)
	icons := map[string]string{}
	for _, e := range uislot.CoreSettings {
		if e.Icon == "" || !uislot.IsKnownIconName(e.Icon) {
			t.Errorf("CoreSettings %s: icon %q is empty or unknown", e.Key, e.Icon)
		}
		icons[e.Key] = e.Icon
	}
	for _, r := range ResolveClassed("en", nil, nil) {
		if r.Icon != icons[r.Key] {
			t.Errorf("row %s: Icon %q, want %q", r.Key, r.Icon, icons[r.Key])
		}
	}
}

func TestEmptyIconResolvesToPuzzle(t *testing.T) {
	// A row with no icon must still draw one: the resolver falls back.
	if got := rowIcon(""); got != "puzzle" {
		t.Errorf("rowIcon(\"\") = %q, want puzzle", got)
	}
	if got := rowIcon("banknote"); got != "banknote" {
		t.Errorf("rowIcon(banknote) = %q", got)
	}
}
