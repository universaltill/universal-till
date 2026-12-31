package pages

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/selfupdate"
)

// The one update popup (owner order 2026-12-31): whatever offers an update
// (status bar, Settings, Power panel, notices) opens #update-progress
// (web/ui/partials/update_box.html, web/public/update-progress.js), and the
// popup asks here what this till can do for this person. It decides nothing
// new: who may update, when a till may go down and which version an additional
// till takes stay with the routes that start the update.

const (
	// playStoreURL is the store page of the Google Play build (applicationId,
	// android/app/build.gradle.kts). The shell hands it to Google Play.
	playStoreURL  = "https://play.google.com/store/apps/details?id=com.universaltill.pos" // core-neutral:allow this app's own store page
	updatePageURL = "https://www.universaltill.com/download"
)

var updateBoxDownloadLink = selfupdate.DownloadLinkActionableNow // test seam

// updateBoxOffer is what the popup shows.
type updateBoxOffer struct {
	// Kind: install (the till replaces itself), android (Android's installer),
	// download (by hand), play, appstore, or none (Text says why).
	Kind    string `json:"kind"`
	Via     string `json:"via"` // the route that starts it: apply, power, android
	Version string `json:"version"`
	Running string `json:"running"`
	Text    string `json:"text"`
	PIN     bool   `json:"pin"`     // the start route will ask for a manager PIN
	Blocked string `json:"blocked"` // why it must not start now, and what to do
	Active  bool   `json:"active"`  // an install runs already: show it, never ask again
	URL     string `json:"url"`
}

func updateBoxOfferFor(w http.ResponseWriter, r *http.Request, d *common.Deps) updateBoxOffer {
	locale := httpx.ResolveLocale(w, r)
	t := func(key string, a ...any) string {
		if len(a) == 0 {
			return httpx.T(locale, key)
		}
		return fmt.Sprintf(httpx.T(locale, key), a...)
	}
	o := updateBoxOffer{Kind: "none", Running: buildinfo.Version}
	if ch := buildinfo.CurrentChannel(); !ch.InAppUpdateAllowed() { // ADR-0194 §2.3: only the store updates these
		o.Kind, o.Text = "appstore", t("update.box.appstore")
		if ch == buildinfo.ChannelPlay {
			o.Kind, o.Text, o.URL = "play", t("update.box.play"), playStoreURL
		}
		return o
	}
	switch updateProgressFn().Step {
	case selfupdate.PhaseIdle, selfupdate.PhaseFailed, "":
	default:
		o.Active = true
	}
	// Installed, but the restart never came: say it, whatever the step still says.
	pending := autoUpdatePendingRestart() != ""
	if pending && updateProgressFn().Step == selfupdate.PhaseRestarting {
		o.Active = false
	}
	offer, st := powerUpdateOfferFn(r.Context(), d), autoUpdateCurrent()
	manager := canPerform(d, r, "plugin_management")
	then := r.URL.Query().Get("then") // the Power panel's "update, then close"
	switch {
	case o.Active && manager: // follow it on GET /api/update/status
		o.Kind, o.Via, o.Version = "install", "apply", offer.Version
		return o
	case o.Active:
		o.Active, o.Text = false, t("settings.update.error.busy")
	case offer.Version != "":
		o.Kind, o.Version, o.Text = "install", offer.Version, t("update.box.install", offer.Version)
		o.Via = "apply"
		// The Power panel's route: the only one a person without the manager's
		// permission may use, and the one that gives an additional till its
		// main till's version instead of the newest.
		confirm, named := map[string]string{
			"restart": "power.update.restart.confirm",
			"close":   "power.update.close.confirm",
			"off":     "power.update.off.confirm",
		}[then]
		if named {
			o.Text = t(confirm, offer.Version)
		}
		if offer.Replica || !manager || named {
			o.Via, o.PIN = "power", powerPINRequired(r, d)
		}
	case pending:
		o.Text = t("status.update_restart_pending")
	case st.HeldBack:
		o.Text = t("settings.update.held_back")
	case st.NoFile:
		o.Text = t("settings.update.no_file", st.Latest)
	case st.NotReady:
		o.Text = t("settings.update.not_ready", st.Latest)
	case st.Latest == "":
		o.Text = t("settings.update.check_failed")
	case !st.Available:
		o.Text = t("settings.update.up_to_date")
	case replicaAheadOf(r.Context(), d, st.Latest):
		o.Text = t("update.box.main_till")
	case selfupdate.InstallBridgeAvailable(autoUpdateGOOS):
		o.Kind, o.Via, o.Version = "android", "android", st.Latest
		o.Text, o.PIN = t("update.box.android", st.Latest), !androidUpdateSessionAuthorizes(d, r)
	case updateApplySupported() && manager: // a development build: by hand only
		o.Kind, o.Via, o.Version, o.Text = "install", "apply", st.Latest, t("update.box.install", st.Latest)
	case updateBoxDownloadLink():
		o.Kind, o.Version, o.Text, o.URL = "download", st.Latest, t("update.box.download", st.Latest), updatePageURL
	default:
		o.Text = t("settings.update.unavailable_here")
	}
	if o.Via != "" {
		o.Blocked = updateBoxWaitText(locale, d)
		// A half filled refund lives only in the page that asks.
		if o.Blocked == "" && strings.HasPrefix(r.URL.Query().Get("page"), "/refund/") {
			o.Blocked = t("update.box.refund_open")
		}
	}
	return o
}

// updateBoxWaitText is why the till may not go down now ("" = it may).
func updateBoxWaitText(locale string, d *common.Deps) string {
	code := tillRestartBlocker(d)
	if code == "" {
		return ""
	}
	return httpx.T(locale, powerMessageKey[code])
}

// updateBoxWaiting is why an install that is ready does not start ("" = it does
// not wait). It goes on by itself, so it never says "try again".
func updateBoxWaiting(locale string, d *common.Deps, step selfupdate.Phase) string {
	if updateDownloading(step) || tillRestartBlocker(d) == "" {
		return ""
	}
	return httpx.T(locale, "update.box.waiting")
}

func registerUpdateBox(mux *http.ServeMux, d *common.Deps) {
	// Store builds are answered too: the popup then leads to the store.
	mux.HandleFunc("GET /api/update/offer", func(w http.ResponseWriter, r *http.Request) {
		if !updateBoxPerson(r) {
			http.Error(w, "sign in first", http.StatusForbidden)
			return
		}
		o := updateBoxOfferFor(w, r, d)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": o, "error": nil})
	})
}

// writeUpdateStatus is the answer of GET /api/update/status and its first
// setup twin: which version runs, and the step of an install.
func writeUpdateStatus(w http.ResponseWriter, r *http.Request, d *common.Deps) {
	locale := httpx.ResolveLocale(w, r) // before the first write: may set a cookie
	p := updateProgressFn()
	step, errText, waiting := string(p.Step), "", ""
	switch p.Step {
	case selfupdate.PhaseFailed:
		if updateApplyAlreadyCurrent(p.Err) {
			step = string(selfupdate.PhaseIdle)
		} else if updateStop.wasStopped() {
			step = "stopped"
		} else {
			errText = updateApplyErrorText(locale, p.Err, updateApplyRetryHint(r.Context(), d))
		}
	case selfupdate.PhaseVerifying, selfupdate.PhaseInstalling, selfupdate.PhaseRestarting:
		// The files are here; an order or a payment that started since holds
		// the install (autoUpdateIdle). Say so instead of only turning.
		waiting = updateBoxWaiting(locale, d, p.Step)
	}
	done := p.BytesDone
	if p.BytesTotal > 0 && done > p.BytesTotal {
		done = p.BytesTotal
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": struct {
		selfupdate.Status
		Step       string `json:"step"`
		BytesDone  int64  `json:"bytes_done"`
		BytesTotal int64  `json:"bytes_total"`
		Attempt    int    `json:"attempt"`
		Retrying   bool   `json:"retrying"`
		Error      string `json:"error"`
		Waiting    string `json:"waiting"`
		CanStop    bool   `json:"can_stop"`
	}{updateStatusFn(), step, done, p.BytesTotal, p.Attempt, p.Retrying, errText, waiting, updateDownloading(p.Step) && updateStop.canStop()}, "error": nil})
}
