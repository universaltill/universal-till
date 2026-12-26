package data

import (
	"context"
	"fmt"
	"time"
)

// HasSalesSince reports whether a completed or voided sale arrived on this
// till since from (zero: ever): the Power panel's "today is not closed yet"
// note (ut-docs#8701). The caller passes the start of the next end-of-day run.
func (r *POSRepo) HasSalesSince(ctx context.Context, from, now time.Time) (bool, error) {
	win, args := instantWindow(saleArrivalCol("s"), from, now.Add(time.Second))
	var n int
	if err := r.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM sales s WHERE s.status IN ('completed', 'voided') AND `+win+`)`,
		args...).Scan(&n); err != nil {
		return false, fmt.Errorf("sales since last close: %w", err)
	}
	return n == 1, nil
}
