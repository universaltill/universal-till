package data

import (
	"context"
	"fmt"
)

// ledgerNamedIDs returns the id of every payee row that a payout row (live or
// archived) names, in one statement (ut-docs#7320). Each payee is checked with
// an EXISTS pair that uses the cashier_id indexes, so the ledger is never
// scanned whole.
func ledgerNamedIDs(ctx context.Context, q rowsQuerier) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT u.id FROM users u WHERE u.role = ? AND (
			EXISTS (SELECT 1 FROM worker_allocations w WHERE w.cashier_id = u.id) OR
			EXISTS (SELECT 1 FROM worker_allocations_archive a WHERE a.cashier_id = u.id))`, PayeeRole)
	if err != nil {
		return nil, fmt.Errorf("ledger named ids: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("ledger named ids: %w", err)
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ledger named ids: %w", err)
	}
	return out, nil
}

// ledgerNamesID reports whether a payout row (live or archived) names id. It
// is not joined to users: the admin-bundle apply asks about ids that may have
// no local users row.
func ledgerNamesID(ctx context.Context, q rowQuerier, id string) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM worker_allocations WHERE cashier_id = ?) OR
		EXISTS (SELECT 1 FROM worker_allocations_archive WHERE cashier_id = ?)`, id, id).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("ledger names id: %w", err)
	}
	return n > 0, nil
}

// LedgerNamedIDs is ledgerNamedIDs on the till's database, for the reports
// Worker filter.
func (r *AuthRepo) LedgerNamedIDs(ctx context.Context) (map[string]bool, error) {
	return ledgerNamedIDs(ctx, r.db)
}

// keptLocalMarks returns the payee ids marked in payee_kept_local, with the
// same role filter as PayeeKeptLocal.
func keptLocalMarks(ctx context.Context, q rowsQuerier) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT k.user_id FROM payee_kept_local k JOIN users u ON u.id = k.user_id WHERE u.role = ?`, PayeeRole)
	if err != nil {
		return nil, fmt.Errorf("payee kept local: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("payee kept local: %w", err)
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("payee kept local: %w", err)
	}
	return out, nil
}
