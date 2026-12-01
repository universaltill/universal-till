package pos

import (
	"context"
	"database/sql"
	"testing"

	"github.com/universaltill/universal-till/internal/money"
)

// ut-docs#7593: CompleteSale records the pricing mode the sale was rung in.
func TestCompleteSale_PersistsTaxInclusive(t *testing.T) {
	for _, tc := range []struct {
		name      string
		inclusive bool
		want      int
	}{{"inclusive", true, 1}, {"exclusive", false, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupSaleDB(t)
			_, _ = db.Exec(`INSERT INTO stock_locations(id,name) VALUES('loc1','Main')`)
			_, _ = db.Exec(`INSERT INTO items(id, sku, name, base_price, is_active) VALUES('itm1','SKU1','Apple', 120, 1)`)
			_, _ = db.Exec(`INSERT INTO payment_methods(id,name,type,is_active) VALUES('cash','Cash','cash',1)`)
			_, _ = db.Exec(`INSERT INTO inventory(id, item_id, variant_id, location_id, quantity, updated_at) VALUES('inv1','itm1',NULL,'loc1',5,datetime('now'))`)
			total := int64(120)
			if !tc.inclusive {
				total = 144
			}
			id, err := CompleteSale(context.Background(), db, SaleInput{
				SaleType: "sale", Currency: "GBP", TaxInclusive: tc.inclusive,
				Lines:    []SaleLineInput{{ItemID: "itm1", SKU: "SKU1", Name: "Apple", Qty: 1, UnitPrice: 120, TaxRateBasisPoints: 2000, LocationID: "loc1"}},
				Payments: []PaymentInput{{MethodID: "cash", Amount: money.FromMinor(total)}},
			})
			if err != nil {
				t.Fatalf("complete sale: %v", err)
			}
			var got sql.NullInt64
			if err := db.QueryRow(`SELECT tax_inclusive FROM sales WHERE id = ?`, id).Scan(&got); err != nil {
				t.Fatalf("read tax_inclusive: %v", err)
			}
			if !got.Valid || got.Int64 != int64(tc.want) {
				t.Fatalf("tax_inclusive = %+v, want %d", got, tc.want)
			}
		})
	}
}
