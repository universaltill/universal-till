package pages

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/universaltill/universal-till/internal/plugins"
)

// A plugin page's action may answer a redirect to its own overlay_only page
// (ut-docs#7487): that page has no direct route, so core goes to the sell
// screen and opens that overlay there (?plugin_overlay=<route>, opened by
// layouts/base.html once the sell screen's plugin buttons are drawn). A
// redirect to an ordinary page of the plugin is unchanged.
func TestPluginView_RedirectToOverlayOnlyOpensTheSellScreen(t *testing.T) {
	h := newViewHarness(t)
	if _, err := h.d.Db.Exec(`UPDATE plugin_entries SET config_json = '{"view":"views.next","overlay_only":true}' WHERE route = '/plugin/views/next'`); err != nil {
		t.Fatal(err)
	}
	answer := func(to string) {
		h.mu.Lock()
		h.answer = func(plugins.Event) (json.RawMessage, error) {
			return json.RawMessage(`{"redirect":"` + to + `"}`), nil
		}
		h.mu.Unlock()
	}
	answer("/plugin/views/next")
	rec := h.doAs(http.MethodPost, "/plugin/views", url.Values{"_action": {"go"}}, nil, map[string]string{"HX-Request": "true"})
	if got, want := rec.Header().Get("HX-Redirect"), "/?plugin_overlay="+url.QueryEscape("/plugin/views/next"); got != want {
		t.Fatalf("HX-Redirect = %q, want %q (status %d)", got, want, rec.Code)
	}
	// without JavaScript: a 303 to the same place
	rec = h.doAs(http.MethodPost, "/plugin/views", url.Values{"_action": {"go"}}, nil, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/?plugin_overlay="+url.QueryEscape("/plugin/views/next") {
		t.Fatalf("no-JS = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// an ordinary page route stays a plain redirect
	answer("/plugin/views")
	rec = h.doAs(http.MethodPost, "/plugin/views", url.Values{"_action": {"go"}}, nil, map[string]string{"HX-Request": "true"})
	if got := rec.Header().Get("HX-Redirect"); got != "/plugin/views" {
		t.Fatalf("plain redirect = %q", got)
	}
}
