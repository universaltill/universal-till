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
// broken mid-word; the amounts below them (td) keep the safety net. The
// rendered layout is pinned by e2e/tests/basket-header-wrap-7790.spec.ts;
// this is the fast static guard.
func TestBasketHeaderCellsNeverBreakMidWord(t *testing.T) {
	b, err := fs.ReadFile(FS, "public/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(string(b), "")
	breakAnywhere := regexp.MustCompile(`overflow-wrap\s*:\s*anywhere|word-break\s*:\s*break-(all|word)|line-break\s*:\s*anywhere`)
	thSel := regexp.MustCompile(`\.basket\b[^,{]*\bth\b`)
	var guard string
	for _, m := range regexp.MustCompile(`(?s)([^{}]+)\{([^{}]*)\}`).FindAllStringSubmatch(css, -1) {
		sel, body := strings.TrimSpace(m[1]), m[2]
		if !thSel.MatchString(sel) {
			continue
		}
		if breakAnywhere.MatchString(body) {
			t.Errorf("rule %q breaks header words mid-word (lone letter on 2nd line)", sel)
		}
		if strings.Contains(sel, "th:nth-child(3)") && strings.Contains(sel, "th:nth-child(4)") && strings.Contains(body, "nowrap") {
			guard = body
		}
	}
	// The fallback for a translation that still doesn't fit: clipped inside
	// its own cell, never wrapped and never painted over the next header.
	for _, want := range []string{"overflow-wrap: normal", "white-space: nowrap", "overflow: hidden", "text-overflow: ellipsis"} {
		if !strings.Contains(guard, want) {
			t.Errorf("price/total header rule lacks %q (got %q)", want, guard)
		}
	}
}
