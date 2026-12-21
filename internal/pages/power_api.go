package pages

import (
	"errors"
	"net/http"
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
// app, Close app and, where the OS allows it, Turn off the device. Every
// action is manager-PIN gated, refused while a sale, payment, shift close or
// fiscal check is open, and shares the restart's "going down" flag so no
// basket edit slips in after one is accepted. Restart is the same
// procrestart path as Settings > Display; nothing here deletes data.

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
)

// powerMessageKey maps a refusal code to its English-keyed message. The
// busy wording is action-neutral ("then try again").
var powerMessageKey = map[string]string{
	"cross_origin":        "power.error.cross_origin",
	"unsupported":         "power.error.unsupported",
	"restart_in_progress": "power.error.in_progress",
	"pin_required":        "power.error.pin_required",
	"pin_invalid":         "power.error.pin_invalid",
	"locked_out":          "auth.error.locked",
	"sale_open":           "power.refused.sale_open",
	"kiosk_order_open":    "power.refused.kiosk_order_open",
	"table_order_open":    "power.refused.table_order_open",
	"shift_closing":       "power.refused.shift_closing",
	"payment_in_flight":   "power.refused.payment_in_flight",
	"fiscal_busy":         "power.refused.fiscal_busy",
	"failed":              "power.error.failed",
}

func writePowerRefusal(w http.ResponseWriter, r *http.Request, status int, code string) {
	msg := httpx.T(httpx.ResolveLocale(w, r), powerMessageKey[code])
	writeTillRestartJSON(w, status, nil, map[string]string{"code": code, "message": msg})
}

// powerSupported answers "does this device do this action" server-side; the
// panel only renders what is true, and the handler re-checks.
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
		httpx.RenderPartial("ui/partials/power_panel.html", map[string]any{
			"canRestart":    powerSupported(powerRestart),
			"canClose":      powerSupported(powerClose),
			"closeNative":   powerCloseKind() == powerctl.CloseNative,
			"canOff":        powerSupported(powerOff),
			"offNotEnabled": powerOffNotEnabled(),
			"android":       runtime.GOOS == "android",
		})(w, r)
	})

	mux.HandleFunc("POST /api/power/restart", powerHandler(d, posRepo, powerRestart))
	mux.HandleFunc("POST /api/power/close", powerHandler(d, posRepo, powerClose))
	mux.HandleFunc("POST /api/power/off", powerHandler(d, posRepo, powerOff))
}

func powerHandler(d *common.Deps, posRepo *data.POSRepo, a powerAction) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Only the till's own page may start a power action: a page on
		// another origin that learned a manager PIN must not drive one.
		if !sameOriginRequest(r) {
			writePowerRefusal(w, r, http.StatusForbidden, "cross_origin")
			return
		}
		if !powerSupported(a) {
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
		_ = r.ParseForm()
		pin := strings.TrimSpace(r.PostForm.Get("manager_pin"))
		if pin == "" { // never reaches AuthorizeManager: no lockout burn
			writePowerRefusal(w, r, http.StatusForbidden, "pin_required")
			return
		}
		approver, err := d.AuthSvc.AuthorizeManager(r.Context(), pin)
		if err != nil {
			if errors.Is(err, auth.ErrLockedOut) {
				writePowerRefusal(w, r, http.StatusTooManyRequests, "locked_out")
				return
			}
			writePowerRefusal(w, r, http.StatusForbidden, "pin_invalid")
			return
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
		detail := map[string]any{"platform": runtime.GOOS}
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
			go func() {
				defer logging.RecoverAndLog("power.close")
				powerSleep(powerDelay)
				if err := powerCloseFn(); err != nil {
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
