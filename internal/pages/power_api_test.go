package pages

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	closes, offs atomic.Int32
	closeKind    powerctl.CloseKind
	offOK        bool
	offErr       error
}

func newPowerHarness(t *testing.T) *powerHarness {
	t.Helper()
	h := &powerHarness{tillRestartHarness: newTillRestartHarness(t), closeKind: powerctl.CloseProcess, offOK: true}
	oldRS, oldRI, oldRF := powerRestartSupported, powerRestartInProcess, powerRestartFn
	oldCK, oldCF, oldOS, oldOF, oldAA, oldD, oldSl := powerCloseKind, powerCloseFn, powerOffSupported, powerOffFn, powerAfterAuth, powerDelay, powerSleep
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
	})
	return h
}

func (h *powerHarness) do(method, path, pin string) *httptest.ResponseRecorder {
	form := url.Values{}
	if pin != "" {
		form.Set("manager_pin", pin)
	}
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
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

func TestSessionChip_PowerButtonNextToLock(t *testing.T) {
	h := newPowerHarness(t)
	rec := h.do(http.MethodGet, "/ui/session-chip", "")
	b := rec.Body.String()
	lock, power := strings.Index(b, `btn-lock`), strings.Index(b, `data-testid="nav-power"`)
	if lock < 0 || power < 0 || power < lock {
		t.Fatalf("Power button not after Lock in the session chip (lock=%d power=%d)", lock, power)
	}
}
