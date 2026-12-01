package data

import (
	"context"
	"fmt"
)

// ut-docs#7443 (ADR-0162 §6): reads and housekeeping for the adoption upload
// (internal/catalogpull). Every scan is a keyset page in a short read, so no
// write lock is held while a page goes over the network.

// adoptionMaxDepth bounds the category tree walk (catalogpull's maxRefDepth).
const adoptionMaxDepth = 8

// DepthID is one category in the adoption scan: its depth below the top level
// (0 = top level or an orphan) and its id. The scan orders by (Depth, ID), so
// a parent always precedes its children.
type DepthID struct {
	Depth int
	ID    string
}

func (*CatalogRepo) idPage(ctx context.Context, q SyncQuerier, query, after string, limit int) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, after, limit)
	if err != nil {
		return nil, fmt.Errorf("adoption scan: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("adoption scan: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// AdoptionTaxCodeIDs returns up to limit tax code ids greater than after.
func (r *CatalogRepo) AdoptionTaxCodeIDs(ctx context.Context, q SyncQuerier, after string, limit int) ([]string, error) {
	return r.idPage(ctx, q, `SELECT id FROM tax_codes WHERE id > ? ORDER BY id LIMIT ?`, after, limit)
}

// AdoptionItemIDs returns up to limit item ids greater than after: the rows
// migration 084's triggers watch.
func (r *CatalogRepo) AdoptionItemIDs(ctx context.Context, q SyncQuerier, after string, limit int) ([]string, error) {
	return r.idPage(ctx, q, `SELECT id FROM items WHERE id > ? ORDER BY id LIMIT ?`, after, limit)
}

// AdoptionCategoryIDs returns up to limit categories after (Depth, ID),
// parents first. A category whose parent does not exist counts as top level
// (it must still be sent); one deeper than the bound, or in a cycle, is not
// reached.
func (*CatalogRepo) AdoptionCategoryIDs(ctx context.Context, q SyncQuerier, after DepthID, limit int) ([]DepthID, error) {
	rows, err := q.QueryContext(ctx, `
WITH RECURSIVE tree(id, depth) AS (
  SELECT id, 0 FROM categories
   WHERE COALESCE(parent_id, '') = '' OR parent_id NOT IN (SELECT id FROM categories)
  UNION ALL
  SELECT c.id, t.depth + 1 FROM categories c JOIN tree t ON c.parent_id = t.id WHERE t.depth < ?
)
SELECT depth, id FROM tree WHERE depth > ? OR (depth = ? AND id > ?) ORDER BY depth, id LIMIT ?`,
		adoptionMaxDepth, after.Depth, after.Depth, after.ID, limit)
	if err != nil {
		return nil, fmt.Errorf("adoption categories: %w", err)
	}
	defer rows.Close()
	var out []DepthID
	for rows.Next() {
		var d DepthID
		if err := rows.Scan(&d.Depth, &d.ID); err != nil {
			return nil, fmt.Errorf("adoption categories: %w", err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// AdoptionRowCount is the number of rows an adoption sends: tax codes,
// categories and items.
func (*CatalogRepo) AdoptionRowCount(ctx context.Context, q SyncQuerier) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM tax_codes) + (SELECT COUNT(*) FROM categories) + (SELECT COUNT(*) FROM items)`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("adoption row count: %w", err)
	}
	return n, nil
}

// DropOtherLinksOfLocal removes every link of entity pointing at localID
// except the one for keepCloudID ("" drops all) and reports how many it
// removed.
func (*CloudLinkRepo) DropOtherLinksOfLocal(ctx context.Context, q SyncQuerier, entity, localID, keepCloudID string) (int64, error) {
	res, err := q.ExecContext(ctx, `DELETE FROM cloud_links WHERE entity = ? AND local_id = ? AND cloud_id <> ?`, entity, localID, keepCloudID)
	if err != nil {
		return 0, fmt.Errorf("cloud links drop others: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// CountByGen counts entity's links stamped with gen.
func (*CloudLinkRepo) CountByGen(ctx context.Context, q SyncQuerier, entity string, gen int64) (int, error) {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM cloud_links WHERE entity = ? AND gen = ?`, entity, gen).Scan(&n); err != nil {
		return 0, fmt.Errorf("cloud links count: %w", err)
	}
	return n, nil
}

// DeleteAll removes every mark, open and sealed, and reports how many.
func (*CloudOutboxRepo) DeleteAll(ctx context.Context, q SyncQuerier) (int64, error) {
	res, err := q.ExecContext(ctx, `DELETE FROM cloud_outbox`)
	if err != nil {
		return 0, fmt.Errorf("cloud outbox delete all: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}
