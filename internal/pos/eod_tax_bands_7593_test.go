package pos

import (
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

func ptrBool(b bool) *bool { return &b }

// ut-docs#7593: a zero-tax, zero-total, fully discounted sale must not
// contribute a (negative) band, stored mode or not.
func TestEODTaxBands_FullyDiscountedInclusiveIsZero(t *testing.T) {
	for _, disc := range []int64{1200, 5000} {
		for _, stored := range []*bool{nil, ptrBool(true)} {
			zero := data.EODTaxBandSale{
				ID: "z", SaleType: "sale", Subtotal: 1200, DiscountTotal: disc,
				TaxInclusive: stored,
				Lines:        []data.EODTaxBandLine{{RateBP: 2000, TaxAmount: 200, LineTotal: 1200}},
			}
			normal := data.EODTaxBandSale{
				ID: "n", SaleType: "sale", Subtotal: 1200, Total: 1200, TaxTotal: 200,
				TaxInclusive: ptrBool(true),
				Lines:        []data.EODTaxBandLine{{RateBP: 2000, TaxAmount: 200, LineTotal: 1200}},
			}
			bands := EODTaxBandsFromSales([]data.EODTaxBandSale{zero, normal})
			if len(bands) != 1 || bands[0].RateBP != 2000 || bands[0].Net != 1000 || bands[0].Tax != 200 || bands[0].Gross != 1200 {
				t.Errorf("disc=%d stored=%v: want only the normal sale's band 1000/200/1200, got %+v", disc, stored, bands)
			}
			if only := EODTaxBandsFromSales([]data.EODTaxBandSale{zero}); len(only) != 0 {
				t.Errorf("disc=%d stored=%v: fully discounted sale alone must have no band, got %+v", disc, stored, only)
			}
		}
	}
}
