package pages

import (
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#7593 review: an inclusive 12.00 item at 20% discounted by 50.00 in
// the same sale as a 20.00 multi-purpose voucher issue. The customer pays
// 20.00 (the voucher, a 0% liability in no band); the item carries no VAT.
// TaxBands skips the item (pos.SaleHasNoTaxBands); the method x rate
// cross-tab must skip it too, or it books a -38.00 band (net -31.66, tax
// -6.34) against cash that TaxBands does not have.
func TestEODMethodTaxBands_FullyDiscountedSaleWithPaidVoucherReconciles(t *testing.T) {
	yes := true
	for _, stored := range []*bool{nil, &yes} {
		s := data.EODTaxBandSale{
			ID: "s1", SaleType: "sale", Subtotal: 1200, DiscountTotal: 5000, TaxTotal: 0,
			Total: 2000, VoucherIssueTotal: 2000, TaxInclusive: stored,
			Lines:    []data.EODTaxBandLine{{RateBP: 2000, TaxAmount: 200, LineTotal: 1200}},
			Payments: []data.EODTaxBandPayment{{Method: "cash", Amount: 2000}},
		}
		sales := []data.EODTaxBandSale{s}
		if b := pos.EODTaxBandsFromSales(sales); len(b) != 0 {
			t.Fatalf("stored=%v: TaxBands = %+v, want none", stored, b)
		}
		if c := computeEODMethodTaxBandsFromSales(sales); len(c) != 0 {
			t.Fatalf("stored=%v: cross-tab = %+v, want none (must reconcile to TaxBands)", stored, c)
		}
	}
}
