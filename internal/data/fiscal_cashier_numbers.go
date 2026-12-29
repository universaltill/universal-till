package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// FiscalCashierNumber returns the number a signer knows this user by, and gives
// the next free one at the first call. 0 for an id that is not a user.
func (r *POSRepo) FiscalCashierNumber(ctx context.Context, userID string) (int64, error) {
	if userID == "" {
		return 0, nil
	}
	if _, err := r.db.ExecContext(ctx, `
INSERT INTO fiscal_cashier_numbers(user_id, number)
SELECT u.id, (SELECT COALESCE(MAX(number), 0) + 1 FROM fiscal_cashier_numbers) FROM users u
WHERE u.id = ? ON CONFLICT(user_id) DO NOTHING`, userID); err != nil {
		return 0, fmt.Errorf("give cashier number: %w", err)
	}
	var n int64
	err := r.db.QueryRowContext(ctx, `SELECT number FROM fiscal_cashier_numbers WHERE user_id = ?`, userID).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read cashier number: %w", err)
	}
	return n, nil
}

// FiscalCashierNumbers returns every number by user id.
func (r *POSRepo) FiscalCashierNumbers(ctx context.Context) (map[string]int64, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT user_id, number FROM fiscal_cashier_numbers`)
	if err != nil {
		return nil, fmt.Errorf("list cashier numbers: %w", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var n int64
		if err := rows.Scan(&id, &n); err != nil {
			return nil, fmt.Errorf("scan cashier number: %w", err)
		}
		out[id] = n
	}
	return out, rows.Err()
}
