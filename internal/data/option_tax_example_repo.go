package data

import (
	"context"
	"fmt"
)

// OptionTaxExampleItem is the item a modifier group's tax example is worked
// out with (ADR-0294 section 8).
type OptionTaxExampleItem struct {
	ItemID, Name, TaxCodeID string
	PriceMinor              int64
	TaxRateBP               int
}

// OptionTaxExampleItems returns one active item with a price for every group
// that has one: an item the group is linked to, else one of its categories
// that did not opt out of the group, first by name.
func (r *ModifierRepo) OptionTaxExampleItems(ctx context.Context) (map[string]OptionTaxExampleItem, error) {
	rows, err := r.db.QueryContext(ctx, `
WITH linked AS (
  SELECT group_id, item_id, 0 AS via FROM item_modifier_group_links
  UNION ALL
  SELECT l.group_id, i.id, 1 FROM category_modifier_group_links l JOIN items i ON i.category_id = l.category_id
  WHERE NOT EXISTS (SELECT 1 FROM item_modifier_group_opt_outs oo WHERE oo.item_id = i.id AND oo.group_id = l.group_id)
), ranked AS (
  SELECT linked.group_id, i.id, i.name, i.base_price, COALESCE(t.id, '') AS code, COALESCE(t.rate_basis_points, 0) AS bp,
         ROW_NUMBER() OVER (PARTITION BY linked.group_id ORDER BY linked.via, i.name, i.id) AS n
  FROM linked JOIN items i ON i.id = linked.item_id
  LEFT JOIN tax_codes t ON t.id = i.tax_code_id
  WHERE i.is_active = 1 AND i.base_price > 0
)
SELECT group_id, id, name, base_price, code, bp FROM ranked WHERE n = 1`)
	if err != nil {
		return nil, fmt.Errorf("option tax example items: %w", err)
	}
	defer rows.Close()
	out := map[string]OptionTaxExampleItem{}
	for rows.Next() {
		var group string
		var it OptionTaxExampleItem
		if err := rows.Scan(&group, &it.ItemID, &it.Name, &it.PriceMinor, &it.TaxCodeID, &it.TaxRateBP); err != nil {
			return nil, fmt.Errorf("scan option tax example item: %w", err)
		}
		out[group] = it
	}
	return out, rows.Err()
}
