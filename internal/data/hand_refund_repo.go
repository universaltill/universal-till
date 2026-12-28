package data

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Refunds that were made by hand on the card terminal and recorded by a manager
// (ADR-0136 9.10, ut-docs#8978). What the manager said is kept in the audit log:
// once when it is claimed (on the payment leg) and once with the recorded return.
const (
	AuditHandRefundClaimed = "refund_by_hand_claimed" // entity payment_leg, id = the leg's key
	AuditHandRefund        = "refund_by_hand"         // entity sale, id = the return's receipt number
)

// HandRefund is what the manager said.
type HandRefund struct {
	Kind       string `json:"kind"` // "void" (the payment was cancelled) or "refund"
	SlipNo     string `json:"slip_no"`
	Reason     string `json:"reason"`
	Method     string `json:"method"`
	Amount     int64  `json:"amount"`
	Total      int64  `json:"terminal_total"` // paid back for the payment, as the terminal shows it
	OriginalNo string `json:"original"`
	ManagerID  string `json:"manager_id"`
}

// HandRefundOf returns what was claimed for this refund leg; ok is false when the
// refund was not made by hand.
func (r *POSRepo) HandRefundOf(ctx context.Context, legKey string) (h HandRefund, ok bool, err error) {
	var raw string
	err = r.db.QueryRowContext(ctx, `
SELECT data_json FROM audit_log WHERE entity_type = 'payment_leg' AND entity_id = ? AND action = ? ORDER BY rowid LIMIT 1`, legKey, AuditHandRefundClaimed).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return h, false, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(raw), &h)
	}
	if err != nil {
		return h, false, fmt.Errorf("read refund by hand: %w", err)
	}
	return h, true, nil
}

// HandRefundSlipUsed reports whether this slip number of the method was claimed
// since the given time; 0042 and 42 are the same slip.
// With tx it reads inside the claim's transaction. A claim a manager took back does not count.
func (r *POSRepo) HandRefundSlipUsed(ctx context.Context, tx *sql.Tx, method, slipNo string, since time.Time) (bool, error) {
	var used bool
	query := r.db.QueryRowContext
	if tx != nil {
		query = tx.QueryRowContext
	}
	err := query(ctx, `
SELECT EXISTS (SELECT 1 FROM audit_log a
WHERE a.entity_type = 'payment_leg' AND a.action = ? AND datetime(a.created_at) >= datetime(?)
  AND json_extract(a.data_json, '$.method') = ? AND UPPER(LTRIM(json_extract(a.data_json, '$.slip_no'), '0')) = UPPER(LTRIM(?, '0'))
  AND COALESCE((SELECT j.reason FROM payment_leg_journal j WHERE j.request_id = a.entity_id ORDER BY j.seq DESC LIMIT 1), '') <> ?)`,
		AuditHandRefundClaimed, since.UTC().Format(time.RFC3339), method, slipNo, LegReasonManagerNotRefunded).Scan(&used)
	if err != nil {
		return false, fmt.Errorf("look up slip number: %w", err)
	}
	return used, nil
}

// handRefundTotals counts the returns of a report window that a manager recorded
// as made by hand. where and args select rows of sales s.
func (r *POSRepo) handRefundTotals(ctx context.Context, rep *EODReport, where string, args ...any) error {
	if err := r.db.QueryRowContext(ctx, `
SELECT COUNT(*), COALESCE(SUM(s.total), 0) FROM sales s
WHERE s.status = 'completed' AND s.sale_type = 'return' AND `+where+`
  AND EXISTS (SELECT 1 FROM audit_log a WHERE a.entity_type = 'sale' AND a.entity_id = s.receipt_no AND a.action = '`+AuditHandRefund+`')`,
		args...).Scan(&rep.HandRefundCount, &rep.HandRefundTotal); err != nil {
		return fmt.Errorf("refunds by hand: %w", err)
	}
	return nil
}
