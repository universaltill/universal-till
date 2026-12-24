package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
)

// ut-docs#8590: payment_holds (migration 180). A hold reserves money on a card;
// it is not a sale and not a payment. The row is its own journal: see the
// migration for the never-twice rule this repo enforces.

// Hold states.
const (
	HoldPlacing   = "placing"
	HoldHeld      = "held"
	HoldCapturing = "capturing"
	HoldCaptured  = "captured"
	HoldReleasing = "releasing"
	HoldReleased  = "released"
	HoldGone      = "gone"
	HoldDeclined  = "declined"
	HoldUnknown   = "unknown"
)

// Hold operations and the definite error codes of the contract.
const (
	HoldOpCapture    = "capture"
	HoldOpRelease    = "release"
	HoldErrStillHeld = "still_held"
	HoldErrGone      = "hold_gone"
)

var (
	ErrHoldNotFound = errors.New("payment hold not found")
	// ErrHoldBusy: the hold is not in a state this step can start from, or
	// another step of it is open.
	ErrHoldBusy = errors.New("payment hold is busy or settled")
	// ErrHoldAmount: zero, or more than the hold.
	ErrHoldAmount = errors.New("payment hold amount out of range")
)

// PaymentHold is one row. Amounts are minor units.
type PaymentHold struct {
	ID, MethodID, Currency, AuthorizeRequestID string
	AmountMinor                                int64
	TransactionRef, ReaderRef                  string
	State                                      string
	OpSeq                                      int
	OpAmountMinor, CapturedMinor               int64
	CaptureRef, SaleID, ExpiresAt, Reason      string
	ActorID                                    string
	CreatedAt, UpdatedAt                       time.Time
}

// HoldOp is a capture or release written down and ready to be asked.
type HoldOp struct {
	HoldID, Op, EventID string
	Seq                 int
	AmountMinor         int64 // capture only
	Repeat              bool  // the same event as an earlier, unanswered try
}

// HoldResult is the plugin's answer to a capture or release.
type HoldResult struct {
	OK            bool
	CapturedMinor int64
	Ref           string
	Error         string
}

// PaymentHoldRepo owns all SQL for payment_holds.
type PaymentHoldRepo struct{ db *sql.DB }

func NewPaymentHoldRepo(db *sql.DB) *PaymentHoldRepo { return &PaymentHoldRepo{db: db} }

const holdCols = `id, method_id, amount_minor, currency, authorize_request_id, transaction_ref, reader_ref, state,
op_seq, op_amount_minor, captured_minor, capture_ref, sale_id, expires_at, reason, actor_id, created_at, updated_at`

func scanHold(row interface{ Scan(...any) error }) (PaymentHold, error) {
	var h PaymentHold
	var created, updated string
	err := row.Scan(&h.ID, &h.MethodID, &h.AmountMinor, &h.Currency, &h.AuthorizeRequestID, &h.TransactionRef, &h.ReaderRef, &h.State,
		&h.OpSeq, &h.OpAmountMinor, &h.CapturedMinor, &h.CaptureRef, &h.SaleID, &h.ExpiresAt, &h.Reason, &h.ActorID, &created, &updated)
	h.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	h.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	return h, err
}

func holdNow() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// Begin inserts a hold in state placing, before the plugin is asked. Its
// authorize request id is hold:<id>.
func (r *PaymentHoldRepo) Begin(ctx context.Context, h PaymentHold) (PaymentHold, error) {
	if h.MethodID == "" || h.AmountMinor <= 0 || !attemptCurrencyRE.MatchString(h.Currency) {
		return PaymentHold{}, ErrHoldAmount
	}
	h.ID = uuid.NewString()
	h.AuthorizeRequestID = "hold:" + h.ID
	h.State = HoldPlacing
	now := holdNow()
	if _, err := r.db.ExecContext(ctx, `INSERT INTO payment_holds (id, method_id, amount_minor, currency, authorize_request_id, reader_ref, state, actor_id, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, h.ID, h.MethodID, h.AmountMinor, h.Currency, h.AuthorizeRequestID, h.ReaderRef, h.State, h.ActorID, now, now); err != nil {
		return PaymentHold{}, fmt.Errorf("payment hold: begin: %w", err)
	}
	return h, nil
}

// Placed: the provider confirmed the hold.
func (r *PaymentHoldRepo) Placed(ctx context.Context, id, ref, expiresAt string) error {
	return r.endPlacing(ctx, id, HoldHeld, ref, expiresAt, "")
}

// PlaceEnded: the place step ended as declined or unknown, with a reason.
func (r *PaymentHoldRepo) PlaceEnded(ctx context.Context, id, state, reason string) error {
	if state != HoldDeclined && state != HoldUnknown && state != HoldGone {
		return ErrHoldBusy
	}
	return r.endPlacing(ctx, id, state, "", "", reason)
}

func (r *PaymentHoldRepo) endPlacing(ctx context.Context, id, state, ref, expiresAt, reason string) error {
	res, err := r.db.ExecContext(ctx, `UPDATE payment_holds SET state = ?, transaction_ref = ?, expires_at = ?, reason = ?, updated_at = ?
WHERE id = ? AND state = ?`, state, ref, expiresAt, reason, holdNow(), id, HoldPlacing)
	return oneRow(res, err)
}

func oneRow(res sql.Result, err error) error {
	if err != nil {
		return fmt.Errorf("payment hold: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrHoldBusy
	}
	return nil
}

// Get returns one hold.
func (r *PaymentHoldRepo) Get(ctx context.Context, id string) (PaymentHold, bool, error) {
	h, err := scanHold(r.db.QueryRowContext(ctx, `SELECT `+holdCols+` FROM payment_holds WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return PaymentHold{}, false, nil
	}
	if err != nil {
		return PaymentHold{}, false, fmt.Errorf("payment hold: get: %w", err)
	}
	return h, true, nil
}

func opState(op string) string {
	if op == HoldOpCapture {
		return HoldCapturing
	}
	return HoldReleasing
}

func holdEventID(op, id string, seq int) string { return op + ":" + id + ":" + strconv.Itoa(seq) }

// BeginOp writes a capture or release down before it is asked: from held it
// takes the hold out of held with op_seq + 1, in one compare-and-set. A hold
// already in this op with the same amount gives the same event again
// (Repeat); anything else is ErrHoldBusy.
func (r *PaymentHoldRepo) BeginOp(ctx context.Context, id, op string, amount int64) (HoldOp, error) {
	if op != HoldOpCapture && op != HoldOpRelease {
		return HoldOp{}, ErrHoldBusy
	}
	if op == HoldOpRelease {
		amount = 0
	}
	h, found, err := r.Get(ctx, id)
	if err != nil {
		return HoldOp{}, err
	}
	if !found {
		return HoldOp{}, ErrHoldNotFound
	}
	if op == HoldOpCapture && (amount <= 0 || amount > h.AmountMinor) {
		return HoldOp{}, ErrHoldAmount
	}
	if h.State == opState(op) && h.OpAmountMinor == amount {
		return HoldOp{HoldID: id, Op: op, Seq: h.OpSeq, EventID: holdEventID(op, id, h.OpSeq), AmountMinor: amount, Repeat: true}, nil
	}
	res, err := r.db.ExecContext(ctx, `UPDATE payment_holds SET state = ?, op_seq = op_seq + 1, op_amount_minor = ?, updated_at = ?
WHERE id = ? AND state = ? AND op_seq = ?`, opState(op), amount, holdNow(), id, HoldHeld, h.OpSeq)
	if err := oneRow(res, err); err != nil {
		// Lost the race: another start of the same op is a repeat.
		if now, ok, gerr := r.Get(ctx, id); gerr == nil && ok && now.State == opState(op) && now.OpAmountMinor == amount && now.OpSeq == h.OpSeq+1 {
			return HoldOp{HoldID: id, Op: op, Seq: now.OpSeq, EventID: holdEventID(op, id, now.OpSeq), AmountMinor: amount, Repeat: true}, nil
		}
		return HoldOp{}, err
	}
	seq := h.OpSeq + 1
	return HoldOp{HoldID: id, Op: op, Seq: seq, EventID: holdEventID(op, id, seq), AmountMinor: amount}, nil
}

// FinishOp records the plugin's answer to op. Only a definite answer moves
// the hold: ok (a capture must report exactly the amount), still_held (back
// to held) or hold_gone. Everything else leaves it open. An answer to an
// older event is ErrHoldBusy.
func (r *PaymentHoldRepo) FinishOp(ctx context.Context, op HoldOp, res HoldResult) error {
	next, ref, captured := "", "", int64(0)
	switch {
	case res.OK && op.Op == HoldOpCapture && res.CapturedMinor == op.AmountMinor && op.AmountMinor > 0:
		next, ref, captured = HoldCaptured, res.Ref, res.CapturedMinor
	case res.OK && op.Op == HoldOpRelease:
		next = HoldReleased
	case !res.OK && res.Error == HoldErrStillHeld:
		next = HoldHeld
	case !res.OK && res.Error == HoldErrGone:
		next = HoldGone
	}
	if next == "" {
		// Unknown: check that op is still the open one, change nothing.
		h, found, err := r.Get(ctx, op.HoldID)
		if err != nil {
			return err
		}
		if !found || h.State != opState(op.Op) || h.OpSeq != op.Seq {
			return ErrHoldBusy
		}
		return nil
	}
	q, err := r.db.ExecContext(ctx, `UPDATE payment_holds SET state = ?, captured_minor = ?, capture_ref = ?, updated_at = ?
WHERE id = ? AND state = ? AND op_seq = ?`, next, captured, ref, holdNow(), op.HoldID, opState(op.Op), op.Seq)
	return oneRow(q, err)
}

// AttachSale records the sale a captured hold paid.
func (r *PaymentHoldRepo) AttachSale(ctx context.Context, id, saleID string) error {
	res, err := r.db.ExecContext(ctx, `UPDATE payment_holds SET sale_id = ?, updated_at = ? WHERE id = ? AND state = ? AND sale_id = ''`,
		saleID, holdNow(), id, HoldCaptured)
	return oneRow(res, err)
}

// holdOpenStates may still hold money on the card.
var holdOpenStates = []any{HoldPlacing, HoldHeld, HoldCapturing, HoldReleasing, HoldUnknown}

// Open lists the holds that may still hold money, oldest first.
func (r *PaymentHoldRepo) Open(ctx context.Context) ([]PaymentHold, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+holdCols+` FROM payment_holds WHERE state IN (?, ?, ?, ?, ?) ORDER BY created_at, rowid LIMIT 500`, holdOpenStates...)
	if err != nil {
		return nil, fmt.Errorf("payment hold: open: %w", err)
	}
	defer rows.Close()
	var out []PaymentHold
	for rows.Next() {
		h, err := scanHold(rows)
		if err != nil {
			return nil, fmt.Errorf("payment hold: scan: %w", err)
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// HeldTotal is the sum of the open holds in currency: money reserved, never sold.
func (r *PaymentHoldRepo) HeldTotal(ctx context.Context, currency string) (int64, error) {
	var sum int64
	args := append([]any{currency}, holdOpenStates...)
	err := r.db.QueryRowContext(ctx, `SELECT COALESCE(SUM(amount_minor), 0) FROM payment_holds WHERE currency = ? AND state IN (?, ?, ?, ?, ?)`, args...).Scan(&sum)
	if err != nil {
		return 0, fmt.Errorf("payment hold: total: %w", err)
	}
	return sum, nil
}
