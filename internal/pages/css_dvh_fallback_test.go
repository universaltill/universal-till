package pages

import (
	"regexp"
	"testing"
)

// The Stripe S710's WebView (Chromium 95) has no dvh unit. A height declared
// only in dvh is dropped, so body.sale-screen grew past the screen while
// overflow:hidden stopped the page scrolling and the pay button could not be
// reached (owner, 2026-12-09). The page-height rules must carry a vh line first.
func TestSaleScreenHeightHasVhFallback(t *testing.T) {
	b := []byte(readFileForTest(t, repoRootForTest(t)+"/web/public/app.css"))
	for _, re := range []string{
		`body\.sale-screen \{ height: 100vh; height: 100dvh;`,
		`body \{[^}]*min-height: 100vh; min-height: 100dvh;`,
	} {
		if !regexp.MustCompile(re).Match(b) {
			t.Errorf("app.css lacks a vh fallback before dvh: %s", re)
		}
	}
}
