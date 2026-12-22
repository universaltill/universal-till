package pages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/cardreaders"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

const tillRestartTestPIN = "482913"

// tillRestartHarness wires full-auth deps with one manager (mgr1) and stubs
// every restart seam; cleanup restores them and clears the flag.
type tillRestartHarness struct {
	mux      *http.ServeMux
	d        *common.Deps
	restarts atomic.Int32
}

func newTillRestartHarness(t *testing.T) *tillRestartHarness {
	t.Helper()
	t.Setenv("UT_AUTH", "")
	mux, _, d := newFullAuthDeps(t)
	hash, err := auth.HashPIN(tillRestartTestPIN)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Db.ExecContext(t.Context(),
		`INSERT INTO users(id,username,display_name,pin_hash,role,is_active) VALUES('mgr1','mgr1','Manager One',?,'manager',1)`, hash); err != nil {
		t.Fatal(err)
	}
	// A resolver that knows ABC, so scan(t, d) really fills the basket.
	d.Engine = pos.NewServiceWithResolver(pos.Config{}, stubResolver{"ABC": {SKU: "ABC", Name: "Apple", Qty: 1, PriceCents: 100, ItemID: "itm1"}})
	h := &tillRestartHarness{mux: mux, d: d}
	oldFn, oldSup, oldIn, oldNow, oldAfter := tillRestartFn, tillRestartSupported, tillRestartInProcess, tillRestartNow, tillRestartAfterAuth
	tillRestartFn = func() { h.restarts.Add(1) }
	tillRestartSupported = func() bool { return true }
	tillRestartInProcess = func() bool { return false }
	endTillRestart()
	t.Cleanup(func() {
		tillRestartFn, tillRestartSupported, tillRestartInProcess, tillRestartNow, tillRestartAfterAuth = oldFn, oldSup, oldIn, oldNow, oldAfter
		endTillRestart()
	})
	return h
}

func (h *tillRestartHarness) post(pin string) *httptest.ResponseRecorder {
	form := url.Values{}
	if pin != "" {
		form.Set("manager_pin", pin)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/settings/till-restart", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = auth.WithUser(req, mgrUser)
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	return rec
}

// lockoutBudgetIntact proves no failed attempt was burned: after the
// device-wide 5-failure budget would have been spent, the right PIN works.
func (h *tillRestartHarness) authorizeStillWorks(t *testing.T) {
	t.Helper()
	if _, err := h.d.AuthSvc.AuthorizeManager(t.Context(), tillRestartTestPIN); err != nil {
		t.Fatalf("AuthorizeManager now fails (a PIN attempt was spent): %v", err)
	}
}

func envErr(t *testing.T, rec *httptest.ResponseRecorder) (code, message string) {
	t.Helper()
	var env struct {
		Data  map[string]any `json:"data"`
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("not the JSON envelope: %q", rec.Body.String())
	}
	if env.Error == nil {
		return "", ""
	}
	return env.Error.Code, env.Error.Message
}

func TestTillRestart_BlankPINRefusedWithoutAuthorize(t *testing.T) {
	h := newTillRestartHarness(t)
	// Six blanks: one more than the 5-failure lockout budget; none may burn it.
	for i := 0; i < 6; i++ {
		rec := h.post("")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("blank PIN = %d, want 403: %s", rec.Code, rec.Body.String())
		}
		if code, _ := envErr(t, rec); code != "pin_required" {
			t.Fatalf("code = %q", code)
		}
	}
	if h.restarts.Load() != 0 {
		t.Fatal("restart called")
	}
	h.authorizeStillWorks(t)
}

func TestTillRestart_WrongPIN403_NoAuditNoRestart(t *testing.T) {
	h := newTillRestartHarness(t)
	rec := h.post("000000")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("wrong PIN = %d: %s", rec.Code, rec.Body.String())
	}
	if code, msg := envErr(t, rec); code != "pin_invalid" || msg == "" {
		t.Fatalf("code=%q msg=%q", code, msg)
	}
	if h.restarts.Load() != 0 || tillRestarting() {
		t.Fatal("restart scheduled on a wrong PIN")
	}
	if n := auditCount(t, h.d.Db, "till_restart"); n != 0 {
		t.Fatalf("audit rows = %d", n)
	}
}

func TestTillRestart_LockedOut429(t *testing.T) {
	h := newTillRestartHarness(t)
	for i := 0; i < 5; i++ {
		_, _ = h.d.AuthSvc.AuthorizeManager(t.Context(), "000000")
	}
	rec := h.post(tillRestartTestPIN)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("locked out = %d: %s", rec.Code, rec.Body.String())
	}
	if code, _ := envErr(t, rec); code != "locked_out" {
		t.Fatalf("code = %q", code)
	}
	if h.restarts.Load() != 0 || auditCount(t, h.d.Db, "till_restart") != 0 {
		t.Fatal("restart or audit on lockout")
	}
}

func TestTillRestart_RefusedBeforePIN_Table(t *testing.T) {
	cases := []struct {
		name, code string
		arrange    func(t *testing.T, d *common.Deps)
	}{
		{"cashier basket", "sale_open", func(t *testing.T, d *common.Deps) { scan(t, d) }},
		{"kiosk basket", "kiosk_order_open", func(t *testing.T, d *common.Deps) {
			d.KioskEngine = pos.NewServiceWithResolver(pos.Config{}, stubResolver{"ABC": {SKU: "ABC", Name: "Apple", Qty: 1, PriceCents: 100, ItemID: "i1"}})
			if _, err := d.KioskEngine.Scan("ABC"); err != nil {
				t.Fatal(err)
			}
		}},
		{"table order", "table_order_open", func(t *testing.T, d *common.Deps) {
			d.SelfOrderSessions = pos.NewSessionBasketManager(func() *pos.Service {
				return pos.NewServiceWithResolver(pos.Config{}, stubResolver{"ABC": {SKU: "ABC", Name: "Apple", Qty: 1, PriceCents: 100, ItemID: "i1"}})
			})
			_, svc, ok := d.SelfOrderSessions.Create()
			if !ok {
				t.Fatal("create session")
			}
			if _, err := svc.Scan("ABC"); err != nil {
				t.Fatal(err)
			}
		}},
		{"shift close", "shift_closing", func(t *testing.T, d *common.Deps) {
			shiftCloseInFlight.Add(1)
			t.Cleanup(func() { shiftCloseInFlight.Add(-1) })
		}},
		{"cashier tender", "payment_in_flight", func(t *testing.T, d *common.Deps) {
			if !d.Engine.TryBeginTender() {
				t.Fatal("claim")
			}
			t.Cleanup(d.Engine.EndTender)
		}},
		{"card reader", "payment_in_flight", func(t *testing.T, d *common.Deps) {
			cardreaders.SharedInFlight().Acquire("rdr-8118")
			t.Cleanup(func() { cardreaders.SharedInFlight().Release("rdr-8118") })
		}},
		{"fiscal lock", "fiscal_busy", func(t *testing.T, d *common.Deps) {
			fiscalStatusBusy.Lock()
			t.Cleanup(fiscalStatusBusy.Unlock)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newTillRestartHarness(t)
			c.arrange(t, h.d)
			rec := h.post(tillRestartTestPIN)
			if rec.Code != http.StatusConflict {
				t.Fatalf("= %d, want 409: %s", rec.Code, rec.Body.String())
			}
			code, msg := envErr(t, rec)
			if code != c.code || msg == "" || strings.Contains(msg, "settings.display") {
				t.Fatalf("code=%q msg=%q, want %q with a translated message", code, msg, c.code)
			}
			if h.restarts.Load() != 0 || tillRestarting() || auditCount(t, h.d.Db, "till_restart") != 0 {
				t.Fatal("restart/audit/flag after a refusal")
			}
			// The PIN was never spent: five wrong guesses in a row would lock
			// out; a refused request with the right PIN must not have counted.
			h.authorizeStillWorks(t)
		})
	}
}

func TestTillRestart_IdleAcceptedAuditsAndRestartsOnce(t *testing.T) {
	h := newTillRestartHarness(t)
	rec := h.post(tillRestartTestPIN)
	if rec.Code != http.StatusOK {
		t.Fatalf("idle = %d: %s", rec.Code, rec.Body.String())
	}
	var env struct {
		Data  map[string]any `json:"data"`
		Error any            `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Error != nil {
		t.Fatalf("envelope: %v %s", err, rec.Body.String())
	}
	if env.Data["restarting"] != true || env.Data["mechanism"] != "reexec" {
		t.Fatalf("data = %v", env.Data)
	}
	if h.restarts.Load() != 1 {
		t.Fatalf("restarts = %d", h.restarts.Load())
	}
	if !tillRestarting() {
		t.Fatal("flag not set")
	}
	var actor, data string
	if err := h.d.Db.QueryRow(`SELECT actor_id, COALESCE(data_json,'') FROM audit_log WHERE action='till_restart'`).Scan(&actor, &data); err != nil {
		t.Fatalf("audit row: %v", err)
	}
	if actor != "mgr1" || !strings.Contains(data, `"mechanism":"reexec"`) {
		t.Fatalf("audit actor=%q data=%q", actor, data)
	}
}

func TestTillRestart_ReportsInProcessMechanism(t *testing.T) {
	h := newTillRestartHarness(t)
	tillRestartInProcess = func() bool { return true }
	rec := h.post(tillRestartTestPIN)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"in_process"`) {
		t.Fatalf("= %d %s", rec.Code, rec.Body.String())
	}
}

func TestTillRestart_SecondRequestRestartInProgress(t *testing.T) {
	h := newTillRestartHarness(t)
	if rec := h.post(tillRestartTestPIN); rec.Code != http.StatusOK {
		t.Fatalf("first = %d", rec.Code)
	}
	rec := h.post(tillRestartTestPIN)
	if rec.Code != http.StatusConflict {
		t.Fatalf("second = %d: %s", rec.Code, rec.Body.String())
	}
	if code, _ := envErr(t, rec); code != "restart_in_progress" {
		t.Fatalf("code = %q", code)
	}
	if h.restarts.Load() != 1 {
		t.Fatalf("restarts = %d, want 1", h.restarts.Load())
	}
}

func TestTillRestart_BusyAfterPINCaughtBySecondCheck(t *testing.T) {
	h := newTillRestartHarness(t)
	tillRestartAfterAuth = func() { scan(t, h.d) } // a sale starts while the PIN is checked
	rec := h.post(tillRestartTestPIN)
	if rec.Code != http.StatusConflict {
		t.Fatalf("= %d: %s", rec.Code, rec.Body.String())
	}
	if code, _ := envErr(t, rec); code != "sale_open" {
		t.Fatalf("code = %q", code)
	}
	if tillRestarting() {
		t.Fatal("flag must be cleared after the second check refuses")
	}
	if h.restarts.Load() != 0 || auditCount(t, h.d.Db, "till_restart") != 0 {
		t.Fatal("restart/audit despite the open sale")
	}
}

// ut-docs#8118 review: a basket edit admitted just before the flag was set
// (still running, basket not yet changed) is seen by the second check.
func TestTillRestart_AdmittedBasketEditCaughtBySecondCheck(t *testing.T) {
	h := newTillRestartHarness(t)
	tillRestartAfterAuth = func() {
		if !h.d.Engine.BeginBasketEdit() {
			t.Fatal("BeginBasketEdit refused")
		}
	}
	t.Cleanup(h.d.Engine.EndBasketEdit)
	rec := h.post(tillRestartTestPIN)
	if rec.Code != http.StatusConflict {
		t.Fatalf("= %d: %s", rec.Code, rec.Body.String())
	}
	if code, _ := envErr(t, rec); code != "sale_open" {
		t.Fatalf("code = %q", code)
	}
	if tillRestarting() || h.restarts.Load() != 0 {
		t.Fatal("restart accepted while a basket edit was running")
	}
}

func TestTillRestart_UnsupportedIs503(t *testing.T) {
	h := newTillRestartHarness(t)
	tillRestartSupported = func() bool { return false }
	rec := h.post(tillRestartTestPIN)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("= %d: %s", rec.Code, rec.Body.String())
	}
	if code, _ := envErr(t, rec); code != "unsupported" {
		t.Fatalf("code = %q", code)
	}
	if h.restarts.Load() != 0 {
		t.Fatal("restart called")
	}
}

func TestTillRestart_StatusReportsFlag(t *testing.T) {
	h := newTillRestartHarness(t)
	get := func() bool {
		req := httptest.NewRequest(http.MethodGet, "/api/settings/till-restart/status", nil)
		req = auth.WithUser(req, mgrUser)
		rec := httptest.NewRecorder()
		h.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		var env struct {
			Data struct {
				Restarting bool `json:"restarting"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		return env.Data.Restarting
	}
	if get() {
		t.Fatal("restarting before any request")
	}
	h.post(tillRestartTestPIN)
	if !get() {
		t.Fatal("not restarting after an accepted request")
	}
}

func TestTillRestarting_ExpiresAfterTTL(t *testing.T) {
	newTillRestartHarness(t)
	base := time.Now()
	tillRestartNow = func() time.Time { return base }
	if !beginTillRestart() {
		t.Fatal("first begin")
	}
	if beginTillRestart() {
		t.Fatal("second begin inside the TTL must fail")
	}
	tillRestartNow = func() time.Time { return base.Add(tillRestartingTTL + time.Second) }
	if tillRestarting() {
		t.Fatal("flag must expire")
	}
	if !beginTillRestart() {
		t.Fatal("begin after expiry must succeed")
	}
}

func TestRegisterTillRestart_ClearsStaleFlag(t *testing.T) {
	newTillRestartHarness(t)
	beginTillRestart()
	// A mobile in-process restart re-runs route registration in the same process.
	_, _, _ = newFullAuthDeps(t)
	if tillRestarting() {
		t.Fatal("registering routes must clear a flag left by the previous instance")
	}
}

// Every state autoUpdateBusy treats as busy must block a restart too.
func TestTillRestartBlocker_CoversAutoUpdateBusy(t *testing.T) {
	h := newTillRestartHarness(t)
	d := h.d
	if autoUpdateBusy(d) || tillRestartBlocker(d) != "" {
		t.Fatal("idle till must not be busy")
	}
	scan(t, d)
	if !autoUpdateBusy(d) || tillRestartBlocker(d) == "" {
		t.Fatal("open basket must block")
	}
	d.Engine.Reset()
	shiftCloseInFlight.Add(1)
	defer shiftCloseInFlight.Add(-1)
	if !autoUpdateBusy(d) || tillRestartBlocker(d) == "" {
		t.Fatal("shift close must block")
	}
}

func TestSettingsDisplay_TillRestartBlock(t *testing.T) {
	render := func(t *testing.T, supported bool) string {
		h := newTillRestartHarness(t)
		tillRestartSupported = func() bool { return supported }
		req := httptest.NewRequest(http.MethodGet, "/settings", nil)
		req = auth.WithUser(req, mgrUser)
		rec := httptest.NewRecorder()
		h.mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("/settings = %d", rec.Code)
		}
		return rec.Body.String()
	}
	t.Run("supported shows the form", func(t *testing.T) {
		body := render(t, true)
		for _, want := range []string{`id="till-restart-form"`, `id="till-restart-pin"`, `id="till-restart-btn"`, `id="till-restart-msg"`} {
			if !strings.Contains(body, want) {
				t.Fatalf("missing %s", want)
			}
		}
	})
	t.Run("unsupported shows close and reopen, no button", func(t *testing.T) {
		body := render(t, false)
		if strings.Contains(body, `id="till-restart-btn"`) {
			t.Fatal("restart button offered where restart is unsupported")
		}
		if !strings.Contains(body, "Close Universal Till and open it again") {
			t.Fatal("missing the close-and-reopen text")
		}
	})
}

// Review 2026-12-21 #6: same body-only PIN rule as the Power panel — a
// manager PIN in the query string is ignored (it would land in logs,
// browser history and Referer headers).
func TestTillRestart_QueryStringPINIgnored(t *testing.T) {
	h := newTillRestartHarness(t)
	req := httptest.NewRequest(http.MethodPost, "/api/settings/till-restart?manager_pin="+tillRestartTestPIN, strings.NewReader(""))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, auth.WithUser(req, mgrUser))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("query-string PIN = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if code, _ := envErr(t, rec); code != "pin_required" {
		t.Fatalf("code = %q, want pin_required", code)
	}
	if h.restarts.Load() != 0 || tillRestarting() {
		t.Fatal("a query-string PIN restarted the till")
	}
}
