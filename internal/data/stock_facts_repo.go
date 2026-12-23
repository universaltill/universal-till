package data

import (
	"context"
	"fmt"
	"math"

	"github.com/universaltill/universal-till/internal/money"
)

// Fact sources of the till's report library that come from the catalogue and
// the stock tables (ut-docs#7947, ADR-0280 §3.5). The sales datasets read the
// cloud rollup's own queries (sales_aggregate_repo.go).

// StockFact is the on-hand stock of one item at one location, now.
type StockFact struct {
	ItemID, ItemName         string
	CategoryID, CategoryName string // both "" for an item with no category
	LocationID               string
	// OnHandMilli is the quantity times 1000 (2500 = 2.5); it can be negative
	// for an oversold item.
	OnHandMilli int64
	// RetailValue is the on-hand quantity at the current SELLING price (cost
	// is not used); a quantity at or below zero is worth nothing.
	RetailValue money.Money
}

// StockFacts lists on-hand stock per item and location, ordered by item id
// then location. A variant's stock is counted under its parent item, valued at
// the variant's own price. Items the shop does not count (stock_untracked) are
// left out, as in ListStockLevels. It reads at most limit inventory rows; more
// is true when there were more, and the caller must then refuse rather than
// show part of the stock.
func (r *POSRepo) StockFacts(ctx context.Context, limit int) (facts []StockFact, more bool, err error) {
	if limit < 1 {
		limit = 1
	}
	rows, err := r.db.QueryContext(ctx, `
SELECT i.id, i.name, COALESCE(i.category_id, ''), COALESCE(c.name, ''), inv.location_id,
  COALESCE(inv.quantity, 0), COALESCE(CASE WHEN inv.variant_id IS NOT NULL THEN v.price ELSE i.base_price END, 0)
FROM inventory inv
LEFT JOIN item_variants v ON v.id = inv.variant_id
JOIN items i ON i.id = COALESCE(inv.item_id, v.item_id)
LEFT JOIN categories c ON c.id = i.category_id
WHERE i.stock_untracked = 0
ORDER BY i.id, inv.location_id
LIMIT ?`, limit+1)
	if err != nil {
		return nil, false, fmt.Errorf("stock facts: %w", err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var f StockFact
		var qty float64
		var price int64
		if err := rows.Scan(&f.ItemID, &f.ItemName, &f.CategoryID, &f.CategoryName, &f.LocationID, &qty, &price); err != nil {
			return nil, false, fmt.Errorf("scan stock fact: %w", err)
		}
		if n++; n > limit {
			return nil, true, nil
		}
		f.OnHandMilli = int64(math.Round(qty * 1000))
		f.RetailValue = money.FromMinor(retailValue(f.OnHandMilli, price))
		if last := len(facts) - 1; last >= 0 && facts[last].ItemID == f.ItemID && facts[last].LocationID == f.LocationID {
			facts[last].OnHandMilli += f.OnHandMilli
			facts[last].RetailValue = facts[last].RetailValue.Add(f.RetailValue)
			continue
		}
		facts = append(facts, f)
	}
	return facts, false, rows.Err()
}

// retailValue is milli/1000 x price: never negative, saturating at MaxInt64
// (the cloud's reportdata.RetailValue).
func retailValue(milli, price int64) int64 {
	if milli <= 0 || price <= 0 {
		return 0
	}
	if price > math.MaxInt64/milli {
		return math.MaxInt64
	}
	return milli * price / 1000
}

// ReportItem is what a report shows for an item id: its name and category.
type ReportItem struct {
	Name       string
	CategoryID string // "" = no category
	Category   string
}

// ReportItemIndex maps every item id to its name and category, for the report
// library's item and category columns. It reads at most limit items; more is
// true when the catalogue is larger, and the caller must then refuse.
func (r *POSRepo) ReportItemIndex(ctx context.Context, limit int) (idx map[string]ReportItem, more bool, err error) {
	if limit < 1 {
		limit = 1
	}
	rows, err := r.db.QueryContext(ctx, `
SELECT i.id, i.name, COALESCE(i.category_id, ''), COALESCE(c.name, '')
FROM items i
LEFT JOIN categories c ON c.id = i.category_id
ORDER BY i.id
LIMIT ?`, limit+1)
	if err != nil {
		return nil, false, fmt.Errorf("report item index: %w", err)
	}
	defer rows.Close()
	idx = map[string]ReportItem{}
	for rows.Next() {
		var id string
		var it ReportItem
		if err := rows.Scan(&id, &it.Name, &it.CategoryID, &it.Category); err != nil {
			return nil, false, fmt.Errorf("scan report item: %w", err)
		}
		if len(idx) >= limit {
			return nil, true, nil
		}
		idx[id] = it
	}
	return idx, false, rows.Err()
}
