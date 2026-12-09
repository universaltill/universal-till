package pages

import (
	"regexp"
	"strings"
	"testing"
)

// ut-docs#7093: on the phone sale screen the status row hides unless it holds a
// problem chip. app.css says it with `.statusbar:not(:has(<list>))`; :has() needs
// Chromium 105 and the Stripe S710 reader ships 95, where that whole rule is
// dropped and the row sat on top of the pay bar. app.js therefore sets
// `.sb-quiet` from the SAME list and app.css hides `.statusbar.sb-quiet` too.
// This pins the two lists together and the extra rule.
func TestStatusbarQuiet_JSListMatchesCSSHasList(t *testing.T) {
	root := repoRootForTest(t)
	css := readFileForTest(t, root+"/web/public/app.css")
	js := readFileForTest(t, root+"/web/public/app.js")

	m := regexp.MustCompile(`\.statusbar:not\(:has\((.*?)\)\) \{ display: none; \}`).FindStringSubmatch(css)
	if m == nil {
		t.Fatal("the :has() rule hiding the quiet status row is gone from app.css")
	}
	j := regexp.MustCompile(`var SB_PROBLEMS = '([^']*)';`).FindStringSubmatch(js)
	if j == nil {
		t.Fatal("app.js lost SB_PROBLEMS (the old-WebView twin of the :has() list)")
	}
	if m[1] != j[1] {
		t.Errorf("status-row problem lists differ:\n css: %s\n  js: %s", m[1], j[1])
	}
	if !strings.Contains(css, ".statusbar.sb-quiet { display: none; }") {
		t.Error("app.css lost the `.statusbar.sb-quiet` rule an old WebView relies on")
	}
	if !strings.Contains(js, "classList.toggle('sb-quiet'") {
		t.Error("app.js no longer sets sb-quiet")
	}
}
