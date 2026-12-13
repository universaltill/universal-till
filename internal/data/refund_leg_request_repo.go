package data

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// RefundLegRequest is what the cashier chose for one journaled refund leg
// (ut-docs#7692): the payment picked and the canonical quantity per line
// index (zeros omitted). It lets a reopened refund screen fill in the open
// refund. Till-local; no card data.
type RefundLegRequest struct {
	RequestID string
	SaleID    string
	RefundLeg string // original payment id, "all", or "" (one payment)
	Qty       map[int]string
}

// SaveRefundLegRequest stores the request of a refund leg; the latest ask of a
// key wins.
func (r *PaymentLegJournalRepo) SaveRefundLegRequest(ctx context.Context, q RefundLegRequest) error {
	if q.RequestID == "" {
		return ErrLegJournalInvalid
	}
	m := make(map[string]string, len(q.Qty))
	for i, v := range q.Qty {
		m[strconv.Itoa(i)] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("encode refund leg request: %w", err)
	}
	_, err = r.db.ExecContext(ctx, `
INSERT INTO refund_leg_requests (request_id, sale_id, refund_leg, qty_json, at) VALUES (?, ?, ?, ?, ?)
ON CONFLICT(request_id) DO UPDATE SET sale_id = excluded.sale_id, refund_leg = excluded.refund_leg,
  qty_json = excluded.qty_json, at = excluded.at`,
		q.RequestID, q.SaleID, q.RefundLeg, string(b), legTS(time.Now()))
	if err != nil {
		return fmt.Errorf("save refund leg request: %w", err)
	}
	return nil
}

// RefundLegRequest reads the stored request of a refund leg key.
func (r *PaymentLegJournalRepo) RefundLegRequest(ctx context.Context, requestID string) (RefundLegRequest, bool, error) {
	var out RefundLegRequest
	var raw string
	err := r.db.QueryRowContext(ctx, `SELECT request_id, sale_id, refund_leg, qty_json FROM refund_leg_requests WHERE request_id = ?`,
		requestID).Scan(&out.RequestID, &out.SaleID, &out.RefundLeg, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return RefundLegRequest{}, false, nil
	}
	if err != nil {
		return RefundLegRequest{}, false, fmt.Errorf("read refund leg request: %w", err)
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return RefundLegRequest{}, false, fmt.Errorf("decode refund leg request: %w", err)
	}
	out.Qty = make(map[int]string, len(m))
	for k, v := range m {
		i, err := strconv.Atoi(k)
		if err != nil || i < 0 {
			return RefundLegRequest{}, false, fmt.Errorf("decode refund leg request: bad line index %q", k)
		}
		out.Qty[i] = v
	}
	return out, true, nil
}
