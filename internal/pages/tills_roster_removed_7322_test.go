package pages

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

// ut-docs#7322: GET /ui/tills/roster and web/public/tills-live.js had no
// caller left once tills-tree.js began polling the whole tree through
// GET /ui/tills/section/{id} (ut-docs#7304). They stay gone.

func TestTillsRosterRoute_IsNoLongerRegistered(t *testing.T) {
	for _, p := range registeredRoutePatterns(t) {
		if strings.Contains(p, "/ui/tills/roster") {
			t.Errorf("route %q is registered; the roster is served by GET /ui/tills/section/others only", p)
		}
	}
	mux, _ := tillsTabsMux(t, nil, nil)
	if rec := tabsGet(mux, "/ui/tills/roster"); rec.Code != http.StatusNotFound {
		t.Errorf("GET /ui/tills/roster = %d, want 404", rec.Code)
	}
}

func TestTillsLiveJS_IsGone(t *testing.T) {
	chdirRoot(t)
	if _, err := os.Stat("web/public/tills-live.js"); err == nil {
		t.Error("web/public/tills-live.js still exists")
	}
	for _, f := range []string{"web/ui/pages/settings.html", "web/ui/partials/tills_roster.html"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "tills-live.js") {
			t.Errorf("%s still references tills-live.js", f)
		}
		// data-live-cell was only tills-live.js's hook (it merged just those
		// cells); nothing reads it now.
		if strings.Contains(string(b), "data-live-cell") {
			t.Errorf("%s still marks data-live-cell, a hook only tills-live.js read", f)
		}
	}
}
