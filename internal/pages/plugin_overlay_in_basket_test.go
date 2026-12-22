package pages

import (
	"net/http"
	"strings"
	"testing"
)

// An overlay suggestion whose (plugin, ref) is already a basket line is
// drawn as "In basket", with no pick button, so a second tap cannot add it
// twice (the open overlay draws itself again after every basket swap:
// layouts/base.html); removing the line makes the button come back.
func TestOverlayBasket_RefInBasketDrawsInBasket(t *testing.T) {
	h := newOverlayBasketHarness(t, true)
	rec := h.doAs(http.MethodGet, "/plugin/views/next", nil, nil, overlayHdr)
	forms := pickForms(t, rec.Body.String())
	if len(forms) != 2 || strings.Contains(rec.Body.String(), "plugin-overlay-in-basket") {
		t.Fatalf("fresh basket: want 2 buttons and no in-basket mark:\n%s", rec.Body.String())
	}
	pick := h.doAs(http.MethodPost, pluginViewPickRoute, forms[0], nil, map[string]string{"HX-Request": "true"})
	if pick.Code != http.StatusOK {
		t.Fatalf("pick = %d", pick.Code)
	}
	// a replayed pick (double tap, the old button) adds nothing
	h.doAs(http.MethodPost, pluginViewPickRoute, forms[0], nil, map[string]string{"HX-Request": "true"})
	if n := len(h.d.Engine.Basket().Lines); n != 1 {
		t.Fatalf("basket lines after a double tap = %d, want 1", n)
	}
	rec = h.doAs(http.MethodGet, "/plugin/views/next", nil, nil, overlayHdr)
	body := rec.Body.String()
	if got := pickForms(t, body); len(got) != 1 || got[0].Get("ref") != "appt:1:1" {
		t.Fatalf("after the pick: want only appt:1:1 as a button, got %v:\n%s", got, body)
	}
	if strings.Count(body, "plugin-overlay-in-basket") != 1 || !strings.Contains(body, "In basket") {
		t.Fatalf("want one in-basket mark:\n%s", body)
	}
	h.d.Engine.RemoveLine(h.d.Engine.Basket().Lines[0].LineKey)
	rec = h.doAs(http.MethodGet, "/plugin/views/next", nil, nil, overlayHdr)
	if len(pickForms(t, rec.Body.String())) != 2 {
		t.Fatalf("after removal both buttons come back:\n%s", rec.Body.String())
	}
}
