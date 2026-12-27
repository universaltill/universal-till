package data

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// RefundLegChoices is what the refund form asked for when a refund leg was
// opened (ut-docs#7692): quantities per original sale line id (lines with
// qty > 0), the method, and the posted refund_leg ("", "all" or an original
// payment id). Ids only, no card data (ADR-0127).
type RefundLegChoices struct {
	RequestID, SaleID, MethodID, RefundLeg string
	QtyByLine                              map[string]float64
}

// RefundLegChoicesRepo reads and writes refund_leg_choices (migration 150).
type RefundLegChoicesRepo struct{ db *sql.DB }

func NewRefundLegChoicesRepo(db *sql.DB) *RefundLegChoicesRepo { return &RefundLegChoicesRepo{db: db} }

// Save keeps the first choices of a request id (INSERT OR IGNORE: a re-ask of
// the same leg never replaces them), then sweeps rows older than
// LegJournalRetention whose journal chain is gone. Callers treat an error as
// best effort: it must never fail a refund.
func (r *RefundLegChoicesRepo) Save(ctx context.Context, c RefundLegChoices) error {
	if err := saveRefundLegChoices(ctx, r.db, c); err != nil {
		return err
	}
	if _, err := r.db.ExecContext(ctx, `DELETE FROM refund_leg_choices WHERE at < ?
  AND request_id NOT IN (SELECT request_id FROM payment_leg_journal)`, legTS(time.Now().Add(-LegJournalRetention))); err != nil {
		return fmt.Errorf("refund leg choices: sweep: %w", err)
	}
	return nil
}

// saveRefundLegChoices is Save's insert alone, also inside a transaction.
func saveRefundLegChoices(ctx context.Context, db interface {
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
}, c RefundLegChoices) error {
	if c.RequestID == "" {
		return errors.New("refund leg choices: empty request id")
	}
	qty, err := json.Marshal(c.QtyByLine)
	if err != nil {
		return err
	}
	if c.QtyByLine == nil {
		qty = []byte("{}")
	}
	if _, err := db.ExecContext(ctx, `INSERT OR IGNORE INTO refund_leg_choices (request_id, sale_id, method_id, refund_leg, qty_json, at)
VALUES (?, ?, ?, ?, ?, ?)`, c.RequestID, c.SaleID, c.MethodID, c.RefundLeg, string(qty), legTS(time.Now())); err != nil {
		return fmt.Errorf("refund leg choices: save: %w", err)
	}
	return nil
}

// Get returns the choices kept for a refund leg's journal key.
func (r *RefundLegChoicesRepo) Get(ctx context.Context, requestID string) (RefundLegChoices, bool, error) {
	c := RefundLegChoices{RequestID: requestID}
	var qty string
	err := r.db.QueryRowContext(ctx, `SELECT sale_id, method_id, refund_leg, qty_json FROM refund_leg_choices WHERE request_id = ?`, requestID).
		Scan(&c.SaleID, &c.MethodID, &c.RefundLeg, &qty)
	if errors.Is(err, sql.ErrNoRows) {
		return RefundLegChoices{}, false, nil
	}
	if err != nil {
		return RefundLegChoices{}, false, fmt.Errorf("refund leg choices: get: %w", err)
	}
	if err := json.Unmarshal([]byte(qty), &c.QtyByLine); err != nil {
		return RefundLegChoices{}, false, fmt.Errorf("refund leg choices: decode: %w", err)
	}
	return c, true, nil
}
