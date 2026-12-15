package pos

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/money"
)

// ut-docs#7846: a return carrying a RefundAttemptID records it in the return
// sale's own transaction; a second return with the same (original, attempt)
// rolls back whole.

func returnInput(orig, attempt string) SaleInput {
	return SaleInput{
		SaleType: "return", RegisterID: "reg1", CashierID: "user1", Currency: "GBP",
		OriginalSaleID: orig, RefundAttemptID: attempt,
		Lines:    []SaleLineInput{{ItemID: "itm1", Name: "Apple", Qty: 1, UnitPrice: money.FromMinor(500), TaxRateBasisPoints: 2000, LocationID: "loc1"}},
		Payments: []PaymentInput{{MethodID: "cash", Amount: money.FromMinor(600), Currency: "GBP"}},
	}
}

func refundAttemptSetup(t *testing.T) (context.Context, *sql.DB, string, func(q string) int) {
	t.Helper()
	ctx := context.Background()
	db := setupSaleDB(t)
	t.Cleanup(func() { db.Close() })
	_, _ = db.Exec(`INSERT INTO stock_locations(id,name) VALUES('loc1','Main')`)
	_, _ = db.Exec(`INSERT INTO items(id, sku, name, base_price, is_active) VALUES('itm1','SKU1','Apple', 500, 1)`)
	_, _ = db.Exec(`INSERT INTO inventory(id, item_id, variant_id, location_id, quantity, updated_at) VALUES('inv1','itm1',NULL,'loc1',5,datetime('now'))`)
	_, _ = db.Exec(`INSERT INTO payment_methods(id,name,type,is_active) VALUES('cash','Cash','cash',1)`)
	orig, err := CompleteSale(ctx, db, SaleInput{
		RegisterID: "reg1", CashierID: "user1", Currency: "GBP",
		Lines:    []SaleLineInput{{ItemID: "itm1", Name: "Apple", Qty: 2, UnitPrice: money.FromMinor(500), TaxRateBasisPoints: 2000, LocationID: "loc1"}},
		Payments: []PaymentInput{{MethodID: "cash", Amount: money.FromMinor(1200), Currency: "GBP"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return ctx, db, orig, func(q string) int {
		var n int
		if err := db.QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
}

func TestCompleteSale_ReturnRecordsRefundAttempt(t *testing.T) {
	ctx, db, orig, _ := refundAttemptSetup(t)
	ret, err := CompleteSale(ctx, db, returnInput(orig, "att-1"))
	if err != nil {
		t.Fatal(err)
	}
	got, ok, err := data.NewPOSRepo(db).RefundAttemptCommitted(ctx, orig, "att-1")
	if err != nil || !ok || got != ret {
		t.Fatalf("lookup = %q %v %v, want %q true", got, ok, err, ret)
	}
	if _, ok, _ := data.NewPOSRepo(db).RefundAttemptCommitted(ctx, orig, "att-2"); ok {
		t.Error("unrelated attempt reported committed")
	}
}

func TestCompleteSale_DuplicateRefundAttempt_RollsBack(t *testing.T) {
	ctx, db, orig, count := refundAttemptSetup(t)
	if _, err := CompleteSale(ctx, db, returnInput(orig, "att-1")); err != nil {
		t.Fatal(err)
	}
	sales, links, moves := count(`SELECT COUNT(*) FROM sales`), count(`SELECT COUNT(*) FROM sale_links`), count(`SELECT COUNT(*) FROM stock_movements`)
	_, err := CompleteSale(ctx, db, returnInput(orig, "att-1"))
	if !errors.Is(err, data.ErrRefundAttemptCommitted) {
		t.Fatalf("err = %v, want ErrRefundAttemptCommitted", err)
	}
	if isReceiptConflictErr(err) {
		t.Error("attempt conflict looks like a receipt-number conflict (would be retried)")
	}
	if s, l, m := count(`SELECT COUNT(*) FROM sales`), count(`SELECT COUNT(*) FROM sale_links`), count(`SELECT COUNT(*) FROM stock_movements`); s != sales || l != links || m != moves {
		t.Errorf("sales/links/moves %d/%d/%d -> %d/%d/%d, want unchanged", sales, links, moves, s, l, m)
	}
}
