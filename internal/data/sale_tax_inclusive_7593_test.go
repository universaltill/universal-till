package data

import (
	"context"
	"testing"
	"time"
)

// ut-docs#7593: the pricing mode written by InsertSale comes back on every
// sale reader (nil for a row recorded before the column).
func TestSaleReaders_CarryTaxInclusive(t *testing.T) {
	d := openBatch8DB(t, "tax_inclusive_7593")
	repo := NewPOSRepo(d.DB)
	ctx := context.Background()
	yes, no := true, false
	now := time.Now().UTC()
	created := now.Format(time.RFC3339)
	day := now.Format("2006-01-02")
	rows := []struct {
		id, receipt string
		mode        *bool
	}{{"s-inc", "R-INC", &yes}, {"s-exc", "R-EXC", &no}, {"s-nil", "R-NIL", nil}}
	for _, r := range rows {
		if err := repo.InsertSale(ctx, nil, InsertSaleParams{
			SaleID: r.id, ReceiptNo: r.receipt, SaleType: "sale", Currency: "GBP",
			Subtotal: 1200, Total: 1200, TaxTotal: 200, CreatedAt: created, TenderType: "cash",
			SyncStatus: "queued", TaxInclusive: r.mode,
		}); err != nil {
			t.Fatalf("InsertSale %s: %v", r.id, err)
		}
	}
	check := func(name string, got map[string]*bool) {
		t.Helper()
		for _, r := range rows {
			g, ok := got[r.id]
			if !ok {
				t.Errorf("%s: sale %s missing", name, r.id)
				continue
			}
			if (g == nil) != (r.mode == nil) || (g != nil && *g != *r.mode) {
				t.Errorf("%s: sale %s tax_inclusive = %v, want %v", name, r.id, g, r.mode)
			}
		}
	}
	collect := func(s []EODTaxBandSale, err error) map[string]*bool {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]*bool{}
		for _, x := range s {
			m[x.ID] = x.TaxInclusive
		}
		return m
	}
	from, to := now.Add(-time.Hour), now.Add(time.Hour)
	check("SalesForTaxBands", collect(repo.SalesForTaxBands(ctx, day, day)))
	check("SalesForTaxBandsInstant", collect(repo.SalesForTaxBandsInstant(ctx, from, to)))
	check("SalesForTaxWindow", collect(repo.SalesForTaxWindow(ctx, from, to)))

	det := map[string]*bool{}
	for _, r := range rows {
		sd, ok, err := repo.GetSaleDetail(ctx, r.receipt)
		if err != nil || !ok {
			t.Fatalf("GetSaleDetail %s: ok=%v err=%v", r.receipt, ok, err)
		}
		det[r.id] = sd.TaxInclusive
	}
	check("GetSaleDetail", det)
}
