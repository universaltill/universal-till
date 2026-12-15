package pages

import (
	"errors"
	"net/http"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/noticeread"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The Settings "Privacy" card (ADR-0200, ut-docs#6559): status only
// (registered, not registered, paused), the last time the cloud answered, the
// notice (what this till tells Universal Till) and the "Send usage facts"
// switch. The notice says "in Settings > Privacy, switch off "Send usage
// facts"", so both names are pinned to it (privacy_card_test.go).
// There is no Register button and no opt-in: the till registers itself.
//
// The registration.notice.* strings are checkin-notice-v3 (ADR-0238,
// legal-reviews/2026-12-02-shop-names-location-contact-7716.md s.6b; v2 was
// legal-reviews/2026-11-17-auto-registration-6559.md), rendered by the
// shared partial checkin_notice.html.
//
// Rendering the card does NOT mark the notice shown (ut-docs#7862, ADR-0238
// amendment 2026-12-04, legal M8): /settings has every section in its DOM, so
// a render proves nothing about what the manager saw. The page marks it once
// the notice text is on screen, through POST /api/settings/privacy/notice-shown
// (registerPrivacyNoticeShown); that stores shown-at (enroll.MarkNoticeShown)
// and wakes the registration loop. The wizard stores it when its last screen
// is submitted; /notice-read, Shop details and Name your shop mark it too.

// registrationCardView is the card's template data; nil for a session that
// may not open Settings (a cashier sees nothing). Building the view never
// marks the notice shown (ut-docs#7862).
func registrationCardView(r *http.Request, d *common.Deps, allowed bool) map[string]any {
	if !allowed {
		return nil
	}
	ctx := r.Context()
	cs := enroll.CurrentCardStatus(ctx, d.Settings)
	v := map[string]any{
		"state":  string(cs.State),
		"paused": cs.State == enroll.StatePaused,
		// ut-docs#7716: the "I have read this" line under the notice.
		"noticeReadReceipt": noticeread.Load(ctx, d.Settings).HasReceipt(),
	}
	if !cs.LastCheckin.IsZero() {
		v["lastCheckin"] = cs.LastCheckin.UTC().Format(time.RFC3339)
	}
	return v
}

// registerPrivacyNoticeShown wires POST /api/settings/privacy/notice-shown
// (ut-docs#7862): the Settings page reports that the Privacy card's notice
// block is on screen (an IntersectionObserver in settings.html). Same-origin
// and settings permission only: a forged cross-site POST must not mark the
// notice shown without a display, and a cashier gets a plain 403, never a PIN
// prompt. The version must be the current one, so a page rendered before an
// update cannot mark the new text. Idempotent; 204, no body.
func registerPrivacyNoticeShown(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("POST /api/settings/privacy/notice-shown", func(w http.ResponseWriter, r *http.Request) {
		if !sameOriginRequest(r) || !canPerform(d, r, "settings") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = r.ParseForm()
		if r.Form.Get("version") != enroll.NoticeVersion {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if err := enroll.MarkNoticeShown(r.Context(), d.Settings, time.Now()); err != nil {
			logging.L().Warnf("settings: remember that the registration notice was shown: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// registerRegistrationStop wires POST /api/settings/registration-stop: the
// shop-wide "Send usage facts" switch (off posts stop=1, on stop=0). Elevation-gated like
// the other shop settings (a cashier gets the in-place PIN prompt), audited,
// persisted under registration.stopped. Stopping halts registration, change
// reports and the start-up refresh of an unpaid till; for an unclaimed shop
// without an account the cloud then blanks the names and city it holds
// (ut-docs#7740). The stop is stamped (registration.stopped_at, shop-wide) and
// an operator check-in is requested so the objection goes out now; if the
// till is offline it is delivered at the next start (enroll.StopReportPending).
func registerRegistrationStop(mux *http.ServeMux, d *common.Deps, posRepo *data.POSRepo) {
	mux.HandleFunc("POST /api/settings/registration-stop", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		_ = r.ParseForm()
		// Only an explicit "0" or "1" is a decision: a missing or garbled
		// value must never read as "resume" (hx-vals js: can be dropped by a
		// stricter CSP). Refused before anything is checked or changed.
		raw := r.Form.Get("stop")
		if raw != "0" && raw != "1" {
			common.LogAndLocalizedError(w, r, http.StatusBadRequest, "settings.error.save_failed", "settings_registration_stop", errors.New("stop must be 0 or 1"))
			return
		}
		stop := raw == "1"
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			summaryKey := "elevation.summary.registration_resume"
			if stop {
				summaryKey = "elevation.summary.registration_stop"
			}
			renderElevationPrompt(w, r, "/api/settings/registration-stop", "#registration-msg",
				httpx.T(locale, summaryKey),
				[]elevationHiddenField{{Name: "stop", Value: r.Form.Get("stop")}}, elev)
			return
		}
		// ut-docs#6618: the switch is shop-wide, so an additional till writes it
		// through to the main till (a local write would be overwritten by the
		// next admin pull); the main till stores it itself.
		kv := map[string]string{enroll.KeyStopped: "false", enroll.KeyStoppedAt: ""}
		if stop {
			// A repeated stop keeps its stamp (no new pending stop per tap);
			// nanosecond resolution keeps a stop, resume, stop apart.
			kv = map[string]string{enroll.KeyStopped: "true"}
			if !enroll.Stopped(r.Context(), d.Settings) {
				kv[enroll.KeyStoppedAt] = time.Now().UTC().Format(time.RFC3339Nano)
			}
		}
		if err := saveShopSettings(r.Context(), d, elev, kv); err != nil {
			if respondSettingsSyncError(w, r, err) {
				return
			}
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "settings.error.save_failed", "settings_registration_stop", err)
			return
		}
		if stop {
			// The shop's objection goes out now, never waiting on the network
			// for this response (offline: the next start delivers it).
			// Only where the start-up route would also report: a till the
			// register made must still pass every honesty guard (dev build,
			// demo, country, notice, replica), else the next start delivers it.
			if ok, _ := enroll.ReportingAllowedIgnoringStop(r.Context(), d.Cfg, d.Settings); ok || !enroll.AutoRegistered(r.Context(), d.Settings) {
				requestOperatorCheckin(d, operatorCheckinWindow)
			}
		} else {
			enroll.KickAutoRegister()
		}
		action := "registration_resumed"
		if stop {
			action = "registration_stopped"
		}
		settingsAudit(r, posRepo, elev, "settings", enroll.KeyStopped, action, map[string]any{"stopped": stop})
		settingsRespondSaved(w, r, elev)
	})
}
