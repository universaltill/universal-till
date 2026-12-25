package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Orders for pickup from the shop's website (ut-docs#1418, ADR-0285): the
// main till's list of what waits for a person and what was accepted but not
// paid yet. The decision and the result the cloud must hear are written in
// one transaction, so an accepted order can never lose its answer.

const (
	OnlineOrderWaiting  = "waiting"
	OnlineOrderAccepted = "accepted"
	OnlineOrderRefused  = "refused"
	OnlineOrderExpired  = "expired"

	OnlineOrderPreparing = "preparing"
	OnlineOrderReady     = "ready"

	// OnlineOrderNoAnswer is the refusal the cloud gets for an order nobody
	// answered in time (cloudsync.GuestOrderOther).
	OnlineOrderNoAnswer = "other"
	// OnlineOrderToldExpired is the refusal of an ACCEPTED order: the cloud
	// refused the accept because the customer had already read "not
	// accepted" (ut-docs#8787, review H2). Staff see it on the order.
	OnlineOrderToldExpired = "customer_told_expired"

	onlineOrderRetention = 7 * 24 * time.Hour
)

// OnlineOrder is one website order. Money is integer minor units; times are
// RFC 3339 in UTC.
type OnlineOrder struct {
	ID, DirectiveID, State  string
	LinesJSON, PreviewJSON  string
	Locale                  string
	QuotedMinor, TotalMinor int64
	Currency                string
	ReceivedAt, ExpiresAt   string
	DecidedAt, Refusal      string
	ReadyAt                 string
	CounterOrderID          string
	DisplayNo               string
	TrackingToken           string
	Stage, StageAt          string
	// Sent: the cloud has acknowledged the decision (InProgress only).
	Sent bool
}

// OnlineOrderAcceptance is what accepting an order produced.
type OnlineOrderAcceptance struct {
	CounterOrderID, DisplayNo, TrackingToken, Currency, ReadyAt string
	TotalMinor                                                  int64
}

// OnlineOrdersRepo owns all SQL for online_orders.
type OnlineOrdersRepo struct{ db *sql.DB }

func NewOnlineOrdersRepo(db *sql.DB) *OnlineOrdersRepo { return &OnlineOrdersRepo{db: db} }

const onlineOrderCols = `o.id, o.directive_id, o.state, o.lines_json, o.preview_json, o.locale, o.quoted_minor, o.total_minor, o.currency,
 o.received_at, o.expires_at, o.decided_at, o.refusal, o.ready_at, o.counter_order_id, o.display_no, o.tracking_token, o.stage, o.stage_at`

// onlineOrderNotPlaced: no counter order exists for the row. A till that died
// between placing the order and saving the decision leaves a waiting row with
// a placed order: it must end accepted, never refused or expired.
const onlineOrderNotPlaced = `NOT EXISTS (SELECT 1 FROM kiosk_counter_orders k WHERE k.guest_order_id = online_orders.id)`

func onlineOrderDest(o *OnlineOrder) []any {
	return []any{&o.ID, &o.DirectiveID, &o.State, &o.LinesJSON, &o.PreviewJSON, &o.Locale, &o.QuotedMinor, &o.TotalMinor, &o.Currency,
		&o.ReceivedAt, &o.ExpiresAt, &o.DecidedAt, &o.Refusal, &o.ReadyAt, &o.CounterOrderID, &o.DisplayNo, &o.TrackingToken, &o.Stage, &o.StageAt}
}

func onlineOrderTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// Add records a waiting order; a second delivery changes nothing. It also
// drops rows past their retention.
func (r *OnlineOrdersRepo) Add(ctx context.Context, o OnlineOrder, now time.Time) error {
	if _, err := r.db.ExecContext(ctx, `
INSERT INTO online_orders (id, directive_id, state, lines_json, preview_json, locale, quoted_minor, total_minor, currency, received_at, expires_at)
VALUES (?, ?, 'waiting', ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO NOTHING`,
		o.ID, o.DirectiveID, o.LinesJSON, o.PreviewJSON, o.Locale, o.QuotedMinor, o.TotalMinor, o.Currency, onlineOrderTime(now), o.ExpiresAt); err != nil {
		return fmt.Errorf("add online order: %w", err)
	}
	return r.Prune(ctx, now)
}

// Prune deletes orders past their retention. Add calls it, and so does every
// check-in, so old rows go also when no new order arrives.
func (r *OnlineOrdersRepo) Prune(ctx context.Context, now time.Time) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM online_orders WHERE received_at < ?`, onlineOrderTime(now.Add(-onlineOrderRetention))); err != nil {
		return fmt.Errorf("prune online orders: %w", err)
	}
	return nil
}

// Get returns one order; found=false when there is none.
func (r *OnlineOrdersRepo) Get(ctx context.Context, id string) (OnlineOrder, bool, error) {
	var o OnlineOrder
	err := r.db.QueryRowContext(ctx, `SELECT `+onlineOrderCols+` FROM online_orders o WHERE o.id = ?`, id).Scan(onlineOrderDest(&o)...)
	if errors.Is(err, sql.ErrNoRows) {
		return OnlineOrder{}, false, nil
	}
	if err != nil {
		return OnlineOrder{}, false, fmt.Errorf("get online order: %w", err)
	}
	return o, true, nil
}

// Waiting expires what is overdue and returns the rest, nearest deadline first.
func (r *OnlineOrdersRepo) Waiting(ctx context.Context, now time.Time) ([]OnlineOrder, error) {
	if err := r.expire(ctx, now); err != nil {
		return nil, err
	}
	return r.list(ctx, `SELECT `+onlineOrderCols+`, 0 FROM online_orders o WHERE o.state = 'waiting' ORDER BY o.expires_at, o.id`)
}

// InProgress returns the accepted orders nobody has paid yet: their parked
// order is still in the open orders.
func (r *OnlineOrdersRepo) InProgress(ctx context.Context) ([]OnlineOrder, error) {
	return r.list(ctx, `
SELECT `+onlineOrderCols+`, COALESCE((SELECT g.posted FROM guest_order_results g WHERE g.guest_order_id = o.id), 1)
FROM online_orders o JOIN held_sales h ON h.id = o.counter_order_id
WHERE o.state = 'accepted' ORDER BY o.ready_at, o.id`)
}

func (r *OnlineOrdersRepo) list(ctx context.Context, q string) ([]OnlineOrder, error) {
	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("list online orders: %w", err)
	}
	defer rows.Close()
	var out []OnlineOrder
	for rows.Next() {
		var o OnlineOrder
		if err := rows.Scan(append(onlineOrderDest(&o), &o.Sent)...); err != nil {
			return nil, fmt.Errorf("scan online order: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// expire closes the waiting orders whose time is up.
func (r *OnlineOrdersRepo) expire(ctx context.Context, now time.Time) error {
	rows, err := r.db.QueryContext(ctx, `SELECT id FROM online_orders WHERE state = 'waiting' AND expires_at <= ? AND `+onlineOrderNotPlaced, onlineOrderTime(now))
	if err != nil {
		return fmt.Errorf("find overdue online orders: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := r.close(ctx, id, OnlineOrderExpired, OnlineOrderNoAnswer, "", now); err != nil {
			return err
		}
	}
	return nil
}

// Refuse closes a waiting order with a refusal code. done=false: it was not
// waiting any more, or its order is already placed.
func (r *OnlineOrdersRepo) Refuse(ctx context.Context, id, code, actorID string, now time.Time) (done bool, err error) {
	return r.close(ctx, id, OnlineOrderRefused, code, actorID, now)
}

func (r *OnlineOrdersRepo) close(ctx context.Context, id, state, code, actorID string, now time.Time) (bool, error) {
	at := onlineOrderTime(now)
	return r.decide(ctx, id, "online_order_"+state, actorID, map[string]any{"reason": code}, at,
		GuestOrderResult{GuestOrderID: id, Status: "failed", Message: code},
		`UPDATE online_orders SET state = ?, refusal = ?, decided_at = ? WHERE id = ? AND state = 'waiting' AND `+onlineOrderNotPlaced,
		state, code, at, id)
}

// Accept records an accepted order together with the result for the cloud.
// done=false: the order was not waiting any more.
func (r *OnlineOrdersRepo) Accept(ctx context.Context, id, actorID string, a OnlineOrderAcceptance, now time.Time) (done bool, err error) {
	at := onlineOrderTime(now)
	return r.decide(ctx, id, "online_order_accepted", actorID, map[string]any{"display_no": a.DisplayNo, "ready_at": a.ReadyAt}, at,
		GuestOrderResult{GuestOrderID: id, Status: "applied", Message: "order " + a.DisplayNo + " accepted", DisplayNo: a.DisplayNo,
			TotalMinor: a.TotalMinor, Currency: a.Currency, TrackingToken: a.TrackingToken, ReadyAt: a.ReadyAt},
		`UPDATE online_orders SET state = 'accepted', decided_at = ?, ready_at = ?, counter_order_id = ?, display_no = ?, tracking_token = ?,
 total_minor = ?, currency = ?, stage = 'preparing', stage_at = ? WHERE id = ? AND state = 'waiting'`,
		at, a.ReadyAt, a.CounterOrderID, a.DisplayNo, a.TrackingToken, a.TotalMinor, a.Currency, at, id)
}

func (r *OnlineOrdersRepo) decide(ctx context.Context, id, action, actorID string, details map[string]any, at string, res GuestOrderResult, update string, args ...any) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("%s: begin: %w", action, err)
	}
	defer func() { _ = tx.Rollback() }()
	out, err := tx.ExecContext(ctx, update, args...)
	if err != nil {
		return false, fmt.Errorf("%s: %w", action, err)
	}
	if n, err := out.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT directive_id FROM online_orders WHERE id = ?`, id).Scan(&res.DirectiveID); err != nil {
		return false, fmt.Errorf("%s: directive: %w", action, err)
	}
	if err := saveGuestOrderResult(ctx, tx, res, at); err != nil {
		return false, err
	}
	if err := NewPOSRepo(nil).InsertAudit(ctx, tx, actorID, "online_order", id, action, details, at, ""); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// MarkReady moves an accepted order from preparing to ready.
func (r *OnlineOrdersRepo) MarkReady(ctx context.Context, id string, now time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE online_orders SET stage = 'ready', stage_at = ? WHERE id = ? AND state = 'accepted' AND stage = 'preparing'`, onlineOrderTime(now), id)
	if err != nil {
		return false, fmt.Errorf("online order ready: %w", err)
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// OnlineOrderStage is how far the kitchen is with an accepted order.
type OnlineOrderStage struct{ Stage, At string }

// StagesByToken returns the stage of every accepted order a customer can
// follow, by tracking token.
func (r *OnlineOrdersRepo) StagesByToken(ctx context.Context) (map[string]OnlineOrderStage, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT tracking_token, stage, stage_at FROM online_orders WHERE state = 'accepted' AND tracking_token <> '' AND stage <> 'cancelled'`)
	if err != nil {
		return nil, fmt.Errorf("online order stages: %w", err)
	}
	defer rows.Close()
	out := map[string]OnlineOrderStage{}
	for rows.Next() {
		var tok string
		var s OnlineOrderStage
		if err := rows.Scan(&tok, &s.Stage, &s.At); err != nil {
			return nil, fmt.Errorf("scan online order stage: %w", err)
		}
		out[tok] = s
	}
	return out, rows.Err()
}

// OnlineOrderCancelled is the stage of an accepted order whose parked order
// the shop cancelled (review N6(a)).
const OnlineOrderCancelled = "cancelled"

// MarkCancelled records that the shop cancelled the parked order heldID of an
// accepted website order; n is 0 when heldID did not come from the website.
func (r *OnlineOrdersRepo) MarkCancelled(ctx context.Context, heldID string, now time.Time) (int64, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE online_orders SET stage = 'cancelled', stage_at = ?
WHERE counter_order_id = ? AND counter_order_id <> '' AND state = 'accepted' AND stage <> 'cancelled'`, onlineOrderTime(now), heldID)
	if err != nil {
		return 0, fmt.Errorf("online order cancelled: %w", err)
	}
	return res.RowsAffected()
}

// CancelledSince returns the cancelled website orders a customer can follow,
// cancelled at or after since, in the shape of the tracking list.
func (r *OnlineOrdersRepo) CancelledSince(ctx context.Context, since time.Time) ([]LiveTrackedOrder, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT tracking_token, display_no, stage_at, received_at FROM online_orders
WHERE state = 'accepted' AND stage = 'cancelled' AND tracking_token <> '' AND stage_at >= ? ORDER BY stage_at, id`, onlineOrderTime(since))
	if err != nil {
		return nil, fmt.Errorf("cancelled online orders: %w", err)
	}
	defer rows.Close()
	var out []LiveTrackedOrder
	for rows.Next() {
		o := LiveTrackedOrder{TrackedOrder: TrackedOrder{Status: OnlineOrderCancelled}, Unpaid: true}
		if err := rows.Scan(&o.Token, &o.DisplayNo, &o.StatusUpdatedAt, &o.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan cancelled online order: %w", err)
		}
		o.ReceiptNo = o.DisplayNo
		out = append(out, o)
	}
	return out, rows.Err()
}

// StageOfCounterOrder returns the stage of the order parked under heldID, ""
// when it did not come from the website.
func (r *OnlineOrdersRepo) StageOfCounterOrder(ctx context.Context, heldID string) (string, error) {
	var s string
	err := r.db.QueryRowContext(ctx, `SELECT stage FROM online_orders WHERE counter_order_id = ? AND counter_order_id <> '' AND state = 'accepted'`, heldID).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("online order stage: %w", err)
	}
	return s, nil
}

// MarkToldExpired notes on an accepted order that the cloud refused the
// accept: the customer had already been told "not accepted".
func (r *OnlineOrdersRepo) MarkToldExpired(ctx context.Context, id string) error {
	if _, err := r.db.ExecContext(ctx, `UPDATE online_orders SET refusal = ? WHERE id = ? AND state = 'accepted'`, OnlineOrderToldExpired, id); err != nil {
		return fmt.Errorf("online order told expired: %w", err)
	}
	return nil
}
