package pages

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/print"
)

// ut-docs#8894: a shop whose standard rate is 0 % prints no "Subtotal" and
// no "Tax 0.00" row for a sale that carries no tax.

func TestReceiptTaxRowsShown(t *testing.T) {
	for _, tc := range []struct {
		name    string
		showTax bool
		rateBP  int
		tax     int64
		want    bool
	}{
		{"0% shop, untaxed sale", true, 0, 0, false},
		{"0% shop, taxed sale", true, 0, 60, true},
		{"0% shop, taxed refund (negative tax)", true, 0, -60, true},
		{"20% shop, taxed sale", true, 2000, 60, true},
		{"20% shop, zero-rated goods only", true, 2000, 0, true},
		{"switch off, taxed sale", false, 2000, 60, false},
		{"switch off, 0% shop, taxed sale", false, 0, 60, false},
		{"switch off, 0% shop, untaxed sale", false, 0, 0, false},
	} {
		if got := receiptTaxRowsShown(tc.showTax, tc.rateBP, tc.tax); got != tc.want {
			t.Errorf("%s: receiptTaxRowsShown(%v, %d, %d) = %v, want %v", tc.name, tc.showTax, tc.rateBP, tc.tax, got, tc.want)
		}
	}
}

// newZeroRateReceiptDeps is a 0 % shop in QAR.
func newZeroRateReceiptDeps(t *testing.T) *common.Deps {
	t.Helper()
	_, dp := newPrintAPITestDeps(t)
	pinCurrency(t, "QAR")
	dp.UpdateState(func(s *common.RuntimeState) { s.TaxRateBP = 0; s.Currency = "QAR" })
	return dp
}

func receiptDocFor(t *testing.T, dp *common.Deps, receiptNo string) print.Doc {
	t.Helper()
	doc, err := buildReceiptDoc(context.Background(), dp, receiptNo)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func assertTaxRows(t *testing.T, doc print.Doc, want bool) {
	t.Helper()
	m := totalsByLabel(doc)
	for _, label := range []string{"Subtotal", "Tax"} {
		if _, ok := m[label]; ok != want {
			t.Errorf("%q row present = %v, want %v; totals = %+v", label, ok, want, doc.Totals)
		}
	}
	if _, ok := m["TOTAL"]; !ok {
		t.Errorf("no TOTAL row: %+v", doc.Totals)
	}
}

func TestBuildReceiptDoc_ZeroRateShopOmitsTaxRows(t *testing.T) {
	dp := newZeroRateReceiptDeps(t)
	seedReceiptSale(t, dp, "z1", "R-Z1", "sale", "", 1200, 0, 0)
	doc := receiptDocFor(t, dp, "R-Z1")
	assertTaxRows(t, doc, false)
	if len(doc.Payments) == 0 {
		t.Error("payment rows missing")
	}
	for _, row := range print.RenderPaper(doc) {
		if strings.Contains(row.Text, "VAT") {
			t.Errorf("a line says VAT: %q", row.Text)
		}
	}
}

func TestBuildReceiptDoc_ZeroRateShopTaxedSaleKeepsTaxRows(t *testing.T) {
	dp := newZeroRateReceiptDeps(t)
	seedMixedRateSale(t, dp, "z2", "R-Z2", "2026-09-30T10:00:00Z")
	assertTaxRows(t, receiptDocFor(t, dp, "R-Z2"), true)
}

func TestBuildReceiptDoc_ZeroRateShopRefund(t *testing.T) {
	dp := newZeroRateReceiptDeps(t)
	seedReceiptSale(t, dp, "z3", "R-Z3", "sale", "", 1200, 0, 0)
	seedReceiptSale(t, dp, "z3r", "R-Z3R", "return", "z3", 1200, 0, 0)
	assertTaxRows(t, receiptDocFor(t, dp, "R-Z3R"), false)

	seedMixedRateSale(t, dp, "z4r", "R-Z4R", "2026-09-30T10:00:00Z")
	if _, err := dp.Db.Exec(`UPDATE sales SET sale_type = 'return', tax_total = -600 WHERE id = 'z4r'`); err != nil {
		t.Fatal(err)
	}
	assertTaxRows(t, receiptDocFor(t, dp, "R-Z4R"), true)
}

// The GB regression pin: zero-rated goods in a shop with a standard rate
// keep the rows.
func TestBuildReceiptDoc_StandardRateShopZeroTaxSaleKeepsTaxRows(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	dp.UpdateState(func(s *common.RuntimeState) { s.TaxRateBP = 2000 })
	seedReceiptSale(t, dp, "z5", "R-Z5", "sale", "", 1200, 0, 0)
	doc := receiptDocFor(t, dp, "R-Z5")
	assertTaxRows(t, doc, true)
	if got := totalsByLabel(doc)["Tax"]; !strings.Contains(got, "0.00") {
		t.Errorf("Tax = %q, want a 0.00 amount", got)
	}
}

func TestBuildReceiptDoc_ZeroRateShopShowTaxOffStillHides(t *testing.T) {
	dp := newZeroRateReceiptDeps(t)
	if err := dp.Settings.Set(context.Background(), keyReceiptShowTax, "false"); err != nil {
		t.Fatal(err)
	}
	seedMixedRateSale(t, dp, "z6", "R-Z6", "2026-09-30T10:00:00Z")
	assertTaxRows(t, receiptDocFor(t, dp, "R-Z6"), false)
}

func TestBuildReceiptDoc_ZeroRateShopVoucherRowFollowsTaxRows(t *testing.T) {
	dp := newZeroRateReceiptDeps(t)
	seedVoucherTotalsSale(t, dp, "z7", "R-Z7", 1200, 2500)
	doc := receiptDocFor(t, dp, "R-Z7")
	assertTaxRows(t, doc, false)
	if _, ok := totalsByLabel(doc)["Vouchers issued"]; ok {
		t.Errorf("Vouchers issued row must follow the tax rows: %+v", doc.Totals)
	}
}

// A shop with a standard rate and a taxed sale: unchanged, both rows print.
func TestBuildReceiptDoc_StandardRateShopTaxedSaleKeepsTaxRows(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	dp.UpdateState(func(s *common.RuntimeState) { s.TaxRateBP = 2000 })
	seedMixedRateSale(t, dp, "z9", "R-Z9", "2026-09-30T10:00:00Z")
	doc := receiptDocFor(t, dp, "R-Z9")
	assertTaxRows(t, doc, true)
	if got := totalsByLabel(doc)["Tax"]; !strings.Contains(got, "6.00") {
		t.Errorf("Tax = %q, want the sale's 6.00", got)
	}
}

// A sale discount on a 0 % shop: the tax rows go, the Discount row stays, so
// the lines minus the discount still add up to the total.
func TestBuildReceiptDoc_ZeroRateShopDiscountRowStays(t *testing.T) {
	dp := newZeroRateReceiptDeps(t)
	seedReceiptSale(t, dp, "z10", "R-Z10", "sale", "", 1200, 0, 0)
	if _, err := dp.Db.Exec(`UPDATE sales SET discount_total = 200, total = 1000 WHERE id = 'z10'`); err != nil {
		t.Fatal(err)
	}
	doc := receiptDocFor(t, dp, "R-Z10")
	assertTaxRows(t, doc, false)
	m := totalsByLabel(doc)
	if got, ok := m["Discount"]; !ok || !strings.Contains(got, "2.00") {
		t.Errorf("Discount row = %q (present %v), want -2.00; totals = %+v", got, ok, doc.Totals)
	}
	if got := m["TOTAL"]; !strings.Contains(got, "10.00") {
		t.Errorf("TOTAL = %q, want 10.00", got)
	}
}

// A shop at 0 % that entered a VAT number: the lump rows go, but the
// per-rate "Total incl. VAT" row is gated on the VAT number only and stays.
func TestBuildReceiptDoc_ZeroRateShopWithVATNumberKeepsPerRateRow(t *testing.T) {
	dp := newZeroRateReceiptDeps(t)
	if err := dp.Settings.Set(context.Background(), keyInvoiceSellerVATNo, "GB123456789"); err != nil {
		t.Fatal(err)
	}
	seedReceiptSale(t, dp, "z11", "R-Z11", "sale", "", 1200, 0, 0)
	doc := receiptDocFor(t, dp, "R-Z11")
	assertTaxRows(t, doc, false)
	var perRate bool
	for _, kv := range doc.Totals {
		if strings.HasPrefix(kv.Label, "Total incl. VAT") {
			perRate = true
		}
	}
	if !perRate {
		t.Errorf("the per-rate VAT row must still print for a shop with a VAT number: %+v", doc.Totals)
	}
}

// The older on-screen card (used when the paper cannot be built).
func TestRenderReceipt_WithTaxRowsOption(t *testing.T) {
	chdirRoot(t)
	payments := []pos.PaymentInput{{MethodID: "cash", Amount: 4000}}
	for _, show := range []bool{false, true} {
		html, err := renderReceipt(voucherTotalsFuncs(), "123", nil, payments, 4000, 0, 4000, false, 0, "", 0, nil, false, false, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true}, "", nil, "", nil, nil, "", "en", 0, withTaxRows(show))
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"basket.subtotal", "basket.tax"} {
			// The exact key, not a longer one that starts with it.
			found := regexp.MustCompile(regexp.QuoteMeta(key) + `\b[^._]`).MatchString(html)
			if found != show {
				t.Errorf("withTaxRows(%v): %s present = %v", show, key, found)
			}
		}
	}
}

func TestReceiptPaperForSale_ZeroRateShop(t *testing.T) {
	dp := newZeroRateReceiptDeps(t)
	seedReceiptSale(t, dp, "z8", "R-Z8", "sale", "", 1200, 0, 0)
	taxLabel := regexp.MustCompile(`\bTax\b`)
	check := func(want bool) {
		t.Helper()
		html, _, ok := receiptPaperForSale(context.Background(), dp, "R-Z8", "")
		if !ok {
			t.Fatal("paper not built")
		}
		if got := strings.Contains(string(html), "Subtotal"); got != want {
			t.Errorf("screen paper has Subtotal = %v, want %v", got, want)
		}
		if got := taxLabel.MatchString(string(html)); got != want {
			t.Errorf("screen paper has Tax = %v, want %v", got, want)
		}
	}
	check(false)
	// Positive control: the same sale on a shop with a rate shows both.
	dp.UpdateState(func(s *common.RuntimeState) { s.TaxRateBP = 2000 })
	check(true)
}
