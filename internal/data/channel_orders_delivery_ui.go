package data

import (
	"context"
	"fmt"
	"strings"
)

// Reads for the till's delivery UI (ut-docs#7486, T3): the alert strip that
// polls on every screen and the note-erased state of the board. Kept apart
// from ListDelivery so the strip's 5 s poll never loads order lines.

// DeliveryStripHead is the waiting order with the nearest accept deadline:
// what the strip names. HasNote says the order or one of its lines carries a
// customer note; the note text itself is never read here (the strip shows a
// "Has note" pill only).
type DeliveryStripHead struct {
	ID, OrderNumber, PluginKey, AcceptBy string
	// OriginChannel is the contract's platform slug ("" when not sent).
	OriginChannel string
	// Aggregator is the middleman's slug ("deliverect", "" when none): the
	// platform name when no origin_channel was sent (ut-docs#7486 D2).
	Aggregator string
	HasNote    bool
}

// deliveryWaitingWhere selects delivery orders still waiting for an answer:
// status new, not rejected by the till itself, not expired by the platform
// (ut-docs#6988 T2: the order is over even while the status still says new),
// and no accept or reject already queued by staff (the strip must stop
// nagging once someone tapped).
const deliveryWaitingWhere = `
WHERE o.order_kind = 'delivery' AND o.status = 'new' AND o.reject_reason = '' AND o.expired_by_platform = 0
  AND NOT EXISTS (SELECT 1 FROM channel_order_actions a WHERE a.order_id = o.id AND a.state = 'pending' AND a.action IN ('accept','reject'))`

// DeliveryStripState returns how many delivery orders wait for an answer and
// the one with the nearest deadline (orders without a deadline come last).
// ok is false when none waits.
func (r *ChannelOrdersRepo) DeliveryStripState(ctx context.Context) (count int, head DeliveryStripHead, ok bool, err error) {
	if err = r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_orders o`+deliveryWaitingWhere).Scan(&count); err != nil {
		return 0, head, false, fmt.Errorf("delivery strip count: %w", err)
	}
	if count == 0 {
		return 0, head, false, nil
	}
	var hasNote int
	err = r.db.QueryRowContext(ctx, `
SELECT o.id, o.order_number, o.plugin_key, o.accept_by, o.origin_channel, o.aggregator,
  CASE WHEN o.note <> '' OR EXISTS (SELECT 1 FROM channel_order_lines l WHERE l.order_id = o.id AND l.note <> '') THEN 1 ELSE 0 END
FROM channel_orders o`+deliveryWaitingWhere+`
ORDER BY CASE WHEN o.accept_by = '' THEN 1 ELSE 0 END, o.accept_by, o.placed_at, o.id LIMIT 1`).
		Scan(&head.ID, &head.OrderNumber, &head.PluginKey, &head.AcceptBy, &head.OriginChannel, &head.Aggregator, &hasNote)
	if err != nil {
		return 0, head, false, fmt.Errorf("delivery strip head: %w", err)
	}
	head.HasNote = hasNote != 0
	return count, head, true, nil
}

// maxOnlineOrderIDs bounds the ids in the strip.
const maxOnlineOrderIDs = 200

// OnlineOrdersWaiting is what the till's online order alert names (ut-docs#4947).
type OnlineOrdersWaiting struct {
	Count int
	// ID and OrderNumber are the order that has waited longest.
	ID, OrderNumber string
	// IDs are the waiting orders, newest recorded first, at most
	// maxOnlineOrderIDs: the alert sounds once for an id it has not seen. Never
	// a time: a till whose clock was once ahead would stay silent.
	IDs []string
}

// OnlineOrdersWaiting returns the web shop orders nobody has handled: status
// new, or partly refunded before anyone accepted them (the rest is still to be
// sent), and no accept or cancel queued. Delivery orders have their own alert.
// A refused accept is no longer pending, so its order waits again.
func (r *ChannelOrdersRepo) OnlineOrdersWaiting(ctx context.Context) (OnlineOrdersWaiting, error) {
	const where = `
WHERE o.order_kind <> 'delivery' AND (o.status = 'new' OR (o.status = 'partially_refunded' AND o.fulfilment_rank = 0))
  AND NOT EXISTS (SELECT 1 FROM channel_order_actions a WHERE a.order_id = o.id AND a.state = 'pending' AND a.action IN ('accept','cancel'))`
	var w OnlineOrdersWaiting
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM channel_orders o`+where).Scan(&w.Count); err != nil {
		return OnlineOrdersWaiting{}, fmt.Errorf("online orders waiting: %w", err)
	}
	if w.Count == 0 {
		return w, nil
	}
	// rowid is the order of recording, whatever the clock said.
	if err := r.db.QueryRowContext(ctx, `SELECT o.id, o.order_number FROM channel_orders o`+where+` ORDER BY o.rowid LIMIT 1`).Scan(&w.ID, &w.OrderNumber); err != nil {
		return OnlineOrdersWaiting{}, fmt.Errorf("oldest online order waiting: %w", err)
	}
	rows, err := r.db.QueryContext(ctx, `SELECT o.id FROM channel_orders o`+where+` ORDER BY o.rowid DESC LIMIT ?`, maxOnlineOrderIDs)
	if err != nil {
		return OnlineOrdersWaiting{}, fmt.Errorf("online orders waiting: ids: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return OnlineOrdersWaiting{}, fmt.Errorf("online orders waiting: ids: %w", err)
		}
		w.IDs = append(w.IDs, id)
	}
	if err := rows.Err(); err != nil {
		return OnlineOrdersWaiting{}, fmt.Errorf("online orders waiting: ids: %w", err)
	}
	return w, nil
}

// HasDeliveryOrders reports whether this till has ever recorded a delivery
// order (the board switch and the till-silent strip show only then).
func (r *ChannelOrdersRepo) HasDeliveryOrders(ctx context.Context) (bool, error) {
	var n int
	if err := r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM channel_orders WHERE order_kind = 'delivery')`).Scan(&n); err != nil {
		return false, fmt.Errorf("has delivery orders: %w", err)
	}
	return n != 0, nil
}

// DeliveryNoteErasure says when and by which rule an order's note was erased
// (note_erased_by values NoteErasedBy*).
type DeliveryNoteErasure struct {
	ErasedAt, ErasedBy string
}

// DeliveryNoteErasures returns the erasure record of each of ids whose note
// was erased; orders whose note is intact (or never had one) are absent.
func (r *ChannelOrdersRepo) DeliveryNoteErasures(ctx context.Context, ids []string) (map[string]DeliveryNoteErasure, error) {
	out := map[string]DeliveryNoteErasure{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := r.db.QueryContext(ctx, `SELECT id, note_erased_at, note_erased_by FROM channel_orders
WHERE note_erased_at <> '' AND id IN (?`+strings.Repeat(",?", len(ids)-1)+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("delivery note erasures: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var e DeliveryNoteErasure
		if err := rows.Scan(&id, &e.ErasedAt, &e.ErasedBy); err != nil {
			return nil, err
		}
		out[id] = e
	}
	return out, rows.Err()
}
