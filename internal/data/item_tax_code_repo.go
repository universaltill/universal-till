package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// ItemsTaxCodeResult is what SetItemsTaxCode did.
type ItemsTaxCodeResult struct {
	// Before is the tax code each changed item had, by item id; "" = none.
	Before  map[string]string
	Same    int // already had the code: not written
	Missing int // no item (any more)
}

// SetItemsTaxCode gives every item of ids the tax code taxCodeID ("" = none,
// the shop's default rate) in one transaction. The code must exist and be
// active, or nothing changes. audit runs inside the transaction with what
// changed, for the audit row: its error undoes the change.
func (r *CatalogRepo) SetItemsTaxCode(ctx context.Context, taxCodeID string, ids []string, audit func(tx *sql.Tx, res ItemsTaxCodeResult) error) (ItemsTaxCodeResult, error) {
	res := ItemsTaxCodeResult{Before: map[string]string{}}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return res, fmt.Errorf("set items tax code: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	taxCodeID = strings.TrimSpace(taxCodeID)
	code := sql.NullString{String: taxCodeID, Valid: taxCodeID != ""}
	if code.Valid {
		ok, err := rowExists(ctx, tx, `SELECT 1 FROM tax_codes WHERE id = ? AND is_active = 1`, taxCodeID)
		if err != nil {
			return res, fmt.Errorf("set items tax code: check: %w", err)
		}
		if !ok {
			return res, fmt.Errorf("tax code %s does not exist on this till or is inactive", taxCodeID)
		}
	}
	read, err := tx.PrepareContext(ctx, `SELECT COALESCE(tax_code_id, '') FROM items WHERE id = ?`)
	if err != nil {
		return res, fmt.Errorf("set items tax code: %w", err)
	}
	defer read.Close()
	write, err := tx.PrepareContext(ctx, `UPDATE items SET tax_code_id = ?, updated_at = datetime('now') WHERE id = ?`)
	if err != nil {
		return res, fmt.Errorf("set items tax code: %w", err)
	}
	defer write.Close()
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		var was string
		err := read.QueryRowContext(ctx, id).Scan(&was)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			res.Missing++
			continue
		case err != nil:
			return res, fmt.Errorf("set items tax code: read: %w", err)
		case was == taxCodeID:
			res.Same++
			continue
		}
		if _, err := write.ExecContext(ctx, code, id); err != nil {
			return res, fmt.Errorf("set items tax code: %w", err)
		}
		res.Before[id] = was
	}
	if err := audit(tx, res); err != nil {
		return res, fmt.Errorf("set items tax code: audit: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return res, fmt.Errorf("set items tax code: commit: %w", err)
	}
	return res, nil
}

// TaxCodeItemCounts is the number of active items per tax code id.
func (r *CatalogRepo) TaxCodeItemCounts(ctx context.Context) (map[string]int, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT tax_code_id, COUNT(*) FROM items WHERE is_active = 1 AND tax_code_id IS NOT NULL GROUP BY tax_code_id`)
	if err != nil {
		return nil, fmt.Errorf("tax code item counts: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, fmt.Errorf("tax code item counts: %w", err)
		}
		out[id] = n
	}
	return out, rows.Err()
}
