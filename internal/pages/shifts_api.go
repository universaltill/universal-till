package pages

import (
	"context"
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
		var openingCash int64
		if req.OpeningCash != nil {
			openingCash = *req.OpeningCash
		} else {
			carried, ok, err := pos.LastClosedShiftNewFloat(ctx, dp.Db, req.RegisterID)
			if err != nil {
				respondShiftError(w, r, http.StatusInternalServerError, err.Error())
				return
			}
			if ok {
				openingCash = carried.Minor()
			}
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

		respondShiftSuccess(w, r, ShiftOpenResponse{ShiftID: opened.ShiftID, Success: true})
		dispatchShiftOpened(ctx, dp, opened) // best-effort, after commit and response (ut-docs#5770)
	}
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
	// ManagerPIN authorizes a skim (ut-docs#1006 review finding 1) — a skim
	// moves real cash out of the drawer, the same class of action
	// RecordCashAdjustment's sign-based gate requires a manager PIN for
	// (ut-docs#266); only required/checked when Skim > 0, same as that
	// handler's own gate only fires on a negative amount.
	ManagerPIN string `json:"manager_pin"`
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
		contentType := r.Header.Get("Content-Type")
		if strings.Contains(contentType, "application/json") {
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
			req.ManagerPIN = r.FormValue("manager_pin")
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

		// Get actor from session (the skim audit row's actor when no PIN
		// gate applies — mirrors RecordCashAdjustment's actorID pattern)
		actorID := getSessionUserID(r)

		// Authorization whenever a skim actually moves cash out of the
		// drawer (ut-docs#1006 review finding 1) — a skim is exactly the
		// class of action RecordCashAdjustment's sign-based gate exists for
		// (ut-docs#266), and closing a shift must not become a way to move
		// cash out without that same authorization just because the skim
		// audit row is written here rather than through
		// RecordCashAdjustment (which requires the shift to still be open).
		// A plain close (no skim) stays ungated, same as a positive
		// adjustment does today.
		//
		// ut-docs#3134: the gate is the cash_adjustment permission — a role
		// granted it on /users/permissions skims with no PIN (the session
		// user is the approver of record); any other session needs a
		// manager PIN (checkOrElevate), whose owner is recorded as the
		// approver and the blocked session user alongside it. A blank PIN
		// never reaches AuthorizeManager (checkOrElevate returns
		// needsElevation with no Err), so it burns no lockout attempt.
		skimApproverID := ""
		skimBlockedActorID := ""
		if req.Skim > 0 {
			authOff := auth.Disabled(os.Getenv("UT_AUTH"))
			if !authOff {
				elev := checkOrElevate(dp, r, "cash_adjustment", strings.TrimSpace(req.ManagerPIN))
				switch elev.Outcome {
				case needsElevation:
					status := http.StatusForbidden
					if errors.Is(elev.Err, auth.ErrLockedOut) {
						status = http.StatusTooManyRequests
					}
					respondCloseError(w, r, status, "manager PIN required")
					return
				case elevated:
					skimApproverID = elev.ApproverID
					skimBlockedActorID = elev.ActorID
				default: // allowed
					skimApproverID = actorID
					if skimApproverID == "" {
						// canPerform can't be true without a session user
						// while auth is on; fail closed if it ever is.
						respondCloseError(w, r, http.StatusForbidden, "manager PIN required")
						return
					}
				}
			} else {
				// Auth disabled (test/dev mode, UT_AUTH) — same convention
				// RecordCashAdjustment follows: the gate itself is skipped,
				// but CloseShift still requires a non-empty
				// SkimApproverID, so fall back to the session actor.
				skimApproverID = actorID
			}
		}

		// 404 pre-check; pos.CloseShift computes and stores expected cash.
		_, ok, err := repo.GetShiftOpeningCash(ctx, req.ShiftID)
		if err != nil {
			respondCloseError(w, r, http.StatusInternalServerError, fmt.Sprintf("query shift: %v", err))
			return
		}
		if !ok {
			respondCloseError(w, r, http.StatusNotFound, "shift not found or already closed")
			return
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
	ShiftID    string `json:"shift_id"`
	Type       string `json:"type"`   // payout|adjustment
	Amount     int64  `json:"amount"` // minor units, negative for payout
	Reason     string `json:"reason"`
	ManagerPIN string `json:"manager_pin"`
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
			respondAdjustmentError(w, r, http.StatusConflict, httpx.T(locale, "refund.error.fiscal_never_configured"))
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
		contentType := r.Header.Get("Content-Type")
		if strings.Contains(contentType, "application/json") {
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
			req.ManagerPIN = r.FormValue("manager_pin")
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
		if req.Type != "payout" && req.Type != "adjustment" && req.Type != "skim" {
			respondAdjustmentError(w, r, http.StatusBadRequest, "type must be 'payout', 'adjustment' or 'skim'")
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

		// Authorization whenever cash actually LEAVES the till (a negative
		// amount) — gated on the sign, not the declared "type", because
		// "type" is a client-supplied label with no sign enforcement: a
		// cashier could otherwise pick "adjustment" instead of "payout" for
		// the same negative amount and bypass a type-only gate entirely
		// (ut-docs#266). Positive adjustments (cash going in, e.g. a float
		// top-up correction) are unaffected, same as the existing
		// refund/PfandRueckgabe gates only ever covering cash leaving the
		// till.
		//
		// ut-docs#3134: the gate is the cash_adjustment permission — a role
		// granted it records the payout itself with no PIN; any other
		// session needs a manager PIN (checkOrElevate), whose owner becomes
		// the audit actor, mirroring PfandRueckgabe/refund, with the
		// blocked session user recorded alongside. An empty PIN never
		// reaches AuthorizeManager (checkOrElevate returns needsElevation
		// with no Err), so a blank manager_pin — the natural first mistake,
		// since this field can't be HTML-`required` — burns no failed
		// attempt from the lockout budget shared with keypad login.
		blockedActorID := ""
		if req.Amount < 0 {
			authOff := auth.Disabled(os.Getenv("UT_AUTH"))
			if !authOff {
				elev := checkOrElevate(dp, r, "cash_adjustment", strings.TrimSpace(req.ManagerPIN))
				switch elev.Outcome {
				case needsElevation:
					status := http.StatusForbidden
					if errors.Is(elev.Err, auth.ErrLockedOut) {
						status = http.StatusTooManyRequests
					}
					respondAdjustmentError(w, r, status, "manager PIN required")
					return
				case elevated:
					actorID = elev.ApproverID
					blockedActorID = elev.ActorID
				}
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

		respondAdjustmentSuccess(w, r, CashAdjustmentResponse{AdjustmentID: adjustmentID, Success: true})
	}
}

// PfandRueckgabeRequest models input for a bottle-deposit cash payout.
type PfandRueckgabeRequest struct {
	Amount     int64  `json:"amount"` // minor units, must be > 0 (the amount paid out)
	ManagerPIN string `json:"manager_pin"`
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

		contentType := r.Header.Get("Content-Type")
		if strings.Contains(contentType, "application/json") {
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				respondAdjustmentError(w, r, http.StatusBadRequest, "invalid JSON")
				return
			}
		} else {
			if err := r.ParseForm(); err != nil {
				respondAdjustmentError(w, r, http.StatusBadRequest, "invalid form data")
				return
			}
			req.ManagerPIN = r.FormValue("manager_pin")
			if amtStr := r.FormValue("amount"); amtStr != "" {
				if amt, err := strconv.ParseInt(amtStr, 10, 64); err == nil {
					req.Amount = amt
				}
			}
		}

		if req.Amount <= 0 {
			respondAdjustmentError(w, r, http.StatusBadRequest, "amount must be greater than zero")
			return
		}

		actorID := getSessionUserID(r)
		if actorID == "" {
			respondAdjustmentError(w, r, http.StatusUnauthorized, "authentication required")
			return
		}

		// Manager approval; the PIN owner is the audit actor (pos-auth),
		// mirroring refund_page.go's gate — paying cash out is at least as
		// sensitive as a refund.
		authOff := auth.Disabled(os.Getenv("UT_AUTH"))
		if !authOff {
			// Same adjacent fix as RecordCashAdjustment's own gate
			// (ut-docs#266 review finding): this field also isn't
			// HTML-`required` (index.html), so a blank submission is a
			// real, easy first mistake — reject it before it burns a
			// failed-attempt count shared device-wide with keypad login.
			if strings.TrimSpace(req.ManagerPIN) == "" {
				respondAdjustmentError(w, r, http.StatusForbidden, "manager PIN required")
				return
			}
			approver, err := dp.AuthSvc.AuthorizeManager(ctx, strings.TrimSpace(req.ManagerPIN))
			if err != nil {
				status := http.StatusForbidden
				if errors.Is(err, auth.ErrLockedOut) {
					status = http.StatusTooManyRequests
				}
				respondAdjustmentError(w, r, status, "manager PIN required")
				return
			}
			actorID = approver.ID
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
		writeHTML(w, http.StatusOK, "<div class='success'>"+html.EscapeString(msg)+"</div>")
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
