package pages

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// settingsEmoji is the emoji-class rune set of settingsnav's
// containsEmoji (ut-docs#7646); arrows are deliberately excluded.
func settingsEmoji(s string) (rune, bool) {
	for _, r := range s {
		if (r >= 0x1F000 && r <= 0x1FAFF) || (r >= 0x2600 && r <= 0x27BF) ||
			(r >= 0x2300 && r <= 0x23FF) || (r >= 0x2B00 && r <= 0x2BFF) ||
			r == 0xFE0F || r == 0x200D {
			return r, true
		}
	}
	return 0, false
}

var (
	settingsHeadingRE  = regexp.MustCompile(`(?s)<h([23])\b[^>]*>(.*?)</h[23]>`)
	settingsCommentRE  = regexp.MustCompile(`(?s)\{\{/\*.*?\*/\}\}|<!--.*?-->`)
	settingsTemplateRE = regexp.MustCompile(`template "([A-Za-z0-9_.-]+\.html)"`)
)

// No settings card heading (h2/h3) carries an emoji: the tree row has the
// drawn icon, the heading has nothing (ut-docs#7646).
func TestSettingsTemplatesHaveNoEmojiHeadings(t *testing.T) {
	ui := filepath.Join("web", "ui")
	files := map[string]bool{}
	var queue []string
	add := func(p string) {
		if !files[p] {
			files[p] = true
			queue = append(queue, p)
		}
	}
	m, _ := filepath.Glob(filepath.Join(ui, "pages", "settings*.html"))
	for _, p := range m {
		add(p)
	}
	for _, g := range []string{"tills_section_*.html", "tills_tab_*.html"} {
		m, _ := filepath.Glob(filepath.Join(ui, "partials", g))
		for _, p := range m {
			add(p)
		}
	}
	if len(files) == 0 {
		t.Fatal("no settings templates found")
	}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		// Comments may mention headings; blank them, keeping line numbers.
		src := settingsCommentRE.ReplaceAllStringFunc(string(b), func(c string) string {
			return strings.Repeat("\n", strings.Count(c, "\n"))
		})
		for _, h := range settingsHeadingRE.FindAllStringSubmatchIndex(src, -1) {
			text := src[h[4]:h[5]]
			if r, ok := settingsEmoji(text); ok {
				line := 1 + strings.Count(src[:h[0]], "\n")
				t.Errorf("%s:%d: heading has emoji %U: %.60q", p, line, r, text)
			}
		}
		for _, mm := range settingsTemplateRE.FindAllStringSubmatch(src, -1) {
			q := filepath.Join(ui, "partials", mm[1])
			if _, err := os.Stat(q); err == nil {
				add(q)
			}
		}
	}
}

// A plugin's settings row draws its declared icon when it is a known name,
// otherwise the generic puzzle (ut-docs#7646).
func TestPluginSettingsNavRows_Icon_7646(t *testing.T) {
	rows := pluginSettingsNavRows("en", []pluginSlotSection{
		{Key: "a", Label: "A", Icon: "banknote"},
		{Key: "b", Label: "B", Icon: "no-such-icon"},
		{Key: "c", Label: "C", Icon: "legacy/icon.png"},
		{Key: "d", Label: "D"},
	})
	want := []string{"banknote", "puzzle", "puzzle", "puzzle"}
	for i, r := range rows {
		if r.Icon != want[i] {
			t.Errorf("row %s icon = %q, want %q", r.Key, r.Icon, want[i])
		}
	}
}
