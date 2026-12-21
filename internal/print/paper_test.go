package print

import (
	"strings"
	"testing"
)

// renderTextLegacy is RenderText as it was before RenderPaper (owner
// 2026-12-16): the oracle that the row layout changed no printed byte.
func renderTextLegacy(d Doc) string {
	d = paperDoc(d) // ut-docs#5847: plain text never goes through encodeText
	var b strings.Builder
	center := func(s string) {
		s = clip(s, Width)
		pad := (Width - displayWidth(s)) / 2
		if pad < 0 {
			pad = 0
		}
		b.WriteString(strings.Repeat(" ", pad) + s + "\n")
	}
	if strings.TrimSpace(d.StoreName) != "" { // unnamed shop: no row (ut-docs#5773)
		center(d.StoreName)
	}
	for _, h := range d.Header {
		center(h)
	}
	for _, r := range testLineRows(d.TestLine) {
		center(r)
	}
	if no := strings.TrimSpace(d.OrderNo); no != "" {
		if l := strings.TrimSpace(d.OrderLabel); l != "" {
			center(l)
		}
		center(no)
	}
	b.WriteString(strings.Repeat("-", Width) + "\n")
	for _, m := range d.Meta {
		for _, row := range wrapRunes(m, Width) {
			b.WriteString(row + "\n")
		}
	}
	b.WriteString(strings.Repeat("-", Width) + "\n")
	for _, l := range d.Lines {
		for _, row := range layoutLine(l) {
			b.WriteString(row + "\n")
		}
	}
	b.WriteString(strings.Repeat("-", Width) + "\n")
	for _, t := range d.Totals {
		b.WriteString(kvRow(t.Label, t.Amount) + "\n")
	}
	if len(d.Payments) > 0 {
		b.WriteString("\n")
		for _, p := range d.Payments {
			b.WriteString(kvRow(p.Label, p.Amount) + "\n")
		}
	}
	if len(d.Vouchers) > 0 {
		b.WriteString("\n" + strings.Repeat("-", Width) + "\n")
		if d.VoucherHeading != "" {
			b.WriteString(clip(d.VoucherHeading, Width) + "\n")
		}
		for _, v := range d.Vouchers {
			writeVoucherText(&b, center, v)
		}
		b.WriteString(strings.Repeat("-", Width) + "\n")
	}
	if d.Barcode != "" {
		b.WriteString("\n")
		center("║█║▌║█║▌║▌█║█║▌║")
		center(d.Barcode)
	}
	// TSEQR is deliberately NOT represented here (ut-docs#1245 review, B2):
	// RenderText backs two different callers — the receipt-designer preview
	// AND system.go's real plain-text CUPS/office-printer path (PrintDoc's
	// "system" mode literally pipes this string to `lp`; it cannot render a
	// raster at all, ESC/POS or otherwise). A fixed "[TSE QR]" placeholder
	// here isn't a preview stand-in on that path — it's exactly what would
	// print on a real customer's TSE-signed receipt, in place of the actual
	// evidence. This mirrors Logo, the other raster-only Doc field: Logo has
	// no RenderText representation either, precisely because there's no
	// honest way to show a raster as plain text. The TSE evidence itself
	// isn't lost on this printer type — doc.Meta's text lines (serial,
	// transaction no., counter, algorithm, signature) print exactly as they
	// did before this ticket; only the *scannable* form is thermal/raster-
	// only. This project's own placeholder policy already forbids this
	// (print_api.go: "fields the signer didn't return are skipped — never
	// placeholders").
	//
	// The order-tracking QR (ut-docs#908) is different: what it encodes is a
	// plain link, so this rendering prints the link itself under the caption
	// — honest on a plain-text printer (the customer can type it) and in the
	// designer preview alike. Keyed off TrackingURL, not the raster.
	if d.TrackingURL != "" {
		b.WriteString("\n")
		if d.TrackingCaption != "" {
			center(d.TrackingCaption)
		}
		for _, row := range wrapRunes(d.TrackingURL, Width) {
			center(row)
		}
	}
	if len(d.Footer) > 0 {
		b.WriteString("\n")
		for _, f := range d.Footer {
			center(f)
		}
	}
	if rows := testLineRows(d.TestLine); rows != nil {
		b.WriteString("\n")
		for _, r := range rows {
			center(r)
		}
	}
	return b.String()
}

func paperFixtures() map[string]Doc {
	full := Doc{
		StoreName: "Task Runner Barbers", Header: []string{"1 High Street", "Town"},
		TestLine: "TEST SHOP - NOT A REAL SALE", OrderNo: "42", OrderLabel: "Order",
		Meta:           []string{"Receipt 000000001", "16/12/2026 10:00", "Sam Taylor", "12 Example Road"},
		Lines:          []Line{{Name: "Haircut", Qty: "1", Amount: "£19.00"}, {Name: "Beard trim", Qty: "2", Amount: "£4.00", Sub: "Extra shot"}},
		Totals:         []KV{{Label: "Subtotal", Amount: "£15.83"}, {Label: "Tax", Amount: "£3.17"}, {Label: "TOTAL", Amount: "£19.00", Strong: true}},
		Payments:       []KV{{Label: "Cash", Amount: "£20.00"}, {Label: "Change", Amount: "£1.00"}},
		Vouchers:       []VoucherBlock{{Label: "Gift voucher", Amount: "£25.00", Holder: "For: Anna", Code: "GV-1"}, {Label: "Gift voucher", Amount: "£5.00", Code: "GV-2", Void: "VOID"}},
		VoucherHeading: "Vouchers issued", Barcode: "000000001", TSEQR: []byte{1},
		TrackingCaption: "Track your order", TrackingURL: "https://example.invalid/o/abc",
		Footer: []string{"Thank you!", "VAT No GB123"},
	}
	return map[string]Doc{
		"empty":   {},
		"minimal": {StoreName: "Shop", Lines: []Line{{Name: "Tea", Qty: "1", Amount: "£1.00"}}, Totals: []KV{{Label: "TOTAL", Amount: "£1.00", Strong: true}}},
		"full":    full,
		"card":    {StoreName: "Shop", Payments: []KV{{Label: "Card (Stripe)", Amount: "£19.00"}}, Barcode: "000000002"},
	}
}

func TestRenderText_EqualsLegacyLayout(t *testing.T) {
	for name, d := range paperFixtures() {
		if got, want := RenderText(d), renderTextLegacy(d); got != want {
			t.Errorf("%s: RenderText changed:\n got:\n%s\nwant:\n%s", name, got, want)
		}
	}
}

func TestRenderPaper_HTMLOnlyRowsAndStrong(t *testing.T) {
	rows := RenderPaper(paperFixtures()["full"])
	kinds := map[PaperKind]int{}
	strongTexts := []string{}
	for _, r := range rows {
		kinds[r.Kind]++
		if r.Strong {
			strongTexts = append(strongTexts, strings.TrimSpace(r.Text))
		}
		if !r.InText() && r.Text != "" {
			t.Errorf("an HTML-only row carries text %q", r.Text)
		}
	}
	// Receipt-number barcode once, one voucher barcode (the void one has
	// none), the TSE QR and the tracking QR slots once each.
	if kinds[PaperBarcode] != 1 || kinds[PaperVoucherBarcode] != 1 || kinds[PaperTSEQR] != 1 || kinds[PaperTrackingQR] != 1 {
		t.Errorf("row kinds = %v", kinds)
	}
	want := []string{"Task Runner Barbers", "TEST SHOP - NOT A REAL SALE", "42", "TOTAL" + strings.Repeat(" ", 42-5-6) + "£19.00", "TEST SHOP - NOT A REAL SALE"}
	if strings.Join(strongTexts, "|") != strings.Join(want, "|") {
		t.Errorf("strong rows = %q, want %q", strongTexts, want)
	}
}

// Owner 2026-12-16: a long item name wraps at spaces, never cut off; the
// amount keeps its own row.
func TestLayoutLine_LongNameWraps(t *testing.T) {
	rows := layoutLine(Line{Name: "A very long product name that will not fit on one line at all", Qty: "1", Amount: "£1.00"})
	if len(rows) != 3 || !strings.HasSuffix(rows[1], "at all") || strings.TrimSpace(rows[2]) != "£1.00" {
		t.Fatalf("rows = %q", rows)
	}
	for _, r := range rows {
		if displayWidth(r) > Width {
			t.Errorf("row wider than the paper: %q", r)
		}
	}
}

// Owner 2026-12-16: a long meta line (a fiscal notice) breaks at spaces on
// screen and on paper, never mid-word.
func TestRenderPaper_MetaWrapsAtSpaces(t *testing.T) {
	d := Doc{Meta: []string{"TSE not accessible. This receipt was not signed."}}
	txt := RenderText(d)
	if !strings.Contains(txt, "TSE not accessible. This receipt was not\nsigned.\n") {
		t.Fatalf("meta wrap:\n%s", txt)
	}
	if !strings.Contains(string(Render(d)), "TSE not accessible. This receipt was not\nsigned.\n") {
		t.Fatal("ESC/POS meta must wrap the same way")
	}
}
