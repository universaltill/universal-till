package pages

import (
	"fmt"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pos"
)

// Booking tester round 2 (2026-12-17): a payment plugin's method printed
// its raw id on the receipt ("stripe"). The payment line now shows the
// method's own name (its payment_methods label, through T, like the tender
// buttons); a built-in method and an unknown id render as before.
func TestRenderReceipt_PluginMethodShowsItsName(t *testing.T) {
	chdirRoot(t)
	funcs := map[string]any{
		"money":         func(v int64) string { return fmt.Sprintf("$%.2f", float64(v)/100) },
		"qty":           func(v any) string { return fmt.Sprintf("%v", v) },
		"barcodesvg":    httpx.BarcodeSVG,
		"tenderLabel":   func(s string) string { return "tl:" + s },
		"barcode128svg": httpx.Code128SVG,
		"bpPercent":     func(bp int64) string { return fmt.Sprintf("%.2f%%", float64(bp)/100.0) },
		"T": func(key string) string {
			if key == "acme.pay.label" {
				return "Card (Acme)"
			}
			return key
		},
	}
	lines := []pos.SaleLineInput{{Name: "Apple", Qty: 1, UnitPrice: 300, TaxRateBasisPoints: 0}}
	payments := []pos.PaymentInput{{MethodID: "acme", Amount: 100}, {MethodID: "cash", Amount: 100}, {MethodID: "other", Amount: 100}}
	html, err := renderReceipt(funcs, "123", lines, payments, 300, 0, 300, false, 0, "", 0, nil, false, false, false, false, nil, nil, "My Store",
		receiptDesign{}, "", nil, "", nil, nil, "", "en", 0, withMethodNames(map[string]string{"acme": "acme.pay.label", "cash": "tender.cash"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<strong>Card (Acme)</strong>", "<strong>tl:cash</strong>", "<strong>tl:other</strong>"} {
		if !strings.Contains(html, want) {
			t.Errorf("receipt lacks %s", want)
		}
	}
	if strings.Contains(html, "<strong>tl:acme</strong>") {
		t.Error("the plugin method still prints its raw id")
	}
}
