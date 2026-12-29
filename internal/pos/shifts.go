package pos

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/money"
)

// ShiftInput captures data for opening a shift
type ShiftInput struct {
	ShiftID     string
	RegisterID  string
	CashierID   string
	OpeningCash money.Money
}

// ShiftCloseInput captures data for closing a shift
type ShiftCloseInput struct {
	ShiftID     string
	ClosingCash money.Money
	Note        string
	// Skim is the cash moved from the counted drawer to the safe at close
	// (ut-docs#1006). Zero means no skim. Must be >= 0 and <= ClosingCash —
	// it's an amount being removed; the sign is handled internally (the
	// audit row records it negative, like any other cash leaving the till).
	// The skim never feeds back into expected/calculated cash: variance is
	// checked against the count BEFORE the skim is applied.
	Skim money.Money
	// SkimReason is the optional free-text reason recorded on the skim's
	// audit row; defaults to CashAdjustmentReasonSkim when empty.
	SkimReason string
	// CountProtocol is an optional denomination-count JSON blob persisted
	// with the close: a flat object keyed by denomination in minor units
	// mapping to piece count, e.g. {"5000":2,"100":13}. Must be well-formed
	// JSON when non-empty.
	CountProtocol string
	// SkimApproverID is the manager who authorized the skim (ut-docs#1006
	// review finding 1) — required whenever Skim > 0. A skim moves real
	// cash out of the drawer, the exact class of action
	// RecordCashAdjustment's sign-based manager-PIN gate exists for
	// (ut-docs#266); closing a shift must not become a way to move cash out
	// without that same authorization just because it bypasses
	// RecordCashAdjustment itself (which requires an open shift). The
	// caller (the HTTP handler) is responsible for running the PIN check
	// and resolving this to the approving manager's user id — this
	// function only enforces that it was actually done, and records that
	// manager (not the shift's cashier) as the skim audit row's actor.
	SkimApproverID string
	// SkimBlockedActorID (ut-docs#3134) is the session user whose role
	// lacks cash_adjustment when SkimApproverID came from a manager-PIN
	// elevation — recorded as the skim audit row's blocked_actor_id
	// (InsertAuditElevated, ut-docs#557). Empty when the session user was
	// allowed to skim themselves.
	SkimBlockedActorID string
}

// CashAdjustmentReasonPfandrueckgabe is the fixed reason recorded for
// bottle-deposit cash payouts, so they're distinguishable in reports from
// any other free-text cash adjustment.
const CashAdjustmentReasonPfandrueckgabe = "Pfandrückgabe"

// CashAdjustmentReasonSkim is the default reason recorded for a
// skim-to-safe when the operator gives none — reason stays free text,
// unlike Pfandrückgabe this is just a suggested default.
const CashAdjustmentReasonSkim = "Skim to safe"

// CashAdjustmentInput captures payouts or adjustments affecting expected cash
type CashAdjustmentInput struct {
	ShiftID string
	// Type is one of:
	//   payout     — cash paid out of the drawer (supplier, petty cash, …)
	//   adjustment — a correction in either direction (float top-up, …)
	//   skim       — cash moved from the drawer to the safe (ut-docs#1006)
	// No TSE/fiscal gate applies to any of these — whether cash
	// adjustments get the ADR-0048 hard-gate is ut-docs#998's open
	// question, deliberately not decided here.
	Type    string
	Amount  money.Money // negative for cash leaving the drawer (payout/skim)
	Reason  string
	ActorID string
	// BlockedActorID (ut-docs#3134): when ActorID is a manager who approved
	// by PIN, the session user who was blocked — written as the audit
	// row's blocked_actor_id (InsertAuditElevated). Empty otherwise.
	BlockedActorID string
}

// OpenedShift is what OpenShift committed (ut-docs#5770): the shift.opened
// event carries these exact values, never a re-stamp.
type OpenedShift struct {
	ShiftID     string
	RegisterID  string
	CashierID   string
	OpeningCash money.Money
	OpenedAt    string // the row's exact RFC 3339 UTC string
}

// ClosedShift is what CloseShift committed (ut-docs#5770).
type ClosedShift struct {
	ShiftID      string
	RegisterID   string
	CashierID    string
	OpenedAt     string // the row's exact strings
	ClosedAt     string
	OpeningCash  money.Money
	ClosingCash  money.Money
	ExpectedCash money.Money // as stored: opening + cash takings + adjustments, before the skim
	Variance     money.Money // closing - expected; may be negative
	Skim         money.Money
	NewFloat     money.Money
}

// OpenShift creates a new shift record with opening cash and audit entry,
// and returns what it committed. On error the zero OpenedShift is returned.
func OpenShift(ctx context.Context, sqlDB *sql.DB, in ShiftInput) (OpenedShift, error) {
	repo := data.NewPOSRepo(sqlDB)
	if in.RegisterID == "" {
		return OpenedShift{}, errors.New("register_id required")
	}
	if in.CashierID == "" {
		return OpenedShift{}, errors.New("cashier_id required")
	}
	if in.OpeningCash < 0 {
		return OpenedShift{}, errors.New("opening_cash must be >= 0")
	}

	// Check if there's already an open shift for this register
	existingID, err := repo.FindOpenShiftForRegister(ctx, nil, in.RegisterID)
	if err != nil {
		return OpenedShift{}, err
	}
	if existingID != "" {
		return OpenedShift{}, fmt.Errorf("register %s already has an open shift: %s", in.RegisterID, existingID)
	}

	shiftID := in.ShiftID
	if shiftID == "" {
		shiftID = uuid.NewString()
	}

	// The stamp is taken INSIDE the write transaction (ut-docs#5831 B1): a stamp read
	// before the lock but committed after a Z's bound would belong to no Z window.
	var now string
	err = db.WithTx(ctx, sqlDB, func(tx *sql.Tx) error {
		now = time.Now().UTC().Format(time.RFC3339)
		if err := repo.InsertShift(ctx, tx, shiftID, in.RegisterID, in.CashierID, in.OpeningCash.Minor(), now); err != nil {
			return err
		}
		payload := map[string]any{
			"register_id":  in.RegisterID,
			"cashier_id":   in.CashierID,
			"opening_cash": in.OpeningCash.Minor(),
		}
		if err := repo.InsertAudit(ctx, tx, in.CashierID, "shift", shiftID, "open", payload, now, ""); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return OpenedShift{}, err
	}

	return OpenedShift{
		ShiftID: shiftID, RegisterID: in.RegisterID, CashierID: in.CashierID,
		OpeningCash: in.OpeningCash, OpenedAt: now,
	}, nil
}

// CloseShift closes an existing shift, calculates expected cash, and
// persists closing cash. With a Skim it also records the skim-to-safe
// (ut-docs#1006): new_float = counted closing cash minus the skim, and the
// skim lands as a cash_adjustment audit row in the SAME transaction as the
// close — written directly here rather than via RecordCashAdjustment,
// which requires the shift to still be open (it no longer is at that
// point), but in the exact shape RecordCashAdjustment writes so
// SumShiftAdjustments-style queries treat it identically. Expected cash is
// computed BEFORE the close is persisted, so the skim row can never feed
// back into the calculated figure — variance compares the count against
// takings, before any skim.
func CloseShift(ctx context.Context, sqlDB *sql.DB, in ShiftCloseInput) (ClosedShift, error) {
	repo := data.NewPOSRepo(sqlDB)
	if in.ShiftID == "" {
		return ClosedShift{}, errors.New("shift_id required")
	}
	if in.ClosingCash < 0 {
		return ClosedShift{}, errors.New("closing_cash must be >= 0")
	}
	if in.Skim < 0 {
		return ClosedShift{}, errors.New("skim must be >= 0")
	}
	if in.Skim > in.ClosingCash {
		return ClosedShift{}, errors.New("skim cannot exceed the counted closing cash")
	}
	if in.Skim > 0 && in.SkimApproverID == "" {
		return ClosedShift{}, errors.New("skim requires an authorized approver")
	}
	if in.CountProtocol != "" && !ValidCountProtocol(in.CountProtocol) {
		return ClosedShift{}, errors.New("count_protocol must be a flat JSON object of denomination:count")
	}

	// ut-docs#7595: load the open shift, compute the drawer figure and close
	// inside ONE write transaction (BEGIN IMMEDIATE), so two closers
	// serialize: the second finds the shift closed and changes nothing. The
	// expected cash is read under the same lock a payout needs to land, so
	// the stored figure includes every adjustment recorded before the close.
	// Stamp inside the write transaction (ut-docs#5831 B1), see OpenShift.
	var (
		registerID, cashierID, openedAt string
		openingCash, expectedCash       int64
		newFloat, variance              money.Money
		now                             string
	)
	err := db.WithTx(ctx, sqlDB, func(tx *sql.Tx) error {
		var err error
		registerID, cashierID, openedAt, openingCash, err = repo.LoadShiftForClose(ctx, tx, in.ShiftID)
		if err != nil {
			return err
		}
		expectedCash, err = repo.ComputeExpectedCashTx(ctx, tx, in.ShiftID, openingCash)
		if err != nil {
			return fmt.Errorf("compute expected cash: %w", err)
		}
		newFloat = in.ClosingCash - in.Skim
		variance = in.ClosingCash - money.FromMinor(expectedCash)
		now = time.Now().UTC().Format(time.RFC3339)
		if err := repo.UpdateShiftClose(ctx, tx, in.ShiftID, in.ClosingCash.Minor(), expectedCash, newFloat.Minor(), in.Note, in.CountProtocol, now); err != nil {
			return err
		}
		payload := map[string]any{
			"closing_cash":  in.ClosingCash.Minor(),
			"expected_cash": expectedCash,
			"variance":      variance.Minor(),
			"note":          in.Note,
		}
		if err := repo.InsertAudit(ctx, tx, cashierID, "shift", in.ShiftID, "close", payload, now, ""); err != nil {
			return err
		}
		if in.Skim > 0 {
			reason := in.SkimReason
			if reason == "" {
				reason = CashAdjustmentReasonSkim
			}
			skimPayload := map[string]any{
				"shift_id": in.ShiftID,
				"type":     "skim",
				"amount":   (-in.Skim).Minor(),
				"reason":   reason,
				// at_close (ut-docs#1146 review finding F1) marks this row as
				// THE close-time skim explicitly, rather than leaving
				// data.CashReconciliationForLocalDay to infer it from
				// created_at == closed_at alone -- both are stamped from this
				// same `now`, but only to second precision (time.RFC3339), so
				// a mid-shift skim landing in the same wall-clock second as
				// this close would otherwise be misclassified as this one.
				"at_close": true,
			}
			if in.SkimBlockedActorID != "" {
				if err := repo.InsertAuditElevated(ctx, tx, in.SkimApproverID, in.SkimBlockedActorID, "shift", in.ShiftID, "cash_adjustment", skimPayload, now, ""); err != nil {
					return err
				}
			} else if err := repo.InsertAudit(ctx, tx, in.SkimApproverID, "shift", in.ShiftID, "cash_adjustment", skimPayload, now, ""); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return ClosedShift{}, err
	}

	return ClosedShift{
		ShiftID: in.ShiftID, RegisterID: registerID, CashierID: cashierID,
		OpenedAt: openedAt, ClosedAt: now,
		OpeningCash: money.FromMinor(openingCash), ClosingCash: in.ClosingCash,
		ExpectedCash: money.FromMinor(expectedCash), Variance: variance,
		Skim: in.Skim, NewFloat: newFloat,
	}, nil
}

// maxCountProtocolLen bounds the denomination-count JSON blob a client can
// attach to a close — generous for any real currency's note/coin set, but
// not unbounded (ut-docs#1006 review finding 6: a client-supplied blob
// written straight into the shifts row had no size limit).
const maxCountProtocolLen = 4096

// ValidCountProtocol reports whether s is a flat JSON object mapping a
// denomination to a piece count, e.g. {"5000":2,"100":13} — the documented
// count_protocol shape, and exactly what ReadCountProtocol can read back
// without dropping anything (ut-docs#6159):
//   - every key is a canonical positive integer in minor units (digits
//     only, no sign, no leading zero, no whitespace, fits int64);
//   - every value is a bare JSON number token (a quoted "3" is refused)
//     that is a non-negative integer fitting int64 (3.5, 1e2, -1, null,
//     true are refused); 0 pieces is allowed;
//   - no denomination*pieces product and no running sum overflows int64;
//   - no key appears twice, and nothing but whitespace follows the object.
//
// json.Valid alone accepts any JSON value (a bare string, a number, an
// array), which silently defeats the contract (ut-docs#1006 review finding
// 6). Exported so the HTTP handler can pre-validate and return 400 rather
// than relying on CloseShift's own error, which the handler layer can't
// safely distinguish from a genuine internal error.
func ValidCountProtocol(s string) bool {
	if len(s) > maxCountProtocolLen {
		return false
	}
	// Walk the object token by token rather than decoding into a map: a
	// map silently keeps the last of two duplicate keys, and Decode+More
	// lets a stray trailing "}" or "]" through (ut-docs#6159 review).
	dec := json.NewDecoder(strings.NewReader(s))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool)
	var sum int64
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return false
		}
		k, isKey := kt.(string)
		if !isKey || seen[k] {
			return false
		}
		seen[k] = true
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return false
		}
		denom, ok := parseDenomKey(k)
		if !ok {
			return false
		}
		// A number token starts with '-' or a digit; this refuses quoted
		// numerals, null, booleans and nested values before parsing.
		if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) {
			return false
		}
		pieces, err := strconv.ParseInt(string(raw), 10, 64)
		if err != nil || pieces < 0 {
			return false // also refuses 3.5 and 1e2 (not integer tokens)
		}
		if pieces > math.MaxInt64/denom {
			return false
		}
		line := denom * pieces
		if line > math.MaxInt64-sum {
			return false
		}
		sum += line
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return false
	}
	if _, err := dec.Token(); err != io.EOF {
		return false // anything but whitespace after the object
	}
	return true
}

// LastClosedShiftNewFloat returns the opening float carried forward from a
// register's most recent closed shift (its new_float after any skim,
// falling back to closing_cash for a shift closed before ut-docs#1006).
// ok is false when the register has no closed shift yet.
func LastClosedShiftNewFloat(ctx context.Context, sqlDB *sql.DB, registerID string) (money.Money, bool, error) {
	if registerID == "" {
		return 0, false, errors.New("register_id required")
	}
	carry, ok, err := data.NewPOSRepo(sqlDB).LastClosedShiftCarryForward(ctx, registerID)
	if err != nil || !ok {
		return 0, false, err
	}
	return money.FromMinor(carry), true, nil
}

// RecordCashAdjustment records a payout or adjustment for a shift
// Stores as audit_log entry with action 'cash_adjustment'
func RecordCashAdjustment(ctx context.Context, sqlDB *sql.DB, in CashAdjustmentInput) (string, error) {
	repo := data.NewPOSRepo(sqlDB)
	if in.ShiftID == "" {
		return "", errors.New("shift_id required")
	}
	if in.Type != "payout" && in.Type != "adjustment" && in.Type != "skim" && in.Type != "float" {
		return "", errors.New("type must be 'payout', 'adjustment', 'skim' or 'float'")
	}
	if in.Type == "float" && in.Amount < 0 {
		return "", errors.New("cash put in must be a positive amount")
	}
	if in.Amount == 0 {
		return "", errors.New("amount must be non-zero")
	}
	if in.Reason == "" {
		return "", errors.New("reason required")
	}
	if in.ActorID == "" {
		return "", errors.New("actor_id required")
	}

	adjustmentID := uuid.NewString()
	now := time.Now().UTC().Format(time.RFC3339)

	payload := map[string]any{
		"shift_id": in.ShiftID,
		"type":     in.Type,
		"amount":   in.Amount.Minor(),
		"reason":   in.Reason,
	}
	// ut-docs#7595: the open check and the audit insert are one write
	// transaction, so a close cannot land between them: the row is either
	// recorded before the close (and counted in its expected cash) or refused.
	err := db.WithTx(ctx, sqlDB, func(tx *sql.Tx) error {
		ok, err := repo.ShiftOpenExists(ctx, tx, in.ShiftID)
		if err != nil {
			return err
		}
		if !ok {
			return data.ErrShiftNotOpen
		}
		if in.BlockedActorID != "" {
			return repo.InsertAuditElevated(ctx, tx, in.ActorID, in.BlockedActorID, "shift", in.ShiftID, "cash_adjustment", payload, now, adjustmentID)
		}
		return repo.InsertAudit(ctx, tx, in.ActorID, "shift", in.ShiftID, "cash_adjustment", payload, now, adjustmentID)
	})
	if err != nil {
		return "", err
	}

	return adjustmentID, nil
}
