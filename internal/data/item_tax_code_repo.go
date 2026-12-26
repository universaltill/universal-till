package data

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// SetItemsTaxCode gives every item of ids the tax code taxCodeID ("" = none,
// the shop's default rate) in one transaction. The code must exist and be
// active, or nothing changes. It answers how many items took the code and how
// many ids are no item (any more).
func (r *CatalogRepo) SetItemsTaxCode(ctx context.Context, taxCodeID string, ids []string) (set, missing int, err error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("set items tax code: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	taxCodeID = strings.TrimSpace(taxCodeID)
	code := sql.NullString{String: taxCodeID, Valid: taxCodeID != ""}
	if code.Valid {
		ok, err := rowExists(ctx, tx, `SELECT 1 FROM tax_codes WHERE id = ? AND is_active = 1`, taxCodeID)
		if err != nil {
			return 0, 0, fmt.Errorf("set items tax code: check: %w", err)
		}
		if !ok {
			return 0, 0, fmt.Errorf("tax code %s does not exist on this till or is inactive", taxCodeID)
		}
	}
	stmt, err := tx.PrepareContext(ctx, `UPDATE items SET tax_code_id = ?, updated_at = datetime('now') WHERE id = ?`)
	if err != nil {
		return 0, 0, fmt.Errorf("set items tax code: %w", err)
	}
	defer stmt.Close()
	for _, id := range ids {
		res, err := stmt.ExecContext(ctx, code, id)
		if err != nil {
			return 0, 0, fmt.Errorf("set items tax code: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			set++
		} else {
			missing++
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("set items tax code: commit: %w", err)
	}
	return set, missing, nil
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
