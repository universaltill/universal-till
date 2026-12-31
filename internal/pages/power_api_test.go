package pages

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/powerctl"
)

// powerHarness reuses the restart harness (manager mgr1, stubbed restart
// seams) and stubs the close/poweroff seams too.
type powerHarness struct {
	*tillRestartHarness
	closes, offs  atomic.Int32
	closeKind     powerctl.CloseKind
	offOK         bool
	offNotEnabled bool // poweroff grant not installed (ships OFF)
	offErr        error
}

func newPowerHarness(t *testing.T) *powerHarness {
	t.Helper()
	h := &powerHarness{tillRestartHarness: newTillRestartHarness(t), closeKind: powerctl.CloseProcess, offOK: true}
	if err := h.d.Settings.Set(t.Context(), "security.power_pin", "on"); err != nil {
		t.Fatal(err)
	}
	oldRS, oldRI, oldRF := powerRestartSupported, powerRestartInProcess, powerRestartFn
	oldCK, oldCF, oldOS, oldOF, oldAA, oldD, oldSl := powerCloseKind, powerCloseFn, powerOffSupported, powerOffFn, powerAfterAuth, powerDelay, powerSleep
	oldNE := powerOffNotEnabled
	powerOffNotEnabled = func() bool { return h.offNotEnabled }
	powerRestartSupported = func() bool { return true }
	powerRestartInProcess = func() bool { return false }
	powerRestartFn = func() { h.restarts.Add(1) }
	powerCloseKind = func() powerctl.CloseKind { return h.closeKind }
	powerCloseFn = func() error { h.closes.Add(1); return nil }
	powerOffSupported = func() bool { return h.offOK }
	powerOffFn = func() error { h.offs.Add(1); return h.offErr }
	powerSleep = func(time.Duration) {}
	t.Cleanup(func() {
		powerRestartSupported, powerRestartInProcess, powerRestartFn = oldRS, oldRI, oldRF
		powerCloseKind, powerCloseFn, powerOffSupported, powerOffFn, powerAfterAuth, powerDelay, powerSleep = oldCK, oldCF, oldOS, oldOF, oldAA, oldD, oldSl
		powerOffNotEnabled = oldNE
	})
	return h
}

func (h *powerHarness) do(method, path, pin string) *httptest.ResponseRecorder {
	form := url.Values{}
	if pin != "" {
		form.Set("manager_pin", pin)
	}
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.RemoteAddr = "127.0.0.1:50000" // the till's own screen
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = auth.WithUser(req, mgrUser)
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	return rec
}

func (h *powerHarness) act(action, pin string) *httptest.ResponseRecorder {
	return h.do(http.MethodPost, "/api/power/"+action, pin)
}

func (h *powerHarness) effects() int32 { return h.restarts.Load() + h.closes.Load() + h.offs.Load() }

var powerActions = []string{"restart", "close", "off"}

func TestPowerPINDefaultIsOffForEveryShopType(t *testing.T) {
	for _, tc := range []struct {
		shopType string
	}{
		{"cafe"}, {"service"}, {"retail"}, {"hospitality"},
		{"market_stall"}, {"other"}, {"unknown"}, {""},
	} {
		t.Run(tc.shopType, func(t *testing.T) {
			h := newPowerHarness(t)
			_ = h.d.Settings.Set(t.Context(), "security.power_pin", "")
			if tc.shopType != "" {
				_ = h.d.Settings.Set(t.Context(), "shop.type", tc.shopType)
			}
			if got := powerPINRequired(ownScreen(), h.d); got {
				t.Fatal("unset setting should not require a PIN")
			}
		})
	}
}

func TestPowerPINExplicitSettingWins(t *testing.T) {
	h := newPowerHarness(t)
	for _, tc := range []struct {
		value string
		want  bool
	}{{"on", true}, {"off", false}} {
		if err := h.d.Settings.Set(t.Context(), "security.power_pin", tc.value); err != nil {
			t.Fatal(err)
		}
		if got := powerPINRequired(ownScreen(), h.d); got != tc.want {
			t.Fatalf("%s: required=%v, want %v", tc.value, got, tc.want)
		}
	}
}

func TestPowerWithoutPINRequiresStaffSessionAndAuditsActor(t *testing.T) {
	for _, a := range powerActions {
		t.Run(a, func(t *testing.T) {
			h := newPowerHarness(t)
			_ = h.d.Settings.Set(t.Context(), "security.power_pin", "")
			rec := h.act(a, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("signed-in no-PIN action = %d: %s", rec.Code, rec.Body.String())
			}
			if !powerAuditHas(t, h, a, mgrUser.ID, false) {
				t.Fatal("audit missing actor or pin:false")
			}
		})
	}
}

func TestPowerNoSessionRefusedWhenPINDisabled(t *testing.T) {
	h := newPowerHarness(t)
	_ = h.d.Settings.Set(t.Context(), "security.power_pin", "")
	req := httptest.NewRequest(http.MethodPost, "/api/power/restart", nil)
	req.RemoteAddr = "127.0.0.1:50000" // the till's own screen
	req.Header.Set("Origin", "http://example.com")
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
		t.Fatalf("anonymous = %d", rec.Code)
	}
}

func TestPowerNoPINRefusesKioskAndBoardSessions(t *testing.T) {
	for _, role := range []string{"kiosk", "board"} {
		t.Run(role, func(t *testing.T) {
			h := newPowerHarness(t)
			_ = h.d.Settings.Set(t.Context(), "security.power_pin", "")
			u := mgrUser
			u.ID = "customer"
			u.Role = role
			req := httptest.NewRequest(http.MethodPost, "/api/power/restart", nil)
			req.RemoteAddr = "127.0.0.1:50000" // the till's own screen
			req = auth.WithUser(req, u)
			rec := httptest.NewRecorder()
			h.mux.ServeHTTP(rec, req)
			if rec.Code == http.StatusOK {
				t.Fatal("non-staff context started power action")
			}
		})
	}
}

func TestPowerNoPINStillHonorsBusyBlocker(t *testing.T) {
	h := newPowerHarness(t)
	_ = h.d.Settings.Set(t.Context(), "security.power_pin", "")
	scan(t, h.d)
	rec := h.act("restart", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("open sale = %d: %s", rec.Code, rec.Body.String())
	}
	if code, _ := envErr(t, rec); code != "sale_open" {
		t.Fatalf("code=%q", code)
	}
	if h.effects() != 0 {
		t.Fatal("power action ran with a live sale")
	}
}

func powerAuditHas(t *testing.T, h *powerHarness, action string, actor string, pin bool) bool {
	t.Helper()
	var gotActor, detail string
	err := h.d.Db.QueryRowContext(t.Context(), `SELECT actor_id, data_json FROM audit_log WHERE action=? ORDER BY created_at DESC LIMIT 1`, map[string]string{"restart": "till_restart", "close": "till_close", "off": "till_poweroff"}[action]).Scan(&gotActor, &detail)
	if err != nil {
		t.Fatal(err)
	}
	want := `"pin":false`
	if pin {
		want = `"pin":true`
	}
	return gotActor == actor && strings.Contains(detail, want)
}

func TestPower_PINRequired_AllActions_NoLockoutBurn(t *testing.T) {
	for _, a := range powerActions {
		t.Run(a, func(t *testing.T) {
			h := newPowerHarness(t)
			for i := 0; i < 6; i++ { // one more than the 5-failure budget
				rec := h.act(a, "")
				if rec.Code != http.StatusForbidden {
					t.Fatalf("blank PIN = %d: %s", rec.Code, rec.Body.String())
				}
				if code, msg := envErr(t, rec); code != "pin_required" || msg == "" || strings.HasPrefix(msg, "power.") {
					t.Fatalf("code=%q msg=%q", code, msg)
				}
			}
			if h.effects() != 0 || tillRestarting() {
				t.Fatal("action ran without a PIN")
			}
			h.authorizeStillWorks(t)
		})
	}
}

func TestPower_WrongPINAndLockout(t *testing.T) {
	for _, a := range powerActions {
		t.Run(a, func(t *testing.T) {
			h := newPowerHarness(t)
			rec := h.act(a, "000000")
			if rec.Code != http.StatusForbidden {
				t.Fatalf("wrong PIN = %d", rec.Code)
			}
			if code, _ := envErr(t, rec); code != "pin_invalid" {
				t.Fatalf("code = %q", code)
			}
			for i := 0; i < 5; i++ {
				_, _ = h.d.AuthSvc.AuthorizeManager(t.Context(), "000000")
			}
			rec = h.act(a, tillRestartTestPIN)
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("locked out = %d", rec.Code)
			}
			if h.effects() != 0 || tillRestarting() {
				t.Fatal("action ran on a wrong PIN or a lockout")
			}
		})
	}
}

func TestPowerCashierPINHasPowerSpecificRefusalAndCountsTowardLockout(t *testing.T) {
	h := newPowerHarness(t)
	if err := h.d.Settings.Set(t.Context(), "security.power_pin", "on"); err != nil {
		t.Fatal(err)
	}
	cashPin := "314159"
	hash, err := auth.HashPIN(cashPin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.d.Db.ExecContext(t.Context(), `INSERT INTO users(id,username,display_name,pin_hash,role,is_active) VALUES('cash','cash','Cashier',?,'cashier',1)`, hash); err != nil {
		t.Fatal(err)
	}
	rec := h.act("close", cashPin)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cashier PIN=%d: %s", rec.Code, rec.Body.String())
	}
	if code, msg := envErr(t, rec); code != "pin_not_authorized" || msg != "This PIN is right, but this person may not close the till. Use a manager's PIN." {
		t.Fatalf("code=%q message=%q", code, msg)
	}
	for i := 0; i < 4; i++ {
		_, _ = h.d.AuthSvc.AuthorizeManager(t.Context(), "000000")
	}
	rec = h.act("close", cashPin)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("fifth failure did not lock out: %d %s", rec.Code, rec.Body.String())
	}
}

func TestPower_RefusedWhileBusy_AllActions(t *testing.T) {
	cases := []struct {
		name, code string
		arrange    func(t *testing.T, h *powerHarness)
	}{
		{"sale", "sale_open", func(t *testing.T, h *powerHarness) { scan(t, h.d) }},
		{"shift close", "shift_closing", func(t *testing.T, h *powerHarness) {
			shiftCloseInFlight.Add(1)
			t.Cleanup(func() { shiftCloseInFlight.Add(-1) })
		}},
		{"payment", "payment_in_flight", func(t *testing.T, h *powerHarness) {
			if !h.d.Engine.TryBeginTender() {
				t.Fatal("claim")
			}
			t.Cleanup(h.d.Engine.EndTender)
		}},
		{"fiscal check", "fiscal_busy", func(t *testing.T, h *powerHarness) {
			fiscalStatusBusy.Lock()
			t.Cleanup(fiscalStatusBusy.Unlock)
		}},
	}
	for _, c := range cases {
		for _, a := range powerActions {
			t.Run(c.name+"/"+a, func(t *testing.T) {
				h := newPowerHarness(t)
				c.arrange(t, h)
				rec := h.act(a, tillRestartTestPIN)
				if rec.Code != http.StatusConflict {
					t.Fatalf("= %d: %s", rec.Code, rec.Body.String())
				}
				code, msg := envErr(t, rec)
				if code != c.code || msg == "" || strings.HasPrefix(msg, "power.") {
					t.Fatalf("code=%q msg=%q, want %q with a translated message", code, msg, c.code)
				}
				if strings.Contains(strings.ToLower(msg), "restart") {
					t.Fatalf("busy message is restart-only wording for %s: %q", a, msg)
				}
				if h.effects() != 0 || tillRestarting() {
					t.Fatal("effect or flag after a refusal")
				}
				h.authorizeStillWorks(t) // the PIN was never spent
			})
		}
	}
}

func TestPower_SaleStartedAfterPINCaughtBySecondCheck(t *testing.T) {
	for _, a := range powerActions {
		t.Run(a, func(t *testing.T) {
			h := newPowerHarness(t)
			powerAfterAuth = func() { scan(t, h.d) }
			rec := h.act(a, tillRestartTestPIN)
			if rec.Code != http.StatusConflict {
				t.Fatalf("= %d: %s", rec.Code, rec.Body.String())
			}
			if code, _ := envErr(t, rec); code != "sale_open" {
				t.Fatalf("code = %q", code)
			}
			if h.effects() != 0 || tillRestarting() {
				t.Fatal("effect or flag after the second check refused")
			}
		})
	}
}

func TestPower_RestartIdleAcceptedAuditsOnce(t *testing.T) {
	h := newPowerHarness(t)
	rec := h.act("restart", tillRestartTestPIN)
	if rec.Code != http.StatusOK {
		t.Fatalf("= %d: %s", rec.Code, rec.Body.String())
	}
	if h.restarts.Load() != 1 || h.closes.Load() != 0 || h.offs.Load() != 0 {
		t.Fatalf("effects restart=%d close=%d off=%d", h.restarts.Load(), h.closes.Load(), h.offs.Load())
	}
	if n := auditCount(t, h.d.Db, "till_restart"); n != 1 {
		t.Fatalf("audit rows = %d", n)
	}
	if !tillRestarting() {
		t.Fatal("going-down flag not set (basket edits would not be refused)")
	}
	// A second accepted request while going down is refused.
	if code, _ := envErr(t, h.act("close", tillRestartTestPIN)); code != "restart_in_progress" {
		t.Fatalf("second action code = %q", code)
	}
}

func TestPower_CloseAcceptedAuditsAndStopsOnce(t *testing.T) {
	h := newPowerHarness(t)
	done := make(chan struct{})
	powerCloseFn = func() error { h.closes.Add(1); close(done); return nil }
	rec := h.act("close", tillRestartTestPIN)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"closing":true`) {
		t.Fatalf("= %d: %s", rec.Code, rec.Body.String())
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("close was not called after the response")
	}
	if h.closes.Load() != 1 || h.restarts.Load() != 0 || h.offs.Load() != 0 {
		t.Fatal("wrong effects")
	}
	if n := auditCount(t, h.d.Db, "till_close"); n != 1 {
		t.Fatalf("audit rows = %d", n)
	}
}

func TestPower_CloseFailureClearsFlag(t *testing.T) {
	h := newPowerHarness(t)
	done := make(chan struct{})
	powerCloseFn = func() error { defer close(done); return errors.New("boom") }
	if rec := h.act("close", tillRestartTestPIN); rec.Code != http.StatusOK {
		t.Fatalf("= %d", rec.Code)
	}
	<-done
	deadline := time.Now().Add(2 * time.Second)
	for tillRestarting() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if tillRestarting() {
		t.Fatal("a failed close left the basket locked")
	}
}

// The close runs a moment after its answer. It must use what stood when it was
// accepted: read late, it met the stubs of whichever test ran by then (a close
// nobody there asked for, or a second close of a channel).
func TestPower_CloseUsesWhatStoodWhenAccepted(t *testing.T) {
	h := newPowerHarness(t)
	gate, own, late := make(chan struct{}), make(chan bool, 2), errors.New("late")
	powerSleep = func(time.Duration) { <-gate }
	powerCloseFn = func() error { own <- true; return nil }
	if rec := h.act("close", tillRestartTestPIN); rec.Code != http.StatusOK {
		t.Fatalf("= %d", rec.Code)
	}
	powerCloseFn = func() error { own <- false; return late } // the next test's
	close(gate)
	if !<-own {
		t.Fatal("the close used what was set after it was accepted")
	}
}

func TestPower_OffAcceptedAudits(t *testing.T) {
	h := newPowerHarness(t)
	rec := h.act("off", tillRestartTestPIN)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"powering_off":true`) {
		t.Fatalf("= %d: %s", rec.Code, rec.Body.String())
	}
	if h.offs.Load() != 1 || h.restarts.Load() != 0 || h.closes.Load() != 0 {
		t.Fatal("wrong effects")
	}
	if n := auditCount(t, h.d.Db, "till_poweroff"); n != 1 {
		t.Fatalf("audit rows = %d", n)
	}
}

func TestPower_OffRefusedByOSClearsFlag(t *testing.T) {
	h := newPowerHarness(t)
	h.offErr = errors.New("sudo: a password is required")
	rec := h.act("off", tillRestartTestPIN)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("= %d: %s", rec.Code, rec.Body.String())
	}
	code, msg := envErr(t, rec)
	if code != "failed" || strings.Contains(msg, "sudo") {
		t.Fatalf("code=%q msg=%q (OS detail must stay in the log)", code, msg)
	}
	if tillRestarting() {
		t.Fatal("flag left set after the OS refused")
	}
}

func TestPower_CapabilityGating(t *testing.T) {
	t.Run("off unsupported is 503, nothing runs, PIN not spent", func(t *testing.T) {
		h := newPowerHarness(t)
		h.offOK = false
		rec := h.act("off", tillRestartTestPIN)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("= %d", rec.Code)
		}
		if code, _ := envErr(t, rec); code != "unsupported" {
			t.Fatalf("code = %q", code)
		}
		if h.offs.Load() != 0 || tillRestarting() {
			t.Fatal("ran")
		}
		h.authorizeStillWorks(t)
	})
	t.Run("close unsupported is 503", func(t *testing.T) {
		h := newPowerHarness(t)
		h.closeKind = powerctl.CloseNone
		if rec := h.act("close", tillRestartTestPIN); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("= %d", rec.Code)
		}
		if h.closes.Load() != 0 {
			t.Fatal("ran")
		}
	})
	t.Run("restart unsupported is 503", func(t *testing.T) {
		h := newPowerHarness(t)
		powerRestartSupported = func() bool { return false }
		if rec := h.act("restart", tillRestartTestPIN); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("= %d", rec.Code)
		}
	})
}

func TestPowerPanel_RendersOnlyWhatTheDeviceCanDo(t *testing.T) {
	get := func(h *powerHarness) string {
		rec := h.do(http.MethodGet, "/ui/power-panel", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("panel = %d", rec.Code)
		}
		return rec.Body.String()
	}
	t.Run("everything", func(t *testing.T) {
		b := get(newPowerHarness(t))
		for _, want := range []string{`data-testid="power-restart"`, `data-testid="power-close"`, `data-testid="power-off"`, `data-testid="power-pin"`} {
			if !strings.Contains(b, want) {
				t.Fatalf("missing %s", want)
			}
		}
		if strings.Contains(b, "hold its power button") {
			t.Fatal("Android close wording shown on a desktop device")
		}
	})
	t.Run("no poweroff (Android, Windows, macOS, no grant)", func(t *testing.T) {
		h := newPowerHarness(t)
		h.offOK = false
		b := get(h)
		if strings.Contains(b, `data-testid="power-off"`) || strings.Contains(b, "Turn off the device") {
			t.Fatal("Turn off the device offered where the OS does not allow it")
		}
		if !strings.Contains(b, `data-testid="power-restart"`) {
			t.Fatal("restart missing")
		}
	})
	t.Run("grant not installed: Turn off is not offered, the reason is shown, restart still works", func(t *testing.T) {
		h := newPowerHarness(t)
		h.offOK, h.offNotEnabled = false, true
		b := get(h)
		if strings.Contains(b, `data-testid="power-off"`) {
			t.Fatal("Turn off the device offered without the grant")
		}
		if !strings.Contains(b, `data-testid="power-off-unavailable"`) {
			t.Fatal("no reason shown for the missing Turn off the device")
		}
		if !strings.Contains(b, `data-testid="power-restart"`) || !strings.Contains(b, `data-testid="power-close"`) {
			t.Fatal("restart/close must stay available without the poweroff grant")
		}
		if rec := h.act("off", tillRestartTestPIN); rec.Code == http.StatusOK || h.offs.Load() != 0 {
			t.Fatalf("POST off without the grant = %d, offs = %d", rec.Code, h.offs.Load())
		}
	})
	t.Run("no reason note where the grant is not the cause", func(t *testing.T) {
		h := newPowerHarness(t)
		h.offOK = false
		if strings.Contains(get(h), `data-testid="power-off-unavailable"`) {
			t.Fatal("grant note shown on a device where the grant is not the cause")
		}
	})
	t.Run("android native close says the tablet is turned off with its own button", func(t *testing.T) {
		h := newPowerHarness(t)
		h.offOK = false
		h.closeKind = powerctl.CloseNative
		if b := get(h); !strings.Contains(b, "hold its power button") {
			t.Fatal("Android close hint missing")
		}
	})
	t.Run("nothing available", func(t *testing.T) {
		h := newPowerHarness(t)
		h.offOK, h.closeKind = false, powerctl.CloseNone
		powerRestartSupported = func() bool { return false }
		b := get(h)
		if strings.Contains(b, "data-power-action") || !strings.Contains(b, `data-testid="power-none"`) {
			t.Fatal("expected no buttons and the none note")
		}
	})
}

func TestPowerPanelHidesPINWhenResolvedOff(t *testing.T) {
	h := newPowerHarness(t)
	_ = h.d.Settings.Set(t.Context(), "security.power_pin", "off")
	rec := h.do(http.MethodGet, "/ui/power-panel", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("panel=%d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, `data-testid="power-pin"`) {
		t.Fatal("PIN field rendered when PIN setting is unset")
	}
	if !strings.Contains(body, `data-confirm-q=`) {
		t.Fatal("named confirmation missing")
	}
}

func TestSessionChip_PowerButtonNextToLock(t *testing.T) {
	h := newPowerHarness(t)
	rec := h.do(http.MethodGet, "/ui/session-chip", "")
	b := rec.Body.String()
	lock, power := strings.Index(b, `btn-lock`), strings.Index(b, `data-testid="nav-power"`)
	if lock < 0 || power < 0 || power < lock {
		t.Fatalf("Power button not after Lock in the session chip (lock=%d power=%d)", lock, power)
	}
}

// Review 2026-12-21 #5: a page on another origin must not be able to drive a
// power action, even with a valid manager PIN (a forged form post carries
// Origin / Sec-Fetch-Site). Refused before anything else runs.
func TestPower_CrossOriginRefused(t *testing.T) {
	for _, a := range powerActions {
		t.Run(a, func(t *testing.T) {
			for _, hdr := range []map[string]string{
				{"Origin": "https://evil.example"},
				{"Sec-Fetch-Site": "cross-site"},
				{"Sec-Fetch-Site": "same-site"},
			} {
				h := newPowerHarness(t)
				form := url.Values{"manager_pin": {tillRestartTestPIN}}
				req := httptest.NewRequest(http.MethodPost, "/api/power/"+a, strings.NewReader(form.Encode()))
				req.RemoteAddr = "127.0.0.1:50000" // the till's own screen
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				for k, v := range hdr {
					req.Header.Set(k, v)
				}
				rec := httptest.NewRecorder()
				h.mux.ServeHTTP(rec, auth.WithUser(req, mgrUser))
				if rec.Code != http.StatusForbidden {
					t.Fatalf("%v: got %d, want 403: %s", hdr, rec.Code, rec.Body.String())
				}
				if code, msg := envErr(t, rec); code != "cross_origin" || msg == "" || strings.HasPrefix(msg, "power.") {
					t.Fatalf("%v: code=%q msg=%q", hdr, code, msg)
				}
				if h.effects() != 0 || tillRestarting() {
					t.Fatalf("%v: a cross-origin request ran the action", hdr)
				}
			}
		})
	}
	// The till's own page (same origin) still works.
	h := newPowerHarness(t)
	form := url.Values{"manager_pin": {tillRestartTestPIN}}
	req := httptest.NewRequest(http.MethodPost, "/api/power/restart", strings.NewReader(form.Encode()))
	req.RemoteAddr = "127.0.0.1:50000" // the till's own screen
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://"+req.Host)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, auth.WithUser(req, mgrUser))
	if rec.Code != http.StatusOK || h.restarts.Load() != 1 {
		t.Fatalf("same-origin restart = %d (restarts %d): %s", rec.Code, h.restarts.Load(), rec.Body.String())
	}
}

// Review 2026-12-21 #6: the PIN is read from the POST body only. A PIN in the
// query string (which ends up in logs, history and Referer) is ignored.
func TestPower_QueryStringPINIgnored(t *testing.T) {
	for _, a := range powerActions {
		t.Run(a, func(t *testing.T) {
			h := newPowerHarness(t)
			req := httptest.NewRequest(http.MethodPost, "/api/power/"+a+"?manager_pin="+tillRestartTestPIN, strings.NewReader(""))
			req.RemoteAddr = "127.0.0.1:50000" // the till's own screen
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			rec := httptest.NewRecorder()
			h.mux.ServeHTTP(rec, auth.WithUser(req, mgrUser))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("query-string PIN = %d, want 403: %s", rec.Code, rec.Body.String())
			}
			if code, _ := envErr(t, rec); code != "pin_required" {
				t.Fatalf("code = %q, want pin_required", code)
			}
			if h.effects() != 0 || tillRestarting() {
				t.Fatal("a query-string PIN ran the action")
			}
		})
	}
}

// Review 2026-12-21 #9: a demo till denies GET /ui/power-panel, so the Power
// button would open an empty panel. The chip does not draw it in demo mode,
// and the panel shows the generic error when its fragment request fails.
func TestSessionChip_NoPowerButtonInDemo(t *testing.T) {
	h := newPowerHarness(t)
	h.d.Cfg.Demo = true
	b := h.do(http.MethodGet, "/ui/session-chip", "").Body.String()
	if !strings.Contains(b, "btn-lock") {
		t.Fatalf("demo chip lost Lock: %s", b)
	}
	if strings.Contains(b, `data-testid="nav-power"`) || strings.Contains(b, "/ui/power-panel") {
		t.Fatalf("demo chip still draws the Power button (its panel is denied in demo): %s", b)
	}
}

func TestPowerPanel_FragmentErrorShowsGenericMessage(t *testing.T) {
	chdirRoot(t)
	base, err := os.ReadFile("web/ui/layouts/base.html")
	if err != nil {
		t.Fatal(err)
	}
	dlg := regexp.MustCompile(`<dialog id="power-panel"[^>]*>`).FindString(string(base))
	if !strings.Contains(dlg, `data-t-error="{{ T "power.error.generic" }}"`) {
		t.Fatalf("#power-panel does not carry the power.error.generic string for a failed fragment load: %s", dlg)
	}
	js, err := os.ReadFile("web/public/power-panel.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"htmx:responseError", "htmx:sendError", "data-t-error"} {
		if !strings.Contains(string(js), want) {
			t.Errorf("power-panel.js does not handle a failed panel load (missing %q)", want)
		}
	}
}

func ownScreen() *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "127.0.0.1:50000"
	return r
}

// With the PIN switched off, a kiosk and another device on the network still need
// one. The panel shows the field exactly when the action asks for it.
func TestPowerPIN_PanelAndActionAgree(t *testing.T) {
	for _, tc := range []struct {
		name, mode, remote string
		pin                bool
	}{
		{"till", "", "127.0.0.1:50000", false},
		{"till over IPv6", "", "[::1]:50000", false},
		{"kiosk", "self_order", "127.0.0.1:50000", true},
		{"phone on the network", "", "192.168.1.20:50000", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newPowerHarness(t)
			for k, v := range map[string]string{"security.power_pin": "off", "display.mode": tc.mode} {
				if err := h.d.Settings.Set(t.Context(), k, v); err != nil {
					t.Fatal(err)
				}
			}
			send := func(method, path, pin string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(method, path, strings.NewReader(url.Values{"manager_pin": {pin}}.Encode()))
				req.RemoteAddr = tc.remote
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Set("Origin", "http://example.com")
				rec := httptest.NewRecorder()
				h.mux.ServeHTTP(rec, auth.WithUser(req, mgrUser))
				return rec
			}
			if got := strings.Contains(send(http.MethodGet, "/ui/power-panel", "").Body.String(), `data-testid="power-pin"`); got != tc.pin {
				t.Fatalf("PIN field shown = %v, want %v", got, tc.pin)
			}
			if rec := send(http.MethodPost, "/api/power/restart", ""); (rec.Code == http.StatusForbidden) != tc.pin {
				t.Fatalf("without a PIN: %d %s", rec.Code, rec.Body.String())
			}
			if !tc.pin {
				return
			}
			if rec := send(http.MethodPost, "/api/power/restart", tillRestartTestPIN); rec.Code != http.StatusOK {
				t.Fatalf("with a manager PIN: %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}
