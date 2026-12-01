package pages

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// ut-docs#7468 (Tester): _row is client input. Core does not sign row keys,
// so a forged key that is well-formed reaches the plugin VERBATIM, only as
// the top-level "row" (the plugin re-validates and re-authorises, which the
// docs require); a forged key that breaks the grammar never reaches it.
func TestPluginView_ForgedRowKey_7468(t *testing.T) {
	h := newViewHarness(t)
	h.answerWith(rowActionDocument)

	// "r2" was never offered: the Back row has a null key (no button).
	const forged = "r2"
	rec := h.do(http.MethodPost, "/plugin/views", url.Values{"_action": {"decommission"}, "_row": {forged}}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST = %d", rec.Code)
	}
	h.mu.Lock()
	pay := h.lastPay
	h.mu.Unlock()
	if pay["row"] != forged {
		t.Fatalf("payload row = %v, want the posted key %q passed through for the plugin to authorise", pay["row"], forged)
	}
	if form, _ := pay["form"].(map[string]any); form["_row"] != nil || form["row"] != nil {
		t.Fatalf("a row key leaked into form: %v", form)
	}

	for name, bad := range map[string]string{
		"65 bytes":       strings.Repeat("k", 65),
		"markup":         `"><script>alert(1)</script>`,
		"path":           "a/b",
		"space":          "r 1",
		"empty":          "",
		"unicode letter": "r\u00e9",
	} {
		h.mu.Lock()
		h.lastPay = nil
		h.mu.Unlock()
		rec := h.do(http.MethodPost, "/plugin/views", url.Values{"_action": {"decommission"}, "_row": {bad}}, true)
		h.mu.Lock()
		asked := h.lastPay != nil
		h.mu.Unlock()
		if asked {
			t.Errorf("%s: the plugin was asked with a malformed _row", name)
		}
		if strings.Contains(rec.Body.String(), "<script>alert(1)</script>") {
			t.Errorf("%s: the forged key was echoed unescaped:\n%s", name, rec.Body.String())
		}
	}
}

// A row action is refused in the sell-screen overlay seam (the one seam
// where a table itself is allowed): the overlay answer is the unavailable
// notice, never a drawn row button.
func TestPluginView_RowActionRefusedInOverlaySeam_7468(t *testing.T) {
	h := newViewHarness(t)
	overlay := map[string]string{"HX-Request": "true", "HX-Target": pluginOverlayTargetID}

	// Control: the same table WITHOUT a row action draws in the overlay.
	h.answerWith(`{"document":{"version":1,"components":[{"type":"table","columns":[{"label":{"literal":"Register"},"kind":"text"}],"rows":[["Front"]]}]}}`)
	rec := h.doAs(http.MethodGet, "/plugin/views/next", nil, nil, overlay)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Front") {
		t.Fatalf("control: a plain table in the overlay = %d:\n%s", rec.Code, rec.Body.String())
	}

	// The same table with a row action (and nothing else).
	h.answerWith(`{"document":{"version":1,"components":[{"type":"table","columns":[{"label":{"literal":"Register"},"kind":"text"}],"rows":[["Front"]],
	 "row_action":{"action":"decommission","label":{"literal":"Decommission"},"style":"secondary"},"row_keys":["r1"]}]}}`)
	rec = h.doAs(http.MethodGet, "/plugin/views/next", nil, nil, overlay)
	body := rec.Body.String()
	if strings.Contains(body, `name="_row"`) || strings.Contains(body, "Decommission") || strings.Contains(body, "Front") {
		t.Fatalf("a row action was drawn in the overlay seam:\n%s", body)
	}
	if !strings.Contains(body, "be shown right now") {
		t.Fatalf("overlay refusal does not say the view is unavailable:\n%s", body)
	}
}
