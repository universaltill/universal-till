package pages

import (
	"encoding/json"
	"errors"
	"net/http"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/cardreaders"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/devicepay"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/procrestart"
)

// "Restart the till" (ut-docs#8118): Settings > Display. A manager restarts
// the till host through internal/procrestart (re-exec on Linux/macOS, the
// registered in-process restarter on Android). Never a data wipe.

// Test seams.
var (
	tillRestartFn        = procrestart.Restart
	tillRestartSupported = procrestart.Supported
	tillRestartInProcess = procrestart.InProcess
	tillRestartNow       = time.Now
	// tillRestartAfterAuth runs right after the PIN check and before the
	// second busy check, so a test can start a sale in that window.
	tillRestartAfterAuth = func() {}
)

// tillRestartingSince is the unix-nano time a restart was accepted; 0 = none.
var tillRestartingSince atomic.Int64

// tillRestartingTTL outlasts procrestart's 2-minute readiness wait: a restart
// abandoned there can never lock the basket for good.
const tillRestartingTTL = 3 * time.Minute

// tillRestarting reports whether an accepted restart is under way.
func tillRestarting() bool {
	since := tillRestartingSince.Load()
	return since != 0 && tillRestartNow().Sub(time.Unix(0, since)) < tillRestartingTTL
}

// beginTillRestart claims the restart (CAS); false while another is under way.
func beginTillRestart() bool {
	for {
		cur := tillRestartingSince.Load()
		if cur != 0 && tillRestartNow().Sub(time.Unix(0, cur)) < tillRestartingTTL {
			return false
		}
		if tillRestartingSince.CompareAndSwap(cur, tillRestartNow().UnixNano()) {
			return true
		}
	}
}

func endTillRestart() { tillRestartingSince.Store(0) }

// tillRestartRefusesEdit runs right AFTER a successful d.Engine.BeginBasketEdit
// on every cashier basket mutation: when a restart was accepted it releases
// the edit and reports true, so the caller refuses. Checking after the claim
// (not before) closes the race with the restart handler, which sets the flag
// and then re-checks tillRestartBlocker (BasketEditActive): either the edit
// sees the flag, or the restart sees the edit — never neither.
func tillRestartRefusesEdit(d *common.Deps) bool {
	if !tillRestarting() {
		powerUpdateStop(errPowerSaleStarted)
		return false
	}
	d.Engine.EndBasketEdit()
	return true
}

// eodInFlight counts end-of-day runs (the button and the nightly one). The
// nightly one is no request, so only this counter shows it (ut-docs#8701).
var eodInFlight atomic.Int32

// tillRestartBlocker names why a restart must wait ("" = idle), first match
// wins. It is the same idle notion as autoUpdateBusy plus payment, end of day
// and signer activity.
func tillRestartBlocker(d *common.Deps) string {
	if why := tillSaleBlocker(d); why != "" {
		return why
	}
	if eodInFlight.Load() > 0 {
		return "eod_running"
	}
	if !fiscalStatusBusy.TryLock() {
		return "fiscal_busy"
	}
	fiscalStatusBusy.Unlock()
	if autoUpdateBusy(d) { // a condition added there later is never missed
		return "sale_open"
	}
	return ""
}

// tillSaleBlocker is the selling part of tillRestartBlocker: a payment, a
// basket or an order that is live on this till ("" = none). A parked order is
// not live; once resumed it is, also with only "add by hand" lines. The terms
// change notice uses it too (termsNoticeBusy).
func tillSaleBlocker(d *common.Deps) string {
	switch {
	case shiftCloseInFlight.Load() > 0:
		return "shift_closing"
	case d.Engine.TenderInFlight(),
		cardreaders.SharedInFlight().Len() > 0,
		devicepay.CollectActive(),
		d.KioskEngine != nil && d.KioskEngine.TenderInFlight():
		return "payment_in_flight"
	case d.Engine.HasItemsOrByHand(), d.Engine.BasketEditActive():
		return "sale_open"
	case d.KioskEngine != nil && d.KioskEngine.HasItemsOrByHand():
		return "kiosk_order_open"
	case d.SelfOrderSessions.HasItems():
		return "table_order_open"
	}
	return ""
}

// tillRestartMessageKey maps a refusal code to its English-keyed message.
var tillRestartMessageKey = map[string]string{
	"unsupported":         "settings.display.till_restart_unsupported",
	"restart_in_progress": "settings.display.till_restart_in_progress",
	"pin_required":        "settings.display.till_restart_pin_required",
	"pin_invalid":         "settings.display.till_restart_pin_invalid",
	"locked_out":          "auth.error.locked",
	"sale_open":           "settings.display.till_restart_refused_sale_open",
	"kiosk_order_open":    "settings.display.till_restart_refused_kiosk_order_open",
	"table_order_open":    "settings.display.till_restart_refused_table_order_open",
	"shift_closing":       "settings.display.till_restart_refused_shift_closing",
	"payment_in_flight":   "settings.display.till_restart_refused_payment_in_flight",
	"fiscal_busy":         "settings.display.till_restart_refused_fiscal_busy",
	"eod_running":         "power.refused.eod_running",
}

func writeTillRestartJSON(w http.ResponseWriter, status int, data, errv any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "error": errv})
}

func writeTillRestartRefusal(w http.ResponseWriter, r *http.Request, status int, code string) {
	msg := httpx.T(httpx.ResolveLocale(w, r), tillRestartMessageKey[code])
	writeTillRestartJSON(w, status, nil, map[string]string{"code": code, "message": msg})
}

// writeTillRestarting refuses a basket mutation while the till restarts.
func writeTillRestarting(w http.ResponseWriter, r *http.Request) {
	msg := httpx.T(httpx.ResolveLocale(w, r), "pos.basket.till_restarting")
	w.Header().Set("HX-Reswap", "none")
	writeTillRestartJSON(w, http.StatusConflict, nil, map[string]string{"code": "till_restarting", "message": msg})
}

func registerTillRestart(mux *http.ServeMux, d *common.Deps, posRepo *data.POSRepo) {
	// pages.Init re-runs on an Android in-process restart (app.Run -> Init
	// -> registerSettings) while package vars survive: start the new
	// instance clear. The TTL is the backstop where this does not run.
	endTillRestart()

	mux.HandleFunc("POST /api/settings/till-restart", func(w http.ResponseWriter, r *http.Request) {
		if !tillRestartSupported() {
			writeTillRestartRefusal(w, r, http.StatusServiceUnavailable, "unsupported")
			return
		}
		if tillRestarting() {
			writeTillRestartRefusal(w, r, http.StatusConflict, "restart_in_progress")
			return
		}
		// Before the PIN, so a refusal never spends an attempt.
		if code := tillRestartBlocker(d); code != "" {
			writeTillRestartRefusal(w, r, http.StatusConflict, code)
			return
		}
		// Body only (PostForm): a query-string PIN is ignored.
		_ = r.ParseForm()
		pin := strings.TrimSpace(r.PostForm.Get("manager_pin"))
		if pin == "" { // never reaches AuthorizeManager: no lockout burn
			writeTillRestartRefusal(w, r, http.StatusForbidden, "pin_required")
			return
		}
		approver, err := d.AuthSvc.AuthorizeManager(r.Context(), pin)
		if err != nil {
			if errors.Is(err, auth.ErrLockedOut) {
				writeTillRestartRefusal(w, r, http.StatusTooManyRequests, "locked_out")
				return
			}
			writeTillRestartRefusal(w, r, http.StatusForbidden, "pin_invalid")
			return
		}
		tillRestartAfterAuth()
		if !beginTillRestart() {
			writeTillRestartRefusal(w, r, http.StatusConflict, "restart_in_progress")
			return
		}
		// Flag first, then re-check: a basket edit that starts now is
		// refused (basketEdit), one that started before is seen here.
		if code := tillRestartBlocker(d); code != "" {
			endTillRestart()
			writeTillRestartRefusal(w, r, http.StatusConflict, code)
			return
		}
		mech := "reexec"
		if tillRestartInProcess() {
			mech = "in_process"
		}
		if err := posRepo.InsertAudit(r.Context(), nil, approver.ID, "settings", "-", "till_restart",
			map[string]any{"mechanism": mech, "platform": runtime.GOOS}, time.Now().UTC().Format(time.RFC3339), ""); err != nil {
			logging.L().Errorf("till-restart audit: %v", err)
		}
		tillRestartFn()
		writeTillRestartJSON(w, http.StatusOK, map[string]any{"restarting": true, "mechanism": mech}, nil)
	})

	// The poller tells the old process (true) from the new one (false);
	// /healthz carries no boot identity.
	mux.HandleFunc("GET /api/settings/till-restart/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		writeTillRestartJSON(w, http.StatusOK, map[string]any{"restarting": tillRestarting()}, nil)
	})
}
