package print

import "strings"

// PaperKind says what one row of the paper layout is (owner 2026-12-16,
// "the receipt is not like the receipt designer"): the on-screen receipt,
// the designer preview and the plain-text printer all draw the SAME rows.
type PaperKind int

const (
	// PaperText is a fixed-width text row, already padded/centred.
	PaperText PaperKind = iota
	// PaperBarcode is the receipt-number barcode. Its Text is the
	// placeholder bars RenderText prints; a screen draws Code as real bars.
	PaperBarcode
	// PaperVoucherBarcode is a gift voucher's scannable code (the code text
	// is the text rows above it). Plain text cannot draw it: Text is "".
	PaperVoucherBarcode
	// PaperTSEQR marks where the fiscal QR prints (Render); Text is "".
	PaperTSEQR
	// PaperTrackingQR marks where the order-tracking QR prints; Text is "".
	PaperTrackingQR
)

// PaperRow is one row of the receipt paper.
type PaperRow struct {
	Kind PaperKind
	// Text is the row as RenderText writes it (no newline); "" for rows a
	// plain-text printer cannot draw (InText false).
	Text string
	// Code is the barcode payload for PaperBarcode / PaperVoucherBarcode.
	Code string
	// Strong marks the rows Render prints bold or double size (shop name,
	// order number, test line, TOTAL).
	Strong bool
}

// InText reports whether the row is part of the plain-text rendering.
func (r PaperRow) InText() bool {
	return r.Kind == PaperText || r.Kind == PaperBarcode
}

// barcodePlaceholder is what plain text shows where the bars print.
const barcodePlaceholder = "║█║▌║█║▌║▌█║█║▌║"

// RenderPaper lays the document out as rows, exactly like RenderText (which
// is built from it): the one receipt layout for the designer preview, the
// receipt on screen after a sale, and the plain-text printer.
func RenderPaper(d Doc) []PaperRow {
	d = paperDoc(d) // ut-docs#5847: plain text never goes through encodeText
	var rows []PaperRow
	text := func(s string) { rows = append(rows, PaperRow{Kind: PaperText, Text: s}) }
	centred := func(s string) string {
		s = clip(s, Width)
		pad := (Width - displayWidth(s)) / 2
		if pad < 0 {
			pad = 0
		}
		return strings.Repeat(" ", pad) + s
	}
	center := func(s string) { text(centred(s)) }
	strong := func(s string) { rows = append(rows, PaperRow{Kind: PaperText, Text: centred(s), Strong: true}) }
	rule := func() { text(strings.Repeat("-", Width)) }

	if strings.TrimSpace(d.StoreName) != "" { // unnamed shop: no row (ut-docs#5773)
		strong(d.StoreName)
	}
	for _, h := range d.Header {
		center(h)
	}
	for _, r := range testLineRows(d.TestLine) {
		strong(r)
	}
	if no := strings.TrimSpace(d.OrderNo); no != "" {
		if l := strings.TrimSpace(d.OrderLabel); l != "" {
			center(l)
		}
		strong(no)
	}
	rule()
	for _, m := range d.Meta {
		for _, row := range wrapWords(m, Width) { // owner 2026-12-16: break at spaces, never mid-word
			text(row)
		}
	}
	rule()
	for _, l := range d.Lines {
		for _, row := range layoutLine(l) {
			text(row)
		}
	}
	rule()
	for _, t := range d.Totals {
		rows = append(rows, PaperRow{Kind: PaperText, Text: kvRow(t.Label, t.Amount), Strong: t.Strong})
	}
	if len(d.Payments) > 0 {
		text("")
		for _, p := range d.Payments {
			text(kvRow(p.Label, p.Amount))
		}
	}
	if len(d.PaymentSlip) > 0 {
		text("")
		for _, l := range d.PaymentSlip {
			for _, row := range wrapWords(l, Width) {
				text(row)
			}
		}
	}
	if len(d.Vouchers) > 0 {
		text("")
		rule()
		if d.VoucherHeading != "" {
			text(clip(d.VoucherHeading, Width))
		}
		for _, v := range d.Vouchers {
			var vb strings.Builder
			writeVoucherText(&vb, func(s string) { vb.WriteString(centred(s) + "\n") }, v)
			for _, row := range strings.Split(strings.TrimSuffix(vb.String(), "\n"), "\n") {
				text(row)
			}
			if v.Void == "" && barcodeEncodable(v.Code) {
				rows = append(rows, PaperRow{Kind: PaperVoucherBarcode, Code: v.Code})
			}
		}
		rule()
	}
	if d.Barcode != "" {
		text("")
		rows = append(rows, PaperRow{Kind: PaperBarcode, Text: centred(barcodePlaceholder), Code: d.Barcode})
		center(d.Barcode)
	}
	// The TSE QR has no plain-text form (see RenderText); a screen draws it
	// where Render prints it: after the barcode, before the tracking block.
	if len(d.TSEQR) > 0 {
		rows = append(rows, PaperRow{Kind: PaperTSEQR})
	}
	if d.TrackingURL != "" {
		text("")
		if d.TrackingCaption != "" {
			center(d.TrackingCaption)
		}
		rows = append(rows, PaperRow{Kind: PaperTrackingQR, Code: d.TrackingURL})
		for _, row := range wrapRunes(d.TrackingURL, Width) {
			center(row)
		}
	}
	if len(d.Footer) > 0 {
		text("")
		for _, f := range d.Footer {
			center(f)
		}
	}
	if trs := testLineRows(d.TestLine); trs != nil {
		text("")
		for _, r := range trs {
			strong(r)
		}
	}
	return rows
}

// PaperString joins the rows a plain-text printer prints, one per line — the
// same string RenderText returns.
func PaperString(rows []PaperRow) string {
	var b strings.Builder
	for _, r := range rows {
		if r.InText() {
			b.WriteString(r.Text + "\n")
		}
	}
	return b.String()
}
