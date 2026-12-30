package pages

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/updates"
)

// ut-docs#1534. The install machinery from ut-docs#1246 works; the operator
// could not reach it. The owner, on a real tablet running v0.10.3 with v0.10.5
// available, tapped the status chip and landed on the Settings page's
// "Software update" card — which offered only "Check for updates", whose
// Android answer was a bare same-page `#android-update` fragment pointing at a
// manager-PIN form filed under the *Exit to OS* heading much further down.
//
// These tests pin the two properties that failure violated: the status line's
// link must work from ANY page, and the install control must live under the
// heading an operator looking for an update actually opens.

// ut-docs#4312 (replacing ut-docs#1534's link): the check-for-updates answer
// on Android is a BUTTON wired to the one shared install flow
// (web/public/android-update.js, [data-android-update-install]). The #1534 link
// to /settings#android-update pointed at the page the operator was already on,
// so "Download" started nothing. The button carries every translated state the
// shared flow can show on it.
func TestAndroidUpdateCheckResultIsAnInstallButton(t *testing.T) {
	got := updateUnavailableHTML("en", "0.2.51", "android")

	if !strings.Contains(got, `<button type="button"`) || !strings.Contains(got, `data-android-update-install`) {
		t.Errorf("android check result must be the shared install button, got %q", got)
	}
	if strings.Contains(got, "<a ") || strings.Contains(got, "href=") {
		t.Errorf("android check result must not be a link (a same-page link starts nothing — ut-docs#4312), got %q", got)
	}
	for _, attr := range []string{"data-downloading=", "data-progress=", "data-installing=", "data-retry=", "data-again=", "data-failed=", "data-locked=", "data-uptodate=", "data-nobridge="} {
		if !strings.Contains(got, attr) {
			t.Errorf("android install button lacks %s (the shared flow would show an empty label), got %q", attr, got)
		}
	}
	// Unchanged from ut-docs#1246: the markup never calls the bridge itself —
	// the shared flow does, only after the server authorised the caller.
	if strings.Contains(got, "installUpdate") {
		t.Errorf("android status line must not call the install bridge directly (ungated kiosk escape), got %q", got)
	}
}

// ut-docs#4312: the three surfaces share ONE install flow. Each template must
// call it rather than carry its own copy of the POST + bridge sequence (three
// copies is how the chip and the form came to restart each other's download).
func TestAndroidInstallSurfacesUseTheSharedFlow(t *testing.T) {
	for _, f := range []string{"web/ui/pages/settings.html", "web/ui/layouts/base.html"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		src := string(b)
		if !strings.Contains(src, "utAndroidUpdater.install(") {
			t.Errorf("%s does not use the shared utAndroidUpdater.install flow (web/public/android-update.js)", f)
		}
		if strings.Contains(src, "AndroidKiosk.installUpdate") {
			t.Errorf("%s calls the install bridge itself — only web/public/android-update.js may (ut-docs#4312)", f)
		}
		if !strings.Contains(src, "ut:android-update") {
			t.Errorf("%s does not listen for the shell's progress (ut:android-update) — the operator sees no %% and no failure", f)
		}
	}
	js, err := os.ReadFile("web/public/android-update.js")
	if err != nil {
		t.Fatalf("read shared flow: %v", err)
	}
	if !strings.Contains(string(js), "window.utAndroidUpdate = function") {
		t.Error("android-update.js no longer defines window.utAndroidUpdate, the callback MainActivity.reportUpdate calls")
	}
}

// renderSettingsAs renders /settings for the given user with the Android
// install bridge forced on or off, so both platform branches are exercised
// regardless of the GOOS the test suite runs on (same seam convention as
// httpx.CrossDeviceLinkActionable, ut-docs#1057).
func renderSettingsAs(t *testing.T, mux *http.ServeMux, user auth.User, bridge bool) string {
	t.Helper()
	orig := httpx.UpdateInstallBridge
	httpx.UpdateInstallBridge = func() bool { return bridge }
	t.Cleanup(func() { httpx.UpdateInstallBridge = orig })
	// ut-docs#1545: the control is gated on an update actually existing now,
	// so these render tests have to say one does. Without the seam this would
	// depend on whatever the real releases API answered when the suite ran.
	origAvail := httpx.UpdateAvailable
	httpx.UpdateAvailable = func() bool { return true }
	t.Cleanup(func() { httpx.UpdateAvailable = origAvail })

	req := httptest.NewRequest(http.MethodGet, "/settings", nil)
	req = auth.WithUser(req, user)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /settings = %d: %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// The heart of ut-docs#1534: the install control must sit inside the
// "Software update" card, not under "Exit to OS" in the Display card. Asserted
// positionally against the two headings rather than by mere presence — the
// broken build contained the form too, just nowhere an operator would look.
func TestAndroidInstallFormLivesInTheSoftwareUpdateCard(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	body := renderSettingsAs(t, mux, mgrUser, true)

	form := strings.Index(body, `id="android-update-form"`)
	if form < 0 {
		t.Fatal("no android install form rendered on an Android till")
	}
	// Walk back to the card the form is actually inside and assert THAT card
	// is the Software update one. An earlier draft asserted only that the
	// form fell between the "Software update" and "Display" headings, which
	// the Theme card sits between too — it would have passed with the form
	// filed under Theme (review finding 5).
	cardStart := strings.LastIndex(body[:form], `<div class="card"`)
	if cardStart < 0 {
		t.Fatal("android install form is not inside a settings card at all")
	}
	card := body[cardStart:form]
	if !strings.Contains(card, httpx.T("en", "settings.update.title")) {
		t.Errorf("android install form is inside a card that is not Software update — "+
			"an operator opening Software update must find the install control there (ut-docs#1534).\nEnclosing card starts: %.300s",
			card)
	}
	// Exactly one heading between the card's start and the form proves the
	// walk-back did not skip over a nested card boundary.
	if n := strings.Count(card, "<h2"); n != 1 {
		t.Errorf("expected exactly one <h2> between the enclosing card and the form, got %d — the enclosing-card walk is unreliable", n)
	}

	// The anchor the status chip and status line both target must be inside
	// the form itself, not merely somewhere on the page.
	formEnd := strings.Index(body[form:], "</form>")
	if formEnd < 0 {
		t.Fatal("android install form is never closed")
	}
	if !strings.Contains(body[form:form+formEnd], `id="android-update"`) {
		t.Error("the /settings#android-update anchor is not inside the install form, so the chip's link lands beside it at best")
	}
	// The gate is unchanged: installing drops the kiosk pin, which is exactly
	// what exit-to-os guards, so the PIN must still be required.
	if !strings.Contains(body, `name="manager_pin"`) {
		t.Error("install form lost its manager-PIN input — that gate is what stops a cashier walking the till out of kiosk mode")
	}
}

// Off-Android the form must not render at all: those platforms either
// self-update in place or have no bridge to drive an installer.
func TestAndroidInstallFormAbsentWithoutTheBridge(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	if body := renderSettingsAs(t, mux, mgrUser, false); strings.Contains(body, `id="android-update-form"`) {
		t.Error("android install form rendered on a platform with no install bridge")
	}
}

// Historically (ut-docs#1534 review, finding 4) a cashier DID see the form
// and the manager PIN stopped them; since ut-docs#3079 a cashier cannot open
// /settings at all (see the body). Original reasoning: base.html shows the "Update available —
// Download" chip to every role, so hiding the form from a cashier did not
// remove a capability — it just recreated this card's own bug one role down:
// tap the chip, land on a page with nothing on it. The boundary that matters
// is server-side and asserted below.
func TestAndroidInstallFormReachableByCashierButPINGated(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	if err := d.Settings.Set(t.Context(), "security.power_pin", "on"); err != nil {
		t.Fatal(err)
	}

	// Pin the freshness pre-check to "an update is available" (ut-docs#1680):
	// without this override the handler falls through to the real
	// updates.CheckNow, and whenever that live check reports "already
	// current" it short-circuits every PIN-gated case below to 200 before
	// the PIN is ever looked at — the assertions then depend on network
	// timing/availability rather than the PIN gate this test exists to pin.
	orig := androidInstallCheckNow
	androidInstallCheckNow = func(context.Context) updates.Status { return updates.Status{Available: true} }
	t.Cleanup(func() { androidInstallCheckNow = orig })

	// ut-docs#3079 (cashier is sale-only) supersedes #1534's "a cashier sees
	// the form": /settings now refuses a cashier outright, and base.html no
	// longer offers a cashier the Android install chip that would send them
	// there (it falls through to the plain status line — asserted in
	// internal/httpx's TestBaseLayoutAndroidUpdateChipFollowsViewer). The
	// install endpoint's own PIN gate below is unchanged.
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/settings", nil), cashUser)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("cashier GET /settings = %d, want 403 (ut-docs#3079)", rec.Code)
	}

	// The real gate: no PIN, no install authorisation, whatever the session.
	// registerUpdateAPI is mounted on its own mux here — newFullAuthDeps wires
	// the settings/setup handlers, not the updater's.
	api := http.NewServeMux()
	registerUpdateAPI(api, d)

	rec = postForm(api, "/api/update/android-install", url.Values{"manager_pin": {""}}, &cashUser)
	if rec.Code != http.StatusForbidden {
		t.Errorf("blank PIN from a cashier = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	rec = postForm(api, "/api/update/android-install", url.Values{"manager_pin": {"0000"}}, &cashUser)
	if rec.Code == http.StatusOK {
		t.Errorf("a wrong PIN authorised an install: %s", rec.Body.String())
	}
	// A MANAGER session with no PIN is deliberately allowed on an ordinary
	// till as of ut-docs#1537 — the same gate the desktop chip uses, and with
	// nothing pinned there is no kiosk lock for it to release. The case where
	// the PIN is still mandatory (self-order mode) is pinned by
	// TestAndroidInstallRequiresPINInSelfOrderModeEvenForAManagerSession.
	rec = postForm(api, "/api/update/android-install", url.Values{"manager_pin": {""}}, &mgrUser)
	if rec.Code != http.StatusOK {
		t.Errorf("manager session with no PIN on an ordinary till = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

// The first-boot wizard renders the same "an update exists" line, and there
// the absolute /settings link is actively harmful: internal/auth/middleware.go
// bounces that route to /login on a till that has no manager account yet,
// throwing away the wizard's Alpine step state. As a bare fragment the link
// had been an inert no-op there, so making it absolute is what exposed this
// (ut-docs#1534 review, finding 3).
// The wizard on Android offers the install itself: no manager exists yet, so
// the native installer runs straight from the button, without the PIN endpoint.
func TestSetupWizardAndroidOffersInstall(t *testing.T) {
	got := setupUnavailableHTML("en", "0.2.51", "android")
	for _, want := range []string{
		"data-android-setup-update", "<button type=\"button\"", "data-android-setup-install",
		"data-android-setup-msg", "data-android-setup-allow", "data-android-setup-open",
		httpx.T("en", "status.update_now"), html.EscapeString(httpx.T("en", "settings.update.android.allow_body")),
		`data-nobridge="`, `data-retry="`, `data-progress="`, `data-allowdenied="`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("wizard Android update misses %q in %q", want, got)
		}
	}
	page, err := os.ReadFile(filepath.Join("web", "ui", "pages", "setup.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page), "/public/android-update.js") {
		t.Error("the setup page does not load android-update.js, so its button would do nothing")
	}
}

func TestSetupWizardAndroidUpdateLineHasNoLink(t *testing.T) {
	got := setupUnavailableHTML("en", "0.2.51", "android")

	if strings.Contains(got, "<a ") || strings.Contains(got, "/settings") {
		t.Errorf("the wizard must not send a first-boot operator to /settings — it loses their setup progress, got %q", got)
	}
	if !strings.Contains(got, "0.2.51") {
		t.Errorf("the wizard should still say an update exists, got %q", got)
	}

	// Every other platform is unchanged: a website link is as usable at first
	// boot as anywhere else.
	if win := setupUnavailableHTML("en", "0.2.51", "windows"); win != updateUnavailableHTML("en", "0.2.51", "windows") {
		t.Errorf("windows wizard line diverged from the settings line: %q", win)
	}
	if kiosk := setupUnavailableHTML("en", "0.2.51", "linux"); kiosk != updateUnavailableHTML("en", "0.2.51", "linux") {
		t.Errorf("unix kiosk wizard line diverged from the settings line: %q", kiosk)
	}
}

// ut-docs#1545, reported from the pilot tablet: "even if there is no new
// version ... after 10~15 seconds it shows the download window."
//
// Two independent guards, because the template's `updateavailable` comes from
// a cached check that is up to 24h stale by design (updates.Start's daily
// ticker) — so the control can legitimately render on a till that has since
// become current, and the endpoint has to be the one that says no.
func TestAndroidUpdateControlHiddenWhenAlreadyCurrent(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)

	origBridge := httpx.UpdateInstallBridge
	httpx.UpdateInstallBridge = func() bool { return true }
	t.Cleanup(func() { httpx.UpdateInstallBridge = origBridge })
	origAvail := httpx.UpdateAvailable
	httpx.UpdateAvailable = func() bool { return false }
	t.Cleanup(func() { httpx.UpdateAvailable = origAvail })

	req := httptest.NewRequest(http.MethodGet, "/settings", nil)
	req = auth.WithUser(req, mgrUser)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), `id="android-update-form"`) {
		t.Error("the install control renders on a till with no update available — a PIN and a ~140MB download that can only reinstall the running version")
	}
}

func TestAndroidInstallRefusesWhenAlreadyCurrent(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	api := http.NewServeMux()
	registerUpdateAPI(api, d)

	orig := androidInstallCheckNow
	androidInstallCheckNow = func(context.Context) updates.Status { return updates.Status{Available: false} }
	t.Cleanup(func() { androidInstallCheckNow = orig })

	rec := postForm(api, "/api/update/android-install", url.Values{}, &mgrUser)
	if rec.Code != http.StatusOK {
		t.Fatalf("already-current = %d, want 200 with already_current: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "already_current") {
		t.Errorf("expected an already_current answer so the page can say 'up to date' instead of downloading, got: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"authorized"`) {
		t.Errorf("a till with no update available must never be authorised to install, got: %s", rec.Body.String())
	}
}

// ut-docs#1545 (independent review, 2026-09-04). The server-side half of this
// card is inert on its own: BOTH Android install surfaces — the settings form
// and base.html's status-bar chip — treated any HTTP 200 as "authorised" and
// went straight into window.AndroidKiosk.installUpdate(). The endpoint's
// already_current answer IS a 200 (the { data, error } envelope), so on the
// exact stale-cache path the endpoint guard exists for, the ~140MB download
// still happened and the reported symptom ("after 10~15 seconds it shows the
// download window") survived the fix.
//
// This is a source-level guard, deliberately: driving the real branch needs
// the native bridge, so there is no Android-free way to assert the behaviour
// end-to-end here. It pins the two things whose absence reproduces the bug —
// the surface reads data.already_current, and it has a translated string to
// say so with. web/ui/layouts/base.html's desktop chip has read this field
// since 2026-07-28; these two are the ones that never did.
func TestAndroidInstallSurfacesHonourAlreadyCurrent(t *testing.T) {
	// ut-docs#4312: the POST + bridge sequence now lives once, in the shared
	// flow; the two templates map its "uptodate" outcome to their own text.
	shared, err := os.ReadFile("web/public/android-update.js")
	if err != nil {
		t.Fatalf("read web/public/android-update.js: %v", err)
	}
	if !strings.Contains(string(shared), "already_current") {
		t.Error("web/public/android-update.js posts to /api/update/android-install but never reads data.already_current — a 200 that means 'you are up to date' is treated as authorisation and downloads the running build again (ut-docs#1545)")
	}
	for _, f := range []string{"web/ui/pages/settings.html", "web/ui/layouts/base.html"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		src := string(b)
		if !strings.Contains(src, "'uptodate'") {
			t.Errorf("%s never handles the shared flow's 'uptodate' outcome — the operator would get silence or a wrong message (ut-docs#1545)", f)
		}
		if !strings.Contains(src, `data-uptodate="{{ T "settings.update.up_to_date" }}"`) {
			t.Errorf("%s has no translated 'already up to date' string to show for that answer — the operator would get silence or a wrong message (ut-docs#1545)", f)
		}
	}
}
