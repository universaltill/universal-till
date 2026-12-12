package data

import (
	"context"
	"fmt"
)

// ledgerNamedIDs returns every cashier id a payout row (live or archived)
// names, in one statement (ut-docs#7320). It is not joined to users on
// purpose: the admin-bundle apply asks about ids with no local users row.
func ledgerNamedIDs(ctx context.Context, q rowsQuerier) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT cashier_id FROM worker_allocations UNION SELECT cashier_id FROM worker_allocations_archive`)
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
