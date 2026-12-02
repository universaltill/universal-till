package data

import "context"

// CountHeldSales is how many sales are on hold (parked). The signing-provider
// change refuses unless it is zero: a held sale may already hold a card
// transaction (ADR-0226 Decision 5, clean boundary).
func (r *POSRepo) CountHeldSales(ctx context.Context) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM held_sales`).Scan(&n)
	return n, err
}
