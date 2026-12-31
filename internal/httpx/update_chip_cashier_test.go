package httpx

import (
	"fmt"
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
		return beforeUpdateBox(w.Body.String())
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

// ut-docs#8493: a downloaded update says when it installs. A manager gets
// Install now (the same button, so the confirm and progress flow is shared)
// and Skip this window; a cashier only reads the sentence.
func TestBaseLayoutStagedUpdateChip(t *testing.T) {
	origAvail, origBridge := UpdateAvailable, UpdateInstallBridge
	UpdateAvailable = func() bool { return true }
	UpdateInstallBridge = func() bool { return false }
	t.Cleanup(func() { UpdateAvailable, UpdateInstallBridge = origAvail, origBridge })
	InitRailVisibility(func(r *http.Request, predicate string) bool {
		return r.Header.Get("X-Test-Role") == "manager"
	})
	t.Cleanup(func() { InitRailVisibility(nil) })
	InitI18n(realI18n(t), "en")
	tomorrow := false
	render := func(role, at string) string {
		req := httptest.NewRequest(http.MethodGet, "/pin", nil)
		req.Header.Set("X-Test-Role", role)
		funcs := withHelpHref(FuncsFor("en"), req)
		funcs["canselfupdate"] = func() bool { return true }
		funcs["updatedownloadlink"] = func() bool { return false }
		funcs["latestversion"] = func() string { return "9.9.9" }
		funcs["updatestagedversion"] = func() string { return "9.9.9" }
		funcs["updateinstallsat"] = func() string { return at }
		funcs["updateinstalltomorrow"] = func() bool { return tomorrow }
		files := append([]string{renderFiles[0], "ui/pages/pin.html"}, renderFiles[1:]...)
		tpl, err := ClonedTemplate(fmt.Sprintf("staged-chip:%s%s%v", role, at, tomorrow), "base.html", funcs, files...)
		if err != nil {
			t.Fatalf("ClonedTemplate: %v", err)
		}
		w := httptest.NewRecorder()
		if err := tpl.ExecuteTemplate(w, "base", map[string]any{"title": "Change PIN", "theme": "", "menuItems": nil, "errKey": ""}); err != nil {
			t.Fatalf("execute base: %v", err)
		}
		return beforeUpdateBox(w.Body.String())
	}
	m := render("manager", "03:12")
	for _, want := range []string{`data-testid="sb-update-staged"`, "Update v9.9.9 ready, installs at 03:12", `id="sb-update-btn"`, "Install now", `hx-post="/api/update/skip-window"`, "Skip this window"} {
		if !strings.Contains(m, want) {
			t.Errorf("manager: missing %q", want)
		}
	}
	if strings.Contains(m, "Update now") {
		t.Error("manager: the plain Update now label must not show next to Install now")
	}
	if now := render("manager", ""); !strings.Contains(now, "Update v9.9.9 ready, installs when no sale is open") {
		t.Error("manager inside the window: want the no-sale wording")
	}
	tomorrow = true
	if tm := render("manager", "03:12"); !strings.Contains(tm, "Update v9.9.9 ready, installs tomorrow at 03:12") {
		t.Error("manager after a skip: want the tomorrow wording")
	}
	if tm := render("cashier", "03:12"); !strings.Contains(tm, "installs tomorrow at 03:12") {
		t.Error("cashier after a skip: want the tomorrow wording")
	}
	tomorrow = false
	c := render("cashier", "03:12")
	if !strings.Contains(c, "Update v9.9.9 ready, installs at 03:12") {
		t.Error("cashier: want the sentence")
	}
	for _, bad := range []string{`id="sb-update-btn"`, "skip-window", "sb-update-ask"} {
		if strings.Contains(c, bad) {
			t.Errorf("cashier must not get %q", bad)
		}
	}
}

// beforeUpdateBox leaves out the update popup: its texts are on every page.
func beforeUpdateBox(body string) string {
	page, _, _ := strings.Cut(body, `<dialog id="update-progress"`)
	return page
}
