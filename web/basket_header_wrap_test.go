package web

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// ut-docs#7790: in the German UI the basket header "GESAMT" is wider than its
// 4rem column, and `overflow-wrap: anywhere` on the header cells broke it
// mid-word, leaving a lone "T" on a second line. Header words must never be
// broken mid-word; the amounts below them (td) keep the safety net.
func TestBasketHeaderCellsNeverBreakMidWord(t *testing.T) {
	b, err := fs.ReadFile(FS, "public/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(string(b), "")
	for _, m := range regexp.MustCompile(`(?s)([^{}]+)\{([^{}]*)\}`).FindAllStringSubmatch(css, -1) {
		sel, body := m[1], m[2]
		if strings.Contains(sel, ".basket th") && strings.Contains(body, "overflow-wrap: anywhere") {
			t.Errorf("rule %q breaks header words mid-word (lone letter on 2nd line)", strings.TrimSpace(sel))
		}
	}
}
