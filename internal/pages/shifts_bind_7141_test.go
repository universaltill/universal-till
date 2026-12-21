package pages

import (
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7141: shift skim (close), cash payout/adjustment and Pfandrueckgabe
// take a manager PIN from a session without cash_adjustment only with the
// prompt's single-use approval, bound to every value the approver saw plus the
// shift/register state. Same mechanism as #7085/#7134 (HTMX) and #7140 (JSON).

type shiftsBindEnv struct {
	mux     *http.ServeMux
	dp      *common.Deps
	shiftID string
	cashier *auth.User
	manager *auth.User
}

func shiftsBindRig(t *testing.T) shiftsBindEnv {
	t.Helper()
	t.Setenv("UT_AUTH", "")
	elevationApprovals.reset()
	t.Cleanup(elevationApprovals.reset)
	pinCurrency(t, "GBP")
	mux, dp := newShiftsAPITestDeps(t)
	seed3134Users(t, dp.Db)
	id := openShift3134(t, dp.Db)
	c, m := cashier3134, manager3134
	return shiftsBindEnv{mux: mux, dp: dp, shiftID: id, cashier: &c, manager: &m}
}

// otherShift opens a second shift on its own register and returns its id.
func (e shiftsBindEnv) otherShift(t *testing.T) string {
	t.Helper()
	if _, err := e.dp.Db.Exec(`INSERT INTO registers(id,name,is_active) VALUES('reg2','Back Till',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dp.Db.Exec(`INSERT INTO shifts(id,register_id,cashier_id,opened_at,opening_cash) VALUES('shift7141b','reg2','cashier1','2026-01-01T10:00:00Z',5000)`); err != nil {
		t.Fatal(err)
	}
	return "shift7141b"
}

func (e shiftsBindEnv) closeShiftRow(t *testing.T, id string) {
	t.Helper()
	if _, err := e.dp.Db.Exec(`UPDATE shifts SET closed_at='2026-01-01T18:00:00Z' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
}

func (e shiftsBindEnv) isOpen(t *testing.T, id string) bool {
	t.Helper()
	var n int
	if err := e.dp.Db.QueryRow(`SELECT COUNT(*) FROM shifts WHERE id=? AND closed_at IS NULL`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

func (e shiftsBindEnv) adjustmentRows(t *testing.T) []auditRow3134 {
	t.Helper()
	return audit3134(t, e.dp.Db, `action='cash_adjustment'`)
}

func (e shiftsBindEnv) nothingWritten(t *testing.T) {
	t.Helper()
	if rows := e.adjustmentRows(t); len(rows) != 0 {
		t.Fatalf("cash_adjustment audit rows = %v, want none", rows)
	}
	var n int
	if err := e.dp.Db.QueryRow(`SELECT COUNT(*) FROM shift_adjustments`).Scan(&n); err == nil && n != 0 {
		t.Fatalf("shift_adjustments rows = %d, want 0", n)
	}
}

func (e shiftsBindEnv) post(path string, f url.Values, u *auth.User) *httptest.ResponseRecorder {
	return postFormHtmx(e.mux, path, f, u)
}

// shiftsPromptFields is promptHiddenFields with the HTML escaping undone, so a
// value like a count-protocol JSON object round-trips as the browser would.
func shiftsPromptFields(t *testing.T, body string) url.Values {
	t.Helper()
	v := url.Values{}
	for k, vs := range promptHiddenFields(t, body) {
		for _, s := range vs {
			v.Add(k, html.UnescapeString(s))
		}
	}
	return v
}

// promptFor posts f as the cashier, asserts a prompt and returns its hidden
// fields with the manager PIN set.
func (e shiftsBindEnv) promptFor(t *testing.T, path string, f url.Values) url.Values {
	t.Helper()
	rec := e.post(path, f, e.cashier)
	if !isElevationPrompt(rec) || rec.Code != http.StatusOK {
		t.Fatalf("%s: want 200 prompt, got %d: %s", path, rec.Code, rec.Body.String())
	}
	h := shiftsPromptFields(t, rec.Body.String())
	h.Set("override_pin", perm3134MgrPIN)
	return h
}

// twoStep7141 is the two-step flow of the bound approval for tests written
// before it: post form over HTMX as u (a prompt is required), then re-post the
// prompt's hidden fields with pin, as the dialog does. It returns both answers.
func twoStep7141(t *testing.T, mux *http.ServeMux, path string, form url.Values, u auth.User, pin string) (prompt, retry *httptest.ResponseRecorder) {
	t.Helper()
	prompt = postFormHtmx(mux, path, form, &u)
	if !isElevationPrompt(prompt) {
		t.Fatalf("%s: want the elevation prompt, got %d: %s", path, prompt.Code, prompt.Body.String())
	}
	h := shiftsPromptFields(t, prompt.Body.String())
	h.Set("override_pin", pin)
	return prompt, postFormHtmx(mux, path, h, &u)
}

func (e shiftsBindEnv) closeForm(skim string) url.Values {
	return url.Values{
		"shift_id": {e.shiftID}, "closing_cash": {"51110"}, "skim": {skim},
		"skim_reason": {"to safe"}, "note": {"busy day"}, "count_protocol": {`{"1000":3}`},
	}
}

func (e shiftsBindEnv) adjForm(amount string) url.Values {
	return url.Values{"shift_id": {e.shiftID}, "type": {"payout"}, "amount": {amount}, "reason": {"till float"}}
}

func pfandForm(amount string) url.Values { return url.Values{"amount": {amount}} }

func isApproved(rec *httptest.ResponseRecorder) bool {
	return rec.Code == http.StatusOK && !isElevationPrompt(rec)
}

func (e shiftsBindEnv) spentTokens() int {
	elevationApprovals.mu.Lock()
	defer elevationApprovals.mu.Unlock()
	return len(elevationApprovals.m)
}

// ---- close (skim) -----------------------------------------------------------

func TestShiftCloseBind7141_SkimPromptsWithBoundFields(t *testing.T) {
	e := shiftsBindRig(t)
	f := e.closeForm("41110")
	rec := e.post("/api/shifts/close", f, e.cashier)
	if rec.Code != http.StatusOK || !isElevationPrompt(rec) {
		t.Fatalf("want 200 prompt, got %d %s: %s", rec.Code, rec.Header().Get("X-UT-Response"), rec.Body.String())
	}
	body := bodyText(rec)
	if !strings.Contains(body, `hx-post="/api/shifts/close"`) && !strings.Contains(body, `action="/api/shifts/close"`) {
		t.Fatalf("dialog must post to /api/shifts/close: %s", body)
	}
	if !strings.Contains(body, "#shift-result") {
		t.Fatalf("dialog must target #shift-result: %s", body)
	}
	h := shiftsPromptFields(t, rec.Body.String())
	for k := range f {
		if h.Get(k) != f.Get(k) {
			t.Fatalf("hidden %s = %q, want %q", k, h.Get(k), f.Get(k))
		}
	}
	if h.Get("approval") == "" {
		t.Fatalf("no approval token: %v", h)
	}
	if !strings.Contains(body, "511.10") || !strings.Contains(body, "411.10") || !strings.Contains(body, "to safe") {
		t.Fatalf("summary must name counted cash, skim and reason: %s", body)
	}
	if !e.isOpen(t, e.shiftID) {
		t.Fatal("shift closed by a prompt")
	}
	e.nothingWritten(t)
}

func TestShiftCloseBind7141_ApprovedRetryClosesAndRecordsBoth(t *testing.T) {
	e := shiftsBindRig(t)
	retry := e.promptFor(t, "/api/shifts/close", e.closeForm("41110"))
	rec := e.post("/api/shifts/close", retry, e.cashier)
	if !isApproved(rec) {
		t.Fatalf("approved retry = %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-UT-Response") != "ok" {
		t.Fatalf("X-UT-Response = %q, want ok", rec.Header().Get("X-UT-Response"))
	}
	if e.isOpen(t, e.shiftID) {
		t.Fatal("shift still open")
	}
	rows := e.adjustmentRows(t)
	if len(rows) != 1 || rows[0].actor != "mgr1" || rows[0].blocked != "cashier1" {
		t.Fatalf("want one skim row actor=mgr1 blocked=cashier1, got %v", rows)
	}
}

func TestShiftCloseBind7141_EachBoundFieldEditedRefused(t *testing.T) {
	e := shiftsBindRig(t)
	other := e.otherShift(t)
	for name, v := range map[string]string{
		"shift_id": other, "closing_cash": "51111", "skim": "41111",
		"skim_reason": "elsewhere", "note": "other note", "count_protocol": `{"1000":4}`,
	} {
		t.Run(name, func(t *testing.T) {
			retry := e.promptFor(t, "/api/shifts/close", e.closeForm("41110"))
			retry.Set(name, v)
			rec := e.post("/api/shifts/close", retry, e.cashier)
			if !refused(rec) {
				t.Fatalf("edited %s not refused: %d %s", name, rec.Code, rec.Body.String())
			}
			if !e.isOpen(t, e.shiftID) || !e.isOpen(t, other) {
				t.Fatal("a shift was closed")
			}
			e.nothingWritten(t)
		})
	}
	// The PIN was never looked at: 6 wrong PINs behind edited values would lock
	// the device, a fresh prompt and the right PIN still work.
	for i := 0; i < 6; i++ {
		retry := e.promptFor(t, "/api/shifts/close", e.closeForm("41110"))
		retry.Set("note", "edited")
		retry.Set("override_pin", "000000")
		if rec := e.post("/api/shifts/close", retry, e.cashier); !refused(rec) {
			t.Fatalf("attempt %d not refused: %d", i, rec.Code)
		}
	}
	fresh := e.promptFor(t, "/api/shifts/close", e.closeForm("41110"))
	if rec := e.post("/api/shifts/close", fresh, e.cashier); !isApproved(rec) {
		t.Fatalf("valid retry after refusals: %d %s", rec.Code, rec.Body.String())
	}
}

func TestShiftCloseBind7141_ReplayRefusedBeforePINLookup(t *testing.T) {
	e := shiftsBindRig(t)
	retry := e.promptFor(t, "/api/shifts/close", e.closeForm("41110"))
	tok := retry.Get("approval")
	if rec := e.post("/api/shifts/close", cloneValues(retry), e.cashier); !isApproved(rec) {
		t.Fatalf("first retry: %d %s", rec.Code, rec.Body.String())
	}
	elevationApprovals.mu.Lock()
	_, live := elevationApprovals.m[tok]
	elevationApprovals.mu.Unlock()
	if live {
		t.Fatal("approval still live after use")
	}
	// A forged or missing token with wrong PINs: refused, never a lockout.
	e2 := shiftsBindRig(t)
	good := e2.promptFor(t, "/api/shifts/close", e2.closeForm("41110"))
	for i := 0; i < 6; i++ {
		bad := cloneValues(good)
		bad.Set("override_pin", "000000")
		if i%2 == 0 {
			bad.Set("approval", "garbage")
		} else {
			bad.Del("approval")
		}
		if rec := e2.post("/api/shifts/close", bad, e2.cashier); !refused(rec) {
			t.Fatalf("attempt %d not refused: %d %s", i, rec.Code, rec.Body.String())
		}
	}
	if rec := e2.post("/api/shifts/close", good, e2.cashier); !isApproved(rec) {
		t.Fatalf("original token after refusals: %d %s", rec.Code, rec.Body.String())
	}
}

func TestShiftCloseBind7141_NoSkimNoPrompt(t *testing.T) {
	e := shiftsBindRig(t)
	rec := e.post("/api/shifts/close", e.closeForm("0"), e.cashier)
	if !isApproved(rec) {
		t.Fatalf("plain close = %d: %s", rec.Code, rec.Body.String())
	}
	if e.isOpen(t, e.shiftID) {
		t.Fatal("plain close left the shift open")
	}
	if n := e.spentTokens(); n != 0 {
		t.Fatalf("a plain close minted %d approvals", n)
	}
}

func TestShiftCloseBind7141_UnknownOrClosedShift404BeforePrompt(t *testing.T) {
	e := shiftsBindRig(t)
	f := e.closeForm("41110")
	f.Set("shift_id", "no-such-shift")
	rec := e.post("/api/shifts/close", f, e.cashier)
	if rec.Code != http.StatusNotFound || isElevationPrompt(rec) {
		t.Fatalf("unknown shift = %d prompt=%v: %s", rec.Code, isElevationPrompt(rec), rec.Body.String())
	}
	e.closeShiftRow(t, e.shiftID)
	rec = e.post("/api/shifts/close", e.closeForm("41110"), e.cashier)
	if rec.Code != http.StatusNotFound || isElevationPrompt(rec) {
		t.Fatalf("closed shift = %d prompt=%v: %s", rec.Code, isElevationPrompt(rec), rec.Body.String())
	}
	if n := e.spentTokens(); n != 0 {
		t.Fatalf("a 404 minted %d approvals", n)
	}
}

// ---- cash adjustment / payout ------------------------------------------------

func TestShiftAdjustmentBind7141_PayoutPromptsAndRetryRecordsBoth(t *testing.T) {
	e := shiftsBindRig(t)
	f := e.adjForm("-500")
	rec := e.post("/api/shifts/adjustment", f, e.cashier)
	if rec.Code != http.StatusOK || !isElevationPrompt(rec) {
		t.Fatalf("want 200 prompt, got %d: %s", rec.Code, rec.Body.String())
	}
	body := bodyText(rec)
	if !strings.Contains(body, "/api/shifts/adjustment") || !strings.Contains(body, "#shift-result") {
		t.Fatalf("dialog must post to /api/shifts/adjustment into #shift-result: %s", body)
	}
	h := shiftsPromptFields(t, rec.Body.String())
	for k := range f {
		if h.Get(k) != f.Get(k) {
			t.Fatalf("hidden %s = %q, want %q", k, h.Get(k), f.Get(k))
		}
	}
	if !strings.Contains(body, "5.00") || !strings.Contains(body, "till float") {
		t.Fatalf("summary must name the amount and reason: %s", body)
	}
	e.nothingWritten(t)

	h.Set("override_pin", perm3134MgrPIN)
	ok := e.post("/api/shifts/adjustment", cloneValues(h), e.cashier)
	if !isApproved(ok) || ok.Header().Get("X-UT-Response") != "ok" {
		t.Fatalf("approved retry = %d ok=%q: %s", ok.Code, ok.Header().Get("X-UT-Response"), ok.Body.String())
	}
	rows := e.adjustmentRows(t)
	if len(rows) != 1 || rows[0].actor != "mgr1" || rows[0].blocked != "cashier1" {
		t.Fatalf("want one row actor=mgr1 blocked=cashier1, got %v", rows)
	}
	// Replay: the token is spent.
	if rec := e.post("/api/shifts/adjustment", cloneValues(h), e.cashier); !refused(rec) {
		t.Fatalf("replay not refused: %d %s", rec.Code, rec.Body.String())
	}
	if rows := e.adjustmentRows(t); len(rows) != 1 {
		t.Fatalf("replay wrote a row: %v", rows)
	}
}

func TestShiftAdjustmentBind7141_EachBoundFieldEditedRefused(t *testing.T) {
	e := shiftsBindRig(t)
	other := e.otherShift(t)
	for name, v := range map[string]string{
		"shift_id": other, "type": "adjustment", "amount": "-501", "reason": "something else",
	} {
		t.Run(name, func(t *testing.T) {
			retry := e.promptFor(t, "/api/shifts/adjustment", e.adjForm("-500"))
			retry.Set(name, v)
			rec := e.post("/api/shifts/adjustment", retry, e.cashier)
			if !refused(rec) {
				t.Fatalf("edited %s not refused: %d %s", name, rec.Code, rec.Body.String())
			}
			e.nothingWritten(t)
		})
	}
	for i := 0; i < 6; i++ {
		retry := e.promptFor(t, "/api/shifts/adjustment", e.adjForm("-500"))
		retry.Set("reason", "edited")
		retry.Set("override_pin", "000000")
		if rec := e.post("/api/shifts/adjustment", retry, e.cashier); !refused(rec) {
			t.Fatalf("attempt %d not refused: %d", i, rec.Code)
		}
	}
	fresh := e.promptFor(t, "/api/shifts/adjustment", e.adjForm("-500"))
	if rec := e.post("/api/shifts/adjustment", fresh, e.cashier); !isApproved(rec) {
		t.Fatalf("valid retry after refusals: %d %s", rec.Code, rec.Body.String())
	}
}

func TestShiftAdjustmentBind7141_ShiftClosedSincePromptRefused(t *testing.T) {
	e := shiftsBindRig(t)
	retry := e.promptFor(t, "/api/shifts/adjustment", e.adjForm("-500"))
	e.closeShiftRow(t, e.shiftID)
	// A wrong PIN too: the closed-shift refusal comes before any PIN lookup.
	retry.Set("override_pin", "000000")
	rec := e.post("/api/shifts/adjustment", retry, e.cashier)
	if rec.Code != http.StatusConflict || isElevationPrompt(rec) {
		t.Fatalf("closed since prompt = %d prompt=%v: %s", rec.Code, isElevationPrompt(rec), rec.Body.String())
	}
	e.nothingWritten(t)
}

func TestShiftAdjustmentBind7141_PositiveAmountNoPrompt(t *testing.T) {
	e := shiftsBindRig(t)
	f := e.adjForm("200")
	f.Set("type", "adjustment")
	if rec := e.post("/api/shifts/adjustment", f, e.cashier); !isApproved(rec) {
		t.Fatalf("positive adjustment = %d: %s", rec.Code, rec.Body.String())
	}
	if n := e.spentTokens(); n != 0 {
		t.Fatalf("a positive adjustment minted %d approvals", n)
	}
}

// ---- Pfandrueckgabe ----------------------------------------------------------

func TestPfandBind7141_PromptsAndRetryRecordsBoth(t *testing.T) {
	e := shiftsBindRig(t)
	rec := e.post("/api/shifts/pfandrueckgabe", pfandForm("500"), e.cashier)
	if rec.Code != http.StatusOK || !isElevationPrompt(rec) {
		t.Fatalf("want 200 prompt, got %d: %s", rec.Code, rec.Body.String())
	}
	body := bodyText(rec)
	if !strings.Contains(body, "/api/shifts/pfandrueckgabe") || !strings.Contains(body, "#pfand-result") || !strings.Contains(body, "5.00") {
		t.Fatalf("prompt lacks endpoint/target/amount: %s", body)
	}
	e.nothingWritten(t)
	h := shiftsPromptFields(t, rec.Body.String())
	if h.Get("amount") != "500" || h.Get("approval") == "" {
		t.Fatalf("hidden = %v", h)
	}
	h.Set("override_pin", perm3134MgrPIN)
	ok := e.post("/api/shifts/pfandrueckgabe", h, e.cashier)
	if !isApproved(ok) || !strings.Contains(ok.Body.String(), "pfand-notice") {
		t.Fatalf("approved retry = %d: %s", ok.Code, ok.Body.String())
	}
	rows := e.adjustmentRows(t)
	if len(rows) != 1 || rows[0].actor != "mgr1" || rows[0].blocked != "cashier1" {
		t.Fatalf("want one row actor=mgr1 blocked=cashier1, got %v", rows)
	}
}

func TestPfandBind7141_AmountEditedRefused(t *testing.T) {
	e := shiftsBindRig(t)
	retry := e.promptFor(t, "/api/shifts/pfandrueckgabe", pfandForm("500"))
	retry.Set("amount", "5000")
	if rec := e.post("/api/shifts/pfandrueckgabe", retry, e.cashier); !refused(rec) {
		t.Fatalf("edited amount not refused: %d %s", rec.Code, rec.Body.String())
	}
	e.nothingWritten(t)
}

func TestPfandBind7141_NewShiftSincePromptRefused(t *testing.T) {
	e := shiftsBindRig(t)
	retry := e.promptFor(t, "/api/shifts/pfandrueckgabe", pfandForm("500"))
	e.closeShiftRow(t, e.shiftID)
	if _, err := e.dp.Db.Exec(`INSERT INTO shifts(id,register_id,cashier_id,opened_at,opening_cash) VALUES('shift7141c','reg1','cashier1','2026-01-02T09:00:00Z',10000)`); err != nil {
		t.Fatal(err)
	}
	if rec := e.post("/api/shifts/pfandrueckgabe", retry, e.cashier); !refused(rec) {
		t.Fatalf("approval for the old shift not refused: %d %s", rec.Code, rec.Body.String())
	}
	e.nothingWritten(t)
}

func TestPfandBind7141_SessionWithCashAdjustmentNeedsNoPIN(t *testing.T) {
	for _, who := range []struct {
		name  string
		grant bool
	}{{"manager", false}, {"cashier granted", true}} {
		t.Run(who.name, func(t *testing.T) {
			e := shiftsBindRig(t)
			u := e.manager
			if who.grant {
				set3134Grant(t, e.dp.Db, "cashier", "cash_adjustment", 1)
				u = e.cashier
			}
			rec := e.post("/api/shifts/pfandrueckgabe", pfandForm("500"), u)
			if !isApproved(rec) {
				t.Fatalf("holder of cash_adjustment = %d: %s", rec.Code, rec.Body.String())
			}
			rows := e.adjustmentRows(t)
			if len(rows) != 1 || rows[0].actor != u.ID || rows[0].blocked != "" {
				t.Fatalf("want actor=%s, no blocked actor, got %v", u.ID, rows)
			}
		})
	}
}

func TestPfandBind7141_NoOpenShiftOrAmbiguousRegisterBeforePrompt(t *testing.T) {
	e := shiftsBindRig(t)
	e.closeShiftRow(t, e.shiftID)
	rec := e.post("/api/shifts/pfandrueckgabe", pfandForm("500"), e.cashier)
	if rec.Code != http.StatusNotFound || isElevationPrompt(rec) {
		t.Fatalf("no open shift = %d prompt=%v: %s", rec.Code, isElevationPrompt(rec), rec.Body.String())
	}
	e2 := shiftsBindRig(t)
	e2.otherShift(t) // a second register and no till identity: ambiguous
	rec = e2.post("/api/shifts/pfandrueckgabe", pfandForm("500"), e2.cashier)
	if rec.Code != http.StatusConflict || isElevationPrompt(rec) {
		t.Fatalf("ambiguous register = %d prompt=%v: %s", rec.Code, isElevationPrompt(rec), rec.Body.String())
	}
	for _, x := range []shiftsBindEnv{e, e2} {
		if n := x.spentTokens(); n != 0 {
			t.Fatalf("a refusal minted %d approvals", n)
		}
	}
}

// ---- shared behaviour ----------------------------------------------------------

func TestShiftsBind7141_WrongPINKeepsTokenLockoutInPrompt(t *testing.T) {
	e := shiftsBindRig(t)
	retry := e.promptFor(t, "/api/shifts/adjustment", e.adjForm("-500"))
	tok := retry.Get("approval")
	wrong := cloneValues(retry)
	wrong.Set("override_pin", "000000")
	for i := 0; i < 3; i++ {
		rec := e.post("/api/shifts/adjustment", wrong, e.cashier)
		if !isElevationPrompt(rec) || refused(rec) || rec.Code != http.StatusOK {
			t.Fatalf("wrong PIN %d should re-prompt with the PIN error: %d %s", i, rec.Code, rec.Body.String())
		}
		if got := shiftsPromptFields(t, rec.Body.String()).Get("approval"); got != tok {
			t.Fatalf("token changed after a wrong PIN: %q -> %q", tok, got)
		}
	}
	e.nothingWritten(t)
	if rec := e.post("/api/shifts/adjustment", retry, e.cashier); !isApproved(rec) {
		t.Fatalf("same token with the right PIN: %d %s", rec.Code, rec.Body.String())
	}

	// A fresh device: keep guessing until the lockout shows inside the prompt.
	e2 := shiftsBindRig(t)
	r2 := e2.promptFor(t, "/api/shifts/adjustment", e2.adjForm("-500"))
	r2.Set("override_pin", "000000")
	locked := false
	for i := 0; i < 12 && !locked; i++ {
		rec := e2.post("/api/shifts/adjustment", r2, e2.cashier)
		if rec.Code != http.StatusOK || !isElevationPrompt(rec) {
			t.Fatalf("attempt %d = %d prompt=%v", i, rec.Code, isElevationPrompt(rec))
		}
		locked = strings.Contains(bodyText(rec), enText(t, "elevation.error_locked_out"))
	}
	if !locked {
		t.Fatal("lockout never shown in the prompt")
	}
	e2.nothingWritten(t)
}

func TestShiftsBind7141_TokenForOtherEndpointOrUserRefused(t *testing.T) {
	e := shiftsBindRig(t)
	adj := e.promptFor(t, "/api/shifts/adjustment", e.adjForm("-500"))
	// The adjustment token on the Pfand endpoint (same amount) and on close.
	p := pfandForm("500")
	p.Set("approval", adj.Get("approval"))
	p.Set("override_pin", perm3134MgrPIN)
	if rec := e.post("/api/shifts/pfandrueckgabe", p, e.cashier); !refused(rec) {
		t.Fatalf("token on another endpoint (pfand) not refused: %d %s", rec.Code, rec.Body.String())
	}
	c := e.closeForm("41110")
	c.Set("approval", adj.Get("approval"))
	c.Set("override_pin", perm3134MgrPIN)
	if rec := e.post("/api/shifts/close", c, e.cashier); !refused(rec) {
		t.Fatalf("token on another endpoint (close) not refused: %d %s", rec.Code, rec.Body.String())
	}
	// Another session user.
	other := &auth.User{ID: "cashier-other", Role: "cashier"}
	if rec := e.post("/api/shifts/adjustment", adj, other); !refused(rec) {
		t.Fatalf("token for another user not refused: %d %s", rec.Code, rec.Body.String())
	}
	e.nothingWritten(t)
	if !e.isOpen(t, e.shiftID) {
		t.Fatal("shift closed")
	}
}

func (e shiftsBindEnv) postJSON(path string, body map[string]any, u *auth.User) (*httptest.ResponseRecorder, map[string]any) {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req = auth.WithUser(req, *u)
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec, out
}

func jsonErr(out map[string]any) (code, approval string) {
	m, _ := out["error"].(map[string]any)
	code, _ = m["code"].(string)
	approval, _ = m["approval"].(string)
	return
}

func TestShiftsBind7141_JSONVariant(t *testing.T) {
	type ep struct {
		name, path string
		body       func(e shiftsBindEnv) map[string]any
		edit       func(m map[string]any)
	}
	eps := []ep{
		{"close", "/api/shifts/close", func(e shiftsBindEnv) map[string]any {
			return map[string]any{"shift_id": e.shiftID, "closing_cash": 51110, "skim": 41110,
				"skim_reason": "to safe", "note": "n", "count_protocol": `{"1000":3}`}
		}, func(m map[string]any) { m["skim"] = 41111 }},
		{"adjustment", "/api/shifts/adjustment", func(e shiftsBindEnv) map[string]any {
			return map[string]any{"shift_id": e.shiftID, "type": "payout", "amount": -500, "reason": "till float"}
		}, func(m map[string]any) { m["amount"] = -501 }},
		{"pfand", "/api/shifts/pfandrueckgabe", func(e shiftsBindEnv) map[string]any {
			return map[string]any{"amount": 500}
		}, func(m map[string]any) { m["amount"] = 501 }},
	}
	for _, c := range eps {
		t.Run(c.name, func(t *testing.T) {
			e := shiftsBindRig(t)
			// One-step manager_pin alone approves nothing.
			one := c.body(e)
			one["manager_pin"] = perm3134MgrPIN
			if rec, _ := e.postJSON(c.path, one, e.cashier); rec.Code != http.StatusForbidden {
				t.Fatalf("one-step PIN = %d: %s", rec.Code, rec.Body.String())
			}
			e.nothingWritten(t)

			rec, out := e.postJSON(c.path, c.body(e), e.cashier)
			code, tok := jsonErr(out)
			if rec.Code != http.StatusForbidden || code != "manager_pin_required" || tok == "" {
				t.Fatalf("first call = %d %s", rec.Code, rec.Body.String())
			}
			edited := c.body(e)
			c.edit(edited)
			edited["approval"], edited["manager_pin"] = tok, perm3134MgrPIN
			rec, out = e.postJSON(c.path, edited, e.cashier)
			if code, _ := jsonErr(out); rec.Code != http.StatusForbidden || code != "approval_changed" {
				t.Fatalf("edited = %d %s", rec.Code, rec.Body.String())
			}
			e.nothingWritten(t)

			rec, out = e.postJSON(c.path, c.body(e), e.cashier)
			_, tok = jsonErr(out)
			wrong := c.body(e)
			wrong["approval"], wrong["manager_pin"] = tok, "000000"
			rec, out = e.postJSON(c.path, wrong, e.cashier)
			if code, again := jsonErr(out); rec.Code != http.StatusForbidden || code != "invalid_pin" || again != tok {
				t.Fatalf("wrong PIN = %d %s", rec.Code, rec.Body.String())
			}
			good := c.body(e)
			good["approval"], good["manager_pin"] = tok, perm3134MgrPIN
			rec, out = e.postJSON(c.path, good, e.cashier)
			if rec.Code != http.StatusOK || out["error"] != nil || out["data"] == nil {
				t.Fatalf("approved = %d %s", rec.Code, rec.Body.String())
			}
			rows := e.adjustmentRows(t)
			if len(rows) != 1 || rows[0].actor != "mgr1" || rows[0].blocked != "cashier1" {
				t.Fatalf("rows = %v", rows)
			}
		})
	}
	t.Run("lockout is 429", func(t *testing.T) {
		e := shiftsBindRig(t)
		_, out := e.postJSON("/api/shifts/adjustment", eps[1].body(e), e.cashier)
		_, tok := jsonErr(out)
		var last *httptest.ResponseRecorder
		var lastOut map[string]any
		for i := 0; i < 12; i++ {
			b := eps[1].body(e)
			b["approval"], b["manager_pin"] = tok, "000000"
			last, lastOut = e.postJSON("/api/shifts/adjustment", b, e.cashier)
			if last.Code == http.StatusTooManyRequests {
				break
			}
		}
		if code, _ := jsonErr(lastOut); last.Code != http.StatusTooManyRequests || code != "locked_out" {
			t.Fatalf("lockout = %d %s", last.Code, last.Body.String())
		}
	})
}

// ---- pages carry no PIN field --------------------------------------------------

func TestShiftsPage7141_NoPINFieldForAnySession(t *testing.T) {
	t.Setenv("UT_AUTH", "")
	mux, dp := newShiftsPageTestDeps(t)
	seed3134Users(t, dp.Db)
	openShift3134(t, dp.Db)
	for _, u := range []auth.User{cashier3134, manager3134} {
		req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/shifts", nil), u)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /shifts as %s: %d", u.Role, rec.Code)
		}
		body := rec.Body.String()
		if strings.Contains(body, pinInput3134) || strings.Contains(body, "Skimming cash to the safe requires manager approval") {
			t.Fatalf("%s: /shifts still shows a manager-PIN field or hint", u.Role)
		}
	}
}

func TestMenuPage7141_PfandHasNoPINField(t *testing.T) {
	mux, _ := newMenuPageTestDeps(t, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/menu", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `id="pfand-modal"`) {
		t.Fatal("the Pfand dialog is gone")
	}
	if strings.Contains(body, pinInput3134) {
		t.Fatal("the Pfand dialog still has a manager-PIN field")
	}
}
