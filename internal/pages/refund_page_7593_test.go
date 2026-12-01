package pages

import (
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

func TestSaleIsTaxInclusive_PrefersStoredColumn(t *testing.T) {
	yes, no := true, false
	if saleIsTaxInclusive(data.SaleDetail{Subtotal: 1200, DiscountTotal: 1200, TaxInclusive: &no}) {
		t.Fatal("stored exclusive must win over a header that looks inclusive")
	}
	if !saleIsTaxInclusive(data.SaleDetail{TaxInclusive: &yes}) {
		t.Fatal("stored inclusive must win over an all-zero header")
	}
	if !saleIsTaxInclusive(data.SaleDetail{Subtotal: 1200, DiscountTotal: 1200}) {
		t.Fatal("NULL column must fall back to the legacy inference")
	}
}
