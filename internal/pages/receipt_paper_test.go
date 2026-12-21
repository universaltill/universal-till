package pages

import (
	"context"
	"html"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/print"
)

// Owner 2026-12-16: "still receipt is not like receipt designer". The
// receipt on screen after a sale is the paper the printer prints and the
// designer previews: print.RenderPaper's rows, from the shop's designer
// settings. These tests pin that the three are the same text.

var (
	paperTag   = regexp.MustCompile(`<[^>]+>`)
	paperStyle = regexp.MustCompile(`(?s)<style>.*?</style>`)
)

// paperScreenText is what a person reads on the screen paper: the HTML's
// text, tags dropped (bars and QR codes have no text).
func paperScreenText(h string) string {
	return html.UnescapeString(paperTag.ReplaceAllString(paperStyle.ReplaceAllString(h, ""), ""))
}

// printedTextWithoutBars is RenderText minus the placeholder bars row the
// screen draws as real bars.
func printedTextWithoutBars(doc print.Doc) string {
	var b strings.Builder
	for _, r := range print.RenderPaper(doc) {
		if r.Kind == print.PaperText {
			b.WriteString(r.Text + "\n")
		}
	}
	return b.String()
}

func seedPaperSale(t *testing.T, dp *common.Deps) {
	t.Helper()
	ctx := context.Background()
	// A haircut, £19.00, paid £20.00 cash, £1.00 change.
	seedReceiptSale(t, dp, "s-hair", "000000001", "sale", "", 1900, 0, 100)
	if _, err := dp.Db.ExecContext(ctx, `UPDATE sale_lines SET name_snapshot = 'Haircut' WHERE sale_id = 's-hair'`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `UPDATE payments SET amount = 2000, trace_id = 'TRACE-SECRET-9', terminal_id = 'TERM-SECRET-7' WHERE sale_id = 's-hair'`); err != nil {
		t.Fatal(err)
	}
	if err := dp.Settings.Set(ctx, common.KeyStoreName, "Task Runner Barbers"); err != nil {
		t.Fatal(err)
	}
}

func attachPaperCustomer(t *testing.T, dp *common.Deps) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO customers (id, name, notes) VALUES ('c-sam', 'Sam Taylor', 'NOTE-SECRET-allergic')`,
		`INSERT INTO customer_address (id, customer_id, kind, line1, city, postcode, country, valid_from, created_at, updated_at) VALUES ('a-sam','c-sam','address','12 Example Road','Sampletown','AB1 2CD','GB','2025-01-01T00:00:00Z','2025-01-01T00:00:00Z','2025-01-01T00:00:00Z')`,
		`INSERT INTO customer_visit_notes (id, customer_id, sale_id, note, created_at, updated_at) VALUES ('vn1','c-sam','s-hair','VISIT-SECRET-note','2025-01-01T00:00:00Z','2025-01-01T00:00:00Z')`,
		`UPDATE sales SET customer_id = 'c-sam' WHERE id = 's-hair'`,
	} {
		if _, err := dp.Db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

func screenPaper(t *testing.T, dp *common.Deps, receiptNo string) (string, print.Doc) {
	t.Helper()
	h, doc, ok := receiptPaperForSale(context.Background(), dp, receiptNo, "")
	if !ok {
		t.Fatalf("no paper for %s", receiptNo)
	}
	return string(h), doc
}

// The screen paper's text IS the printed text, row for row, for several
// designer configurations; the printed doc is what the printer gets.
func TestReceiptPaper_ScreenTextEqualsPrintedText(t *testing.T) {
	initPagesI18n(t)
	_, dp := newPrintAPITestDeps(t)
	seedPaperSale(t, dp)
	attachPaperCustomer(t, dp)
	ctx := context.Background()
	set := func(k, v string) {
		if err := dp.Settings.Set(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name     string
		settings map[string]string
		want     []string
		absent   []string
	}{
		{"defaults", nil,
			[]string{"Task Runner Barbers", "Receipt 000000001", "Haircut", "£19.00", "Subtotal", "Tax", "TOTAL", "Cash", "£20.00", "Change", "£1.00", "Thank you!"},
			[]string{"Sam Taylor"}},
		{"customer and address", map[string]string{keyReceiptShowCustomer: "true", keyReceiptHeader1: "1 High Street, Town"},
			[]string{"Sam Taylor", "12 Example Road", "Sampletown", "AB1 2CD", "1 High Street, Town"}, nil},
		{"no tax rows, own footer", map[string]string{keyReceiptShowTax: "false", keyReceiptFooter: "See you soon"},
			[]string{"TOTAL", "See you soon"}, []string{"Subtotal", "Thank you!"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for k, v := range c.settings {
				set(k, v)
			}
			t.Cleanup(func() { // back to the defaults for the next case
				set(keyReceiptShowCustomer, "false")
				set(keyReceiptHeader1, "")
				set(keyReceiptShowTax, "true")
				set(keyReceiptFooter, "Thank you!")
			})
			h, doc := screenPaper(t, dp, "000000001")
			printed, err := buildReceiptDoc(ctx, dp, "000000001")
			if err != nil {
				t.Fatal(err)
			}
			if got, want := paperScreenText(h), printedTextWithoutBars(printed); got != want {
				t.Fatalf("screen text != printed text\nscreen:\n%s\nprinted:\n%s", got, want)
			}
			text := print.RenderText(doc)
			for _, w := range c.want {
				if !strings.Contains(text, w) {
					t.Errorf("paper lacks %q:\n%s", w, text)
				}
			}
			for _, a := range c.absent {
				if strings.Contains(text, a) {
					t.Errorf("paper has %q:\n%s", a, text)
				}
			}
			for _, secret := range []string{"NOTE-SECRET", "VISIT-SECRET", "TRACE-SECRET", "TERM-SECRET"} {
				if strings.Contains(h, secret) {
					t.Errorf("the receipt shows %s", secret)
				}
			}
			if !strings.Contains(h, `dir="ltr"`) {
				t.Error("the paper must stay left-to-right")
			}
		})
	}
}

// Hiding the barcode in the designer hides it on the designer preview AND
// on the screen receipt; showing it draws real bars on screen.
func TestReceiptPaper_DesignerBarcodeToggleReachesBoth(t *testing.T) {
	initPagesI18n(t)
	_, dp := newPrintAPITestDeps(t)
	seedPaperSale(t, dp)
	ctx := context.Background()

	h, _ := screenPaper(t, dp, "000000001")
	if !strings.Contains(h, `class="receipt-paper-bars barcode"`) || !strings.Contains(designerPreview("S", receiptDesignFromSettings(ctx, dp), "en"), "║") {
		t.Fatal("barcode on by default: both must show it")
	}
	if err := dp.Settings.Set(ctx, keyReceiptShowBarcode, "false"); err != nil {
		t.Fatal(err)
	}
	h, _ = screenPaper(t, dp, "000000001")
	if strings.Contains(h, `class="receipt-paper-bars`) {
		t.Error("screen receipt still shows the barcode")
	}
	if strings.Contains(designerPreview("S", receiptDesignFromSettings(ctx, dp), "en"), "║") {
		t.Error("designer preview still shows the barcode")
	}
	// A header line typed in the designer shows on both.
	if err := dp.Settings.Set(ctx, keyReceiptHeader2, "Open Mon-Sat"); err != nil {
		t.Fatal(err)
	}
	h, _ = screenPaper(t, dp, "000000001")
	if !strings.Contains(h, "Open Mon-Sat") || !strings.Contains(designerPreview("S", receiptDesignFromSettings(ctx, dp), "en"), "Open Mon-Sat") {
		t.Error("header line must reach the preview and the screen receipt")
	}
}

// The designer preview's sample drawn as screen paper reads exactly as the
// preview text: one renderer.
func TestReceiptPaper_DesignerSampleMatchesPreview(t *testing.T) {
	initPagesI18n(t)
	for _, rd := range []receiptDesign{
		{ShowTax: true, ShowBarcode: true, Footer: "Thank you!"},
		{ShowCustomer: true, Header: []string{"1 High Street"}},
		{ShowSKU: true, ShowStaff: true, ShowBarcode: true},
	} {
		doc := sampleReceiptDoc("Shop", rd, "en")
		got := paperScreenText(string(receiptPaperHTML(doc, receiptPaperExtras{})))
		if want := printedTextWithoutBars(doc); got != want {
			t.Fatalf("screen paper != preview\n%s\n---\n%s", got, want)
		}
		if strings.TrimLeft(designerPreview("Shop", rd, "en"), "\u00a0") != strings.TrimLeft(print.RenderText(doc), " ") {
			t.Fatal("the designer preview is no longer RenderText of the sample")
		}
	}
}

// A card sale shows the method's own name, the card's last digits and auth
// code; a discount and a refund show their rows.
func TestReceiptPaper_CardDiscountRefund(t *testing.T) {
	initPagesI18n(t)
	_, dp := newPrintAPITestDeps(t)
	seedReceiptSale(t, dp, "s-card", "000000002", "sale", "", 1900, 0, 0)
	for _, q := range []string{
		`INSERT OR IGNORE INTO payment_methods (id, name, type) VALUES ('acme', 'Card (Acme)', 'card')`,
		`UPDATE payments SET method_id = 'acme', masked_pan = '**** 4242', auth_code = 'A1B2' WHERE sale_id = 's-card'`,
		`UPDATE sales SET discount_total = 200 WHERE id = 's-card'`,
		`UPDATE sale_lines SET line_discount = 100 WHERE sale_id = 's-card'`,
	} {
		if _, err := dp.Db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	seedReceiptSale(t, dp, "s-ret", "000000003", "return", "s-card", -1900, 0, 0)

	h, doc := screenPaper(t, dp, "000000002")
	text := print.RenderText(doc)
	for _, w := range []string{"Card (Acme)", "**** 4242", "Auth A1B2", "Discount", "-£2.00", "Discount -£1.00"} {
		if !strings.Contains(text, w) {
			t.Errorf("card sale paper lacks %q:\n%s", w, text)
		}
	}
	if strings.Contains(text, "Acme\n") || strings.Contains(paperScreenText(h), " acme ") {
		t.Errorf("raw method id on the paper:\n%s", text)
	}
	_, rdoc := screenPaper(t, dp, "000000003")
	rtext := print.RenderText(rdoc)
	for _, w := range []string{"REFUND", "000000002"} {
		if !strings.Contains(strings.ToUpper(rtext), strings.ToUpper(w)) {
			t.Errorf("refund paper lacks %q:\n%s", w, rtext)
		}
	}
}

// The post-sale view: the paper replaces the older card, the action row
// (Print, New customer, Refund) and the auto-reset notice stay around it.
func TestRenderReceipt_WithSalePaper(t *testing.T) {
	initPagesI18n(t)
	_, dp := newPrintAPITestDeps(t)
	seedPaperSale(t, dp)
	out, err := renderReceipt(httpx.FuncsFor("en"), "000000001", nil, nil, 1900, 0, 1900, true, 0, "", 0, nil, true, false, false, false, nil, nil, "Task Runner Barbers",
		receiptDesign{ShowBarcode: true, ShowTax: true}, "", nil, "", nil, nil, "", "en", 0, withSalePaper(context.Background(), dp, "000000001", ""))
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{`data-testid="receipt-paper"`, "receipt-print:000000001", `data-testid="receipt-new-customer"`, "/refund/000000001", "receipt-auto-reset", "receipt-printer-retry"} {
		if !strings.Contains(out, w) {
			t.Errorf("post-sale view lacks %s", w)
		}
	}
	if strings.Contains(out, `class="receipt-lines"`) {
		t.Error("the older receipt card still renders next to the paper")
	}
	// The action row is outside the paper.
	paperEnd := strings.Index(out, `data-testid="receipt-paper"`)
	if strings.Contains(out[paperEnd:strings.Index(out, `<div class="actions">`)], "receipt-print:") {
		t.Error("the Print button is inside the paper")
	}
}

// The journal's "Receipt as printed" panel is the same paper.
func TestJournalReceiptPaper_SameAsScreen(t *testing.T) {
	initPagesI18n(t)
	_, dp := newPrintAPITestDeps(t)
	seedPaperSale(t, dp)
	screen, _ := screenPaper(t, dp, "000000001")
	if got := string(journalReceiptPaper(context.Background(), dp, "000000001")); got != screen {
		t.Fatalf("journal paper differs from the post-sale paper:\n%s\n---\n%s", got, screen)
	}
	if journalReceiptPaper(context.Background(), dp, "NOPE") != "" {
		t.Error("an unknown receipt must show no panel")
	}
}
