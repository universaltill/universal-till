package data

import (
	"context"
	"fmt"
	"time"
)

// Kitchen ticket bookkeeping of a delivery order (ADR-0215 Decision 3 and
// amendment 2026-11-30 item 5, ut-docs#6988 T2). The ticket prints once the
// order is accepted and, where the connection pushes order status, once the
// platform confirmed the accept (writeback confirmed); a scheduled order
// prints at its start. ticket_printed_at is claimed before the send, so two
// callers (the apply hook and the timer) or a restart never print it twice.

// DueDeliveryTickets returns the delivery orders whose automatic kitchen
// ticket is due at now: accepted, preparing or ready, not rejected by the
// till, not expired by the platform, not yet claimed, write-back absent or
// confirmed (never pending or failed), and either unscheduled or at or past
// their scheduled start. Lines are loaded.
func (r *ChannelOrdersRepo) DueDeliveryTickets(ctx context.Context, now time.Time) ([]ChannelOrder, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT id, scheduled_start_at FROM channel_orders
WHERE order_kind = 'delivery' AND ticket_printed_at = '' AND reject_reason = '' AND expired_by_platform = 0
  AND status IN ('accepted','preparing','ready') AND writeback IN ('', 'confirmed')
ORDER BY placed_at, id LIMIT 200`)
	if err != nil {
		return nil, fmt.Errorf("find due delivery tickets: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id, sched string
		if err := rows.Scan(&id, &sched); err != nil {
			rows.Close()
			return nil, err
		}
		if sched != "" {
			start, perr := time.Parse(time.RFC3339, sched)
			if perr == nil && now.Before(start) {
				continue // the offline timer prints it at its start
			}
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	out := make([]ChannelOrder, 0, len(ids))
	for _, id := range ids {
		o, ok, err := r.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, o)
		}
	}
	return out, nil
}

// ClaimDeliveryTicket marks the order's automatic ticket as taken at now and
// reports whether this caller won the claim (false: already claimed).
func (r *ChannelOrdersRepo) ClaimDeliveryTicket(ctx context.Context, id string, now time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE channel_orders SET ticket_printed_at = ? WHERE id = ? AND ticket_printed_at = ''`,
		now.UTC().Format(time.RFC3339), id)
	if err != nil {
		return false, fmt.Errorf("claim delivery ticket: %w", err)
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// SetDeliveryTicketFailed records a failed print at `at` (RFC 3339), or clears
// the flag with "" after a print that worked. A manual reprint also stamps
// ticket_printed_at, so a reprinted order is never printed again by the timer.
func (r *ChannelOrdersRepo) SetDeliveryTicketFailed(ctx context.Context, id, at string) error {
	_, err := r.db.ExecContext(ctx, `
UPDATE channel_orders SET ticket_print_failed_at = ?,
  ticket_printed_at = CASE WHEN ticket_printed_at = '' THEN ? ELSE ticket_printed_at END
WHERE id = ?`, at, time.Now().UTC().Format(time.RFC3339), id)
	if err != nil {
		return fmt.Errorf("set delivery ticket state: %w", err)
	}
	return nil
}
