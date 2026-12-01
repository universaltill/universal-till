package pages

import (
	"context"
	"testing"
)

func zeroTotalInclusiveJournal(id string, mode *bool) journalSale {
	j := seedJournalSale(id, "T2-"+id, "sale", "", "itm1", 1, 1200)
	j.Sale.Lines[0].TaxRateBP = 2000
	j.Sale.DiscountTotal = 1200
	j.Sale.TaxTotal = 0
	j.Sale.Total = 0
	j.Sale.Payments = nil
	j.Sale.TaxInclusive = mode
	return j
}

func assertZeroTotalApplied(t *testing.T, id string, mode *bool) {
	t.Helper()
	_, dp := newSyncSalesTestDeps(t)
	ctx := context.Background()
	applied, _, err := applyJournal(ctx, dp, "till-1", zeroTotalInclusiveJournal(id, mode))
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !applied {
		t.Fatal("zero-total inclusive journal must apply")
	}
	var tax, total int64
	var inc *int64
	if err := dp.Db.QueryRowContext(ctx, `SELECT tax_total, total, tax_inclusive FROM sales WHERE id = ?`, id).Scan(&tax, &total, &inc); err != nil {
		t.Fatal(err)
	}
	if tax != 0 || total != 0 {
		t.Fatalf("tax/total = %d/%d, want 0/0", tax, total)
	}
	if inc == nil || *inc != 1 {
		t.Fatalf("tax_inclusive = %v, want 1", inc)
	}
}

func TestJournalReplay_ZeroTotalInclusiveSaleApplies(t *testing.T) {
	yes := true
	assertZeroTotalApplied(t, "zt-1", &yes)
}

func TestJournalReplay_LegacyZeroTotalWithoutFieldApplies(t *testing.T) {
	assertZeroTotalApplied(t, "zt-2", nil)
}
