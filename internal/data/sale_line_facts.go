package data

import (
	"context"
	"encoding/json"
	"fmt"
)

// SaleLineFact is what the catalog knows about an article that its sale line
// does not store.
type SaleLineFact struct {
	Group   string // the name of its category, "" without one
	Weighed bool
}

// SaleLineFacts reads them for the given article ids; an unknown id is absent.
func (r *CatalogRepo) SaleLineFacts(ctx context.Context, itemIDs []string) (map[string]SaleLineFact, error) {
	out := map[string]SaleLineFact{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	ids, err := json.Marshal(itemIDs)
	if err != nil {
		return nil, err
	}
	rows, err := r.db.QueryContext(ctx, `
SELECT i.id, COALESCE(c.name, ''), i.is_weighed
FROM items i LEFT JOIN categories c ON c.id = i.category_id
WHERE i.id IN (SELECT value FROM json_each(?))`, string(ids))
	if err != nil {
		return nil, fmt.Errorf("sale line facts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var f SaleLineFact
		if err := rows.Scan(&id, &f.Group, &f.Weighed); err != nil {
			return nil, fmt.Errorf("scan sale line facts: %w", err)
		}
		out[id] = f
	}
	return out, rows.Err()
}
