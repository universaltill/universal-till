package pages

import (
	"encoding/json"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/uislot"
)

// settingsPathRE finds "Settings > A > B" (also → and ›) in a message.
var settingsPathRE = regexp.MustCompile(`Settings((?:\s*(?:>|→|›)\s*[^>→›.()\n"]+)+)`)
var settingsPathSepRE = regexp.MustCompile(`\s*(?:>|→|›)\s*`)

// settingsSidebar is what the Settings sidebar really shows, in English:
// every category title, and every section title with its category.
type settingsSidebar struct {
	cats     map[string]bool
	sections map[string]string // section title -> category title
}

func loadSettingsSidebar(t *testing.T, en map[string]string) settingsSidebar {
	t.Helper()
	sb := settingsSidebar{cats: map[string]bool{}, sections: map[string]string{}}
	for _, c := range uislot.SettingsCategories {
		l := en[c.LabelKey]
		if l == "" {
			t.Fatalf("settings category %q: label key %q is not in en.json", c.Key, c.LabelKey)
		}
		sb.cats[l] = true
	}
	for _, e := range uislot.CoreSettings {
		l := en[e.LabelKey]
		if l == "" {
			t.Fatalf("settings section %q: label key %q is not in en.json", e.Key, e.LabelKey)
		}
		sb.sections[l] = en[e.Group]
	}
	return sb
}

// labelAt returns the longest label that seg starts with as a whole name:
// "Tills & devices" before "Tills", and "Displays" never matches "Display".
func labelAt(seg string, labels []string) (string, bool) {
	sort.Slice(labels, func(i, j int) bool { return len(labels[i]) > len(labels[j]) })
	for _, l := range labels {
		if !strings.HasPrefix(seg, l) {
			continue
		}
		if r, _ := utf8.DecodeRuneInString(seg[len(l):]); len(seg) == len(l) || !(unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return l, true
		}
	}
	return "", false
}

// problems lists each "Settings > …" path in text whose first step is not a
// sidebar category or section, or whose category is followed by a step that
// is not one of that category's own sections. Steps inside a section (a
// heading or a button in its card) are not checked here.
func (sb settingsSidebar) problems(text string) []string {
	var all []string
	for l := range sb.cats {
		all = append(all, l)
	}
	for l := range sb.sections {
		all = append(all, l)
	}
	var bad []string
	for _, m := range settingsPathRE.FindAllStringSubmatch(text, -1) {
		var steps []string
		for _, s := range settingsPathSepRE.Split(m[1], -1) {
			if s = strings.TrimSpace(s); s != "" {
				steps = append(steps, s)
			}
		}
		if len(steps) == 0 {
			continue
		}
		first, ok := labelAt(steps[0], all)
		if !ok {
			bad = append(bad, "Settings > "+steps[0])
			continue
		}
		if sb.cats[first] && len(steps) > 1 && first == steps[0] {
			var mine []string
			for l, g := range sb.sections {
				if g == first {
					mine = append(mine, l)
				}
			}
			if _, ok := labelAt(steps[1], mine); !ok {
				bad = append(bad, "Settings > "+first+" > "+steps[1])
			}
		}
	}
	return bad
}

func readEnglishLocale(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(repoPath("web/locales/en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var en map[string]string
	if err := json.Unmarshal(raw, &en); err != nil {
		t.Fatal(err)
	}
	return en
}

// A message that sends the owner to "Settings > X" must name a place the
// Settings sidebar really has (tablet, 2026-12-21: "See your plan under
// Settings > Subscription" named a card that was merged into Tills &
// devices > Shop and sync by ut-docs#7173).
func TestMessages_SettingsMenuPathsNameRealSidebarEntries(t *testing.T) {
	en := readEnglishLocale(t)
	sb := loadSettingsSidebar(t, en)
	keys := make([]string, 0, len(en))
	for k := range en {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var bad []string
	for _, k := range keys {
		for _, p := range sb.problems(en[k]) {
			bad = append(bad, k+": "+p)
		}
	}
	if len(bad) > 0 {
		t.Fatalf("messages name Settings places the sidebar does not have:\n%s", strings.Join(bad, "\n"))
	}
}

// The checker itself: the two paths the tablet bug and its neighbours used are
// reported, the real ones are not.
func TestSettingsSidebarProblems_FindsMadeUpPaths(t *testing.T) {
	sb := loadSettingsSidebar(t, readEnglishLocale(t))
	for _, text := range []string{
		"See your plan under Settings > Subscription.",
		"Open Settings → Tills → Show pairing code.",
		"Use Settings → Displays.",
		"Use Settings → Tills & devices → Receipt printer.",
	} {
		if len(sb.problems(text)) == 0 {
			t.Errorf("%q: made-up path not reported", text)
		}
	}
	for _, text := range []string{
		"Its plan is under Settings → Tills & devices → Shop and sync → Your plan.",
		"Switch the connection in Settings → Receipts & printers → Receipt printer.",
		"Use Settings → Tills & devices on this till instead.",
	} {
		if p := sb.problems(text); len(p) > 0 {
			t.Errorf("%q: real path reported: %v", text, p)
		}
	}
}
