package pages

import (
	"context"
	"strings"
	"testing"
)

// ut-docs#7941: receiptVATLine is the designer's "VAT Number: X" line — empty
// when the box is off or the shop has no VAT number.
func TestReceiptVATLine(t *testing.T) {
	cases := []struct {
		name string
		rd   receiptDesign
		want string
	}{
		{"on with a number", receiptDesign{ShowVAT: true, VATNumber: " GB123456789 "}, "VAT Number: GB123456789"},
		{"box off", receiptDesign{ShowVAT: false, VATNumber: "GB123456789"}, ""},
		{"no number", receiptDesign{ShowVAT: true, VATNumber: "  "}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := receiptVATLine(c.rd, "en"); got != c.want {
				t.Fatalf("receiptVATLine = %q, want %q", got, c.want)
			}
		})
	}
}

// countVAT counts the printed lines (Meta, header lines and Footer) naming the
// VAT number.
func countVAT(header, meta, footer []string, vat string) int {
	n := 0
	for _, group := range [][]string{header, meta, footer} {
		for _, l := range group {
			if strings.Contains(l, vat) {
				n++
			}
		}
	}
	return n
}

// ut-docs#7941 review: a VAT-registered shop already prints "VAT No: X" in the
// paper receipt's header (ut-docs#3337); the designer's new footer line (on by
// default) must not print the same number a second time.
func TestBuildReceiptDoc_VATNumberPrintsOnce(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	ctx := context.Background()
	setSeller(t, dp)
	seedMixedRateSale(t, dp, "sale-mix", "R-MIX", "2026-09-30T10:00:00Z")

	doc, err := buildReceiptDoc(ctx, dp, "R-MIX")
	if err != nil {
		t.Fatal(err)
	}
	if got := countVAT(nil, doc.Meta, doc.Footer, "GB123456789"); got != 1 {
		t.Fatalf("VAT number printed %d times, want 1 (meta %q, footer %q)", got, doc.Meta, doc.Footer)
	}
	if !strings.Contains(strings.Join(doc.Meta, "\n"), "VAT No: GB123456789") {
		t.Fatalf("the header keeps its VAT No line (ut-docs#3337), got meta %q", doc.Meta)
	}
}

// The shop typed its VAT number into a header line itself: the header line is
// the one copy, so neither the Meta line nor the footer line repeats it.
func TestBuildReceiptDoc_VATNumberInOwnHeaderPrintsOnce(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	ctx := context.Background()
	setSeller(t, dp)
	if err := dp.Settings.Set(ctx, keyReceiptHeader1, "VAT GB123456789"); err != nil {
		t.Fatal(err)
	}
	seedMixedRateSale(t, dp, "sale-mix", "R-MIX", "2026-09-30T10:00:00Z")

	doc, err := buildReceiptDoc(ctx, dp, "R-MIX")
	if err != nil {
		t.Fatal(err)
	}
	if got := countVAT(doc.Header, doc.Meta, doc.Footer, "GB123456789"); got != 1 {
		t.Fatalf("VAT number printed %d times, want 1 (header %q, meta %q, footer %q)", got, doc.Header, doc.Meta, doc.Footer)
	}
}
