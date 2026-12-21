package data

import (
	"context"
	"errors"
	"fmt"
)

// Comp/waste stock on a joined till (owner 2026-12-20). The main till owns
// the shop's stock, so a comp or waste rung on a joined till reaches it the
// way a sale's stock decrement does: the joined till's push tick journals the
// stock movement its removal wrote (POST /api/sync/shrinkage-stock), and the
// main till applies it once, keyed by the removal's event id (migration 164's
// unique stock_movements.shrinkage_event_id). Only the STOCK effect travels:
// shrinkage_events stays per-till history (sync_admin_repo.go's never-synced
// list), so the main till's own Shrinkage & Loss report is unchanged.

// ShrinkageStockJournal is one comp/waste stock removal on the wire.
// Quantity is the positive amount taken out of stock.
type ShrinkageStockJournal struct {
	EventID, CreatedAt, Reason, ItemID, VariantID, RegisterID, ActorID string
	Quantity                                                           float64
}

// LocalShrinkageStockSince returns this till's comp/waste stock removals past
// the "<created_at>|<id>" cursor of the push tick, ordered by (created_at,
// event id): every stock movement linked to a shrinkage event of this till.
func (r *POSRepo) LocalShrinkageStockSince(ctx context.Context, afterCreatedAt, afterID string, limit int) ([]ShrinkageStockJournal, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT se.id, se.created_at, sm.type, COALESCE(sm.item_id, ''), COALESCE(sm.variant_id, ''),
       -sm.quantity, COALESCE(se.register_id, ''), COALESCE(se.actor_id, '')
FROM stock_movements sm
JOIN shrinkage_events se ON se.id = sm.shrinkage_event_id
WHERE se.created_at > ? OR (se.created_at = ? AND se.id > ?)
ORDER BY se.created_at, se.id
LIMIT ?`, afterCreatedAt, afterCreatedAt, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("local shrinkage stock: %w", err)
	}
	defer rows.Close()
	var out []ShrinkageStockJournal
	for rows.Next() {
		var j ShrinkageStockJournal
		if err := rows.Scan(&j.EventID, &j.CreatedAt, &j.Reason, &j.ItemID, &j.VariantID, &j.Quantity, &j.RegisterID, &j.ActorID); err != nil {
			return nil, fmt.Errorf("scan local shrinkage stock: %w", err)
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// HasShrinkageStockSince reports whether any comp/waste stock removal lies
// past the push cursor, i.e. the main till may not have counted it yet.
func (r *POSRepo) HasShrinkageStockSince(ctx context.Context, afterCreatedAt, afterID string) (bool, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `
SELECT EXISTS (
  SELECT 1 FROM stock_movements sm
  JOIN shrinkage_events se ON se.id = sm.shrinkage_event_id
  WHERE se.created_at > ? OR (se.created_at = ? AND se.id > ?))`, afterCreatedAt, afterCreatedAt, afterID).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("pending shrinkage stock: %w", err)
	}
	return n == 1, nil
}

// ApplyJournaledShrinkageStock takes a joined till's comp/waste removal out of
// this (main) till's stock at locationID, once per event id. It follows the
// main till's own rules for what is stock-tracked, and never refuses on stock
// (the removal already happened at the till, like a journaled sale). It
// returns what it did to stock; applied is false for a repeat or for an item
// that is not stock-tracked here.
func (r *POSRepo) ApplyJournaledShrinkageStock(ctx context.Context, j ShrinkageStockJournal, locationID string) (applied bool, moved ShrinkageStockMove, err error) {
	switch {
	case j.EventID == "":
		return false, ShrinkageStockMove{}, errors.New("apply journaled shrinkage stock: event id is required")
	case j.Reason != "comp" && j.Reason != "waste":
		return false, ShrinkageStockMove{}, fmt.Errorf("apply journaled shrinkage stock: reason %q moves no stock", j.Reason)
	case locationID == "":
		return false, ShrinkageStockMove{}, errors.New("apply journaled shrinkage stock: location is required")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, ShrinkageStockMove{}, fmt.Errorf("begin journaled shrinkage stock: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM stock_movements WHERE shrinkage_event_id = ?`, j.EventID).Scan(&exists); err != nil {
		return false, ShrinkageStockMove{}, fmt.Errorf("check journaled shrinkage stock: %w", err)
	}
	if exists > 0 {
		return false, ShrinkageStockMove{}, nil
	}
	moved, err = r.moveStockForShrinkage(ctx, tx, ShrinkageRemoval{
		ReasonCategory: j.Reason, ItemID: j.ItemID, VariantID: j.VariantID, Quantity: j.Quantity,
		ActorID: j.ActorID, EventID: j.EventID, LocationID: locationID, AllowNegative: true,
	})
	if err != nil {
		return false, ShrinkageStockMove{}, err
	}
	if err := tx.Commit(); err != nil {
		return false, ShrinkageStockMove{}, fmt.Errorf("commit journaled shrinkage stock: %w", err)
	}
	return moved.Moved > 0, moved, nil
}
