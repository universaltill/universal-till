package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// ut-docs#6653 (ADR-0136 Decision 9): the durable, append-only journal of
// every electronic payment leg. One row per state change, keyed by the leg's
// authorize request id and an ask counter; a leg is in the state of its
// newest row. Written BEFORE the provider is asked and closed inside the
// sale's own transaction, so a crash between capture and sale leaves a row
// boot can act on. Till-local. No card number, expiry or CVV is ever stored;
// the provider's transaction reference is (a reversal needs it in full, as
// payment_attempts.pi_id already keeps). All SQL for the table lives here.

// Leg states.
const (
	LegAsked         = "asked"
	LegCaptured      = "captured"
	LegUnknown       = "unknown"
	LegDeclined      = "declined"
	LegSettled       = "settled"
	LegReversing     = "reversing"
	LegReversed      = "reversed"
	LegReverseFailed = "reverse_failed"
	LegWarned        = "warned"
	LegResolved      = "resolved"

	// LegReasonRestart is the reason boot writes on a leg it warns about.
	LegReasonRestart = "till_restarted"
	// LegReasonAttemptSettled: boot closed an unknown/asked tap leg whose
	// payment attempt was already settled (ADR-0136 Decision 9.5, ut-docs#7027).
	LegReasonAttemptSettled = "attempt_settled"
	// LegReasonAttemptSettledLive: a live check or settle decided the tap attempt
	// while its leg was unknown/asked, and closed the leg at once
	// (ADR-0136 Decision 9.2/9.6, ut-docs#7390).
	LegReasonAttemptSettledLive = "attempt_settled_live"
	// LegReasonTapChargedNoSale: boot found a captured tap/phone leg with no
	// sale; the customer was charged (ADR-0136 Decision 9.2, ut-docs#7028).
	LegReasonTapChargedNoSale = "tap_charged_no_sale"
	// LegReasonTapApprovedNoSale: boot found an unknown/asked tap leg whose
	// attempt is approved (a late broker approval or a manager's override); the
	// customer was charged and there is no sale (ADR-0136 Decision 9.5,
	// ut-docs#7391).
	LegReasonTapApprovedNoSale = "tap_approved_no_sale"
	// LegReasonRefundNoReturn: a provider refund was sent back to the customer
	// but the return sale is not recorded (ADR-0136 Decision 9.8, ut-docs#7041).
	LegReasonRefundNoReturn = "refund_no_return"
	// LegRefundKeyPrefix starts the journal key of a refund leg.
	LegRefundKeyPrefix = "refund:"
	// ut-docs#6653 slice 3: why a leg is reverse_failed or resolved.
	LegReasonMainTillOnly    = "main_till_only"
	LegReasonReversalFailed  = "reversal_failed"
	LegReasonNoRefundPlugin  = "no_refund_plugin"
	LegReasonManagerResolved = "manager_resolved"
	// LegReasonSaleAbandoned: the sale was cleared, parked or replaced while the
	// outcome of this leg was unknown; a manager settles it (ut-docs#6577).
	LegReasonSaleAbandoned = "sale_abandoned"
	// LegReasonStatusChecked: the provider answered payment.<key>.status about a
	// leg the last run left open (ADR-0136 9.2 amendment 2026-12-24, ut-docs#6577).
	LegReasonStatusChecked = "status_checked"
	// What a manager decided about a refund the provider did not confirm
	// (ADR-0136 D9.8). Refunded: settled with its return, or resolved when the
	// return could not be recorded. A resolved refund leg with
	// LegReasonManagerResolved is one of an older till version (Mark as handled):
	// nobody said what happened, so it is undecided (ut-docs#8587). Not refunded
	// means that no refund is missing in the books: it was not made, or it is
	// recorded already. Its sale_id names a return of the sale that is not among
	// this till's sales, if there is one.
	LegReasonManagerRefunded    = "manager_refunded"
	LegReasonManagerNotRefunded = "manager_not_refunded"
	// LegReasonManagerSame is only read: an earlier build wrote it for a refund
	// that is the return named by the row's sale_id. It means not refunded.
	LegReasonManagerSame = "manager_same_refund"
	// LegReasonManagerByHand: a manager says the money went back by hand on the card
	// terminal (ADR-0136 9.10, ut-docs#8978). On the asked and warned rows that close
	// the sale for other refunds.
	LegReasonManagerByHand = "manager_by_hand"
	// LegReasonRefundPartial is on an unknown refund leg of which a part was sent.
	// Later rows do not repeat it: see RefundFacts.
	LegReasonRefundPartial = "refund_partial"

	legJournalScanMax = 1000
)

// LegJournalRetention is how long a finished (terminal) chain is kept.
const LegJournalRetention = 90 * 24 * time.Hour

var (
	// ErrJournalWrite: the journal could not be written. For the asked row
	// the caller refuses to ask the provider (fail closed, Decision 9.3).
	ErrJournalWrite = errors.New("payment leg journal write failed")
	// ErrLegJournalTransition: the move is not allowed from the leg's state.
	ErrLegJournalTransition = errors.New("payment leg journal: transition not allowed")
	// ErrLegJournalInvalid: the entry is malformed.
	ErrLegJournalInvalid = errors.New("payment leg journal: invalid entry")
	// ErrLegJournalNotFound: the leg has no row.
	ErrLegJournalNotFound = errors.New("payment leg journal: leg not found")
)

// legFrom lists, per target state, the states it may follow ("" = no row
// yet): the allowed moves of Decision 9.2. warned -> captured|declined is a
// status answer only (SettleByStatus). unknown|asked -> resolved is the
// live close of a settled tap leg (ut-docs#7390); appendTx pins its reason.
var legFrom = map[string][]string{
	LegAsked:         {"", LegUnknown, LegDeclined},
	LegCaptured:      {LegAsked, LegWarned},
	LegUnknown:       {LegAsked},
	LegDeclined:      {LegAsked, LegWarned},
	LegSettled:       {LegCaptured},
	LegReversing:     {LegCaptured, LegReverseFailed},
	LegReversed:      {LegReversing},
	LegReverseFailed: {LegReversing},
	LegWarned:        {LegUnknown, LegAsked, LegReversing, LegCaptured},
	LegResolved:      {LegWarned, LegReverseFailed, LegUnknown, LegAsked},
}

// legTerminal: chains whose newest state is one of these are swept after
// LegJournalRetention. warned and reverse_failed are never swept.
const legTerminalSQL = `'settled','reversed','declined','resolved'`

// refundHeldSQL: a resolved refund leg that still holds its sale, because the
// money went back and no return is recorded, or because nobody said what happened
// (undecided), or because the sale has a return that is not among this till's
// sales, so what is left is not known. Another refund could pay the customer
// twice, so such a leg blocks the sale's other refunds and is not swept. An undecided one holds the
// sale for LegJournalRetention after it was closed, the time every closed leg was
// kept before ut-docs#8587; a payment plugin still finds a later double refund by
// refunded_amount. Takes refundHeldArgs.
const refundHeldSQL = `(j.state = ? AND (j.reason = ? OR (j.reason = ? AND j.at >= ?)
  OR (j.reason IN (?, ?) AND j.sale_id <> '' AND NOT EXISTS (SELECT 1 FROM sales rs WHERE rs.id = j.sale_id AND rs.status = 'completed')))
  AND j.request_id >= ? AND j.request_id < ?)`

// refundHeldArgs: an undecided refund counts when it was closed since closedSince.
func refundHeldArgs(closedSince time.Time) []any {
	return []any{LegResolved, LegReasonManagerRefunded, LegReasonManagerResolved, legTS(closedSince), LegReasonManagerNotRefunded, LegReasonManagerSame, LegRefundKeyPrefix, legRefundKeyEnd}
}

// legRefundKeyEnd: [LegRefundKeyPrefix, legRefundKeyEnd) is every refund key.
const legRefundKeyEnd = "refund;"

// RefundLegKey is the journal key of a refund leg: the tap refund key
// `refund:<original sale id>:<method>:<request id>` (ut-docs#7041).
func RefundLegKey(saleID, method, requestID string) string {
	return LegRefundKeyPrefix + saleID + ":" + method + ":" + requestID
}

// RefundVoidSuffix ends the request id of a refund sent as a cancellation of the
// card payment (ut-docs#8965). The refund to the card of the same form has the id
// without it, so the two are never the same request.
const RefundVoidSuffix = ":void"

// RefundLegAttemptID is the refund_attempt_id inside a refund leg key built by
// POST /api/refund: refund:<sale>:<method>:<attempt id>:<16-hex digest>, with
// RefundVoidSuffix behind it for a cancellation of the card payment. false for a
// key minted without an attempt id (no digest) or another sale/method.
func RefundLegAttemptID(key, saleID, method string) (string, bool) {
	tail, ok := strings.CutPrefix(key, RefundLegKey(saleID, method, ""))
	if !ok {
		return "", false
	}
	id, dig, ok := strings.Cut(strings.TrimSuffix(tail, RefundVoidSuffix), ":")
	if !ok || id == "" || strings.Contains(dig, ":") || len(dig) != 16 {
		return "", false
	}
	for _, c := range dig {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", false
		}
	}
	return id, true
}

// RefundLegOriginalSale is the original sale id inside a refund leg key;
// false for any other key.
func RefundLegOriginalSale(key string) (string, bool) {
	rest, ok := strings.CutPrefix(key, LegRefundKeyPrefix)
	if !ok {
		return "", false
	}
	id, _, _ := strings.Cut(rest, ":")
	return id, id != ""
}

// LegEntry is one journal row.
type LegEntry struct {
	Seq       int64
	RequestID string
	Ask       int // 1 for the first ask of the request id, +1 per re-ask
	State     string
	MethodID  string
	// AmountMinor is the exact captured amount including any reader tip
	// (DB/DTO boundary: convert with money.FromMinor).
	AmountMinor    int64
	Currency       string
	TipMinor       int64
	ReaderRef      string
	TransactionRef string // the provider's reference, in full
	SaleID         string
	Reason         string
	At             time.Time
	Facts          RefundFacts // filled by OpenRefundLegs and UnrecordedRefundLegs only
}

// RefundFacts are what the provider once told the till about a refund leg,
// whatever its newest row says.
type RefundFacts struct {
	Confirmed bool // it was made
	ByHand    bool // a manager said so, not the provider (ClaimHandRefund); then Confirmed too
	Partial   bool // only a part of it was made
}

// PaymentLegJournalRepo owns all SQL for payment_leg_journal.
type PaymentLegJournalRepo struct{ db *sql.DB }

func NewPaymentLegJournalRepo(db *sql.DB) *PaymentLegJournalRepo {
	return &PaymentLegJournalRepo{db: db}
}

const legCols = `seq, request_id, ask, state, method_id, amount_minor, currency, tip_minor, reader_ref, transaction_ref, sale_id, reason, at`

// legTS is fixed width, so the stored text also sorts correctly.
func legTS(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }

func scanLeg(row interface{ Scan(...any) error }) (LegEntry, error) {
	var e LegEntry
	var at string
	if err := row.Scan(&e.Seq, &e.RequestID, &e.Ask, &e.State, &e.MethodID, &e.AmountMinor, &e.Currency, &e.TipMinor, &e.ReaderRef, &e.TransactionRef, &e.SaleID, &e.Reason, &at); err != nil {
		return LegEntry{}, err
	}
	e.At, _ = time.Parse(time.RFC3339Nano, at)
	return e, nil
}

// Append records a state change. The move is validated against the leg's
// newest row in the same transaction (ErrLegJournalTransition). Repeating the
// state the leg is already in is a no-op, so a retried leg's answer is never
// recorded twice. An asked row carries ask+1 of the previous one. Any write
// failure is ErrJournalWrite. An asked row also sweeps finished chains past
// LegJournalRetention.
func (r *PaymentLegJournalRepo) Append(ctx context.Context, e LegEntry) error {
	if e.RequestID == "" || e.MethodID == "" || e.AmountMinor < 0 || e.TipMinor < 0 || len(legFrom[e.State]) == 0 {
		return ErrLegJournalInvalid
	}
	now := e.At
	if now.IsZero() {
		now = time.Now()
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%w: begin: %v", ErrJournalWrite, err)
	}
	defer func() { _ = tx.Rollback() }()
	cur, err := latestLeg(ctx, tx, e.RequestID)
	if err != nil {
		return fmt.Errorf("%w: read: %v", ErrJournalWrite, err)
	}
	if _, err := appendTx(ctx, tx, cur, e, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%w: commit: %v", ErrJournalWrite, err)
	}
	return nil
}

// appendTx validates e against cur (the leg's newest row, read in tx) and
// inserts it. It returns the new newest row; a same-state repeat writes
// nothing and returns cur.
func appendTx(ctx context.Context, tx *sql.Tx, cur, e LegEntry, now time.Time) (LegEntry, error) {
	if cur.State == e.State {
		return cur, nil
	}
	if !slices.Contains(legFrom[e.State], cur.State) {
		return cur, fmt.Errorf("%w: %q -> %q", ErrLegJournalTransition, cur.State, e.State)
	}
	// warned -> captured|declined: the provider's own status answer, nothing else.
	if cur.State == LegWarned && (e.State == LegCaptured || e.State == LegDeclined) && e.Reason != LegReasonStatusChecked {
		return cur, fmt.Errorf("%w: %q -> %q needs reason %q", ErrLegJournalTransition, cur.State, e.State, LegReasonStatusChecked)
	}
	// captured -> warned exists only for a charged tap with no sale (ut-docs#7028)
	// or a refunded card whose return was not recorded (ut-docs#7041).
	if cur.State == LegCaptured && e.State == LegWarned && e.Reason != LegReasonTapChargedNoSale && e.Reason != LegReasonRefundNoReturn {
		return cur, fmt.Errorf("%w: %q -> %q needs reason %q or %q", ErrLegJournalTransition, cur.State, e.State, LegReasonTapChargedNoSale, LegReasonRefundNoReturn)
	}
	// ...and refund_no_return is written on no other move.
	if e.Reason == LegReasonRefundNoReturn && !(cur.State == LegCaptured && e.State == LegWarned) {
		return cur, fmt.Errorf("%w: reason %q is only for %q -> %q (not %q -> %q)", ErrLegJournalTransition, e.Reason, LegCaptured, LegWarned, cur.State, e.State)
	}
	// sale_abandoned is for unknown -> warned only (ut-docs#6577).
	if e.Reason == LegReasonSaleAbandoned && !(cur.State == LegUnknown && e.State == LegWarned) {
		return cur, fmt.Errorf("%w: reason %q is only for %q -> %q (not %q -> %q)", ErrLegJournalTransition, e.Reason, LegUnknown, LegWarned, cur.State, e.State)
	}
	// ...and the tap reason is written on no other move.
	if e.Reason == LegReasonTapChargedNoSale && !(cur.State == LegCaptured && e.State == LegWarned) {
		return cur, fmt.Errorf("%w: reason %q is only for %q -> %q (not %q -> %q)", ErrLegJournalTransition, e.Reason, LegCaptured, LegWarned, cur.State, e.State)
	}
	// ...and tap_approved_no_sale is for unknown/asked -> warned only (ut-docs#7391).
	if e.Reason == LegReasonTapApprovedNoSale && !((cur.State == LegUnknown || cur.State == LegAsked) && e.State == LegWarned) {
		return cur, fmt.Errorf("%w: reason %q is only for %q|%q -> %q (not %q -> %q)", ErrLegJournalTransition, e.Reason, LegUnknown, LegAsked, LegWarned, cur.State, e.State)
	}
	// ...and manager_by_hand only on a refund leg, where ClaimHandRefund writes it.
	if e.Reason == LegReasonManagerByHand && (!strings.HasPrefix(e.RequestID, LegRefundKeyPrefix) || (e.State != LegAsked && e.State != LegWarned)) {
		return cur, fmt.Errorf("%w: reason %q on %q -> %q", ErrLegJournalTransition, e.Reason, cur.State, e.State)
	}
	// attempt_settled closes a leg boot already warned, and only that move (ut-docs#7027).
	if e.Reason == LegReasonAttemptSettled && !(cur.State == LegWarned && e.State == LegResolved) {
		return cur, fmt.Errorf("%w: reason %q is only for %q -> %q (not %q -> %q)", ErrLegJournalTransition, e.Reason, LegWarned, LegResolved, cur.State, e.State)
	}
	// unknown|asked -> resolved is the live close of a settled tap leg only: its own
	// reason, never a refund key (ut-docs#7390).
	if e.State == LegResolved && (cur.State == LegUnknown || cur.State == LegAsked) &&
		(e.Reason != LegReasonAttemptSettledLive || strings.HasPrefix(e.RequestID, LegRefundKeyPrefix)) {
		return cur, fmt.Errorf("%w: %q -> %q needs reason %q on a tap key", ErrLegJournalTransition, cur.State, e.State, LegReasonAttemptSettledLive)
	}
	// ...and attempt_settled_live is written on no other move.
	if e.Reason == LegReasonAttemptSettledLive && !((cur.State == LegUnknown || cur.State == LegAsked) && e.State == LegResolved) {
		return cur, fmt.Errorf("%w: reason %q is only for %q|%q -> %q (not %q -> %q)", ErrLegJournalTransition, e.Reason, LegUnknown, LegAsked, LegResolved, cur.State, e.State)
	}
	e.Ask = max(cur.Ask, 1)
	if e.State == LegAsked {
		e.Ask = cur.Ask + 1
	}
	if err := insertLeg(ctx, tx, e, now); err != nil {
		return cur, err
	}
	if e.State == LegAsked {
		// An undecided refund is never deleted, however old it looks: a clock that
		// once ran far ahead must not lose it.
		if _, err := tx.ExecContext(ctx, `
DELETE FROM payment_leg_journal WHERE request_id IN (
  SELECT j.request_id FROM payment_leg_journal j
  WHERE j.seq = (SELECT MAX(seq) FROM payment_leg_journal WHERE request_id = j.request_id)
    AND j.state IN (`+legTerminalSQL+`) AND j.at < ? AND NOT `+refundHeldSQL+`)`,
			append([]any{legTS(now.Add(-LegJournalRetention))}, refundHeldArgs(time.Time{})...)...); err != nil {
			return cur, fmt.Errorf("%w: sweep: %v", ErrJournalWrite, err)
		}
	}
	e.Seq = 0
	return e, nil
}

// CloseSettledTapLeg appends resolved/attempt_settled_live to a tap leg whose
// newest row is unknown or asked, read and written in one transaction
// (ADR-0136 Decision 9.6, ut-docs#7390). Amount, method, currency, tip,
// references and ask are copied from that row, and the row is stamped now. A leg
// with no row, or in any other state (already resolved, warned, captured, ...),
// is left as it is: closed=false, err=nil. A refund key is ErrLegJournalTransition.
// Any write failure is ErrJournalWrite. The caller decides that the attempt is
// settled; this method does not read payment_attempts.
func (r *PaymentLegJournalRepo) CloseSettledTapLeg(ctx context.Context, requestID string) (closed bool, err error) {
	if requestID == "" {
		return false, ErrLegJournalInvalid
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("%w: begin: %v", ErrJournalWrite, err)
	}
	defer func() { _ = tx.Rollback() }()
	cur, err := latestLeg(ctx, tx, requestID)
	if err != nil {
		return false, fmt.Errorf("%w: read: %v", ErrJournalWrite, err)
	}
	if cur.State != LegUnknown && cur.State != LegAsked {
		return false, nil
	}
	next := cur
	next.State, next.Reason, next.SaleID = LegResolved, LegReasonAttemptSettledLive, ""
	if _, err := appendTx(ctx, tx, cur, next, time.Now()); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("%w: commit: %v", ErrJournalWrite, err)
	}
	return true, nil
}

// AppendReversing records that a live reversal of the leg is starting
// (ADR-0136 Decision 9.3, ut-docs#7698). The move set is unchanged (9.2); this
// only writes, late and in one transaction, rows whose events already happened.
// The leg's newest row is read in the transaction and decides what is written:
//   - captured or reverse_failed: reversing (as Append);
//   - reversing: nothing (same-state no-op);
//   - asked: captured (from e: amount with tip, tip, full reference, reader),
//     then reversing: the leg was approved but its captured write failed;
//   - unknown: asked (ask+1, the re-ask that really happened), captured, reversing;
//   - a refund key, or any other state (no row, settled, reversed, declined,
//     warned, resolved): nothing, ErrLegJournalTransition.
//
// It returns the state the leg was in. All rows or none; every step is checked
// as Append checks it; every row is stamped with the time of the call. e is the
// reversing entry (State is ignored). Any write failure is ErrJournalWrite.
func (r *PaymentLegJournalRepo) AppendReversing(ctx context.Context, e LegEntry) (from string, err error) {
	if e.RequestID == "" || e.MethodID == "" || e.AmountMinor < 0 || e.TipMinor < 0 {
		return "", ErrLegJournalInvalid
	}
	now := time.Now()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("%w: begin: %v", ErrJournalWrite, err)
	}
	defer func() { _ = tx.Rollback() }()
	cur, err := latestLeg(ctx, tx, e.RequestID)
	if err != nil {
		return "", fmt.Errorf("%w: read: %v", ErrJournalWrite, err)
	}
	from = cur.State
	reversing := e
	reversing.State = LegReversing
	steps := []LegEntry{reversing}
	switch cur.State {
	case LegCaptured, LegReverseFailed, LegReversing:
	case LegAsked, LegUnknown:
		if strings.HasPrefix(e.RequestID, LegRefundKeyPrefix) {
			return from, fmt.Errorf("%w: %q -> %q for a refund leg", ErrLegJournalTransition, cur.State, LegReversing)
		}
		captured := e
		captured.State, captured.Reason, captured.SaleID = LegCaptured, "", ""
		steps = []LegEntry{captured, reversing}
		if cur.State == LegUnknown {
			ask := cur
			ask.State, ask.Reason, ask.SaleID = LegAsked, "", ""
			steps = append([]LegEntry{ask}, steps...)
		}
	default:
		return from, fmt.Errorf("%w: %q -> %q", ErrLegJournalTransition, cur.State, LegReversing)
	}
	for _, st := range steps {
		if cur, err = appendTx(ctx, tx, cur, st, now); err != nil {
			return from, err
		}
	}
	if err := tx.Commit(); err != nil {
		return from, fmt.Errorf("%w: commit: %v", ErrJournalWrite, err)
	}
	return from, nil
}

// AppendChain appends next in order, in one transaction, after the leg's
// newest row, which must still be from (same Seq), else
// ErrLegJournalTransition and nothing is written. Every step is checked as
// Append checks it. All rows or none (ut-docs#7027). Every row is stamped
// with the time of the call; a step's At is ignored.
func (r *PaymentLegJournalRepo) AppendChain(ctx context.Context, from LegEntry, next ...LegEntry) error {
	if len(next) == 0 {
		return ErrLegJournalInvalid
	}
	for _, e := range next {
		if e.RequestID == "" || e.MethodID == "" || e.AmountMinor < 0 || e.TipMinor < 0 || len(legFrom[e.State]) == 0 || e.State == LegAsked {
			return ErrLegJournalInvalid
		}
	}
	now := time.Now()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%w: begin: %v", ErrJournalWrite, err)
	}
	defer func() { _ = tx.Rollback() }()
	cur, err := latestLeg(ctx, tx, from.RequestID)
	if err != nil {
		return fmt.Errorf("%w: read: %v", ErrJournalWrite, err)
	}
	if cur.Seq != from.Seq {
		return fmt.Errorf("%w: the leg changed since it was read", ErrLegJournalTransition)
	}
	for _, e := range next {
		if e.RequestID != from.RequestID {
			return ErrLegJournalInvalid
		}
		if cur, err = appendTx(ctx, tx, cur, e, now); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%w: commit: %v", ErrJournalWrite, err)
	}
	return nil
}

// StatusCheckable reports whether a payment.<key>.status answer may still settle
// the leg: it is asked, unknown, or warned by a restart or a cleared sale, not a refund leg, and no
// reversal of it was ever started (then "approved" would not say whether the
// money already went back). ut-docs#6577.
func (r *PaymentLegJournalRepo) StatusCheckable(ctx context.Context, requestID string) (bool, error) {
	cur, err := latestLeg(ctx, r.db, requestID)
	if err != nil {
		return false, fmt.Errorf("read payment leg journal: %w", err)
	}
	return statusCheckable(ctx, r.db, cur)
}

func statusCheckable(ctx context.Context, q legQuerier, cur LegEntry) (bool, error) {
	switch {
	case strings.HasPrefix(cur.RequestID, LegRefundKeyPrefix):
		return false, nil
	case cur.State == LegAsked, cur.State == LegUnknown:
	case cur.State == LegWarned && (cur.Reason == LegReasonRestart || cur.Reason == LegReasonSaleAbandoned):
	default:
		return false, nil
	}
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM payment_leg_journal WHERE request_id = ? AND state = ?`, cur.RequestID, LegReversing).Scan(&n); err != nil {
		return false, fmt.Errorf("read payment leg journal: %w", err)
	}
	return n == 0, nil
}

// SettleByStatus records what the provider answered about a leg that was open:
// to.State is captured (amount with tip, tip and reference as answered) or
// declined, with reason status_checked. from must still be the leg's newest row
// and checkable, else ErrLegJournalTransition and nothing is written. An unknown
// leg gets the re-ask row first: the provider was asked again. One transaction.
func (r *PaymentLegJournalRepo) SettleByStatus(ctx context.Context, from, to LegEntry) error {
	if from.RequestID == "" || to.RequestID != from.RequestID || to.MethodID == "" || to.AmountMinor < 0 || to.TipMinor < 0 ||
		(to.State != LegCaptured && to.State != LegDeclined) {
		return ErrLegJournalInvalid
	}
	now := time.Now()
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%w: begin: %v", ErrJournalWrite, err)
	}
	defer func() { _ = tx.Rollback() }()
	cur, err := latestLeg(ctx, tx, from.RequestID)
	if err != nil {
		return fmt.Errorf("%w: read: %v", ErrJournalWrite, err)
	}
	if cur.Seq != from.Seq {
		return fmt.Errorf("%w: the leg changed since it was read", ErrLegJournalTransition)
	}
	ok, err := statusCheckable(ctx, tx, cur)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrJournalWrite, err)
	}
	if !ok {
		return fmt.Errorf("%w: a status answer cannot settle this leg", ErrLegJournalTransition)
	}
	if cur.State == LegUnknown {
		ask := cur
		ask.State, ask.Reason = LegAsked, ""
		if cur, err = appendTx(ctx, tx, cur, ask, now); err != nil {
			return err
		}
	}
	to.Reason = LegReasonStatusChecked
	if _, err := appendTx(ctx, tx, cur, to, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%w: commit: %v", ErrJournalWrite, err)
	}
	return nil
}

func insertLeg(ctx context.Context, tx *sql.Tx, e LegEntry, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `
INSERT INTO payment_leg_journal (request_id, ask, state, method_id, amount_minor, currency, tip_minor, reader_ref, transaction_ref, sale_id, reason, at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.RequestID, max(e.Ask, 1), e.State, e.MethodID, e.AmountMinor, e.Currency, e.TipMinor, e.ReaderRef, e.TransactionRef, e.SaleID, e.Reason, legTS(now)); err != nil {
		return fmt.Errorf("%w: insert: %v", ErrJournalWrite, err)
	}
	return nil
}

// AskLeg records the leg as asked before the provider is called. A leg that
// is already asked (an earlier outcome write failed) needs no new row, and a
// leg already captured (a retry that re-asks an approved leg under its
// original id) must stay captured; neither gets one, and only a captured leg
// reports began=false. Unknown and declined legs are asked again, ask+1. Any
// other state is ErrLegJournalTransition.
func (r *PaymentLegJournalRepo) AskLeg(ctx context.Context, e LegEntry) (began bool, err error) {
	cur, ok, err := r.Latest(ctx, e.RequestID)
	if err != nil {
		return false, fmt.Errorf("%w: %v", ErrJournalWrite, err)
	}
	switch {
	case ok && cur.State == LegCaptured:
		return false, nil
	case ok && cur.State == LegAsked:
		return true, nil
	}
	e.State = LegAsked
	if err := r.Append(ctx, e); err != nil {
		return false, err
	}
	return true, nil
}

// SettleLegsTx closes the legs of one sale inside the sale's own transaction:
// one settled row per request id carrying the sale id, unless the leg already
// has a settled row for this sale (the receipt-number retry re-runs the whole
// transaction). Amount, method, currency, reference and reader are copied from
// the leg's newest row. An id with no row is skipped: nothing was journaled
// for it. reason is "" but for a refund a manager confirmed.
func (r *PaymentLegJournalRepo) SettleLegsTx(ctx context.Context, tx *sql.Tx, saleID string, requestIDs []string, reason string) error {
	now := time.Now()
	for _, id := range requestIDs {
		if id == "" {
			continue
		}
		cur, err := latestLeg(ctx, tx, id)
		if err != nil {
			return fmt.Errorf("settle payment leg: %w", err)
		}
		if cur.State == "" || (cur.State == LegSettled && cur.SaleID == saleID) {
			continue
		}
		cur.State, cur.SaleID, cur.Reason = LegSettled, saleID, reason
		if err := insertLeg(ctx, tx, cur, now); err != nil {
			return err
		}
	}
	return nil
}

type legQuerier interface {
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

// latestLeg returns the newest row for id; State is "" when there is none.
func latestLeg(ctx context.Context, q legQuerier, id string) (LegEntry, error) {
	e, err := scanLeg(q.QueryRowContext(ctx, `SELECT `+legCols+` FROM payment_leg_journal WHERE request_id = ? ORDER BY seq DESC LIMIT 1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return LegEntry{}, nil
	}
	return e, err
}

// Latest returns the newest row for the leg; ok is false when there is none.
func (r *PaymentLegJournalRepo) Latest(ctx context.Context, id string) (LegEntry, bool, error) {
	e, err := latestLeg(ctx, r.db, id)
	if err != nil {
		return LegEntry{}, false, fmt.Errorf("read payment leg journal: %w", err)
	}
	return e, e.State != "", nil
}

// listNewest returns, per leg, the newest row when its state is one of
// states, oldest first, at most legJournalScanMax rows.
func (r *PaymentLegJournalRepo) listNewest(ctx context.Context, states []string) ([]LegEntry, error) {
	if len(states) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(states)+1)
	for _, s := range states {
		args = append(args, s)
	}
	args = append(args, legJournalScanMax)
	rows, err := r.db.QueryContext(ctx, `
SELECT `+legCols+` FROM payment_leg_journal j
WHERE j.seq = (SELECT MAX(seq) FROM payment_leg_journal WHERE request_id = j.request_id)
  AND j.state IN (`+strings.TrimSuffix(strings.Repeat("?,", len(states)), ",")+`)
ORDER BY j.seq LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("list payment leg journal: %w", err)
	}
	defer rows.Close()
	var out []LegEntry
	for rows.Next() {
		e, err := scanLeg(rows)
		if err != nil {
			return nil, fmt.Errorf("scan payment leg journal: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// OpenRefundLegs returns the refund legs that block the other refunds of one
// original sale: newest row asked, captured, unknown or warned (ADR-0136 D9.8,
// ut-docs#7104), or closed but still holding the sale (refundHeldSQL), oldest first.
func (r *PaymentLegJournalRepo) OpenRefundLegs(ctx context.Context, saleID string) ([]LegEntry, error) {
	if saleID == "" {
		return nil, nil
	}
	// ';' is ':' + 1: [refund:<S>:, refund:<S>;) is exactly the keys of sale S, so
	// refund:S1: never matches refund:S10:.
	lo := LegRefundKeyPrefix + saleID + ":"
	hi := LegRefundKeyPrefix + saleID + ";"
	return r.saleRefundLegs(ctx, lo, hi, `(j.state IN (?, ?, ?, ?) OR `+refundHeldSQL+`)`,
		append([]any{LegAsked, LegCaptured, LegUnknown, LegWarned}, refundHeldArgs(time.Now().Add(-LegJournalRetention))...))
}

// UnrecordedRefundLegs returns every refund leg of the sale that has no return
// and was not refused, whatever a manager said about it and however old it is.
func (r *PaymentLegJournalRepo) UnrecordedRefundLegs(ctx context.Context, saleID string) ([]LegEntry, error) {
	if saleID == "" {
		return nil, nil
	}
	lo := LegRefundKeyPrefix + saleID + ":"
	return r.saleRefundLegs(ctx, lo, strings.TrimSuffix(lo, ":")+";", `j.state IN (?, ?, ?, ?, ?)`, []any{LegAsked, LegCaptured, LegUnknown, LegWarned, LegResolved})
}

// saleRefundLegs returns the newest rows with a key in [lo, hi) that meet cond,
// oldest first, with their facts.
func (r *PaymentLegJournalRepo) saleRefundLegs(ctx context.Context, lo, hi, cond string, condArgs []any) ([]LegEntry, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT `+legCols+` FROM payment_leg_journal j
WHERE j.request_id >= ? AND j.request_id < ? AND `+cond+`
  AND NOT EXISTS (SELECT 1 FROM payment_leg_journal n WHERE n.request_id = j.request_id AND n.seq > j.seq)
ORDER BY j.seq LIMIT ?`, append(append([]any{lo, hi}, condArgs...), legJournalScanMax)...)
	if err != nil {
		return nil, fmt.Errorf("list open refund legs: %w", err)
	}
	defer rows.Close()
	var out []LegEntry
	for rows.Next() {
		e, err := scanLeg(rows)
		if err != nil {
			return nil, fmt.Errorf("scan open refund leg: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Facts, err = r.RefundFacts(ctx, out[i].RequestID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// refundLegsWithReason returns the refund legs with a key in [lo, hi) whose
// newest row carries one of reasons, oldest first. and is one more condition.
func (r *PaymentLegJournalRepo) refundLegsWithReason(ctx context.Context, lo, hi, and string, andArgs []any, reasons ...string) ([]LegEntry, error) {
	args := []any{lo, hi}
	for _, s := range reasons {
		args = append(args, s)
	}
	rows, err := r.db.QueryContext(ctx, `
SELECT `+legCols+` FROM payment_leg_journal j
WHERE j.request_id >= ? AND j.request_id < ?
  AND j.reason IN (`+strings.TrimSuffix(strings.Repeat("?,", len(reasons)), ",")+`) `+and+`
  AND NOT EXISTS (SELECT 1 FROM payment_leg_journal n WHERE n.request_id = j.request_id AND n.seq > j.seq)
ORDER BY j.seq LIMIT ?`, append(append(args, andArgs...), legJournalScanMax)...)
	if err != nil {
		return nil, fmt.Errorf("list decided refund legs: %w", err)
	}
	defer rows.Close()
	var out []LegEntry
	for rows.Next() {
		e, err := scanLeg(rows)
		if err != nil {
			return nil, fmt.Errorf("scan decided refund leg: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// DecidedRefundLegs returns the refund legs of one original sale and method that
// a manager closed with a decision, oldest first.
func (r *PaymentLegJournalRepo) DecidedRefundLegs(ctx context.Context, saleID, method string) ([]LegEntry, error) {
	if saleID == "" || method == "" {
		return nil, nil
	}
	lo := RefundLegKey(saleID, method, "")
	return r.refundLegsWithReason(ctx, lo, strings.TrimSuffix(lo, ":")+";", "", nil, LegReasonManagerRefunded, LegReasonManagerNotRefunded, LegReasonManagerSame)
}

// AllDecidedRefundLegs is DecidedRefundLegs over every sale: first the legs that
// hold their sale (refundHeldSQL), then the others.
func (r *PaymentLegJournalRepo) AllDecidedRefundLegs(ctx context.Context) (holding, others []LegEntry, err error) {
	held := refundHeldArgs(time.Time{})
	reasons := []string{LegReasonManagerRefunded, LegReasonManagerNotRefunded, LegReasonManagerSame}
	if holding, err = r.refundLegsWithReason(ctx, LegRefundKeyPrefix, legRefundKeyEnd, "AND "+refundHeldSQL, held, reasons...); err != nil {
		return nil, nil, err
	}
	others, err = r.refundLegsWithReason(ctx, LegRefundKeyPrefix, legRefundKeyEnd, "AND NOT "+refundHeldSQL, held, reasons...)
	return holding, others, err
}

// UndecidedRefundLegs returns the refunds an older till version closed with Mark
// as handled in the last LegJournalRetention: nobody said whether the money went
// back (refundHeldSQL).
func (r *PaymentLegJournalRepo) UndecidedRefundLegs(ctx context.Context) ([]LegEntry, error) {
	legs, err := r.refundLegsWithReason(ctx, LegRefundKeyPrefix, legRefundKeyEnd, "", nil, LegReasonManagerResolved)
	since := time.Now().Add(-LegJournalRetention)
	return slices.DeleteFunc(legs, func(e LegEntry) bool { return e.At.Before(since) }), err
}

// RecordedReturn is a completed return of a sale.
type RecordedReturn struct {
	SaleID, ReceiptNo string
	TillName          string // "" = not known
	Here              bool   // recorded on this till
	Counted           bool   // among this till's sales, so it knows what is left
	At                time.Time
	Amount            int64            // paid back by the methods asked about, minor units
	ByMethod          map[string]int64 // Amount, per method
}

// recordedReturnsSQL lists the completed returns of one sale, a row for each
// method that paid back. Verbs: the table
// prefix, "" or "mirror_"; the columns till name, here and counted; a join; the
// marks of the methods. Takes the methods, then the original sale's id.
func recordedReturnsSQL(prefix, columns, join string, methods []string, saleID string) (string, []any) {
	args := make([]any, 0, len(methods)+1)
	for _, m := range methods {
		args = append(args, m)
	}
	return `
SELECT s.id, s.receipt_no, ` + columns + `, s.created_at,
  COALESCE(p.method_id, ''), COALESCE(SUM(ABS(p.amount)), 0)
FROM ` + prefix + `sales s ` + join + `
LEFT JOIN ` + prefix + `payments p ON p.sale_id = s.id AND p.method_id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(methods)), ",") + `)
WHERE s.id IN (SELECT sale_id FROM ` + prefix + `sale_links WHERE original_sale_id = ?) AND s.sale_type = 'return' AND s.status = 'completed'
GROUP BY s.id, p.method_id
ORDER BY s.created_at, s.id`, append(args, saleID)
}

// RecordedReturns lists the returns of a sale among this till's sales; on a main
// till these include the other tills'.
func (r *PaymentLegJournalRepo) RecordedReturns(ctx context.Context, saleID string, methods []string) ([]RecordedReturn, error) {
	q, args := recordedReturnsSQL("", `COALESCE(t.name, ''), COALESCE(s.till_id, '') = '', 1`, `LEFT JOIN tills t ON t.id = s.till_id`, methods, saleID)
	return scanRecordedReturns(r.db.QueryContext(ctx, q, args...))
}

// ReturnedPerPayment is what each return of the sale sent back to each original
// payment: return id, then payment id. A return of another till is not in it.
func (r *PaymentLegJournalRepo) ReturnedPerPayment(ctx context.Context, saleID string) (map[string]map[string]int64, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT return_sale_id, original_payment_id, amount FROM refund_leg_refunds WHERE original_sale_id = ?`, saleID)
	if err != nil {
		return nil, fmt.Errorf("returned per payment: %w", err)
	}
	defer rows.Close()
	out := map[string]map[string]int64{}
	for rows.Next() {
		var ret, payment string
		var amount int64
		if err := rows.Scan(&ret, &payment, &amount); err != nil {
			return nil, fmt.Errorf("scan returned per payment: %w", err)
		}
		if out[ret] == nil {
			out[ret] = map[string]int64{}
		}
		out[ret][payment] += amount
	}
	return out, rows.Err()
}

func scanRecordedReturns(rows *sql.Rows, err error) ([]RecordedReturn, error) {
	if err != nil {
		return nil, fmt.Errorf("list returns of a sale: %w", err)
	}
	defer rows.Close()
	var out []RecordedReturn
	for rows.Next() {
		var l RecordedReturn
		var at, method string
		var amount int64
		if err := rows.Scan(&l.SaleID, &l.ReceiptNo, &l.TillName, &l.Here, &l.Counted, &at, &method, &amount); err != nil {
			return nil, fmt.Errorf("scan return of a sale: %w", err)
		}
		if n := len(out); n == 0 || out[n-1].SaleID != l.SaleID {
			l.At, _ = time.Parse(time.RFC3339Nano, at)
			l.ByMethod = map[string]int64{}
			out = append(out, l)
		}
		if method != "" {
			last := &out[len(out)-1]
			last.Amount += amount
			last.ByMethod[method] += amount
		}
	}
	return out, rows.Err()
}

// IsUndecidedRefund: see UndecidedRefundLegs.
func IsUndecidedRefund(e LegEntry) bool {
	return e.State == LegResolved && e.Reason == LegReasonManagerResolved && strings.HasPrefix(e.RequestID, LegRefundKeyPrefix)
}

// RefundFacts reads what the provider once said about this refund leg.
func (r *PaymentLegJournalRepo) RefundFacts(ctx context.Context, requestID string) (RefundFacts, error) {
	var f RefundFacts
	if err := r.db.QueryRowContext(ctx, `
SELECT EXISTS (SELECT 1 FROM payment_leg_journal WHERE request_id = ? AND state = ?),
       EXISTS (SELECT 1 FROM payment_leg_journal WHERE request_id = ? AND reason = ?),
       EXISTS (SELECT 1 FROM payment_leg_journal WHERE request_id = ? AND reason = ?)`, requestID, LegCaptured, requestID, LegReasonRefundPartial, requestID, LegReasonManagerByHand).Scan(&f.Confirmed, &f.Partial, &f.ByHand); err != nil {
		return RefundFacts{}, fmt.Errorf("read payment leg journal: %w", err)
	}
	f.Confirmed = f.Confirmed || f.ByHand
	f.Partial = f.Partial && !f.Confirmed // a repeat finished it
	return f, nil
}

// DecideRefund closes a refund leg with a manager's decision without recording a
// return, or changes an earlier decision. reason is LegReasonManagerRefunded or
// LegReasonManagerNotRefunded; the latter may name a return this till does not
// count, which then holds the sale (refundHeldSQL). from must still be the leg's
// newest row. inTx runs in the same transaction (the audit row): both are written or none. A leg
// whose return is recorded (settled), or that is still being sent, is
// ErrLegJournalTransition; so is "not refunded" for a leg the provider made, in
// full or in part.
func (r *PaymentLegJournalRepo) DecideRefund(ctx context.Context, from LegEntry, reason, returnID string, inTx func(*sql.Tx) error) error {
	if (reason != LegReasonManagerRefunded && reason != LegReasonManagerNotRefunded) ||
		(returnID != "" && reason != LegReasonManagerNotRefunded) || !strings.HasPrefix(from.RequestID, LegRefundKeyPrefix) {
		return ErrLegJournalInvalid
	}
	facts, err := r.RefundFacts(ctx, from.RequestID)
	if err != nil {
		return err
	}
	was := facts.Confirmed || facts.Partial
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%w: begin: %v", ErrJournalWrite, err)
	}
	defer func() { _ = tx.Rollback() }()
	cur, err := latestLeg(ctx, tx, from.RequestID)
	if err != nil {
		return fmt.Errorf("%w: read: %v", ErrJournalWrite, err)
	}
	if cur.Seq != from.Seq || !RefundDecisionOpen(cur) || cur.Reason == reason || (was && reason == LegReasonManagerNotRefunded) {
		return fmt.Errorf("%w: %q (%s) -> %q (%s)", ErrLegJournalTransition, cur.State, cur.Reason, LegResolved, reason)
	}
	next := cur
	next.State, next.Reason, next.SaleID = LegResolved, reason, returnID
	if err := insertLeg(ctx, tx, next, time.Now()); err != nil {
		return err
	}
	if err := inTx(tx); err != nil {
		return fmt.Errorf("%w: %v", ErrJournalWrite, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%w: commit: %v", ErrJournalWrite, err)
	}
	return nil
}

// RefundDecisionOpen: a manager may still say, or say again, what happened to
// this refund: it is unclear, or closed without a recorded return.
func RefundDecisionOpen(e LegEntry) bool {
	if !strings.HasPrefix(e.RequestID, LegRefundKeyPrefix) {
		return false
	}
	switch e.State {
	case LegUnknown, LegWarned:
		return true
	case LegResolved:
		return slices.Contains([]string{LegReasonManagerResolved, LegReasonManagerRefunded, LegReasonManagerNotRefunded, LegReasonManagerSame}, e.Reason)
	}
	return false
}

// HadUnconfirmedRefund reports whether a refund of this original sale was once
// unknown or handed to a manager, and has no recorded return: the money
// may have gone back all the same.
func (r *PaymentLegJournalRepo) HadUnconfirmedRefund(ctx context.Context, saleID string) (bool, error) {
	lo := LegRefundKeyPrefix + saleID + ":"
	hi := LegRefundKeyPrefix + saleID + ";" // see OpenRefundLegs
	var had bool
	err := r.db.QueryRowContext(ctx, `
SELECT EXISTS (SELECT 1 FROM payment_leg_journal j
WHERE j.request_id >= ? AND j.request_id < ? AND j.state IN (?, ?, ?)
  AND NOT EXISTS (SELECT 1 FROM payment_leg_journal n WHERE n.request_id = j.request_id AND n.state = ?))`,
		lo, hi, LegUnknown, LegWarned, LegResolved, LegSettled).Scan(&had)
	if err != nil {
		return false, fmt.Errorf("unconfirmed refunds of a sale: %w", err)
	}
	return had, nil
}

// PendingRefundSales returns the original sale ids (among saleIDs) that have a
// refund leg whose newest state is unknown or warned, or that nobody decided:
// the provider may have paid the customer back but the outcome is not settled
// (ut-docs#7064, ut-docs#8587). One
// sargable range scan over the refund key prefix (the open legs are a small
// manager attention list), parsed in Go, capped at legJournalScanMax.
func (r *PaymentLegJournalRepo) PendingRefundSales(ctx context.Context, saleIDs []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(saleIDs) == 0 {
		return out, nil
	}
	want := make(map[string]bool, len(saleIDs))
	for _, id := range saleIDs {
		want[id] = true
	}
	// ';' is ':' + 1, so [prefix, upper) is exactly the keys starting "refund:".
	upper := strings.TrimSuffix(LegRefundKeyPrefix, ":") + ";"
	rows, err := r.db.QueryContext(ctx, `
SELECT j.request_id FROM payment_leg_journal j
WHERE j.request_id >= ? AND j.request_id < ?
  AND (j.state IN ('unknown','warned') OR (j.state = 'resolved' AND j.reason = '`+LegReasonManagerResolved+`' AND j.at >= ?))
  AND NOT EXISTS (SELECT 1 FROM payment_leg_journal n WHERE n.request_id = j.request_id AND n.seq > j.seq)
ORDER BY j.seq DESC LIMIT ?`, LegRefundKeyPrefix, upper, legTS(time.Now().Add(-LegJournalRetention)), legJournalScanMax)
	if err != nil {
		return nil, fmt.Errorf("list pending refund legs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("scan pending refund leg: %w", err)
		}
		if id, ok := RefundLegOriginalSale(key); ok && want[id] {
			out[id] = true
		}
	}
	return out, rows.Err()
}

// ListCurrent returns, per leg, the newest row when its state is one of
// states, oldest first, at most limit rows (capped at legJournalScanMax):
// the manager's attention list (ut-docs#6653 slice 3).
func (r *PaymentLegJournalRepo) ListCurrent(ctx context.Context, states []string, limit int) ([]LegEntry, error) {
	rows, err := r.listNewest(ctx, states)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > legJournalScanMax {
		limit = legJournalScanMax
	}
	if len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, nil
}

// BeginRetry opens a manager's Retry of a reverse_failed leg, in one
// transaction: it writes the reversing row (a copy of the failed row, no
// reason) and returns that failed row and the retry's counter n, the number
// of reversing rows the leg now has. A reverse_failed leg always has at least
// one earlier reversing row, so the first Retry is 2 and never collides with
// the live send's 1 (ADR-0136 Decision 9.6). Any state but reverse_failed is
// ErrLegJournalTransition, reversing included, so a second Retry while one is
// in flight is refused (Append's same-state no-op would let it through, which
// is why Retry never goes through Append). No row is ErrLegJournalNotFound.
// Any other failure is an ErrJournalWrite and nothing was written: the caller
// must not send.
func (r *PaymentLegJournalRepo) BeginRetry(ctx context.Context, requestID string) (cur LegEntry, n int, err error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return LegEntry{}, 0, fmt.Errorf("%w: begin: %v", ErrJournalWrite, err)
	}
	defer func() { _ = tx.Rollback() }()
	cur, err = latestLeg(ctx, tx, requestID)
	if err != nil {
		return LegEntry{}, 0, fmt.Errorf("%w: read: %v", ErrJournalWrite, err)
	}
	if cur.State == "" {
		return LegEntry{}, 0, ErrLegJournalNotFound
	}
	if cur.State != LegReverseFailed {
		return LegEntry{}, 0, fmt.Errorf("%w: %q -> %q", ErrLegJournalTransition, cur.State, LegReversing)
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM payment_leg_journal WHERE request_id = ? AND state = ?`, requestID, LegReversing).Scan(&count); err != nil {
		return LegEntry{}, 0, fmt.Errorf("%w: count: %v", ErrJournalWrite, err)
	}
	next := cur
	next.State, next.Reason = LegReversing, ""
	if err := insertLeg(ctx, tx, next, time.Now()); err != nil {
		return LegEntry{}, 0, err
	}
	if err := tx.Commit(); err != nil {
		return LegEntry{}, 0, fmt.Errorf("%w: commit: %v", ErrJournalWrite, err)
	}
	return cur, count + 1, nil
}

// ListBefore returns, per leg, the newest row when its state is one of
// states and it was written before cutoff, oldest first, at most limit rows
// (capped at legJournalScanMax). Times are compared parsed, in Go.
func (r *PaymentLegJournalRepo) ListBefore(ctx context.Context, cutoff time.Time, states []string, limit int) ([]LegEntry, error) {
	if limit <= 0 || limit > legJournalScanMax {
		limit = legJournalScanMax
	}
	rows, err := r.listNewest(ctx, states)
	if err != nil {
		return nil, err
	}
	var out []LegEntry
	for _, e := range rows {
		if e.At.Before(cutoff) && len(out) < limit {
			out = append(out, e)
		}
	}
	return out, nil
}

// ClaimHandRefund writes down that the money of e went back by hand on the card
// terminal, before its return is recorded: from here on every other refund of the
// sale is refused (OpenRefundLegs). choices is what the return will contain. inTx
// runs in the same transaction (the audit row): all is written or nothing.
func (r *PaymentLegJournalRepo) ClaimHandRefund(ctx context.Context, e LegEntry, choices RefundLegChoices, inTx func(*sql.Tx) error) error {
	if e.MethodID == "" || e.AmountMinor <= 0 || !strings.HasPrefix(e.RequestID, LegRefundKeyPrefix) {
		return ErrLegJournalInvalid
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%w: begin: %v", ErrJournalWrite, err)
	}
	defer func() { _ = tx.Rollback() }()
	cur, err := latestLeg(ctx, tx, e.RequestID)
	if err != nil {
		return fmt.Errorf("%w: read: %v", ErrJournalWrite, err)
	}
	if cur.State != "" { // a claim is always a new leg
		return fmt.Errorf("%w: %q exists", ErrLegJournalTransition, cur.State)
	}
	now := time.Now()
	e.Reason = LegReasonManagerByHand
	for _, state := range []string{LegAsked, LegWarned} {
		e.State = state
		if cur, err = appendTx(ctx, tx, cur, e, now); err != nil {
			return err
		}
	}
	choices.RequestID = e.RequestID
	if err := saveRefundLegChoices(ctx, tx, choices); err != nil {
		return fmt.Errorf("%w: %v", ErrJournalWrite, err)
	}
	if err := inTx(tx); err != nil {
		return fmt.Errorf("%w: %v", ErrJournalWrite, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%w: commit: %v", ErrJournalWrite, err)
	}
	return nil
}
