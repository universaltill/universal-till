package pages

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// ShiftOpenRequest models input for opening a shift. OpeningCash is a
// pointer so "explicitly provided" (any value, including 0) is
// distinguishable from "omitted": omitted defaults to the float carried
// forward from the register's last close (ut-docs#1006), while an explicit
// value — an operator correcting the drawer — is always respected.
type ShiftOpenRequest struct {
	RegisterID  string `json:"register_id"`
	CashierID   string `json:"cashier_id"`
	OpeningCash *int64 `json:"opening_cash"` // minor units; nil = carry forward
}

// ShiftOpenResponse models response with created shift ID
type ShiftOpenResponse struct {
	ShiftID string `json:"shift_id"`
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
}

// OpenShift handles POST /api/shifts/open
func OpenShift(dp *common.Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		var req ShiftOpenRequest

		// Handle both JSON and form-encoded data
		contentType := r.Header.Get("Content-Type")
		if strings.Contains(contentType, "application/json") {
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				respondShiftError(w, r, http.StatusBadRequest, "invalid JSON")
				return
			}
		} else {
			if err := r.ParseForm(); err != nil {
				respondShiftError(w, r, http.StatusBadRequest, "invalid form data")
				return
			}
			req.RegisterID = r.FormValue("register_id")
			req.CashierID = r.FormValue("cashier_id")
			// Only an actually-submitted value sets the pointer — an absent
			// or empty field stays nil so the carry-forward default below
			// applies, mirroring the JSON path's omitted-field behavior.
			if ocStr := r.FormValue("opening_cash"); ocStr != "" {
				if oc, err := strconv.ParseInt(ocStr, 10, 64); err == nil {
					req.OpeningCash = &oc
				}
			}
		}

		// Default cashier to session user if not provided
		if req.CashierID == "" {
			req.CashierID = getSessionUserID(r)
		}

		// Validate input
		if req.RegisterID == "" {
			respondShiftError(w, r, http.StatusBadRequest, "register_id required")
			return
		}
		if req.CashierID == "" {
			respondShiftError(w, r, http.StatusBadRequest, "cashier_id required")
			return
		}
		// The cashier must be an existing, active, non-payee user (ADR-0063
		// amendment 1, ut-docs#7309); one message for unknown / deactivated /
		// payee so the refusal reveals nothing. Checked before the open tx: a
		// deactivation racing the open is harmless, no money moves.
		cashier, found, err := data.NewAuthRepo(dp.Db).GetUser(ctx, req.CashierID)
		if err != nil {
			respondShiftError(w, r, http.StatusInternalServerError, err.Error())
			return
		}
		if !found || !data.IsActiveOperator(cashier) {
			respondShiftError(w, r, http.StatusBadRequest, httpx.T(httpx.ResolveLocale(w, r), "shifts.error.cashier_not_operator"))
			return
		}
		// Resolve the opening float: an omitted opening_cash carries the
		// last close's new float forward (ut-docs#1006) — or 0 when the
		// register has never closed a shift; a provided value (even 0) is
		// the operator's explicit count and wins unchanged.
		carried, hasCarried, err := pos.LastClosedShiftNewFloat(ctx, dp.Db, req.RegisterID)
		if err != nil {
			respondShiftError(w, r, http.StatusInternalServerError, err.Error())
			return
		}
		if !hasCarried {
			carried = 0 // a drawer that was never closed counts as empty
		}
		openingCash := carried.Minor()
		if req.OpeningCash != nil {
			openingCash = *req.OpeningCash
		}
		if openingCash < 0 {
			respondShiftError(w, r, http.StatusBadRequest, "opening_cash must be >= 0")
			return
		}

		// Open shift
		opened, err := pos.OpenShift(ctx, dp.Db, pos.ShiftInput{
			RegisterID:  req.RegisterID,
			CashierID:   req.CashierID,
			OpeningCash: money.FromMinor(openingCash),
		})
		if err != nil {
			respondShiftError(w, r, http.StatusInternalServerError, err.Error())
			return
		}

		recordFiscalOpening(ctx, dp, opened.ShiftID, opened.OpeningCash, carried)
		respondShiftSuccess(w, r, ShiftOpenResponse{ShiftID: opened.ShiftID, Success: true})
		if dp.LinkClient != nil {
			dp.LinkClient.Redial() // the register may be another than the till's own: tell the main till now (ut-docs#3387)
		}
		dispatchShiftOpened(ctx, dp, opened) // best-effort, after commit and response (ut-docs#5770)
	}
}

// shiftsApprovalInputs returns the manager PIN and approval token of a shifts
// request (ut-docs#7141): the dialog's override_pin/approval form fields, or the
// JSON body's manager_pin/approval for an API caller. Form parsing no longer
// reads manager_pin: a PIN only counts with the prompt's token.
func shiftsApprovalInputs(r *http.Request, jsonBody bool, jsonPIN, jsonApproval string) (pin, tok string) {
	if jsonBody {
		return strings.TrimSpace(jsonPIN), jsonApproval
	}
	return strings.TrimSpace(r.Form.Get("override_pin")), r.Form.Get("approval")
}

// shiftsBoundGate is the bound manager approval of the shift skim, cash payout
// and Pfandrueckgabe (ut-docs#7141, the #7134 refund / #7140 no-sale pattern):
// a session holding cash_adjustment passes as itself; any other needs a
// manager PIN that only counts with the single-use token of the prompt it saw,
// bound to hidden (the exact values it summarised, replayed by the dialog),
// the session user and extras (server state). A refusal is written here (the
// elevation dialog for HTMX, the #7140 JSON envelope otherwise) and ok is
// false; otherwise approver is who the action is recorded as and blocked is
// the session user an approver stood in for ("" when none).
func shiftsBoundGate(dp *common.Deps, w http.ResponseWriter, r *http.Request, endpoint, target, summary string,
	hidden []elevationHiddenField, extras []string, pin, tok string) (approver, blocked string, ok bool) {
	session := getSessionUserID(r)
	if auth.Disabled(os.Getenv("UT_AUTH")) {
		return session, "", true
	}
	binding := approvalBinding(endpoint, session, []string{"cash_adjustment"}, hidden, extras...)
	elev, newTok := checkOrElevateApproval(dp, r, binding, pin, tok, "cash_adjustment")
	switch elev.Outcome {
	case needsElevation:
		if r.Header.Get("HX-Request") == "" {
			writeElevationRefusalJSON(w, r, elev, newTok, http.StatusTooManyRequests)
			return "", "", false
		}
		fields := append(append([]elevationHiddenField(nil), hidden...), elevationHiddenField{Name: "approval", Value: newTok})
		renderElevationPrompt(w, r, endpoint, target, summary, fields, elev)
		return "", "", false
	case elevated:
		return elev.ApproverID, elev.ActorID, true
	}
	if session == "" {
		// canPerform can't be true without a session user while auth is on;
		// fail closed if it ever is.
		respondAdjustmentError(w, r, http.StatusForbidden, "manager PIN required")
		return "", "", false
	}
	return session, "", true
}

// ShiftCloseRequest models input for closing a shift. Skim, SkimReason and
// CountProtocol are the optional close-time cash reconciliation extras
// (ut-docs#1006) — see pos.ShiftCloseInput for their semantics.
type ShiftCloseRequest struct {
	ShiftID       string `json:"shift_id"`
	ClosingCash   int64  `json:"closing_cash"` // minor units
	Note          string `json:"note"`
	Skim          int64  `json:"skim"` // minor units, >= 0
	SkimReason    string `json:"skim_reason"`
	CountProtocol string `json:"count_protocol"` // raw JSON denomination count
	// ManagerPIN and Approval are the JSON second step of a skim's bound
	// approval (ut-docs#7141): the refusal's error.approval token plus the
	// manager PIN, re-sent with the same values. Only read when Skim > 0. A
	// PIN without the token approves nothing.
	ManagerPIN string `json:"manager_pin"`
	Approval   string `json:"approval"`
}

// ShiftCloseResponse models response for shift close
type ShiftCloseResponse struct {
	Success      bool   `json:"success"`
	ShiftID      string `json:"shift_id,omitempty"` // ut-docs#5841: lets the client print the shift slip
	Message      string `json:"message,omitempty"`
	ExpectedCash int64  `json:"expected_cash,omitempty"`
	ClosingCash  int64  `json:"closing_cash,omitempty"`
	Variance     int64  `json:"variance,omitempty"`
	Skim         int64  `json:"skim,omitempty"`
	NewFloat     int64  `json:"new_float,omitempty"`
	// ut-docs#5755: the closed shift's no-sale drawer opens. Informational
	// only (never in expected/variance/skim/new float); omitted when 0.
	NoSaleCount     int                   `json:"no_sale_count,omitempty"`
	NoSaleOperators []data.NoSaleOperator `json:"no_sale_operators,omitempty"`
}

// CloseShift handles POST /api/shifts/close
func CloseShift(dp *common.Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// An unattended update must not restart the till mid-close
		// (autoUpdateBusy, ut-docs#2739).
		shiftCloseInFlight.Add(1)
		defer shiftCloseInFlight.Add(-1)
		ctx := r.Context()
		repo := data.NewPOSRepo(dp.Db)

		var req ShiftCloseRequest

		// Handle both JSON and form-encoded data
		jsonBody := strings.Contains(r.Header.Get("Content-Type"), "application/json")
		if jsonBody {
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				respondCloseError(w, r, http.StatusBadRequest, "invalid JSON")
				return
			}
		} else {
			if err := r.ParseForm(); err != nil {
				respondCloseError(w, r, http.StatusBadRequest, "invalid form data")
				return
			}
			req.ShiftID = r.FormValue("shift_id")
			req.Note = r.FormValue("note")
			req.SkimReason = r.FormValue("skim_reason")
			req.CountProtocol = r.FormValue("count_protocol")
			if ccStr := r.FormValue("closing_cash"); ccStr != "" {
				if cc, err := strconv.ParseInt(ccStr, 10, 64); err == nil {
					req.ClosingCash = cc
				}
			}
			if skStr := r.FormValue("skim"); skStr != "" {
				if sk, err := strconv.ParseInt(skStr, 10, 64); err == nil {
					req.Skim = sk
				}
			}
		}

		// Validate input
		if req.ShiftID == "" {
			respondCloseError(w, r, http.StatusBadRequest, "shift_id required")
			return
		}
		if req.ClosingCash < 0 {
			respondCloseError(w, r, http.StatusBadRequest, "closing_cash must be >= 0")
			return
		}
		if req.Skim < 0 {
			respondCloseError(w, r, http.StatusBadRequest, "skim must be >= 0")
			return
		}
		// ut-docs#1006 review finding 6: these are user-input errors, not
		// internal ones — checked here (400) rather than left to surface
		// as pos.CloseShift's generic error (which the handler mapped to
		// 500 across the board).
		if req.Skim > req.ClosingCash {
			respondCloseError(w, r, http.StatusBadRequest, "skim cannot exceed the counted closing cash")
			return
		}
		if req.CountProtocol != "" && !pos.ValidCountProtocol(req.CountProtocol) {
			respondCloseError(w, r, http.StatusBadRequest, "count_protocol must be a flat JSON object of denomination:count")
			return
		}

		// Refuse a shift that cannot be closed BEFORE any prompt (ut-docs#7142:
		// an approver must never be asked to approve the impossible); the race
		// after the gate is closed by data.ErrShiftNotOpen below (#7595).
		shift, err := repo.GetShift(ctx, req.ShiftID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			respondCloseError(w, r, http.StatusInternalServerError, fmt.Sprintf("query shift: %v", err))
			return
		}
		if err != nil || !shift.Open {
			respondCloseError(w, r, http.StatusNotFound, "shift not found or already closed")
			return
		}

		// A skim moves cash out of the drawer, the class of action a negative
		// cash adjustment is (ut-docs#1006, #266): the cash_adjustment
		// permission (ut-docs#3134) lets a role skim itself; any other session
		// needs a manager's bound single-use approval (ut-docs#7141) of exactly
		// these figures and this shift. A plain close stays ungated. The
		// expected cash is deliberately not bound: another till selling on the
		// register while the prompt is open must not void the approval, and
		// the approver does not approve that figure.
		skimApproverID := ""
		skimBlockedActorID := ""
		if req.Skim > 0 {
			locale := httpx.ResolveLocale(w, r)
			counted := httpx.FormatMoneyDisplay(req.ClosingCash, locale)
			skim := httpx.FormatMoneyDisplay(req.Skim, locale)
			summary := fmt.Sprintf(httpx.T(locale, "elevation.summary.shift_close_skim"), counted, skim)
			if req.SkimReason != "" {
				summary = fmt.Sprintf(httpx.T(locale, "elevation.summary.shift_close_skim_reason"), counted, skim, req.SkimReason)
			}
			pin, tok := shiftsApprovalInputs(r, jsonBody, req.ManagerPIN, req.Approval)
			var ok bool
			skimApproverID, skimBlockedActorID, ok = shiftsBoundGate(dp, w, r, "/api/shifts/close", "#shift-result", summary,
				[]elevationHiddenField{
					{"shift_id", req.ShiftID},
					{"closing_cash", strconv.FormatInt(req.ClosingCash, 10)},
					{"skim", strconv.FormatInt(req.Skim, 10)},
					{"skim_reason", req.SkimReason},
					{"note", req.Note},
					{"count_protocol", req.CountProtocol},
				}, []string{shift.RegisterID, shift.OpenedAt, "open"}, pin, tok)
			if !ok {
				return
			}
		}

		// Close shift
		closed, err := pos.CloseShift(ctx, dp.Db, pos.ShiftCloseInput{
			ShiftID:            req.ShiftID,
			ClosingCash:        money.FromMinor(req.ClosingCash),
			Note:               req.Note,
			Skim:               money.FromMinor(req.Skim),
			SkimReason:         req.SkimReason,
			CountProtocol:      req.CountProtocol,
			SkimApproverID:     skimApproverID,
			SkimBlockedActorID: skimBlockedActorID,
		})
		if err != nil {
			// ut-docs#7595: lost the race to another closer of this shift.
			if errors.Is(err, data.ErrShiftNotOpen) {
				respondCloseError(w, r, http.StatusConflict, err.Error())
				return
			}
			respondCloseError(w, r, http.StatusInternalServerError, err.Error())
			return
		}

		if closed.Variance != 0 {
			recordFiscalCashMovement(ctx, dp, "difference-"+closed.ShiftID, fiscalMoveDifference, closed.Variance, 0)
		}
		if closed.Skim > 0 {
			recordFiscalCashMovement(ctx, dp, "skim-"+closed.ShiftID, fiscalMoveSkim, -closed.Skim, 0)
		}
		// The response, the stored row and the event are one value (ut-docs#5770).
		resp := ShiftCloseResponse{
			Success:      true,
			ShiftID:      req.ShiftID,
			ExpectedCash: closed.ExpectedCash.Minor(),
			ClosingCash:  closed.ClosingCash.Minor(),
			Variance:     closed.Variance.Minor(),
			Skim:         closed.Skim.Minor(),
			NewFloat:     closed.NewFloat.Minor(),
		}
		// ut-docs#5755: best-effort -- the close is already committed; a
		// failed query only omits the no-sale line.
		if n, ops, nsErr := repo.NoSaleForShift(ctx, req.ShiftID); nsErr == nil {
			resp.NoSaleCount, resp.NoSaleOperators = n, ops
		} else {
			log.Printf("shift close: no-sale opens for %s: %v", req.ShiftID, nsErr)
		}
		respondCloseSuccess(w, r, resp)
		dispatchShiftClosed(ctx, dp, closed)
	}
}

// CashAdjustmentRequest models input for cash adjustments/payouts
type CashAdjustmentRequest struct {
	ShiftID string `json:"shift_id"`
	Type    string `json:"type"`   // payout|adjustment
	Amount  int64  `json:"amount"` // minor units, negative for payout
	Reason  string `json:"reason"`
	// ManagerPIN and Approval: the JSON second step of a payout's bound
	// approval (ut-docs#7141); see ShiftCloseRequest.
	ManagerPIN string `json:"manager_pin"`
	Approval   string `json:"approval"`
}

// CashAdjustmentResponse models response for cash adjustment
type CashAdjustmentResponse struct {
	AdjustmentID string `json:"adjustment_id"`
	Success      bool   `json:"success"`
	Message      string `json:"message,omitempty"`
}

// enforceCashAdjustmentFiscalGate applies ADR-0048's DE+TR fiscal-signing-device hard gate (fiscal.RequiresHardGate) to
// a cash-leaving-the-till completion (RecordCashAdjustment/PfandRueckgabe) —
// the same gate #731 applied to the refund/return paths (ut-docs#998):
// `RecordCashAdjustment` takes cash physically out of the drawer, the same
// aufzeichnungspflichtig event under KassenSichV a refund is, and had never
// been swept into the gate because it doesn't call pos.CompleteSale. On a
// block, writes the refusal response itself and returns ok=false so the
// caller can just `return`. Localized copy, not raw sentinel text — the
// refund flow's fix for the same defect class (ut-docs#731 review
// finding B1: a settings-store read failure inside EvaluateGate is an
// internal fault, not a fiscal posture, so it gets the honest 500/server
// copy, not "no TSE configured").
func enforceCashAdjustmentFiscalGate(dp *common.Deps, w http.ResponseWriter, r *http.Request) (fiscal.Gate, bool) {
	gate, err := enforceFiscalGate(r.Context(), dp)
	if err != nil {
		locale := httpx.ResolveLocale(w, r)
		var fiscalNC *fiscalNeverConfiguredError
		var fiscalTF *fiscalTSEFailingError
		switch {
		case errors.As(err, &fiscalTF):
			log.Printf("cash adjustment rejected: %v (ADR-0048 fiscal hard gate)", err)
			respondAdjustmentError(w, r, http.StatusConflict, httpx.T(locale, "refund.error.fiscal_tse_failing"))
		case errors.As(err, &fiscalNC):
			log.Printf("cash adjustment rejected: %v (ADR-0048 fiscal hard gate)", err)
			respondAdjustmentError(w, r, http.StatusConflict, httpx.T(locale, fiscalNC.refundKey()))
		default:
			log.Printf("cash adjustment: fiscal gate evaluation failed: %v", err)
			respondAdjustmentError(w, r, http.StatusInternalServerError, httpx.T(locale, "refund.error.server"))
		}
		return gate, false
	}
	return gate, true
}

// auditCashAdjustmentOverride writes the same per-completion
// unsigned_override audit marker completeTender/the refund flow write for a
// sale/return taken during an active TSE-override window (ADR-0048
// Decision 3) — the journal must show exactly which money-moving
// completions, payouts included, were taken unsigned. Best-effort after the
// fact: the adjustment is already committed, so a failed marker write is
// logged, never unwinds it. entity_type "shift_adjustment" (not "shift",
// which pos.RecordCashAdjustment's own cash_adjustment audit row already
// uses for the shift as a whole) keyed on the specific adjustmentID, so
// this marker identifies the one payout taken under override, not the
// shift.
func auditCashAdjustmentOverride(ctx context.Context, dp *common.Deps, gate fiscal.Gate, actorID, adjustmentID string) {
	if gate.Decision != fiscal.AllowedWithOverride {
		return
	}
	repo := data.NewPOSRepo(dp.Db)
	if auditErr := repo.InsertAudit(ctx, nil, actorID, "shift_adjustment", adjustmentID, "unsigned_override", map[string]any{
		"override_actor":  gate.OverrideActor,
		"override_reason": gate.OverrideReason,
		"override_until":  gate.OverrideUntil.UTC().Format(time.RFC3339),
	}, time.Now().UTC().Format(time.RFC3339), ""); auditErr != nil {
		log.Printf("fiscal gate: unsigned_override audit marker for cash adjustment %s failed: %v", adjustmentID, auditErr)
	}
}

// RecordCashAdjustment handles POST /api/shifts/adjustment
func RecordCashAdjustment(dp *common.Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		var req CashAdjustmentRequest

		// Handle both JSON and form-encoded data
		jsonBody := strings.Contains(r.Header.Get("Content-Type"), "application/json")
		if jsonBody {
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				respondAdjustmentError(w, r, http.StatusBadRequest, "invalid JSON")
				return
			}
		} else {
			if err := r.ParseForm(); err != nil {
				respondAdjustmentError(w, r, http.StatusBadRequest, "invalid form data")
				return
			}
			req.ShiftID = r.FormValue("shift_id")
			req.Type = r.FormValue("type")
			req.Reason = r.FormValue("reason")
			if amtStr := r.FormValue("amount"); amtStr != "" {
				if amt, err := strconv.ParseInt(amtStr, 10, 64); err == nil {
					req.Amount = amt
				}
			}
		}

		// Get actor from session
		actorID := getSessionUserID(r)
		if actorID == "" {
			respondAdjustmentError(w, r, http.StatusUnauthorized, "authentication required")
			return
		}

		// Validate input
		if req.ShiftID == "" {
			respondAdjustmentError(w, r, http.StatusBadRequest, "shift_id required")
			return
		}
		if req.Type != "payout" && req.Type != "adjustment" && req.Type != "skim" && req.Type != fiscalMoveFloat {
			respondAdjustmentError(w, r, http.StatusBadRequest, "type must be 'payout', 'adjustment', 'skim' or 'float'")
			return
		}
		if req.Amount == 0 {
			respondAdjustmentError(w, r, http.StatusBadRequest, "amount must be non-zero")
			return
		}
		if req.Reason == "" {
			respondAdjustmentError(w, r, http.StatusBadRequest, "reason required")
			return
		}
		// type=payout is, by definition, cash LEAVING the till — a positive
		// amount there would record a payout that actually adds cash, an
		// audit row lying about its own direction (the same class of gap
		// this change closes for the type/sign mismatch below). Doesn't
		// affect expected-cash math (that's sign-only, see
		// pos.RecordCashAdjustment/SumShiftAdjustments) but the audit trail
		// itself must stay honest about what happened.
		if req.Type == "payout" && req.Amount > 0 {
			respondAdjustmentError(w, r, http.StatusBadRequest, "a payout amount must be negative")
			return
		}
		// Same direction-honesty rule for a skim (ut-docs#1006): skimming is,
		// by definition, cash leaving the drawer for the safe — a positive
		// "skim" would be an audit row lying about its own direction.
		if req.Type == "skim" && req.Amount > 0 {
			respondAdjustmentError(w, r, http.StatusBadRequest, "a skim amount must be negative")
			return
		}
		if req.Type == fiscalMoveFloat && req.Amount < 0 {
			respondAdjustmentError(w, r, http.StatusBadRequest, "cash put in must be a positive amount")
			return
		}

		// Authorization whenever cash actually LEAVES the till (a negative
		// amount) — gated on the sign, not the declared "type", because
		// "type" is a client-supplied label with no sign enforcement: a
		// cashier could otherwise pick "adjustment" instead of "payout" for
		// the same negative amount and bypass a type-only gate entirely
		// (ut-docs#266). Positive adjustments (cash going in, e.g. a float
		// top-up correction) are unaffected.
		//
		// ut-docs#3134: the gate is the cash_adjustment permission — a role
		// granted it records the payout itself; any other session needs a
		// manager's bound single-use approval (ut-docs#7141) of exactly this
		// shift, type, amount and reason; the approver becomes the audit
		// actor, the blocked session user is recorded alongside. A blank PIN
		// never reaches AuthorizeManager, so it burns no lockout attempt.
		blockedActorID := ""
		if req.Amount < 0 {
			// Refuse a shift that is gone or closed BEFORE any prompt
			// (ut-docs#7142); the race after the gate is data.ErrShiftNotOpen
			// below (#7595). Same code and text as that write's refusal.
			shift, err := data.NewPOSRepo(dp.Db).GetShift(ctx, req.ShiftID)
			if errors.Is(err, sql.ErrNoRows) {
				respondAdjustmentError(w, r, http.StatusNotFound, data.ErrShiftNotOpen.Error())
				return
			}
			if err != nil {
				respondAdjustmentError(w, r, http.StatusInternalServerError, fmt.Sprintf("query shift: %v", err))
				return
			}
			if !shift.Open {
				respondAdjustmentError(w, r, http.StatusConflict, data.ErrShiftNotOpen.Error())
				return
			}
			locale := httpx.ResolveLocale(w, r)
			amount := httpx.FormatMoneyDisplay(-req.Amount, locale)
			key := "elevation.summary.cash_adjustment_out"
			switch req.Type {
			case "payout":
				key = "elevation.summary.cash_payout"
			case "skim":
				key = "elevation.summary.cash_skim"
			}
			pin, tok := shiftsApprovalInputs(r, jsonBody, req.ManagerPIN, req.Approval)
			approver, blocked, ok := shiftsBoundGate(dp, w, r, "/api/shifts/adjustment", "#shift-result",
				fmt.Sprintf(httpx.T(locale, key), amount, req.Reason),
				[]elevationHiddenField{
					{"shift_id", req.ShiftID},
					{"type", req.Type},
					{"amount", strconv.FormatInt(req.Amount, 10)},
					{"reason", req.Reason},
				}, []string{shift.RegisterID, shift.OpenedAt, "open"}, pin, tok)
			if !ok {
				return
			}
			if blocked != "" {
				actorID = approver
				blockedActorID = blocked
			}
		}

		// DE+TR fiscal-signing-device hard gate (ADR-0048, ut-docs#998, fiscal.RequiresHardGate): same scope as the
		// manager-approval gate just above — cash actually LEAVING the till
		// (a negative amount), not every adjustment. A positive adjustment
		// (float top-up) isn't the payout this gate exists for. Checked
		// after the manager PIN (an unapproved payout should fail on
		// authorization first, not leak fiscal state to an unapproved
		// request) and before the money-moving call itself.
		var gate fiscal.Gate
		if req.Amount < 0 {
			var ok bool
			gate, ok = enforceCashAdjustmentFiscalGate(dp, w, r)
			if !ok {
				return
			}
		}

		// Record adjustment
		adjustmentID, err := pos.RecordCashAdjustment(ctx, dp.Db, pos.CashAdjustmentInput{
			ShiftID: req.ShiftID,
			Type:    req.Type,
			Amount:  money.FromMinor(req.Amount),
			Reason:  req.Reason,
			ActorID: actorID,
			// ut-docs#3134: set only when a manager PIN approved it.
			BlockedActorID: blockedActorID,
		})
		if err != nil {
			// ut-docs#7595: the shift closed between the check and the write.
			if errors.Is(err, data.ErrShiftNotOpen) {
				respondAdjustmentError(w, r, http.StatusConflict, err.Error())
				return
			}
			respondAdjustmentError(w, r, http.StatusInternalServerError, err.Error())
			return
		}
		auditCashAdjustmentOverride(ctx, dp, gate, actorID, adjustmentID)
		recordFiscalCashMovement(ctx, dp, adjustmentID, req.Type, money.FromMinor(req.Amount), 0)

		respondAdjustmentSuccess(w, r, CashAdjustmentResponse{AdjustmentID: adjustmentID, Success: true})
	}
}

// PfandRueckgabeRequest models input for a bottle-deposit cash payout.
type PfandRueckgabeRequest struct {
	Amount int64 `json:"amount"` // minor units, must be > 0 (the amount paid out)
	// TaxRateBP is the VAT rate of the goods the deposit was paid for; 0 = the shop's own rate.
	TaxRateBP int `json:"tax_rate_bp"`
	// ManagerPIN and Approval: the JSON second step of the bound approval
	// (ut-docs#7141); see ShiftCloseRequest.
	ManagerPIN string `json:"manager_pin"`
	Approval   string `json:"approval"`
}

// PfandRueckgabe handles POST /api/shifts/pfandrueckgabe — a first-class,
// manager-gated bottle-deposit cash payout. Recorded via the same
// cash-adjustment machinery as any other payout (internal/pos.
// RecordCashAdjustment), with a fixed reason so it's reportable distinctly
// from free-text adjustments (pos.CashAdjustmentReasonPfandrueckgabe).
func PfandRueckgabe(dp *common.Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		var req PfandRueckgabeRequest

		jsonBody := strings.Contains(r.Header.Get("Content-Type"), "application/json")
		if jsonBody {
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				respondAdjustmentError(w, r, http.StatusBadRequest, "invalid JSON")
				return
			}
		} else {
			if err := r.ParseForm(); err != nil {
				respondAdjustmentError(w, r, http.StatusBadRequest, "invalid form data")
				return
			}
			if amtStr := r.FormValue("amount"); amtStr != "" {
				if amt, err := strconv.ParseInt(amtStr, 10, 64); err == nil {
					req.Amount = amt
				}
			}
			if v := r.FormValue("tax_rate_bp"); v != "" {
				bp, err := strconv.Atoi(v)
				if err != nil {
					respondAdjustmentError(w, r, http.StatusBadRequest, errUnknownDepositRate.Error())
					return
				}
				req.TaxRateBP = bp
			}
		}

		if req.Amount <= 0 {
			respondAdjustmentError(w, r, http.StatusBadRequest, "amount must be greater than zero")
			return
		}
		if refused, err := depositRefundRefused(ctx, dp); err != nil {
			respondAdjustmentError(w, r, http.StatusInternalServerError, err.Error())
			return
		} else if refused {
			respondAdjustmentError(w, r, http.StatusConflict, httpx.T(httpx.ResolveLocale(w, r), "pfand.error.cannot_be_recorded"))
			return
		}
		rateBP, err := depositRateOf(ctx, dp, req.TaxRateBP)
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, errUnknownDepositRate) {
				status = http.StatusBadRequest
			}
			respondAdjustmentError(w, r, status, err.Error())
			return
		}

		actorID := getSessionUserID(r)
		if actorID == "" {
			respondAdjustmentError(w, r, http.StatusUnauthorized, "authentication required")
			return
		}

		// A payout is a WRITE against a shift, so it resolves against THIS
		// till's own register identity — never "whichever shift was opened
		// most recently anywhere", the heuristic that paid deposits out of
		// another register's drawer on a two-register shop (ut-docs#268).
		registerID, err := pos.ResolveTillRegisterID(ctx, dp.Db, dp.Settings)
		if err != nil {
			if errors.Is(err, pos.ErrRegisterIdentityAmbiguous) {
				respondAdjustmentError(w, r, http.StatusConflict, "this till's register is not set — choose it in Settings > Tills before recording a payout")
				return
			}
			respondAdjustmentError(w, r, http.StatusInternalServerError, err.Error())
			return
		}
		current, hasOpen, err := data.NewPOSRepo(dp.Db).CurrentOpenShiftForRegister(ctx, registerID)
		if err != nil {
			respondAdjustmentError(w, r, http.StatusInternalServerError, err.Error())
			return
		}
		if !hasOpen {
			respondAdjustmentError(w, r, http.StatusNotFound, "shift not found or already closed")
			return
		}

		// Pfand is cash leaving the drawer, so it follows the cash_adjustment
		// permission like a payout (ut-docs#7141): a holder records it with no
		// PIN; any other session needs a manager's bound single-use approval of
		// this amount on this till's open shift. The register and shift are
		// resolved above so an impossible request is refused before any prompt
		// (ut-docs#7142); the approval dies if the shift changes meanwhile.
		locale := httpx.ResolveLocale(w, r)
		pin, tok := shiftsApprovalInputs(r, jsonBody, req.ManagerPIN, req.Approval)
		approver, blocked, ok := shiftsBoundGate(dp, w, r, "/api/shifts/pfandrueckgabe", "#pfand-result",
			fmt.Sprintf(httpx.T(locale, "elevation.summary.pfand_payout"), httpx.FormatMoneyDisplay(req.Amount, locale)),
			[]elevationHiddenField{{"amount", strconv.FormatInt(req.Amount, 10)}, {"tax_rate_bp", strconv.Itoa(rateBP)}},
			[]string{registerID, current.ID, current.OpenedAt}, pin, tok)
		if !ok {
			return
		}
		actorID = approver

		// DE+TR fiscal-signing-device hard gate (ADR-0048, ut-docs#998, fiscal.RequiresHardGate) — a PfandRueckgabe is
		// ALWAYS cash leaving the till (validated `req.Amount > 0` above,
		// then negated below), so unlike RecordCashAdjustment's own gate
		// this one applies unconditionally, not on a sign check.
		gate, ok := enforceCashAdjustmentFiscalGate(dp, w, r)
		if !ok {
			return
		}

		adjustmentID, err := pos.RecordCashAdjustment(ctx, dp.Db, pos.CashAdjustmentInput{
			ShiftID: current.ID,
			Type:    "payout",
			Amount:  -money.FromMinor(req.Amount),
			Reason:  pos.CashAdjustmentReasonPfandrueckgabe,
			ActorID: actorID,
			// ut-docs#7141: set only when a manager's approval stood in.
			BlockedActorID: blocked,
		})
		if err != nil {
			// ut-docs#7595: the shift closed between the check and the write.
			if errors.Is(err, data.ErrShiftNotOpen) {
				respondAdjustmentError(w, r, http.StatusConflict, err.Error())
				return
			}
			respondAdjustmentError(w, r, http.StatusInternalServerError, err.Error())
			return
		}
		auditCashAdjustmentOverride(ctx, dp, gate, actorID, adjustmentID)
		recordFiscalCashMovement(ctx, dp, adjustmentID, fiscalMoveDeposit, -money.FromMinor(req.Amount), rateBP)

		respondPfandSuccess(w, r, CashAdjustmentResponse{AdjustmentID: adjustmentID, Success: true}, req.Amount)
	}
}

// Helper response functions for shifts. JSON responses use the
// { "data": …, "error": … } envelope universal-till/CLAUDE.md mandates for
// every JSON API response (ut-docs#378).
func respondShiftError(w http.ResponseWriter, r *http.Request, status int, message string) {
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeJSON(w, status, map[string]any{"data": nil, "error": message})
	} else {
		writeHTML(w, status, fmt.Sprintf("<div class='error'>%s</div>", html.EscapeString(message)))
	}
}

func respondShiftSuccess(w http.ResponseWriter, r *http.Request, data ShiftOpenResponse) {
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeJSON(w, http.StatusOK, map[string]any{"data": data, "error": nil})
	} else {
		// ut-docs#1406: was a hardcoded, untranslated "Shift opened: %s" and
		// never escaped — same defect class #1289 fixed on respondCloseSuccess.
		// ut-docs#5810: the confirmation carries no internal id; the JSON
		// branch still returns shift_id for API clients.
		locale := httpx.ResolveLocale(w, r)
		msg := httpx.T(locale, "shifts.open_confirmed")
		writeHTML(w, http.StatusOK, "<div class='success'>"+html.EscapeString(msg)+"</div>")
	}
}

func respondCloseError(w http.ResponseWriter, r *http.Request, status int, message string) {
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeJSON(w, status, map[string]any{"data": nil, "error": message})
	} else {
		writeHTML(w, status, fmt.Sprintf("<div class='error'>%s</div>", html.EscapeString(message)))
	}
}

func respondCloseSuccess(w http.ResponseWriter, r *http.Request, data ShiftCloseResponse) {
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeJSON(w, http.StatusOK, map[string]any{"data": data, "error": nil})
	} else {
		// ut-docs#1289/#1401: was a hardcoded `£%.2f` + `/100` — wrong symbol
		// and wrong scale on any non-GBP or 0-decimal-currency shop
		// (IRR/IRT/IQD/AFN/JPY), and never routed through T() at all. Now
		// currency-aware (httpx.FormatMoney, the same minor→display
		// formatter #1274/#1290 established for this page) and translated,
		// with the amounts interpolated into a locale template rather than
		// baked into the English sentence.
		locale := httpx.ResolveLocale(w, r)
		expected := httpx.FormatMoneyDisplay(data.ExpectedCash, locale)
		actual := httpx.FormatMoneyDisplay(data.ClosingCash, locale)
		variance := httpx.FormatMoneyDisplay(data.Variance, locale)
		var msg string
		if data.Skim != 0 {
			// ut-docs#1006 review finding 9: the HTML path (what the close
			// form actually renders) previously dropped the skim/new-float
			// figures the JSON path already returned — an operator who just
			// skimmed the drawer got no on-screen confirmation of the new
			// float they left it on.
			skim := httpx.FormatMoneyDisplay(-data.Skim, locale)
			newFloat := httpx.FormatMoneyDisplay(data.NewFloat, locale)
			msg = fmt.Sprintf(httpx.T(locale, "shifts.close_success_with_skim"), expected, actual, variance, skim, newFloat)
		} else {
			msg = fmt.Sprintf(httpx.T(locale, "shifts.close_success"), expected, actual, variance)
		}
		out := "<div class='success'>" + html.EscapeString(msg)
		if data.NoSaleCount > 0 {
			// Own line, not space-joined: ja/zh/th don't separate sentences
			// with spaces (ut-docs#5755).
			// Locale digit shape, like the money figures above ({{ qty }}'s Go twin).
			count := httpx.FormatQty(float64(data.NoSaleCount), locale)
			out += "<br>" + html.EscapeString(fmt.Sprintf(httpx.T(locale, "shifts.close_no_sale_opens"), count))
		}
		out += "</div>"
		markShiftsHTMXOK(w, r, "ok")
		if data.ShiftID != "" {
			// ut-docs#5841: offer the shift close slip. Inline, no dialog;
			// the message span is a XR_TARGETS id on /shifts.
			slipURL := html.EscapeString("/api/shifts/" + url.PathEscape(data.ShiftID) + "/close-slip/print")
			out += "<div class='x-report-actions'><button type='button' id='shift-slip-print' class='btn secondary' hx-post='" + slipURL + "'" +
				" hx-target='#shift-slip-print-msg' hx-swap='innerHTML' hx-indicator='#shift-slip-print-busy' hx-disabled-elt='this'>" +
				html.EscapeString(httpx.T(locale, "shifts.close_slip.print")) + "</button>" +
				"<span id='shift-slip-print-busy' class='htmx-indicator muted' role='status'>" + html.EscapeString(httpx.T(locale, "shifts.close_slip.printing")) + "</span></div>" +
				"<span id='shift-slip-print-msg' class='x-report-print-msg' aria-live='polite'></span>"
		}
		writeHTML(w, http.StatusOK, out)
	}
}

func respondAdjustmentError(w http.ResponseWriter, r *http.Request, status int, message string) {
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeJSON(w, status, map[string]any{"data": nil, "error": message})
	} else {
		writeHTML(w, status, fmt.Sprintf("<div class='error'>%s</div>", html.EscapeString(message)))
	}
}

func respondAdjustmentSuccess(w http.ResponseWriter, r *http.Request, data CashAdjustmentResponse) {
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeJSON(w, http.StatusOK, map[string]any{"data": data, "error": nil})
	} else {
		// ut-docs#1504: was a hardcoded, untranslated "Adjustment recorded: %s"
		// and never escaped — same defect class #1289/#1406 fixed on the
		// sibling respondShiftSuccess/respondCloseSuccess in this file.
		// ut-docs#5814: the confirmation carries no internal id; the JSON
		// branch still returns adjustment_id for API clients.
		locale := httpx.ResolveLocale(w, r)
		msg := httpx.T(locale, "shifts.adjustment_confirmed")
		markShiftsHTMXOK(w, r, "ok")
		writeHTML(w, http.StatusOK, "<div class='success'>"+html.EscapeString(msg)+"</div>")
	}
}

// markShiftsHTMXOK sets X-UT-Response on an HTMX success (ut-docs#7141): when
// the success came through the elevation dialog, its elevation-done hook reads
// "ok" to refresh the page region (the dialog's own 200 prompt carries
// "elevation-prompt" and is left alone) and "done" to close the opener dialog.
func markShiftsHTMXOK(w http.ResponseWriter, r *http.Request, v string) {
	if r.Header.Get("HX-Request") != "" {
		w.Header().Set("X-UT-Response", v)
	}
}

// pfandNoticeDismissMs is how long the Pfand confirmation stays up before
// app.js's scheduleToastDismiss removes it (pausable; the ✕ dismisses sooner).
const pfandNoticeDismissMs = 8000

// respondPfandSuccess answers a successful Pfand payout (ut-docs#5823). The
// dialog closes on a 2xx, so an in-dialog message would vanish unseen; the HTML
// branch instead sends only an out-of-band notice into the page-level
// #pfand-notice live region on the menu page (the in-dialog #pfand-result
// target is swapped with nothing). The JSON branch is the shared envelope.
func respondPfandSuccess(w http.ResponseWriter, r *http.Request, data CashAdjustmentResponse, amountMinor int64) {
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		respondAdjustmentSuccess(w, r, data)
		return
	}
	locale := httpx.ResolveLocale(w, r)
	amount := httpx.FormatMoneyDisplay(amountMinor, locale)
	// Escape the template, then substitute the escaped amount wrapped in <bdi>
	// so an RTL paragraph keeps the number and currency symbol in one run.
	tmpl := httpx.T(locale, "pfand.recorded")
	if strings.Count(tmpl, "%s") != 1 || strings.Contains(strings.ReplaceAll(tmpl, "%s", ""), "%") {
		// A translation without exactly one usable %s: use the English template.
		tmpl = httpx.T("en", "pfand.recorded")
	}
	msg := strings.Replace(html.EscapeString(tmpl), "%s", "<bdi>"+html.EscapeString(amount)+"</bdi>", 1)
	// "done", not "ok": /menu has no data-ut-refresh region, so a refresh would
	// reload the page and lose the notice below; the elevation dialog closes
	// the Pfand dialog instead (ut-docs#7141).
	markShiftsHTMXOK(w, r, "done")
	dismiss := httpx.T(locale, "notice.dismiss")
	writeHTML(w, http.StatusOK, fmt.Sprintf(
		`<div id="pfand-notice" hx-swap-oob="innerHTML"><div class="pos-notice success" role="status" data-dismiss-ms="%d"><span class="notice-text">%s</span><button type="button" class="notice-dismiss" aria-label="%s">✕</button></div></div>`,
		pfandNoticeDismissMs, msg, html.EscapeString(dismiss)))
}

// registerShiftsAPI registers shift API routes
func registerShiftsAPI(mux *http.ServeMux, dp *common.Deps) {
	mux.HandleFunc("POST /api/shifts/open", OpenShift(dp))
	mux.HandleFunc("POST /api/shifts/close", CloseShift(dp))
	mux.HandleFunc("POST /api/shifts/adjustment", RecordCashAdjustment(dp))
	mux.HandleFunc("POST /api/shifts/pfandrueckgabe", PfandRueckgabe(dp))
}
