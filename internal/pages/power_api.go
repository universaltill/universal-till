package pages

import (
	"errors"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/powerctl"
	"github.com/universaltill/universal-till/internal/procrestart"
)

// The Power panel (left rail, next to Lock; ut-docs#8118 follow-up): Restart
// app, Close app and, where the OS allows it, Turn off the device. The
// per-till manager-PIN setting defaults off for every shop type. Every action
// is refused while a sale, payment, shift close or fiscal check is open, and
// shares the restart's "going down" flag so no basket edit slips in after one
// is accepted. Restart is the same procrestart path as Settings > Display;
// nothing here deletes data.

// Test seams (the real ones are in procrestart / powerctl).
var (
	powerRestartFn        = procrestart.Restart
	powerRestartSupported = procrestart.Supported
	powerRestartInProcess = procrestart.InProcess
	powerCloseKind        = powerctl.Close
	powerCloseFn          = powerctl.CloseApp
	powerOffSupported     = powerctl.PowerOffSupported
	powerOffFn            = powerctl.PowerOff
	powerOffNotEnabled    = powerctl.PowerOffNotEnabled
	// powerAfterAuth runs right after the PIN check, before the second busy
	// check, so a test can start a sale in that window.
	powerAfterAuth = func() {}
	// powerDelay lets the response reach the browser before the process stops.
	powerDelay = 1500 * time.Millisecond
	powerSleep = time.Sleep
)

type powerAction string

const (
	powerRestart powerAction = "restart"
	powerClose   powerAction = "close"
	powerOff     powerAction = "off"
	// powerUpdate is "Update and close / turn off" (ADR-0290): install the
	// update that is ready, start the new version, then powerThen().
	powerUpdate powerAction = "update"
)

// powerMessageKey maps a refusal code to its English-keyed message. The
// busy wording is action-neutral ("then try again").
var powerMessageKey = map[string]string{
	"cross_origin":        "power.error.cross_origin",
	"unsupported":         "power.error.unsupported",
	"restart_in_progress": "power.error.in_progress",
	"pin_required":        "power.error.pin_required",
	"pin_invalid":         "power.error.pin_invalid",
	"pin_not_authorized":  "power.error.pin_not_authorized",
	"locked_out":          "auth.error.locked",
	"sale_open":           "power.refused.sale_open",
	"kiosk_order_open":    "power.refused.kiosk_order_open",
	"table_order_open":    "power.refused.table_order_open",
	"shift_closing":       "power.refused.shift_closing",
	"payment_in_flight":   "power.refused.payment_in_flight",
	"fiscal_busy":         "power.refused.fiscal_busy",
	"eod_running":         "power.refused.eod_running",
	"failed":              "power.error.failed",
	"update_failed":       "power.update.error.start",
}

func writePowerRefusal(w http.ResponseWriter, r *http.Request, status int, code string) {
	msg := httpx.T(httpx.ResolveLocale(w, r), powerMessageKey[code])
	writeTillRestartJSON(w, status, nil, map[string]string{"code": code, "message": msg})
}

// powerPINRequired is the one rule for the panel (draws the PIN field) and the
// handlers (demand it). The owner default is no PIN for every shop type, for
// staff standing at the till. It is always asked at a self-order kiosk, where a
// left-over staff session proves nothing (ut-docs#1253), and from another device
// on the network: nobody there sees whether the till is in use.
func powerPINRequired(r *http.Request, d *common.Deps) bool {
	if d == nil || d.Settings == nil {
		return true
	}
	mode, _, err := d.Settings.Get(r.Context(), "display.mode")
	if err != nil || mode == "self_order" || !isLoopbackAddr(r.RemoteAddr) {
		return true
	}
	v, _, err := d.Settings.Get(r.Context(), "security.power_pin")
	return err == nil && strings.TrimSpace(v) == "on"
}

// powerSupported answers "does this device do this action" server-side; the
// panel only renders what is true, and the handler re-checks. powerUpdate is
// answered by the handler from the offer (it needs the till's settings).
func powerSupported(a powerAction) bool {
	switch a {
	case powerRestart:
		return powerRestartSupported()
	case powerClose:
		return powerCloseKind() != powerctl.CloseNone
	case powerOff:
		return powerOffSupported()
	}
	return false
}

func registerPower(mux *http.ServeMux, d *common.Deps, posRepo *data.POSRepo) {
	// The panel body: only what this device can really do (htmx fragment).
	mux.HandleFunc("GET /ui/power-panel", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		powerRefreshStatus(r.Context(), d)
		offer := powerUpdateOfferFn(r.Context(), d)
		canClose, canOff := powerSupported(powerClose), powerSupported(powerOff)
		line, version := powerUpdateLine(r.Context(), d, offer)
		locale := httpx.ResolveLocale(w, r)
		httpx.RenderPartial("ui/partials/power_panel.html", map[string]any{
			// ADR-0290: End of day first, the "not closed yet" note, and
			// where the update stands, always.
			"dayOpen":         dayOpen(r.Context(), d, posRepo),
			"canCloseDay":     canPerform(d, r, "reports"), // the page the link opens
			"updateLine":      string(line),
			"updateAndroid":   line == lineAndroid,
			"updateLineKey":   powerLineKey[line],
			"updateVersion":   version,
			"runningVersion":  powerRunningVersion(),
			"updateReady":     line == lineReady,
			"updateFailed":    powerUpdateFailure(locale),
			"updateOnClose":   line == lineReady && powerInstallsOnClose(offer) && (canClose || canOff),
			"updateDownloads": !offer.Staged,
			"canRestart":      powerSupported(powerRestart),
			"canClose":        canClose,
			"closeNative":     powerCloseKind() == powerctl.CloseNative,
			"canOff":          canOff,
			"offNotEnabled":   powerOffNotEnabled(),
			"android":         runtime.GOOS == "android",
			"pinRequired":     powerPINRequired(r, d),
		})(w, r)
	})

	mux.HandleFunc("POST /api/power/restart", powerHandler(d, posRepo, powerRestart))
	mux.HandleFunc("POST /api/power/close", powerHandler(d, posRepo, powerClose))
	mux.HandleFunc("POST /api/power/off", powerHandler(d, posRepo, powerOff))
	mux.HandleFunc("POST /api/power/update", powerHandler(d, posRepo, powerUpdate))
	registerPowerUpdate(mux, d)
	// The new version's half of "Update and close": act on the note the old
	// version left (once; pages.Init re-runs find none).
	powerAfterUpdateRun(d, posRepo)
}

func powerHandler(d *common.Deps, posRepo *data.POSRepo, a powerAction) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Only the till's own page may start a power action: a page on
		// another origin that learned a manager PIN must not drive one.
		if !sameOriginRequest(r) {
			writePowerRefusal(w, r, http.StatusForbidden, "cross_origin")
			return
		}
		var offer powerOffer
		if a == powerUpdate || a == powerClose || a == powerOff {
			offer = powerUpdateOfferFn(r.Context(), d)
		}
		// What follows an update is the button's word; without one, the
		// strongest thing this device can do.
		_ = r.ParseForm()
		then := powerThen()
		if v := strings.TrimSpace(r.PostForm.Get("then")); a == powerUpdate && v != "" {
			then = powerctl.AfterAction(v)
			if then != powerctl.AfterRestart && !powerSupported(powerAction(v)) {
				writePowerRefusal(w, r, http.StatusServiceUnavailable, "unsupported")
				return
			}
		}
		if (a == powerUpdate && offer.Version == "") || (a != powerUpdate && !powerSupported(a)) {
			writePowerRefusal(w, r, http.StatusServiceUnavailable, "unsupported")
			return
		}
		if tillRestarting() {
			writePowerRefusal(w, r, http.StatusConflict, "restart_in_progress")
			return
		}
		// Before the PIN, so a refusal never spends an attempt.
		if code := tillRestartBlocker(d); code != "" {
			writePowerRefusal(w, r, http.StatusConflict, code)
			return
		}
		// Body only (PostForm): a PIN in the query string would land in
		// logs, history and Referer headers, so it is ignored.
		var approver auth.User
		pinAsked := powerPINRequired(r, d)
		if pinAsked {
			pin := strings.TrimSpace(r.PostForm.Get("manager_pin"))
			if pin == "" { // never reaches AuthorizeManager: no lockout burn
				writePowerRefusal(w, r, http.StatusForbidden, "pin_required")
				return
			}
			var err error
			approver, err = d.AuthSvc.AuthorizeManager(r.Context(), pin)
			if err != nil {
				if errors.Is(err, auth.ErrLockedOut) {
					writePowerRefusal(w, r, http.StatusTooManyRequests, "locked_out")
					return
				}
				if errors.Is(err, auth.ErrPINNotAuthorized) {
					writePowerRefusal(w, r, http.StatusForbidden, "pin_not_authorized")
					return
				}
				writePowerRefusal(w, r, http.StatusForbidden, "pin_invalid")
				return
			}
		} else {
			user, ok := auth.FromContext(r.Context())
			if (!ok && !auth.Disabled(os.Getenv("UT_AUTH"))) || (ok && (user.ID == "" || user.Role == "kiosk" || user.Role == "board")) {
				writePowerRefusal(w, r, http.StatusForbidden, "pin_required")
				return
			}
			if ok {
				approver = user
			} else {
				approver = auth.User{ID: settingsActorID(r)}
			}
		}
		powerAfterAuth()
		if !beginTillRestart() {
			writePowerRefusal(w, r, http.StatusConflict, "restart_in_progress")
			return
		}
		// Flag first, then re-check (same race closure as the restart).
		if code := tillRestartBlocker(d); code != "" {
			endTillRestart()
			writePowerRefusal(w, r, http.StatusConflict, code)
			return
		}
		// ADR-0290: "Update and close", and Close / Turn off with a downloaded
		// update waiting, install the update first; the NEW version then does
		// the closing (powerAfterUpdateRun), never this one.
		if a == powerUpdate || ((a == powerClose || a == powerOff) && powerInstallsOnClose(offer)) {
			if a != powerUpdate {
				then = powerctl.AfterAction(a)
			}
			started, code := powerStartUpdate(r, d, posRepo, approver.ID, offer, then, pinAsked)
			if started {
				// The till sells while the update downloads; the install
				// claims the flag again when its file is ready (powerInstallIdle).
				endTillRestart()
				writeTillRestartJSON(w, http.StatusOK, map[string]any{
					"action": a, "updating": true, "version": offer.Version, "then": string(then), "downloads": !offer.Staged}, nil)
				return
			}
			if a == powerUpdate {
				endTillRestart()
				status := http.StatusBadGateway
				if code == "restart_in_progress" {
					status = http.StatusConflict
				}
				writePowerRefusal(w, r, status, code)
				return
			}
			// Closing must never depend on an update: go on and close.
		}
		powerUpdateStop(errPowerOtherAction) // one that still downloads
		detail := map[string]any{"platform": runtime.GOOS}
		if !pinAsked {
			detail["pin"] = false
		}
		action := "till_restart"
		switch a {
		case powerRestart:
			if powerRestartInProcess() {
				detail["mechanism"] = "in_process"
			} else {
				detail["mechanism"] = "reexec"
			}
		case powerClose:
			action = "till_close"
			detail["mechanism"] = string(powerCloseKind())
		case powerOff:
			action = "till_poweroff"
			detail["mechanism"] = "os"
		}
		// Audited BEFORE the action: a poweroff leaves no later chance.
		if err := posRepo.InsertAudit(r.Context(), nil, approver.ID, "settings", "-", action,
			detail, time.Now().UTC().Format(time.RFC3339), ""); err != nil {
			logging.L().Errorf("power %s audit: %v", a, err)
		}
		switch a {
		case powerRestart:
			powerRestartFn()
			writeTillRestartJSON(w, http.StatusOK, map[string]any{"action": a, "restarting": true, "mechanism": detail["mechanism"]}, nil)
		case powerClose:
			// Respond first, stop a moment later: the browser must get this.
			// Read the seams now: the goroutine may run later than the test
			// that set them, and would then close in another test's name.
			sleep, delay, closeApp := powerSleep, powerDelay, powerCloseFn
			go func() {
				defer logging.RecoverAndLog("power.close")
				sleep(delay)
				if err := closeApp(); err != nil {
					logging.L().Errorf("power close: %v", err)
					endTillRestart()
				}
			}()
			writeTillRestartJSON(w, http.StatusOK, map[string]any{"action": a, "closing": true, "mechanism": detail["mechanism"]}, nil)
		case powerOff:
			// The OS stops this service with SIGTERM (graceful drain) once it
			// accepts the request; refuse loudly when it does not.
			if err := powerOffFn(); err != nil {
				logging.L().Errorf("power off: %v", err)
				endTillRestart()
				writePowerRefusal(w, r, http.StatusInternalServerError, "failed")
				return
			}
			// The going-down flag is deliberately left set: the OS is about
			// to stop this process. Should the OS accept but never follow
			// through, tillRestartingTTL (3 minutes) clears it, after which
			// basket edits and power actions work again.
			writeTillRestartJSON(w, http.StatusOK, map[string]any{"action": a, "powering_off": true}, nil)
		}
	}
}

// powerStartUpdate writes the after-update note, audits the press and starts
// the update. It reports whether the update is under way; when it is not,
// nothing is left behind (no note) and code names the refusal. The caller
// holds the going-down flag and releases it itself on a refusal.
func powerStartUpdate(r *http.Request, d *common.Deps, posRepo *data.POSRepo, approverID string, offer powerOffer, then powerctl.AfterAction, pinAsked bool) (started bool, code string) {
	if !powerUpdateBegin(offer.Version, then) {
		return false, "restart_in_progress"
	}
	fail := func(err error) (bool, string) {
		powerctl.ClearAfterUpdate(powerNoteDir())
		u := &powerUpdateRun
		u.Lock()
		u.running, u.failedFor, u.failedErr = false, offer.Version, err
		u.Unlock()
		logging.L().Errorf("power: update to v%s did not start: %v", offer.Version, err)
		return false, "update_failed"
	}
	// The note first: the update may restart the process at once.
	if err := powerctl.WriteAfterUpdate(powerNoteDir(), powerctl.AfterUpdateNote{
		Action: then, Version: offer.Version, By: approverID, At: time.Now()}); err != nil {
		return fail(err)
	}
	detail := map[string]any{"platform": runtime.GOOS, "version": offer.Version, "then": string(then), "downloaded": offer.Staged}
	if !pinAsked {
		detail["pin"] = false
	}
	if err := posRepo.InsertAudit(r.Context(), nil, approverID, "settings", "-", "till_update",
		detail,
		time.Now().UTC().Format(time.RFC3339), ""); err != nil {
		logging.L().Errorf("power update audit: %v", err)
	}
	if err := powerUpdateStartFn(r.Context(), d, offer); err != nil {
		return fail(err)
	}
	return true, ""
}
