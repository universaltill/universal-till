package pages

import (
	"context"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// In a market whose sales are signed (Germany), the receipt names the seller,
// its address and the amount at each VAT rate also when the shop has entered
// no VAT number and has the tax rows switched off (KassenSichV section 6
// numbers 1 and 5, UStDV section 33 numbers 1 and 4; read 2026-12-27).
func TestBuildReceiptDoc_SigningMarketAlwaysShowsSellerAndRates(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	ctx := context.Background()
	dp.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	if !fiscal.SupportsSigningProviderChoice(dp.CurrentState().Country) {
		t.Fatal("not a signing market")
	}
	for k, v := range map[string]string{keyReceiptShowTax: "false", keyInvoiceSellerName: "Example Trading GmbH", keyInvoiceSellerAddress: "Example Street 1, 10115 Berlin"} {
		if err := dp.Settings.Set(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	seedMixedRateSale(t, dp, "sale-mix", "R-MIX", "2026-09-30T10:00:00Z")
	labels := func() (meta, totals string) {
		doc, err := buildReceiptDoc(ctx, dp, "R-MIX")
		if err != nil {
			t.Fatal(err)
		}
		var l []string
		for _, kv := range doc.Totals {
			l = append(l, kv.Label+"="+kv.Amount)
		}
		return strings.Join(doc.Meta, "|"), strings.Join(l, "|")
	}
	meta, totals := labels()
	for _, want := range []string{"Example Trading GmbH", "Example Street 1, 10115 Berlin"} {
		if strings.Count(meta, want) != 1 {
			t.Errorf("%q is not on the receipt once: %q", want, meta)
		}
	}
	if strings.Contains(meta, "VAT No") {
		t.Errorf("a VAT number line without a number: %q", meta)
	}
	for _, want := range []string{"Total incl. VAT 0.00%=£3.00", "Total incl. VAT 20.00%=£36.00"} {
		if !strings.Contains(totals, want) {
			t.Errorf("no %q in %q", want, totals)
		}
	}
	// Already in the header: not twice.
	if err := dp.Settings.Set(ctx, keyReceiptHeader1, "Example Trading GmbH"); err != nil {
		t.Fatal(err)
	}
	if meta, _ = labels(); strings.Contains(meta, "Example Trading GmbH") {
		t.Errorf("the name is printed twice: %q", meta)
	}
}

// The refund receipt, a copy (each print builds the document again), the copy
// in the customer's language and the receipt of a practice sale carry the same
// details: there is one builder.
func TestBuildReceiptDoc_SigningMarketEveryKindOfReceipt(t *testing.T) {
	for name, set := range map[string]string{
		"refund":   `UPDATE sales SET sale_type = 'return' WHERE id = 'sale-mix'`,
		"practice": `UPDATE sales SET test_mode = 1 WHERE id = 'sale-mix'`,
		"copy":     ``,
	} {
		t.Run(name, func(t *testing.T) {
			_, dp := newPrintAPITestDeps(t)
			ctx := context.Background()
			dp.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
			setSeller(t, dp)
			if err := dp.Settings.Set(ctx, keyInvoiceSellerVATNo, ""); err != nil {
				t.Fatal(err)
			}
			seedMixedRateSale(t, dp, "sale-mix", "R-MIX", "2026-09-30T10:00:00Z")
			if set != "" {
				if _, err := dp.Db.ExecContext(ctx, set); err != nil {
					t.Fatal(err)
				}
			}
			for _, locale := range []string{"en", "de"} {
				doc, err := buildReceiptDocIn(ctx, dp, "R-MIX", locale)
				if err != nil {
					t.Fatal(err)
				}
				meta := strings.Join(doc.Meta, "|")
				bands := 0
				for _, kv := range doc.Totals {
					if strings.Contains(kv.Label, "%") {
						bands++
					}
				}
				if !strings.Contains(meta, "Task Runner Ltd") || !strings.Contains(meta, "1 High Street") || bands != 2 {
					t.Errorf("%s: %q, %d rates in %+v", locale, meta, bands, doc.Totals)
				}
			}
		})
	}
}
