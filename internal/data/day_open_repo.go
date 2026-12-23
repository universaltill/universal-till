package data

import (
	"context"
	"fmt"
	"time"
)

// HasSalesSinceLastClose reports whether a completed or voided sale arrived
// on this till since the last end-of-day close (all of them when the day was
// never closed): the Power panel's "today is not closed yet" note
// (ut-docs#8701). Same window as the next end-of-day run (ADR-0066).
func (r *POSRepo) HasSalesSinceLastClose(ctx context.Context, now time.Time) (bool, error) {
	last, err := r.LatestArchivedAt(ctx, "eod")
	if err != nil {
		return false, err
	}
	var from time.Time
	if last != nil {
		from = *last
	}
	win, args := instantWindow(saleArrivalCol("s"), from, now.Add(time.Second))
	var n int
	if err := r.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM sales s WHERE s.status IN ('completed', 'voided') AND `+win+`)`,
		args...).Scan(&n); err != nil {
		return false, fmt.Errorf("sales since last close: %w", err)
	}
	return n == 1, nil
}
