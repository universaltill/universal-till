package pages

import (
	"fmt"
	"html"
	"net/http"
	"runtime"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/selfupdate"
	"github.com/universaltill/universal-till/internal/updates"
)

// ut-docs#1165: the setup wizard's first screen (step 1) checks whether a
// newer release exists and, if so, offers to update BEFORE setup continues
// — accept applies in place and returns to the wizard on the new version,
// decline just continues on the current one. Never automatic. Reuses the
// EXACT existing mechanisms (internal/updates.CheckNow, internal/selfupdate,
// update_api.go's updateUnavailableHTML) rather than a second copy of any of
// them — see those files' own doc comments for the offline-first/10s-timeout
// contract this relies on.
//
// POST /api/update/check and POST /api/update/apply (update_api.go) can't be
// reused directly: both are gated by canPerform(d, r, "plugin_management"),
// and no admin session exists yet during first-boot setup. These two mirror
// them exactly but auth-exempt and NeedsFirstBoot-gated instead — the same
// tier as setupLanguageInstallHandler (setup_language_catalog.go) and
// setupTaxPluginInstallHandler (setup_tax_catalog.go).

// Test seams, same hermetic-test convention as update_api.go's autoUpdate*
// seams: production code never reassigns these; tests do, so the full
// check/apply flow can run without ever hitting the real GitHub API or
// calling the real selfupdate.PrepareApply (which would try to re-exec the test
// binary).
var (
	setupUpdateCheckNow  = updates.CheckNow
	setupUpdateSupported = selfupdate.Supported
	setupUpdateApply     = selfupdate.PrepareApply
	setupUpdateEnabled   = updates.Enabled
)

// setupUpdateBannerHTML is step 1's "a newer version exists" prompt. Its button
// opens the one update popup (web/public/update-progress.js), which asks,
// starts POST /api/setup/update-apply and shows how far it is. It sends
// nothing of the wizard's form, which holds later steps' PIN fields.
func setupUpdateBannerHTML(locale, latest, kind string) string {
	ask := "update.box.install"
	switch kind {
	case "android":
		ask = "update.box.android"
	case "download":
		ask = "update.box.download"
	}
	return fmt.Sprintf(`<div class="setup-update-banner"><p>%s (v%s)</p><button type="button" class="btn primary" data-update-open="setup" data-kind="%s" data-version="%s" data-url="%s" data-text="%s">%s</button></div>`,
		html.EscapeString(httpx.T(locale, "setup.update.prompt")),
		html.EscapeString(latest), kind, html.EscapeString(latest), updatePageURL,
		html.EscapeString(fmt.Sprintf(httpx.T(locale, ask), latest)),
		html.EscapeString(httpx.T(locale, "status.update_now")))
}

// setupUpdateCheckHandler is POST /api/setup/update-check: one synchronous
// release check (bounded by updates.CheckNow's own 10s timeout), answered as
// a swappable HTML snippet — empty when there's nothing to say (no update,
// or the check failed/timed out; offline-first: never an error, never a
// delay to the wizard painting first). Auth-exempt on the same first-boot-
// only window as POST /api/setup/language — NeedsFirstBoot is the gate.
func setupUpdateCheckHandler(d *common.Deps, svc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if refuseInAppUpdate(w, r) { // ADR-0194 §2.3: store builds are updated by the store
			return
		}
		firstBoot, err := svc.NeedsFirstBoot(r.Context())
		if err != nil || !firstBoot {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		// UT_UPDATE_CHECK=0 (air-gapped/opted-out installs, internal/updates'
		// own Start docs): unlike Settings' manual "Check for updates" button
		// (an explicit user action, exempt by established precedent), this
		// check fires automatically on step 1's load — so it must honor the
		// same opt-out rather than making an outbound call regardless
		// (review finding N2, ut-docs#1165).
		if !setupUpdateEnabled() {
			return
		}
		st := setupUpdateCheckNow(r.Context())
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if st.Latest != "" && !st.Available && st.HeldBack {
			// ut-docs#6958: a release exists but a test build is not offered
			// it; an empty step would read as "nothing newer".
			fmt.Fprint(w, updateHeldBackHTML(locale))
			return
		}
		if st.Latest == "" || !st.Available {
			// st.Latest == "": the check failed or timed out — nothing was
			// ever confirmed, so say nothing (never an error on this screen).
			// !st.Available: genuinely up to date, or this till's file is not
			// in the release yet — nothing to prompt either.
			return
		}
		if setupUpdateSupported() {
			fmt.Fprint(w, setupUpdateBannerHTML(locale, st.Latest, "install"))
			return
		}
		fmt.Fprint(w, setupUnavailableHTML(locale, st.Latest, runtime.GOOS))
	}
}

// setupUpdateApplyHandler is POST /api/setup/update-apply: the wizard's
// explicit "yes, update before continuing", sent by the update popup. It
// re-checks freshness (the banner can be stale), starts the install in the
// background and answers at once, as POST /api/update/apply does; the popup
// then follows GET /api/setup/update-status. Auth-exempt on the same
// first-boot-only window as setupUpdateCheckHandler above.
func setupUpdateApplyHandler(d *common.Deps, svc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if refuseInAppUpdate(w, r) { // ADR-0194 §2.3: store builds are updated by the store
			return
		}
		firstBoot, err := svc.NeedsFirstBoot(r.Context())
		if err != nil || !firstBoot {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		locale := httpx.ResolveLocale(w, r)
		st := setupUpdateCheckNow(r.Context())
		if st.NotReady || st.NoFile { // ut-docs#8981
			respondUpdateApplyError(w, r, http.StatusConflict, updateNotReadyErrorKey(st), "setup_update", nil)
			return
		}
		if !st.Available {
			respondUpdateApplyCurrent(w, locale)
			return
		}
		if !setupUpdateSupported() {
			respondUpdateApplyError(w, r, http.StatusBadRequest, "settings.update.unavailable_here", "setup_update", selfupdate.ErrUnsupported)
			return
		}
		run, err := setupUpdateApply(selfupdate.Attended(updateApplyBgCtx), nil) // nothing can be open yet
		if err != nil {
			respondUpdateApplyErrorText(w, updateApplyErrorStatus(err), updateApplyErrorText(locale, err, updateRetryHint{}), "setup_update", err)
			return
		}
		runUpdateApply(run, "setup_update")
		respondUpdateApplyStarted(w, locale, st.Latest)
	}
}

// setupUpdateStatusHandler is GET /api/setup/update-status: the progress the
// popup shows during first setup, and the version that answers after the
// restart. Same first-boot-only window.
func setupUpdateStatusHandler(d *common.Deps, svc *auth.Service) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if refuseInAppUpdate(w, r) {
			return
		}
		if firstBoot, err := svc.NeedsFirstBoot(r.Context()); err != nil || !firstBoot {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		writeUpdateStatus(w, r, d)
	}
}
