package pages

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pos"
)

// TestRenderReceipt_WorksFromAnyWorkingDirectory guards the sale-completion
// path specifically: renderReceipt used to ParseFiles("web/ui/partials/
// receipt.html") straight off disk, so a real install launched from
// anywhere other than the repo/install root would panic the instant a
// checkout completed — the single most critical moment in a POS. Every
// other test in this file uses chdirRoot(t) (its own comment: "chdir to
// repo root so templates resolve during tests") which was true — required
// — before this fix, and is now a vestigial no-op left in place rather
// than proof of anything. This test deliberately does the opposite.
func TestRenderReceipt_WorksFromAnyWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	orig, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Chdir: %v", err)
	}
	// Force a fresh ParseFS (ut-docs#1320 review, finding 1): renderReceipt's
	// template is now cached process-lifetime keyed on "pages.renderReceipt"
	// — without this, whichever other renderReceipt test in this file (or
	// package) ran first already primed that key from a normal working
	// directory, and this test would get a harmless cache hit instead of
	// actually exercising the disk-read regression it exists to catch.
	httpx.ResetCacheForTests()
	t.Cleanup(func() {
		if err := os.Chdir(orig); err != nil {
			t.Fatalf("restore cwd: %v", err)
		}
		httpx.ResetCacheForTests()
	})

	funcs := map[string]any{
		"money":         func(v int64) string { return fmt.Sprintf("$%.2f", float64(v)/100) },
		"qty":           func(v any) string { return fmt.Sprintf("%v", v) },
		"barcodesvg":    httpx.BarcodeSVG,
		"tenderLabel":   func(s string) string { return s },
		"barcode128svg": httpx.Code128SVG,
		"bpPercent":     func(bp int64) string { return fmt.Sprintf("%.2f%%", float64(bp)/100.0) },
		"T":             func(key string) string { return key },
	}
	lines := []pos.SaleLineInput{{Name: "Apple", Qty: 1, UnitPrice: 100, TaxRateBasisPoints: 0}}
	payments := []pos.PaymentInput{{MethodID: "cash", Amount: 100, Reference: "REF"}}
	if _, err := renderReceipt(funcs, "123", lines, payments, 100, 0, 100, false, 0, "", 0, nil, false, false, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true, ShowBarcode: true}, "", nil, "", nil, nil, "", "en", 0); err != nil {
		t.Fatalf("renderReceipt from an unrelated CWD: %v", err)
	}
}

// ut-docs#820 (ADR-0054): the table a sale was served at shows on the
// printed/on-screen receipt when one was assigned, and the block is
// entirely absent (not an empty line) when it wasn't.
func TestRenderReceipt_TableLabelShownWhenAssigned(t *testing.T) {
	chdirRoot(t)
	funcs := map[string]any{
		"money":         func(v int64) string { return fmt.Sprintf("$%.2f", float64(v)/100) },
		"qty":           func(v any) string { return fmt.Sprintf("%v", v) },
		"barcodesvg":    httpx.BarcodeSVG,
		"tenderLabel":   func(s string) string { return s },
		"barcode128svg": httpx.Code128SVG,
		"bpPercent":     func(bp int64) string { return fmt.Sprintf("%.2f%%", float64(bp)/100.0) },
		"T": func(key string) string {
			if key == "basket.table.label" {
				return "Table"
			}
			return key
		},
	}
	lines := []pos.SaleLineInput{{Name: "Apple", Qty: 1, UnitPrice: 100, TaxRateBasisPoints: 0}}
	payments := []pos.PaymentInput{{MethodID: "cash", Amount: 100, Reference: "REF"}}

	html, err := renderReceipt(funcs, "123", lines, payments, 100, 0, 100, false, 0, "", 0, nil, false, false, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true, ShowBarcode: true}, "T7", nil, "", nil, nil, "", "en", 0)
	if err != nil {
		t.Fatalf("renderReceipt error: %v", err)
	}
	if !strings.Contains(html, "Table") || !strings.Contains(html, "T7") {
		t.Fatalf("expected the assigned table label on the receipt, got: %s", html)
	}

	htmlNoTable, err := renderReceipt(funcs, "123", lines, payments, 100, 0, 100, false, 0, "", 0, nil, false, false, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true, ShowBarcode: true}, "", nil, "", nil, nil, "", "en", 0)
	if err != nil {
		t.Fatalf("renderReceipt error: %v", err)
	}
	if strings.Contains(htmlNoTable, "receipt-table") {
		t.Fatalf("expected no table block when no table was assigned, got: %s", htmlNoTable)
	}
}

// Ensure receipt rendering includes discount and totals.
func TestRenderReceipt_DiscountShown(t *testing.T) {
	chdirRoot(t)
	funcs := map[string]any{
		"money":         func(v int64) string { return fmt.Sprintf("$%.2f", float64(v)/100) },
		"qty":           func(v any) string { return fmt.Sprintf("%v", v) },
		"barcodesvg":    httpx.BarcodeSVG,
		"tenderLabel":   func(s string) string { return s },
		"barcode128svg": httpx.Code128SVG,
		"bpPercent":     func(bp int64) string { return fmt.Sprintf("%.2f%%", float64(bp)/100.0) },
		"T": func(key string) string {
			switch key {
			case "receipt.legal.plugin_label":
				return "Legal notice (%s v%s)"
			case "receipt.printer.unavailable":
				return "Printer unavailable"
			case "receipt.printer.retry":
				return "Retry print"
			case "basket.discount":
				return "Discount"
			case "basket.total":
				return "Total"
			case "basket.subtotal":
				return "Subtotal"
			case "basket.tax":
				return "Tax"
			case "receipt.payments":
				return "Payments"
			}
			return key
		},
	}
	lines := []pos.SaleLineInput{
		{Name: "Apple", Qty: 1, UnitPrice: 100, TaxRateBasisPoints: 0},
	}
	payments := []pos.PaymentInput{{MethodID: "cash", Amount: 100, ChangeGiven: 10, Reference: "REF"}}
	html, err := renderReceipt(funcs, "123", lines, payments, 100, 0, 90, false, 10, "amount", 10, nil, false, false, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true, ShowBarcode: true}, "", nil, "", nil, nil, "", "en", 0)
	if err != nil {
		t.Fatalf("renderReceipt error: %v", err)
	}
	if !strings.Contains(html, "Discount") {
		t.Fatalf("expected discount in receipt html, got: %s", html)
	}
	if !strings.Contains(html, "$0.10") {
		t.Fatalf("expected discount amount in receipt html, got: %s", html)
	}
	if !strings.Contains(html, "Total") {
		t.Fatalf("expected total in receipt html")
	}
	if !strings.Contains(html, "Payments") || !strings.Contains(html, "cash") {
		t.Fatalf("expected payments breakdown in receipt html: %s", html)
	}
}

// ut-docs#543: when a payment carries card-present reconciliation data
// (masked PAN + auth code), the receipt shows the standard EC-receipt
// line instead of the generic Reference text -- and must NEVER show
// anything but the already-masked value handed to it (masking happens
// upstream, at CompleteSale's validation boundary, not here).
func TestRenderReceipt_ShowsMaskedPANAndAuthCode(t *testing.T) {
	chdirRoot(t)
	funcs := map[string]any{
		"money":         func(v int64) string { return fmt.Sprintf("$%.2f", float64(v)/100) },
		"qty":           func(v any) string { return fmt.Sprintf("%v", v) },
		"barcodesvg":    httpx.BarcodeSVG,
		"tenderLabel":   func(s string) string { return s },
		"barcode128svg": httpx.Code128SVG,
		"bpPercent":     func(bp int64) string { return fmt.Sprintf("%.2f%%", float64(bp)/100.0) },
		"T": func(key string) string {
			if key == "receipt.auth_code" {
				return "Auth"
			}
			return key
		},
	}
	lines := []pos.SaleLineInput{{Name: "Coffee", Qty: 1, UnitPrice: 370, TaxRateBasisPoints: 0}}
	payments := []pos.PaymentInput{{
		MethodID: "card", Amount: 370,
		MaskedPAN: "VISA •••• 4242", AuthCode: "013579",
		// Reference is set too, so the test proves MaskedPAN wins the
		// generic-Reference-line fallback rather than both rendering.
		Reference: "should-not-appear",
	}}
	html, err := renderReceipt(funcs, "123", lines, payments, 370, 0, 370, false, 0, "", 0, nil, false, false, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true, ShowBarcode: true}, "", nil, "", nil, nil, "", "en", 0)
	if err != nil {
		t.Fatalf("renderReceipt error: %v", err)
	}
	if !strings.Contains(html, "VISA •••• 4242") {
		t.Fatalf("expected masked PAN in receipt html, got: %s", html)
	}
	if !strings.Contains(html, "013579") {
		t.Fatalf("expected auth code in receipt html, got: %s", html)
	}
	if strings.Contains(html, "should-not-appear") {
		t.Fatalf("expected the generic Reference line to be suppressed when MaskedPAN is set, got: %s", html)
	}
}

// Existing (non-card-present) payment methods keep showing today's
// Reference line unchanged -- no MaskedPAN means no behaviour change.
func TestRenderReceipt_NoCardPresentFieldsFallsBackToReference(t *testing.T) {
	chdirRoot(t)
	funcs := map[string]any{
		"money":         func(v int64) string { return fmt.Sprintf("$%.2f", float64(v)/100) },
		"qty":           func(v any) string { return fmt.Sprintf("%v", v) },
		"barcodesvg":    httpx.BarcodeSVG,
		"tenderLabel":   func(s string) string { return s },
		"barcode128svg": httpx.Code128SVG,
		"bpPercent":     func(bp int64) string { return fmt.Sprintf("%.2f%%", float64(bp)/100.0) },
		"T":             func(key string) string { return key },
	}
	lines := []pos.SaleLineInput{{Name: "Tea", Qty: 1, UnitPrice: 250, TaxRateBasisPoints: 0}}
	payments := []pos.PaymentInput{{MethodID: "cash", Amount: 250, Reference: "sumup-ref-1"}}
	html, err := renderReceipt(funcs, "123", lines, payments, 250, 0, 250, false, 0, "", 0, nil, false, false, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true, ShowBarcode: true}, "", nil, "", nil, nil, "", "en", 0)
	if err != nil {
		t.Fatalf("renderReceipt error: %v", err)
	}
	if !strings.Contains(html, "sumup-ref-1") {
		t.Fatalf("expected Reference to still render when no card-present fields are set: %s", html)
	}
}

func TestRenderReceipt_LegalText(t *testing.T) {
	chdirRoot(t)
	funcs := map[string]any{
		"money":         func(v int64) string { return fmt.Sprintf("$%.2f", float64(v)/100) },
		"qty":           func(v any) string { return fmt.Sprintf("%v", v) },
		"barcodesvg":    httpx.BarcodeSVG,
		"tenderLabel":   func(s string) string { return s },
		"barcode128svg": httpx.Code128SVG,
		"bpPercent":     func(bp int64) string { return fmt.Sprintf("%.2f%%", float64(bp)/100.0) },
		"T": func(key string) string {
			switch key {
			case "receipt.legal.plugin_label":
				return "Legal notice (%s v%s)"
			case "receipt.printer.unavailable":
				return "Printer unavailable"
			case "receipt.printer.retry":
				return "Retry print"
			case "basket.discount":
				return "Discount"
			case "basket.total":
				return "Total"
			case "basket.subtotal":
				return "Subtotal"
			case "basket.tax":
				return "Tax"
			case "receipt.payments":
				return "Payments"
			}
			return key
		},
	}
	lines := []pos.SaleLineInput{
		{Name: "Apple", Qty: 1, UnitPrice: 100, TaxRateBasisPoints: 0},
	}
	payments := []pos.PaymentInput{{MethodID: "cash", Amount: 100, ChangeGiven: 0}}
	legalBlocks := []receiptLegalBlock{
		{
			PluginName:    "TaxPlugin",
			PluginVersion: "1.2.3",
			Lines:         []string{"VAT Reg 123"},
		},
	}
	html, err := renderReceipt(funcs, "123", lines, payments, 100, 0, 100, false, 0, "", 0, legalBlocks, false, false, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true, ShowBarcode: true}, "", nil, "", nil, nil, "", "en", 0)
	if err != nil {
		t.Fatalf("renderReceipt error: %v", err)
	}
	if !strings.Contains(html, "VAT Reg 123") {
		t.Fatalf("expected legal text in receipt html, got: %s", html)
	}
	if !strings.Contains(html, "TaxPlugin") || !strings.Contains(html, "1.2.3") {
		t.Fatalf("expected plugin version context in receipt html, got: %s", html)
	}
}

func TestRenderReceipt_NoLegalText(t *testing.T) {
	chdirRoot(t)
	funcs := map[string]any{
		"money":         func(v int64) string { return fmt.Sprintf("$%.2f", float64(v)/100) },
		"qty":           func(v any) string { return fmt.Sprintf("%v", v) },
		"barcodesvg":    httpx.BarcodeSVG,
		"tenderLabel":   func(s string) string { return s },
		"barcode128svg": httpx.Code128SVG,
		"bpPercent":     func(bp int64) string { return fmt.Sprintf("%.2f%%", float64(bp)/100.0) },
		"T": func(key string) string {
			switch key {
			case "receipt.legal.plugin_label":
				return "Legal notice (%s v%s)"
			case "receipt.printer.unavailable":
				return "Printer unavailable"
			case "receipt.printer.retry":
				return "Retry print"
			case "basket.discount":
				return "Discount"
			case "basket.total":
				return "Total"
			case "basket.subtotal":
				return "Subtotal"
			case "basket.tax":
				return "Tax"
			case "receipt.payments":
				return "Payments"
			}
			return key
		},
	}
	lines := []pos.SaleLineInput{
		{Name: "Apple", Qty: 1, UnitPrice: 100, TaxRateBasisPoints: 0},
	}
	payments := []pos.PaymentInput{{MethodID: "cash", Amount: 100, ChangeGiven: 0}}
	html, err := renderReceipt(funcs, "123", lines, payments, 100, 0, 100, false, 0, "", 0, nil, false, false, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true, ShowBarcode: true}, "", nil, "", nil, nil, "", "en", 0)
	if err != nil {
		t.Fatalf("renderReceipt error: %v", err)
	}
	if strings.Contains(html, `<div class="receipt-legal">`) {
		t.Fatalf("did not expect legal text block in receipt html, got: %s", html)
	}
}

// The on-screen receipt must follow the same owner design as the thermal
// print (docs: receipt-designer.md).
func TestRenderReceiptHonorsDesign(t *testing.T) {
	chdirRoot(t)
	funcs := map[string]any{
		"money":         func(v int64) string { return fmt.Sprintf("$%.2f", float64(v)/100) },
		"qty":           func(v any) string { return fmt.Sprintf("%v", v) },
		"barcodesvg":    httpx.BarcodeSVG,
		"tenderLabel":   func(s string) string { return s },
		"barcode128svg": httpx.Code128SVG,
		"bpPercent":     func(bp int64) string { return fmt.Sprintf("%.2f%%", float64(bp)/100.0) },
		"T":             func(key string) string { return key },
	}
	lines := []pos.SaleLineInput{
		{Name: "Apple", SKU: "SKU-9", Qty: 1, UnitPrice: 100, TaxRateBasisPoints: 0},
	}
	design := receiptDesign{
		Header:  []string{"12 High Street", "Tel 0123"},
		Footer:  "Thanks for shopping!",
		ShowSKU: true,
		// ShowTax and ShowBarcode off: subtotal/tax rows + barcode hidden.
	}
	html, err := renderReceipt(funcs, "123", lines, nil, 100, 0, 100, false, 0, "", 0, nil, false, false, false, false, nil, nil, "Corner Shop", design, "", nil, "", nil, nil, "", "en", 0)
	if err != nil {
		t.Fatalf("renderReceipt error: %v", err)
	}
	for _, want := range []string{"Corner Shop", "12 High Street", "Thanks for shopping!", "SKU-9"} {
		if !strings.Contains(html, want) {
			t.Fatalf("design element %q missing from receipt html", want)
		}
	}
	if strings.Contains(html, "basket.subtotal") || strings.Contains(html, `class="barcode"`) {
		t.Fatal("hidden design sections still rendered")
	}
}

// ADR-0048: a sale completed during an active TSE-override window carries a
// receipt line marking it — and no such line renders otherwise.
func TestRenderReceipt_UnsignedOverrideLine(t *testing.T) {
	chdirRoot(t)
	funcs := map[string]any{
		"money":         func(v int64) string { return fmt.Sprintf("$%.2f", float64(v)/100) },
		"qty":           func(v any) string { return fmt.Sprintf("%v", v) },
		"barcodesvg":    httpx.BarcodeSVG,
		"tenderLabel":   func(s string) string { return s },
		"barcode128svg": httpx.Code128SVG,
		"bpPercent":     func(bp int64) string { return fmt.Sprintf("%.2f%%", float64(bp)/100.0) },
		"T":             func(key string) string { return key },
	}
	lines := []pos.SaleLineInput{{Name: "Apple", Qty: 1, UnitPrice: 100, TaxRateBasisPoints: 0}}
	payments := []pos.PaymentInput{{MethodID: "cash", Amount: 100}}

	html, err := renderReceipt(funcs, "123", lines, payments, 100, 0, 100, false, 0, "", 0, nil, false, true, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true}, "", nil, "", nil, nil, "", "en", 0)
	if err != nil {
		t.Fatalf("renderReceipt: %v", err)
	}
	if !strings.Contains(html, "receipt.fiscal.unsigned_override") {
		t.Fatalf("expected the unsigned-override marker line, got: %s", html)
	}

	html, err = renderReceipt(funcs, "123", lines, payments, 100, 0, 100, false, 0, "", 0, nil, false, false, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true}, "", nil, "", nil, nil, "", "en", 0)
	if err != nil {
		t.Fatalf("renderReceipt: %v", err)
	}
	if strings.Contains(html, "receipt.fiscal.unsigned_override") {
		t.Fatalf("no marker line expected without an active override, got: %s", html)
	}
}

// ADR-0044 proceed-and-declare (ut-docs#675): a sale whose fiscal.sign.ask
// dispatch failed carries a visible outage-notice line — and no such line
// renders otherwise.
func TestRenderReceipt_UnsignedFiscalSigningLine(t *testing.T) {
	chdirRoot(t)
	funcs := map[string]any{
		"money":         func(v int64) string { return fmt.Sprintf("$%.2f", float64(v)/100) },
		"qty":           func(v any) string { return fmt.Sprintf("%v", v) },
		"barcodesvg":    httpx.BarcodeSVG,
		"tenderLabel":   func(s string) string { return s },
		"barcode128svg": httpx.Code128SVG,
		"bpPercent":     func(bp int64) string { return fmt.Sprintf("%.2f%%", float64(bp)/100.0) },
		"T":             func(key string) string { return key },
	}
	lines := []pos.SaleLineInput{{Name: "Apple", Qty: 1, UnitPrice: 100, TaxRateBasisPoints: 0}}
	payments := []pos.PaymentInput{{MethodID: "cash", Amount: 100}}

	html, err := renderReceipt(funcs, "123", lines, payments, 100, 0, 100, false, 0, "", 0, nil, false, false, true, false, nil, nil, "My Store", receiptDesign{ShowTax: true}, "", nil, "", nil, nil, "", "en", 0)
	if err != nil {
		t.Fatalf("renderReceipt: %v", err)
	}
	if !strings.Contains(html, "receipt.fiscal.not_signed_notice") || strings.Contains(html, "receipt.fiscal.unsigned_signing") {
		t.Fatalf("expected only the not-signed notice for the outage kind, got: %s", html)
	}

	html, err = renderReceipt(funcs, "123", lines, payments, 100, 0, 100, false, 0, "", 0, nil, false, false, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true}, "", nil, "", nil, nil, "", "en", 0)
	if err != nil {
		t.Fatalf("renderReceipt: %v", err)
	}
	if strings.Contains(html, "receipt.fiscal.unsigned_signing") {
		t.Fatalf("no outage line expected for a signed sale, got: %s", html)
	}
}

// ut-docs#835: a sale whose signer declared it CANNOT be signed as
// presented carries its own, differently-worded notice line — and no such
// line renders otherwise. Distinct key from unsigned_signing above: the two
// must never share wording, since one implies a connectivity outage and the
// other explicitly is not one.
func TestRenderReceipt_UnsignedCannotSignLine(t *testing.T) {
	chdirRoot(t)
	funcs := map[string]any{
		"money":         func(v int64) string { return fmt.Sprintf("$%.2f", float64(v)/100) },
		"qty":           func(v any) string { return fmt.Sprintf("%v", v) },
		"barcodesvg":    httpx.BarcodeSVG,
		"tenderLabel":   func(s string) string { return s },
		"barcode128svg": httpx.Code128SVG,
		"bpPercent":     func(bp int64) string { return fmt.Sprintf("%.2f%%", float64(bp)/100.0) },
		"T":             func(key string) string { return key },
	}
	lines := []pos.SaleLineInput{{Name: "Apple", Qty: 1, UnitPrice: 100, TaxRateBasisPoints: 0}}
	payments := []pos.PaymentInput{{MethodID: "cash", Amount: 100}}

	html, err := renderReceipt(funcs, "123", lines, payments, 100, 0, 100, false, 0, "", 0, nil, false, false, false, true, nil, nil, "My Store", receiptDesign{ShowTax: true}, "", nil, "", nil, nil, "", "en", 0)
	if err != nil {
		t.Fatalf("renderReceipt: %v", err)
	}
	if !strings.Contains(html, "receipt.fiscal.unsigned_cannot_sign") {
		t.Fatalf("expected the cannot-sign notice line, got: %s", html)
	}
	if strings.Contains(html, "receipt.fiscal.unsigned_signing") {
		t.Fatalf("cannot-sign must not also render the outage-wording key, got: %s", html)
	}

	html, err = renderReceipt(funcs, "123", lines, payments, 100, 0, 100, false, 0, "", 0, nil, false, false, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true}, "", nil, "", nil, nil, "", "en", 0)
	if err != nil {
		t.Fatalf("renderReceipt: %v", err)
	}
	if strings.Contains(html, "receipt.fiscal.unsigned_cannot_sign") {
		t.Fatalf("no cannot-sign line expected for a signed sale, got: %s", html)
	}
}

// ut-docs#906: receiptTSEView.QRDataURI is a data:image/png;base64 URI
// interpolated into an <img src="..."> attribute via html/template. A
// plain Go string in that position goes through html/template's URL
// sanitizer, which strips data: URIs and substitutes the safe placeholder
// "#ZgotmplZ" — so the TSE fiscal-evidence QR (compliance-critical on the
// Germany pilot's receipt) silently rendered as a broken image on every
// signed sale. Must render the real data: URI, never the placeholder.
func TestRenderReceipt_TSEQRDataURIRendersNotZgotmplZ(t *testing.T) {
	chdirRoot(t)
	funcs := map[string]any{
		"money":         func(v int64) string { return fmt.Sprintf("$%.2f", float64(v)/100) },
		"qty":           func(v any) string { return fmt.Sprintf("%v", v) },
		"barcodesvg":    httpx.BarcodeSVG,
		"tenderLabel":   func(s string) string { return s },
		"barcode128svg": httpx.Code128SVG,
		"bpPercent":     func(bp int64) string { return fmt.Sprintf("%.2f%%", float64(bp)/100.0) },
		"T":             func(key string) string { return key },
	}
	lines := []pos.SaleLineInput{{Name: "Apple", Qty: 1, UnitPrice: 100, TaxRateBasisPoints: 0}}
	payments := []pos.PaymentInput{{MethodID: "cash", Amount: 100}}
	sig := &data.FiscalTSESignature{
		TransactionNumber:  4711,
		SignatureCounter:   12345,
		SerialNumber:       "TSE-TEST-SERIAL-1",
		StartTime:          "2026-08-15T10:31:00Z",
		LogTime:            "2026-08-15T10:31:02Z",
		Signature:          "TESTSIGBASE64==",
		SignatureAlgorithm: "ecdsa-plain-SHA256",
	}

	// ut-docs#2880: the QR comes from the signer's stored receipt payload.
	ev := &data.FiscalReceiptEvidence{SaleID: "s1", QRPayload: fiskalyStyleQR, Lines: []string{"Signer line"}}

	html, err := renderReceipt(funcs, "123", lines, payments, 100, 0, 100, false, 0, "", 0, nil, false, false, false, false, sig, nil, "My Store", receiptDesign{ShowTax: true}, "", nil, "", ev, nil, "", "en", 0)
	if err != nil {
		t.Fatalf("renderReceipt: %v", err)
	}
	if strings.Contains(html, "#ZgotmplZ") {
		t.Fatalf("TSE QR data: URI was stripped to the html/template safe placeholder instead of rendering — got: %s", html)
	}
	if !strings.Contains(unescapedHTML(html), `src="`+qrDataURIFor(t, fiskalyStyleQR)+`"`) {
		t.Fatalf("expected the QR of the stored payload in an <img src>, got: %s", html)
	}
	if !strings.Contains(html, "Signer line") {
		t.Fatalf("expected the signer's receipt line, got: %s", html)
	}

	// Same sale without a stored receipt object: TSE lines, no QR.
	html, err = renderReceipt(funcs, "123", lines, payments, 100, 0, 100, false, 0, "", 0, nil, false, false, false, false, sig, nil, "My Store", receiptDesign{ShowTax: true}, "", nil, "", nil, nil, "", "en", 0)
	if err != nil {
		t.Fatalf("renderReceipt: %v", err)
	}
	if strings.Contains(html, "data:image/png;base64,") {
		t.Fatalf("no receipt evidence must render no QR, got: %s", html)
	}
}

// ut-docs#1832: a sale that ISSUES a voucher prints every issued code and
// its face value — the pilot merchant hands the customer a preprinted card,
// so the receipt is the only record of which code was just loaded, and an
// auto-generated code (blank code at the till) is otherwise never shown to
// anyone. The block is entirely absent when no voucher was issued.
func TestRenderReceipt_IssuedVouchersListed(t *testing.T) {
	chdirRoot(t)
	funcs := map[string]any{
		"money":         func(v int64) string { return fmt.Sprintf("$%.2f", float64(v)/100) },
		"qty":           func(v any) string { return fmt.Sprintf("%v", v) },
		"barcodesvg":    httpx.BarcodeSVG,
		"tenderLabel":   func(s string) string { return s },
		"barcode128svg": httpx.Code128SVG,
		"bpPercent":     func(bp int64) string { return fmt.Sprintf("%.2f%%", float64(bp)/100.0) },
		"T":             func(key string) string { return key },
	}
	payments := []pos.PaymentInput{{MethodID: "cash", Amount: 2500}}
	issued := []receiptVoucherIssue{
		{Code: "GS-PRINTED-7", Amount: 1500, Holder: "Anna"},
		{Code: "8b1c2d3e-0000-4000-8000-000000000001", Amount: 1000},
	}

	html, err := renderReceipt(funcs, "123", nil, payments, 0, 0, 2500, false, 0, "", 0, nil, false, false, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true}, "", issued, "", nil, nil, "", "en", 0)
	if err != nil {
		t.Fatalf("renderReceipt error: %v", err)
	}
	for _, want := range []string{"receipt.vouchers.issued", "GS-PRINTED-7", "$15.00", "8b1c2d3e-0000-4000-8000-000000000001", "$10.00", "receipt-vouchers"} {
		if !strings.Contains(html, want) {
			t.Fatalf("issued-voucher block missing %q in receipt: %s", want, html)
		}
	}
	// ut-docs#4224: the holder line, and the code as a scannable barcode.
	// ut-docs#4248: CODE128, so the lowercase uuid code gets one too.
	if !strings.Contains(html, "basket.gift_voucher.for") {
		t.Fatalf("holder line missing: %s", html)
	}
	if n := strings.Count(html, `<div class="barcode"><svg`); n != 2 {
		t.Fatalf("want a voucher barcode for both codes, got %d: %s", n, html)
	}
	if !strings.Contains(html, `aria-label="8b1c2d3e-0000-4000-8000-000000000001"`) {
		t.Fatalf("uuid voucher code has no barcode: %s", html)
	}

	plain, err := renderReceipt(funcs, "124", nil, payments, 0, 0, 2500, false, 0, "", 0, nil, false, false, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true}, "", nil, "", nil, nil, "", "en", 0)
	if err != nil {
		t.Fatalf("renderReceipt error: %v", err)
	}
	if strings.Contains(plain, `class="receipt-payments receipt-vouchers"`) || strings.Contains(plain, "receipt.vouchers.issued") {
		t.Fatalf("no voucher issued, yet the receipt rendered the issued-voucher block: %s", plain)
	}
}

// ut-docs#1832: a tracked voucher REDEMPTION prints the voucher's code on
// its payment line (the customer's proof of which voucher was debited),
// the same slot a card payment's masked PAN or a reference uses.
func TestRenderReceipt_VoucherRedemptionShowsCode(t *testing.T) {
	chdirRoot(t)
	funcs := map[string]any{
		"money":         func(v int64) string { return fmt.Sprintf("$%.2f", float64(v)/100) },
		"qty":           func(v any) string { return fmt.Sprintf("%v", v) },
		"barcodesvg":    httpx.BarcodeSVG,
		"tenderLabel":   func(s string) string { return s },
		"barcode128svg": httpx.Code128SVG,
		"bpPercent":     func(bp int64) string { return fmt.Sprintf("%.2f%%", float64(bp)/100.0) },
		"T":             func(key string) string { return key },
	}
	lines := []pos.SaleLineInput{{Name: "Apple", Qty: 1, UnitPrice: 300, TaxRateBasisPoints: 0}}
	payments := []pos.PaymentInput{{MethodID: "voucher", Amount: 300, VoucherID: "GS-REDEEM-9"}}

	html, err := renderReceipt(funcs, "123", lines, payments, 300, 0, 300, false, 0, "", 0, nil, false, false, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true}, "", nil, "", nil, nil, "", "en", 0)
	if err != nil {
		t.Fatalf("renderReceipt error: %v", err)
	}
	if !strings.Contains(html, "GS-REDEEM-9") {
		t.Fatalf("redemption receipt does not show the voucher code on the payment line: %s", html)
	}
}

// ut-docs#6663: the on-screen receipt shows the order number large above the
// receipt number; a sale with none (a legacy sale) shows no hero at all.
func TestRenderReceipt_ShowsOrderNumberHero(t *testing.T) {
	funcs := httpx.FuncsFor("en")
	lines := []pos.SaleLineInput{{Name: "Apple", Qty: 1, UnitPrice: 100}}
	payments := []pos.PaymentInput{{MethodID: "cash", Amount: 100}}
	with, err := renderReceipt(funcs, "1-000000042", lines, payments, 100, 0, 100, false, 0, "", 0, nil, false, false, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true}, "", nil, "", nil, nil, "", "en", 0, withDisplayNo("42"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(with, `data-testid="receipt-order-no"`) || !strings.Contains(with, `<span class="order-no-value" dir="ltr">42</span>`) {
		t.Fatalf("order number hero missing: %s", with)
	}
	if strings.Index(with, "order-no-hero") > strings.Index(with, "1-000000042") {
		t.Fatal("the order number must come above the receipt number")
	}
	without, err := renderReceipt(funcs, "000000042", lines, payments, 100, 0, 100, false, 0, "", 0, nil, false, false, false, false, nil, nil, "My Store", receiptDesign{ShowTax: true}, "", nil, "", nil, nil, "", "en", 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(without, "order-no-hero") || !strings.Contains(without, "000000042") {
		t.Fatalf("a sale without an order number must show only the receipt number: %s", without)
	}
}

// The browser-print copy (a second language) carries the order number too.
func TestRenderReceipt_PrintCopyShowsOrderNumberToo(t *testing.T) {
	html, err := renderReceipt(httpx.FuncsFor("en"), "R-1", nil, nil, 100, 0, 100, false, 0, "", 0, nil, false, false, false, false, nil, nil, "S", receiptDesign{}, "", nil, "", nil, nil, "tr", "en", 0, withDisplayNo("7"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(html, `class="order-no-value" dir="ltr">7</span>`) != 2 {
		t.Fatalf("want the order number in the screen copy and the print copy: %s", html)
	}
}

func TestJoinedReceiptPrefix(t *testing.T) {
	for _, tc := range []struct {
		granted string
		no      int
		want    string
	}{
		{"3-", 3, "3-"}, {"T4-", 4, "T4-"}, {"", 2, "T2-"}, {"1-", 2, "T2-"}, {"A-", 2, "T2-"}, {"x-1", 5, "T5-"},
	} {
		if got := joinedReceiptPrefix(tc.granted, tc.no); got != tc.want {
			t.Errorf("joinedReceiptPrefix(%q, %d) = %q, want %q", tc.granted, tc.no, got, tc.want)
		}
	}
}

// ADR-0241 Decision 4.2 / 5.3 (ut-docs#7874): every unsigned sale (outage,
// cannot-sign, owner-override window) prints the one failed-signing notice;
// a signed sale never does.
func TestRenderReceipt_FailedSigningNoticeOnEveryUnsignedSale(t *testing.T) {
	chdirRoot(t)
	funcs := map[string]any{
		"money":         func(v int64) string { return fmt.Sprintf("$%.2f", float64(v)/100) },
		"qty":           func(v any) string { return fmt.Sprintf("%v", v) },
		"barcodesvg":    httpx.BarcodeSVG,
		"tenderLabel":   func(s string) string { return s },
		"barcode128svg": httpx.Code128SVG,
		"bpPercent":     func(bp int64) string { return fmt.Sprintf("%.2f%%", float64(bp)/100.0) },
		"T":             func(key string) string { return key },
	}
	lines := []pos.SaleLineInput{{Name: "Apple", Qty: 1, UnitPrice: 100, TaxRateBasisPoints: 0}}
	payments := []pos.PaymentInput{{MethodID: "cash", Amount: 100}}
	render := func(override, outage, cannot bool) string {
		html, err := renderReceipt(funcs, "123", lines, payments, 100, 0, 100, false, 0, "", 0, nil, false, override, outage, cannot, nil, nil, "My Store", receiptDesign{ShowTax: true}, "", nil, "", nil, nil, "", "en", 0)
		if err != nil {
			t.Fatalf("renderReceipt: %v", err)
		}
		return html
	}
	// Exactly ONE signing notice line per unsigned sale, none on a signed one.
	count := func(html string) int {
		n := 0
		for _, k := range []string{"receipt.fiscal.not_signed_notice", "receipt.fiscal.unsigned_override", "receipt.fiscal.unsigned_cannot_sign"} {
			n += strings.Count(html, k+"</div>")
		}
		return n
	}
	for name, tc := range map[string]struct {
		html string
		want int
	}{
		"outage": {render(false, true, false), 1}, "cannot-sign": {render(false, false, true), 1},
		"override": {render(true, false, false), 1}, "override+outage": {render(true, true, false), 1},
		"signed": {render(false, false, false), 0},
	} {
		if got := count(tc.html); got != tc.want {
			t.Errorf("%s: %d signing notice lines, want %d", name, got, tc.want)
		}
	}
}
