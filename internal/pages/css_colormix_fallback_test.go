package pages

import (
	"regexp"
	"strings"
	"testing"
)

// ut-docs#7093: the Stripe S710 reader ships a Chromium 95 WebView. It does not
// know color-mix() (Chromium 111). A colour declaration that uses color-mix()
// with var() inside is accepted when the stylesheet is parsed and only found
// invalid when the page is drawn, so it still overrides a plain-colour line
// written before it: the phone pay bar came out with no background and white
// text (a button nobody could read). The only fallback that works is to keep
// the plain colour in the rule and put the color-mix() declaration in an
// @supports (color: color-mix(...)) block, which an old WebView skips whole.
//
// Not covered, on purpose: layered gradients (the scroll-shadow overlays are
// cosmetic; an old WebView only loses the shadow) and @keyframes steps (a
// pulse colour).
func TestAppCSS_ColorMixOnlyInsideSupports(t *testing.T) {
	root := repoRootForTest(t)
	css := readFileForTest(t, root+"/web/public/app.css")
	css = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(css, "")

	colourProps := map[string]bool{
		"background": true, "background-color": true, "color": true,
		"border-color": true, "outline-color": true, "border": true,
	}
	supportsGuard := regexp.MustCompile(`^@supports\s*\(\s*[a-z-]+\s*:\s*color-mix\(`)

	var headers []string // open block headers, innermost last
	start := 0
	for i := 0; i < len(css); i++ {
		switch css[i] {
		case '{':
			headers = append(headers, strings.TrimSpace(css[start:i]))
			start = i + 1
		case '}':
			body := css[start:i]
			sel := headers[len(headers)-1]
			headers = headers[:len(headers)-1]
			start = i + 1
			if sel == "to" || sel == "from" || strings.HasSuffix(sel, "%") || strings.HasPrefix(sel, "@") {
				continue // @keyframes step, or an at-rule wrapper
			}
			guarded := false
			for _, h := range headers {
				if supportsGuard.MatchString(h) {
					guarded = true
				}
			}
			for _, decl := range strings.Split(body, ";") {
				prop, val, ok := strings.Cut(decl, ":")
				if !ok {
					continue
				}
				prop, val = strings.ToLower(strings.TrimSpace(strings.TrimLeft(prop, "} \n\t"))), strings.TrimSpace(val)
				if !colourProps[prop] || !strings.Contains(val, "color-mix(") || strings.Contains(val, "gradient(") {
					continue
				}
				if !guarded {
					t.Errorf("rule %q: `%s: %s` is outside an @supports (color: color-mix(...)) block "+
						"(Chromium 95 on the S710 reader keeps it and draws nothing)",
						strings.Join(strings.Fields(sel), " "), prop, strings.Join(strings.Fields(val), " "))
				}
			}
		case ';':
			if len(headers) == 0 || !strings.HasPrefix(headers[len(headers)-1], "@") {
				continue
			}
		}
	}
}
