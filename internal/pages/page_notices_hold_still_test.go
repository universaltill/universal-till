package pages

import (
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/noticeread"
)

// A notice above the page must not appear or go by a timer: the page would move
// under a finger. Every box between the page's start and <main> that asks the
// server on a timer must be in the short list of urgent ones. The behaviour
// itself is in e2e/tests/page-notices-hold-still.spec.ts.
func TestNoticesAboveThePageHaveNoTimer(t *testing.T) {
	chdirRoot(t)
	base := readBaseHTML(t)
	_, page, ok := strings.Cut(base, `<div id="ut-page"`)
	above, _, ok2 := strings.Cut(page, "\n    <main")
	if !ok || !ok2 {
		t.Fatal("no page region in base.html")
	}
	urgent := map[string]bool{"notifications-strip": true, "notices-strip": true, "replaced-banner-mount": true, "payment-attention-line-mount": true}
	// These cannot move the page: one draws nothing, one floats over the page
	// (position: fixed, app.css).
	still := map[string]bool{"theme-sync-poll": true, "fiscal-closing-wait": true}
	// Pages the server never shows a notice on (its handler asks onSaleScreen,
	// onNameShopPage, onPagePath): it must not be carried there either.
	notOn := map[string]string{
		"shop-name-notice-mount":     "/ " + nameShopPath,
		"notice-read-banner-mount":   "/ " + nameShopPath + " " + noticeread.PathPage,
		"shop-details-notice-mount":  "/ " + nameShopPath + " /settings",
		"move-approval-notice-mount": "/",
	}
	if !strings.Contains(above, `<div id="night-update-mount" data-page-notice="calm" data-not-on="/ `+nameShopPath+` /settings">`) {
		t.Error("the night update notice must name the pages it is not meant for")
	}
	seen := 0
	for _, tag := range regexp.MustCompile(`<div id="[^"]+"[^>]*hx-get="[^>]*>`).FindAllString(above, -1) {
		id := strings.SplitN(tag, `"`, 3)[1]
		timer := strings.Contains(tag, "every ")
		switch {
		case still[id] || id == "delivery-strip": // delivery: a deadline runs; its fragment asks by itself
			continue
		case urgent[id]:
			if !timer || !strings.Contains(tag, `data-page-notice="urgent"`) {
				t.Errorf("urgent notice must keep its timer and its mark: %s", tag)
			}
		default:
			if timer || !strings.Contains(tag, `data-page-notice="calm"`) {
				t.Errorf("a notice may not come or go by a timer: %s", tag)
			}
		}
		if want := notOn[id]; (want != "") != strings.Contains(tag, "data-not-on=") || (want != "" && !strings.Contains(tag, `data-not-on="`+want+`"`)) {
			t.Errorf("want data-not-on=%q: %s", want, tag)
		}
		if !strings.Contains(tag, "ut:page-shown") {
			t.Errorf("a notice must be asked again as a page opens: %s", tag)
		}
		seen++
	}
	if seen != 11 {
		t.Errorf("checked %d notices, want 11", seen)
	}
}
