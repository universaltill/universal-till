package pages

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// ut-docs#7093 review R7 (tester R2-N1): the disabled "Card reader / Not
// available" tender on the on-reader app must read as unavailable in words,
// not as a faded primary. reader.css restyles it as a neutral button: full
// opacity, --text on --surface, the sub-label in --muted, a dashed --muted
// border. The rule is pinned here, and so is the contrast of the two text
// pairs in the base palette and every shipped theme (WCAG 1.4.3, >= 4.5:1),
// light and dark alike.
func TestReaderCSS_UnavailableCardButtonIsReadable(t *testing.T) {
	root := repoRootForTest(t)
	css := readFileForTest(t, root+"/web/public/reader.css")
	css = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(css, "")
	rule := func(sel string) string {
		m := regexp.MustCompile(regexp.QuoteMeta(sel) + `\s*\{([^}]*)\}`).FindStringSubmatch(css)
		if m == nil {
			t.Fatalf("reader.css has no rule for %q", sel)
		}
		return strings.Join(strings.Fields(m[1]), " ")
	}
	btn := rule("body.on-reader #pay-card-unavailable:disabled")
	for _, want := range []string{"opacity: 1;", "background: var(--surface);", "color: var(--text);", "border: 1px dashed var(--muted);"} {
		if !strings.Contains(btn, want) {
			t.Errorf("#pay-card-unavailable:disabled must declare %q, got %q", want, btn)
		}
	}
	if sub := rule("body.on-reader #pay-card-unavailable:disabled .pay-btn-sub"); !strings.Contains(sub, "color: var(--muted);") {
		t.Errorf("the sub-label must use --muted, got %q", sub)
	}

	base := cssRootTokens(readFileForTest(t, root+"/web/public/app.css"))
	themes, _ := filepath.Glob(root + "/web/public/themes/*.css")
	if len(themes) == 0 {
		t.Fatal("no themes found")
	}
	palettes := map[string]map[string]string{"app.css": base}
	for _, f := range themes {
		p := map[string]string{}
		for k, v := range base {
			p[k] = v
		}
		for k, v := range cssRootTokens(readFileForTest(t, f)) {
			p[k] = v
		}
		palettes[filepath.Base(f)] = p
	}
	for name, p := range palettes {
		for _, fg := range []string{"--text", "--muted"} {
			a, err1 := parseCSSColour(p[fg])
			b, err2 := parseCSSColour(p["--surface"])
			if err1 != nil || err2 != nil {
				t.Errorf("%s: %s %q or --surface %q is not a plain colour", name, fg, p[fg], p["--surface"])
				continue
			}
			c := wcagContrast(a, b)
			if c < 4.5 {
				t.Errorf("%s: %s on --surface = %.2f:1, want >= 4.5:1", name, fg, c)
			}
		}
	}
}
