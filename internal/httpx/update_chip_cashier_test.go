package httpx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Tester round 3 (2026-12-16): on a till that updates itself a cashier got
// the "Update now" button, whose script polls /api/update/status (manager
// only): four 403s in the console on every page. A cashier now gets the
// non-interactive "ask a manager" pill and no button (so no poll); a manager
// keeps the button.
func TestBaseLayoutSelfUpdateChipIsManagerOnly(t *testing.T) {
	origAvail, origBridge := UpdateAvailable, UpdateInstallBridge
	UpdateAvailable = func() bool { return true }
	UpdateInstallBridge = func() bool { return false }
	t.Cleanup(func() { UpdateAvailable, UpdateInstallBridge = origAvail, origBridge })
	InitRailVisibility(func(r *http.Request, predicate string) bool {
		return r.Header.Get("X-Test-Role") == "manager"
	})
	t.Cleanup(func() { InitRailVisibility(nil) })
	InitI18n(realI18n(t), "en")
	render := func(role string) string {
		req := httptest.NewRequest(http.MethodGet, "/pin", nil)
		req.Header.Set("X-Test-Role", role)
		funcs := withHelpHref(FuncsFor("en"), req)
		funcs["canselfupdate"] = func() bool { return true }
		funcs["updatedownloadlink"] = func() bool { return false }
		funcs["latestversion"] = func() string { return "9.9.9" }
		files := append([]string{renderFiles[0], "ui/pages/pin.html"}, renderFiles[1:]...)
		tpl, err := ClonedTemplate("self-update-chip:"+role, "base.html", funcs, files...)
		if err != nil {
			t.Fatalf("ClonedTemplate: %v", err)
		}
		w := httptest.NewRecorder()
		if err := tpl.ExecuteTemplate(w, "base", map[string]any{"title": "Change PIN", "theme": "", "menuItems": nil, "errKey": ""}); err != nil {
			t.Fatalf("execute base: %v", err)
		}
		return w.Body.String()
	}
	cashier := render("cashier")
	if strings.Contains(cashier, `id="sb-update-btn"`) {
		t.Fatal("cashier must not get the Update now button (its status poll is manager-only)")
	}
	if !strings.Contains(cashier, `data-testid="sb-update-ask"`) || !strings.Contains(cashier, "ask a manager") {
		t.Fatal("cashier: want the ask-a-manager pill")
	}
	manager := render("manager")
	if !strings.Contains(manager, `id="sb-update-btn"`) || strings.Contains(manager, "sb-update-ask") {
		t.Fatal("manager: want the Update now button, not the pill")
	}
}
