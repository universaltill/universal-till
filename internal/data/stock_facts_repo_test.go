package data

import (
	"context"
	"testing"

	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// ut-docs#7947 T3: the till's own stock facts for the report library: on hand
// per item and location, valued at the selling price, variants under their
// parent item, untracked items left out.
func TestStockFacts(t *testing.T) {
	d, err := db.Open(testsupport.MigratedDBFile(t, "stockfacts.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	for _, q := range []string{
		`INSERT INTO categories (id, name) VALUES ('c-1', 'Drinks')`,
		`INSERT INTO items (id, sku, name, base_price, category_id) VALUES ('it-a', 'A', 'Apple juice', 250, 'c-1'), ('it-b', 'B', 'Bag', 50, NULL), ('it-s', 'S', 'Shirt', 1000, NULL), ('it-neg', 'N', 'Oversold', 100, NULL)`,
		`INSERT INTO items (id, sku, name, base_price, stock_untracked) VALUES ('it-u', 'U', 'Haircut', 1500, 1)`,
		`INSERT INTO item_variants (id, item_id, sku, name, price) VALUES ('v-s', 'it-s', 'S-S', 'Small', 1000), ('v-l', 'it-s', 'S-L', 'Large', 1200)`,
		`INSERT INTO stock_locations (id, name) VALUES ('loc-1', 'Shop'), ('loc-2', 'Store room')`,
		`INSERT INTO inventory (id, item_id, variant_id, location_id, quantity) VALUES
 ('i1', 'it-a', NULL, 'loc-1', 2.5), ('i2', 'it-a', NULL, 'loc-2', 10), ('i3', 'it-b', NULL, 'loc-1', 0),
 ('i4', NULL, 'v-s', 'loc-1', 2), ('i5', NULL, 'v-l', 'loc-1', 1), ('i6', 'it-u', NULL, 'loc-1', 7), ('i7', 'it-neg', NULL, 'loc-1', -3)`,
	} {
		if _, err := d.DB.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	repo := NewPOSRepo(d.DB)
	got, more, err := repo.StockFacts(context.Background(), 100)
	if err != nil || more {
		t.Fatalf("err %v more %v", err, more)
	}
	type want struct {
		item, name, cat, catName, loc string
		milli, value                  int64
	}
	wants := []want{
		{"it-a", "Apple juice", "c-1", "Drinks", "loc-1", 2500, 625},
		{"it-a", "Apple juice", "c-1", "Drinks", "loc-2", 10000, 2500},
		{"it-b", "Bag", "", "", "loc-1", 0, 0},
		{"it-neg", "Oversold", "", "", "loc-1", -3000, 0}, // an oversold item is worth nothing, never a negative value
		{"it-s", "Shirt", "", "", "loc-1", 3000, 3200},    // 2 x 10.00 + 1 x 12.00, each variant at its own price
	}
	if len(got) != len(wants) {
		t.Fatalf("%d facts, want %d: %+v", len(got), len(wants), got)
	}
	for i, w := range wants {
		g := got[i]
		if g.ItemID != w.item || g.ItemName != w.name || g.CategoryID != w.cat || g.CategoryName != w.catName ||
			g.LocationID != w.loc || g.OnHandMilli != w.milli || g.RetailValue.Minor() != w.value {
			t.Errorf("fact %d = %+v, want %+v", i, g, w)
		}
	}
	// Past the limit the caller is told, so it refuses instead of showing part.
	if _, more, err := repo.StockFacts(context.Background(), 2); err != nil || !more {
		t.Fatalf("limit 2: more %v err %v", more, err)
	}

	idx, more, err := repo.ReportItemIndex(context.Background(), 100)
	if err != nil || more {
		t.Fatalf("index: err %v more %v", err, more)
	}
	if it := idx["it-a"]; it.Name != "Apple juice" || it.CategoryID != "c-1" || it.Category != "Drinks" {
		t.Errorf("index it-a = %+v", it)
	}
	if it, ok := idx["it-b"]; !ok || it.CategoryID != "" {
		t.Errorf("index it-b = %+v %v", it, ok)
	}
	if _, more, _ := repo.ReportItemIndex(context.Background(), 1); !more {
		t.Error("index past the limit must say so")
	}
}
