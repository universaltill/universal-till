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
		// The next-steps card sits on the sale screen and is capped so it does
		// not push Pay off screen; without a vh line the cap is lost on the S710.
		`max-block-size: 35vh; max-block-size: 35dvh;`,
	} {
		if !regexp.MustCompile(re).Match(b) {
			t.Errorf("app.css lacks a vh fallback before dvh: %s", re)
		}
	}
}

// The Plugins page's "Import from file" card cannot work on the reader (no file
// picker) and its native "Choose file" text uses the device language, not the
// app's (Persian on an English app, owner 2026-12-09), so the reader hides it.
func TestReaderHidesPluginFileImport(t *testing.T) {
	root := repoRootForTest(t)
	if !regexp.MustCompile(`class="card plugin-file-import"`).MatchString(readFileForTest(t, root+"/web/ui/pages/plugins.html")) {
		t.Error("plugins.html import card lost the plugin-file-import class")
	}
	if !regexp.MustCompile(`body\.on-reader \.plugin-file-import \{ display: none !important; \}`).MatchString(readFileForTest(t, root+"/web/public/reader.css")) {
		t.Error("reader.css does not hide .plugin-file-import")
	}
}
