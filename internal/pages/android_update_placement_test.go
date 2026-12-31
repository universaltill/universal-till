package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// The check-for-updates answer on Android is a BUTTON (ut-docs#4312: a link to
// the page the operator was already on started nothing). It opens the one
// update popup and never calls the bridge itself.
func TestAndroidUpdateCheckResultIsAnInstallButton(t *testing.T) {
	got := updateUnavailableHTML("en", "0.2.51", "android")
	if !strings.Contains(got, `<button type="button"`) || !strings.Contains(got, `data-update-open`) {
		t.Errorf("android check result must open the update popup, got %q", got)
	}
	if strings.Contains(got, "<a ") || strings.Contains(got, "installUpdate") {
		t.Errorf("no link and no ungated bridge call, got %q", got)
	}
}

// ut-docs#4312: ONE install flow. No template carries its own copy of the POST
// and bridge sequence; the popup runs the shared one and hears the shell.
func TestAndroidInstallSurfacesUseTheSharedFlow(t *testing.T) {
	for _, f := range []string{"web/ui/pages/settings.html", "web/ui/layouts/base.html", "web/ui/partials/power_panel.html"} {
		src := readRepoFile(t, f)
		if strings.Contains(src, "AndroidKiosk.installUpdate") || strings.Contains(src, "utAndroidUpdater") {
			t.Errorf("%s starts the Android install itself", f)
		}
	}
	box := readRepoFile(t, "web/public/update-progress.js")
	for _, want := range []string{"utAndroidUpdater", "ut:android-update", "'uptodate'", "needs_permission", "permission_granted"} {
		if !strings.Contains(box, want) {
			t.Errorf("update-progress.js lacks %q", want)
		}
	}
	js := readRepoFile(t, "web/public/android-update.js")
	if !strings.Contains(js, "window.utAndroidUpdate = function") {
		t.Error("android-update.js no longer defines window.utAndroidUpdate, the callback MainActivity.reportUpdate calls")
	}
	// ut-docs#1545: a 200 with already_current is not permission to download.
	if !strings.Contains(js, "already_current") {
		t.Error("android-update.js never reads data.already_current")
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

// The heart of ut-docs#1534: the install control sits inside the "Software
// update" card, with the #android-update anchor beside it.
func TestAndroidInstallButtonLivesInTheSoftwareUpdateCard(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	body := renderSettingsAs(t, mux, mgrUser, true)
	btn := strings.Index(body, `data-testid="settings-update-open"`)
	if btn < 0 {
		t.Fatal("no Update now button on an Android till with an update")
	}
	card := body[strings.LastIndex(body[:btn], `<div class="card"`):btn]
	if !strings.Contains(card, httpx.T("en", "settings.update.title")) || strings.Count(card, "<h2") != 1 {
		t.Errorf("the button is not in the Software update card: %.300s", card)
	}
	if !strings.Contains(card, `id="android-update"`) {
		t.Error("the /settings#android-update anchor is gone")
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

// The wizard on Android offers the install itself: no manager exists yet, so
// the popup runs the native installer without the PIN endpoint.
func TestSetupWizardAndroidOffersInstall(t *testing.T) {
	got := setupUnavailableHTML("en", "0.2.51", "android")
	for _, want := range []string{`data-update-open="setup"`, `data-kind="android"`, `data-version="0.2.51"`, httpx.T("en", "status.update_now")} {
		if !strings.Contains(got, want) {
			t.Errorf("wizard Android update misses %q in %q", want, got)
		}
	}
	page := readRepoFile(t, "web/ui/pages/setup.html")
	for _, want := range []string{"/public/android-update.js", "/public/update-progress.js", "{{ updatebox }}", `id="ut-scrim"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the setup page lacks %s, so the button would do nothing", want)
		}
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

	// A computer that cannot install by itself: the popup with the download page.
	if win := setupUnavailableHTML("en", "0.2.51", "windows"); !strings.Contains(win, `data-update-open="setup" data-kind="download"`) {
		t.Errorf("windows wizard: %q", win)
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
	if strings.Contains(rec.Body.String(), `data-testid="settings-update-open"`) {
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
