package pages

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#7487: an overlay_only page answers only the sell-screen overlay's
// own requests; anything else is a 404 and the plugin is never asked.

func overlayOnlyHarness(t *testing.T) (*viewHarness, *atomic.Int32) {
	t.Helper()
	h := newViewHarness(t)
	if _, err := h.d.Db.Exec(`UPDATE plugin_entries SET config_json = '{"view":"views.next","overlay_only":true}' WHERE route = '/plugin/views/next'`); err != nil {
		t.Fatal(err)
	}
	var asks atomic.Int32
	h.mu.Lock()
	h.answer = func(plugins.Event) (json.RawMessage, error) {
		asks.Add(1)
		return json.RawMessage(viewDocument), nil
	}
	h.mu.Unlock()
	return h, &asks
}

func TestPluginView_OverlayOnlyRefusesDirectRequests_7487(t *testing.T) {
	h, asks := overlayOnlyHarness(t)
	cases := []struct {
		name   string
		method string
		path   string
		form   url.Values
		hdr    map[string]string
	}{
		{"plain GET", http.MethodGet, "/plugin/views/next", nil, nil},
		{"HEAD", http.MethodHead, "/plugin/views/next", nil, nil},
		{"no-JS POST", http.MethodPost, "/plugin/views/next", url.Values{"_action": {"refresh"}}, nil},
		{"htmx GET aimed at the page", http.MethodGet, "/plugin/views/next", nil, map[string]string{"HX-Request": "true", "HX-Target": "plugin-view"}},
		{"htmx POST without the overlay target", http.MethodPost, "/plugin/views/next", url.Values{"_action": {"refresh"}}, map[string]string{"HX-Request": "true"}},
		{"poll", http.MethodGet, "/plugin/views/next?" + pluginJobParam + "=abc", nil, nil},
	}
	for _, c := range cases {
		rec := h.doAs(c.method, c.path, c.form, nil, c.hdr)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", c.name, rec.Code)
		}
		body := rec.Body.String()
		if strings.Contains(body, "Tea") || strings.Contains(body, "alert(1)") || strings.Contains(body, "plugin-view-title") {
			t.Errorf("%s: plugin content in the refusal:\n%s", c.name, body)
		}
		if c.method != http.MethodHead && !strings.Contains(body, "opens from a button") {
			t.Errorf("%s: refusal does not explain itself:\n%s", c.name, body)
		}
		if c.hdr["HX-Request"] != "true" && c.method != http.MethodHead && !strings.Contains(body, "<h1>Opens from a button</h1>") {
			t.Errorf("%s: the page heading must be the overlay-only one, not the generic error:\n%s", c.name, body)
		}
		if c.hdr["HX-Request"] == "true" && strings.Contains(body, `class="nav"`) {
			t.Errorf("%s: an htmx refusal must be a small partial, never the whole page:\n%s", c.name, body)
		}
	}
	if n := asks.Load(); n != 0 {
		t.Fatalf("the plugin was asked %d times, want 0", n)
	}
}

func TestPluginView_OverlayOnlyServesTheOverlay_7487(t *testing.T) {
	h, asks := overlayOnlyHarness(t)
	overlay := map[string]string{"HX-Request": "true", "HX-Target": pluginOverlayTargetID}

	rec := h.doAs(http.MethodGet, "/plugin/views/next", nil, nil, overlay)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `hx-target="#plugin-overlay-view"`) {
		t.Fatalf("overlay GET = %d:\n%s", rec.Code, rec.Body.String())
	}
	rec = h.doAs(http.MethodPost, "/plugin/views/next", url.Values{"_action": {"refresh"}}, nil, overlay)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `hx-target="#plugin-overlay-view"`) {
		t.Fatalf("overlay action = %d:\n%s", rec.Code, rec.Body.String())
	}
	if asks.Load() != 2 {
		t.Fatalf("asks = %d, want 2", asks.Load())
	}
}

// A normal page of the same plugin is unaffected.
func TestPluginView_OverlayOnlyLeavesSiblingPages_7487(t *testing.T) {
	h, _ := overlayOnlyHarness(t)
	rec := h.doAs(http.MethodGet, "/plugin/views", nil, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("sibling page GET = %d, want 200", rec.Code)
	}
}
