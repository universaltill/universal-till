// Package print renders receipts to ESC/POS bytes and delivers them to a
// thermal printer (docs: architecture/receipt-printing.md). The document
// model is plain strings — callers format money and translate labels; this
// package stays dumb and byte-for-byte testable. Printing is never on the
// checkout critical path: callers fire it async and treat failure as a log
// line, not a sale blocker.
package print

import (
	"bytes"
	"strings"
	"unicode"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

// Width is the character width of an 80mm printer's default font.
const Width = 42

// Doc is one printable receipt.
type Doc struct {
	StoreName string
	Header    []string // address/contact lines, optional
	Meta      []string // receipt no, date, operator
	// OrderNo is the short, unprefixed order number a customer waits for
	// (ut-docs#6663). Printed centred under the store header in double
	// width and height, bold, under OrderLabel on a normal line; empty = no
	// block, byte-identical to before. The receipt number stays in Meta.
	OrderNo    string
	OrderLabel string // already-translated label above OrderNo
	// TestLine is the already-translated ADR-0204 test-shop line, printed
	// centred and bold under the header and again as the last row; empty =
	// byte-identical to before (ut-docs#8080).
	TestLine string
	Lines    []Line
	Totals   []KV // subtotal, tax, TOTAL (last is emphasised)
	Payments []KV
	Footer   []string
	// Barcode prints as CODE128 above the footer (receipt number — the
	// cashier scans it to open the sale for a refund). ASCII only.
	Barcode    string
	KickDrawer bool
	// DrawerPin selects the drawer-kick connector pin: 2 (default) or 5.
	// Any value other than 5 -- including the zero value, so every caller
	// that predates this setting (ut-docs#1136) keeps today's behaviour --
	// resolves to pin 2.
	DrawerPin int
	Charset   string // "utf8" (default), "ascii", "cp858", "win1250", "win1257", "win1253", or "win1254"
	// Logo is a pre-encoded GS v 0 raster block (RasterLogo), printed
	// centered above the store name when present.
	Logo []byte
	// Brand is the logo and the shop name drawn side by side as one raster
	// block (RasterBrand); when set it replaces Logo and the store name row.
	Brand []byte
	// TSEQR is a pre-encoded GS v 0 raster block (RasterLogo) of the fiscal
	// receipt QR (ut-docs#585/#1245) — since ut-docs#2880 encoding the
	// signer's own stored receipt.qr_payload (fiscal-sign-ask.md 1.10.0),
	// never a payload core builds — printed centered after the barcode and
	// before the footer when present. The name predates that generalisation.
	TSEQR []byte
	// TrackingQR is a pre-encoded GS v 0 raster block (RasterLogo) of the
	// customer order-tracking link (ut-docs#908, /o/{token}), printed
	// centred under TrackingCaption after the TSE QR and before the footer.
	// Empty = no block, byte-identical to before the field existed.
	TrackingQR []byte
	// TrackingCaption is the one-line, already-translated text printed
	// above TrackingQR (and, in RenderText, above TrackingURL); clipped to
	// Width. Printed only together with TrackingQR (Render) or TrackingURL
	// (RenderText), never on its own.
	TrackingCaption string
	// TrackingURL is the link TrackingQR encodes. Render never prints it
	// (the raster carries it); RenderText — which cannot show a raster —
	// prints it as text under the caption, so a plain-text receipt still
	// carries a link the customer can type.
	TrackingURL string
	// Vouchers are the gift vouchers this sale issued (ut-docs#4224),
	// printed under VoucherHeading after the payments: value, holder, and
	// the code as a CODE128 symbol (its HRI is the code text) so scanning
	// the receipt redeems it. Empty = no block, byte-identical to before.
	Vouchers       []VoucherBlock
	VoucherHeading string
	// VoucherSlipText is the shop's own text for the gift voucher slips
	// derived from this receipt (receipt.voucher_slip_text, ut-docs#6179),
	// one entry per line. Render/RenderText ignore it.
	VoucherSlipText []string
}

// VoucherBlock is one issued voucher, every field already formatted and
// translated by the caller.
type VoucherBlock struct {
	Label  string // "Gift voucher"
	Amount string // pre-formatted money
	Holder string // "For: Anna"; empty = no row
	// Balance is the voucher's balance after a top-up (ut-docs#4252),
	// pre-formatted with its label ("New balance £35.00"); empty = no row
	// (every newly issued voucher — its balance is its value). A slip
	// reprinted from the voucher's page uses BalanceLabel/BalanceAmount
	// instead (ut-docs#6044).
	Balance string
	// BalanceLabel/BalanceAmount print as one right-aligned row
	// ("Balance on <date>   10.00") when BalanceAmount is set; only the
	// label is ever clipped, so a long translation can't cut the amount.
	BalanceLabel, BalanceAmount string
	Code                        string
	// Void, when set, is the notice printed for a voided voucher; its code
	// then prints as text only, never as a scannable symbol.
	Void string
	// Slip marks a block that also gets a stand-alone hand-over slip when
	// printer.voucher_slip is on (ut-docs#4247 issued vouchers, #5793
	// top-ups). Render/RenderText ignore it; a block with Void set never
	// gets a slip.
	Slip bool
	// SlipDate is the pre-formatted date line of this block's stand-alone
	// slip ("Issued 13/11/2026" / "Topped up …", ut-docs#6179); "" = no line.
	// Render/RenderText ignore it: the receipt never prints it.
	SlipDate string
}

// Line is one sale line.
type Line struct {
	Name   string
	Qty    string // pre-formatted ("2" / "0.350 kg")
	Amount string // pre-formatted money
	// Sub is an optional second detail row printed indented under the
	// Name/Amount row (ut-docs#3337: an invoice line's unit price excl.
	// VAT and its VAT rate). Empty — every receipt and label caller —
	// renders byte-identical to before the field existed.
	Sub string
}

// KV is a label/amount pair right-aligned on one row.
type KV struct {
	Label  string
	Amount string
	Strong bool
}

// ESC/POS command sequences (Epson dialect — the de-facto standard).
var (
	cmdInit           = []byte{0x1b, 0x40}
	cmdAlignLeft      = []byte{0x1b, 0x61, 0x00}
	cmdAlignMid       = []byte{0x1b, 0x61, 0x01}
	cmdBoldOn         = []byte{0x1b, 0x45, 0x01}
	cmdBoldOff        = []byte{0x1b, 0x45, 0x00}
	cmdDoubleOn       = []byte{0x1d, 0x21, 0x11}
	cmdDoubleOff      = []byte{0x1d, 0x21, 0x00}
	cmdFeedCut        = []byte{0x1d, 0x56, 0x42, 0x03}       // feed 3 + partial cut
	cmdKickDrawer     = []byte{0x1b, 0x70, 0x00, 0x19, 0xfa} // ESC p 0 25 250 -- connector pin 2
	cmdKickDrawerPin5 = []byte{0x1b, 0x70, 0x01, 0x19, 0xfa} // ESC p 1 25 250 -- connector pin 5

	cmdBarcodeHeight  = []byte{0x1d, 0x68, 0x50} // GS h 80 dots
	cmdBarcodeHRI     = []byte{0x1d, 0x48, 0x02} // GS H print number below
	cmdBarcodeCode128 = []byte{0x1d, 0x6b, 0x49} // GS k 73 <len> <data>
)

// barcodeMaxDots is the printable dot width of the 80mm head, the only paper
// width the till supports (same as rasterMaxWidth).
const barcodeMaxDots = rasterMaxWidth

// barcodeEncodable reports whether code is printable ASCII, at most 60
// characters -- what a CODE128 code set B/C symbol can carry.
func barcodeEncodable(code string) bool {
	if code == "" || len(code) > 60 {
		return false
	}
	for _, r := range code {
		if r < 0x20 || r > 0x7e {
			return false
		}
	}
	return true
}

// code128Data builds the ESC/POS GS k 73 payload for a printable-ASCII code
// using code sets B and C with the fewest CODE128 symbols (ut-docs#4403).
// Set C carries a digit pair per symbol, sent as one byte 0-99; a set switch
// ({B / {C) costs a symbol, the starting set is free; ties prefer set B. A
// literal '{' in set B is sent as "{{". symbols counts the data symbols
// including switches, excluding start, check and stop.
func code128Data(code string) (data []byte, symbols int) {
	n := len(code)
	const inf = 1 << 20
	digitPair := func(i int) bool {
		return i+1 < n && code[i] >= '0' && code[i] <= '9' && code[i+1] >= '0' && code[i+1] <= '9'
	}
	// f[i][0] / f[i][1]: fewest symbols to encode code[i:] currently in set B / C.
	f := make([][2]int, n+2)
	stay := func(i int) (b, c int) { // cost without switching at i
		b = 1 + f[i+1][0]
		c = inf
		if digitPair(i) {
			c = 1 + f[i+2][1]
		}
		return b, c
	}
	for i := n - 1; i >= 0; i-- {
		b, c := stay(i)
		f[i][0] = min(b, 1+c)
		f[i][1] = min(c, 1+b)
	}
	inC := f[0][1] < f[0][0]
	if inC {
		data = append(data, '{', 'C')
	} else {
		data = append(data, '{', 'B')
	}
	for i := 0; i < n; {
		b, c := stay(i)
		if inC {
			if c <= 1+b {
				data = append(data, (code[i]-'0')*10+code[i+1]-'0')
				symbols++
				i += 2
				continue
			}
			data = append(data, '{', 'B')
			symbols++
			inC = false
			continue
		}
		if b <= 1+c {
			if code[i] == '{' {
				data = append(data, '{') // ESC/POS escape for a literal '{'
			}
			data = append(data, code[i])
			symbols++
			i++
			continue
		}
		data = append(data, '{', 'C')
		symbols++
		inC = true
	}
	return data, symbols
}

// barcodeHRIDots is one font-A character of the HRI line under the bars.
const barcodeHRIDots = 12

// barcodeModuleWidth picks the GS w module width for code: 2 when the symbol
// plus its 10X quiet zones fits barcodeMaxDots, else 1, else ok is false
// (ut-docs#4403). Modules = 11 per symbol (start, data, check) + 13 stop +
// 20 quiet zone. The HRI text must fit too, or the printer clips the code a
// customer would type.
func barcodeModuleWidth(code string) (width int, ok bool) {
	if !barcodeEncodable(code) || len(code)*barcodeHRIDots > barcodeMaxDots {
		return 0, false
	}
	_, symbols := code128Data(code)
	modules := 11*(symbols+2) + 13 + 20
	for _, w := range []int{2, 1} {
		if modules*w <= barcodeMaxDots {
			return w, true
		}
	}
	return 0, false
}

// barcodePrintable reports whether code is encodable AND its symbol fits the
// paper; false means print the code as text instead (ut-docs#4403).
func barcodePrintable(code string) bool {
	_, ok := barcodeModuleWidth(code)
	return ok
}

// barcode emits a CODE128 symbol for a printable-ASCII code, at the widest
// module width that fits the paper.
func barcode(b *bytes.Buffer, code string) {
	width, ok := barcodeModuleWidth(code)
	if !ok {
		return // unencodable or too wide -- skip rather than jam the printer
	}
	data, _ := code128Data(code)
	b.Write(cmdBarcodeHeight)
	if width == 1 {
		// Some printers (Epson TM-T88: n = 2-6) ignore GS w 1; set 2 first so
		// they print at 2, not ESC @'s default 3.
		b.Write([]byte{0x1d, 0x77, 0x02})
	}
	b.Write([]byte{0x1d, 0x77, byte(width)}) // GS w n
	b.Write(cmdBarcodeHRI)
	b.Write(cmdBarcodeCode128)
	b.WriteByte(byte(len(data)))
	b.Write(data)
	b.WriteByte('\n')
}

// testLineRows word-wraps the ADR-0204 test-shop line to Width rows; it never
// clips, so a long translation keeps its meaning. Empty = no rows.
func testLineRows(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	return wrapWords(s, Width)
}

// Render produces the full ESC/POS byte stream for a document.
func Render(d Doc) []byte {
	var b bytes.Buffer
	enc := func(s string) []byte { return encodeText(s, d.Charset) }
	line := func(s string) {
		b.Write(enc(s))
		b.WriteByte('\n')
	}

	b.Write(cmdInit)
	if cmd := codepageSelectCmd(d.Charset); cmd != nil {
		b.Write(cmd) // once per document, before any text (ut-docs#1243)
	}
	if d.KickDrawer {
		b.Write(DrawerKickBytes(d.DrawerPin))
	}

	b.Write(cmdAlignMid)
	switch {
	case len(d.Brand) > 0:
		// Logo and shop name side by side, drawn as one raster (RasterBrand).
		b.Write(cmdAlignLeft)
		b.Write(d.Brand)
		b.WriteByte('\n')
		b.Write(cmdAlignMid)
	case len(d.Logo) > 0:
		b.Write(d.Logo) // pre-encoded GS v 0 raster (RasterLogo)
		b.WriteByte('\n')
	}
	if strings.TrimSpace(d.StoreName) != "" && len(d.Brand) == 0 { // unnamed shop: no row, no gap (ut-docs#5773)
		b.Write(cmdDoubleOn)
		line(clip(d.StoreName, Width/2)) // double-width font halves the columns
		b.Write(cmdDoubleOff)
	}
	for _, h := range d.Header {
		line(clip(h, Width))
	}
	if rows := testLineRows(d.TestLine); rows != nil {
		b.Write(cmdBoldOn)
		for _, r := range rows {
			line(r)
		}
		b.Write(cmdBoldOff)
	}
	if no := strings.TrimSpace(d.OrderNo); no != "" {
		// The label sits on its own normal line: at double width a long
		// translated label would not fit beside the number.
		if l := strings.TrimSpace(d.OrderLabel); l != "" {
			line(clip(l, Width))
		}
		b.Write(cmdBoldOn)
		b.Write(cmdDoubleOn)
		line(clip(no, Width/2)) // double-width font halves the columns
		b.Write(cmdDoubleOff)
		b.Write(cmdBoldOff)
	}
	b.Write(cmdAlignLeft)
	line(strings.Repeat("-", Width))
	for _, m := range d.Meta {
		for _, row := range wrapRunes(m, Width) {
			line(row)
		}
	}
	line(strings.Repeat("-", Width))

	for _, l := range d.Lines {
		for _, row := range layoutLine(l) {
			line(row)
		}
	}
	line(strings.Repeat("-", Width))

	for _, t := range d.Totals {
		if t.Strong {
			b.Write(cmdBoldOn)
		}
		line(kvRow(t.Label, t.Amount))
		if t.Strong {
			b.Write(cmdBoldOff)
		}
	}
	if len(d.Payments) > 0 {
		line("")
		for _, p := range d.Payments {
			line(kvRow(p.Label, p.Amount))
		}
	}

	if len(d.Vouchers) > 0 {
		line("")
		line(strings.Repeat("-", Width))
		if d.VoucherHeading != "" {
			b.Write(cmdBoldOn)
			line(clip(d.VoucherHeading, Width))
			b.Write(cmdBoldOff)
		}
		for _, v := range d.Vouchers {
			writeVoucherESC(&b, line, v)
		}
		line(strings.Repeat("-", Width))
	}

	if d.Barcode != "" {
		line("")
		b.Write(cmdAlignMid)
		barcode(&b, d.Barcode)
		b.Write(cmdAlignLeft)
	}

	if len(d.TSEQR) > 0 {
		line("")
		b.Write(cmdAlignMid)
		b.Write(d.TSEQR) // pre-encoded GS v 0 raster (RasterLogo)
		b.WriteByte('\n')
		b.Write(cmdAlignLeft)
	}

	if len(d.TrackingQR) > 0 {
		line("")
		b.Write(cmdAlignMid)
		if d.TrackingCaption != "" {
			line(clip(d.TrackingCaption, Width))
		}
		b.Write(d.TrackingQR) // pre-encoded GS v 0 raster (RasterLogo)
		b.WriteByte('\n')
		b.Write(cmdAlignLeft)
	}

	if len(d.Footer) > 0 {
		line("")
		b.Write(cmdAlignMid)
		for _, f := range d.Footer {
			line(clip(f, Width))
		}
		b.Write(cmdAlignLeft)
	}

	if rows := testLineRows(d.TestLine); rows != nil {
		line("")
		b.Write(cmdAlignMid)
		b.Write(cmdBoldOn)
		for _, r := range rows {
			line(r)
		}
		b.Write(cmdBoldOff)
		b.Write(cmdAlignLeft)
	}

	b.Write(cmdFeedCut)
	return b.Bytes()
}

// writeVoucherESC writes one voucher block: value row, holder, balance and
// the centred CODE128 (or the code as text). Shared by the receipt and the
// stand-alone slip (ut-docs#4247) so there is one voucher layout.
func writeVoucherESC(b *bytes.Buffer, line func(string), v VoucherBlock) {
	line("")
	line(kvRow(v.Label, v.Amount))
	if v.Holder != "" {
		line(clip(v.Holder, Width))
	}
	if v.Balance != "" {
		line(clip(v.Balance, Width))
	}
	if v.BalanceAmount != "" {
		line(kvRow(v.BalanceLabel, v.BalanceAmount))
	}
	b.Write(cmdAlignMid)
	if v.Void != "" {
		line(clip(v.Void, Width))
	}
	if v.Void == "" && barcodePrintable(v.Code) {
		barcode(b, v.Code) // HRI prints the code text under the bars
	} else {
		for _, row := range wrapRunes(v.Code, Width) {
			line(row)
		}
	}
	b.Write(cmdAlignLeft)
}

// writeVoucherText is writeVoucherESC for the plain-text renderer.
func writeVoucherText(b *strings.Builder, center func(string), v VoucherBlock) {
	b.WriteString("\n" + kvRow(v.Label, v.Amount) + "\n")
	if v.Holder != "" {
		b.WriteString(clip(v.Holder, Width) + "\n")
	}
	if v.Balance != "" {
		b.WriteString(clip(v.Balance, Width) + "\n")
	}
	if v.BalanceAmount != "" {
		b.WriteString(kvRow(v.BalanceLabel, v.BalanceAmount) + "\n")
	}
	if v.Void != "" {
		center(v.Void)
	}
	// The code as text only: a plain-text printer can't draw the
	// symbol, and placeholder bars would print on a real receipt.
	for _, row := range wrapRunes(v.Code, Width) {
		center(row)
	}
}

// layoutLine renders one sale line: "qty x name" left, amount right; long
// names wrap onto their own row with the amount on the last row. The
// one-row/two-row threshold is measured in columns (displayWidth), not
// bytes -- Width tracks visible columns, and kvRow (which this calls for the
// one-row case) pads by displayWidth too, so a byte-based threshold here was
// inconsistent with what kvRow can actually fit on one row: a multi-byte
// label/amount pair (é/ö/ü/ß, ar/fa/tr text) sitting between the column and
// byte widths got routed to an unnecessary two-row fallback (ut-docs#438,
// ut-docs#4685).
func layoutLine(l Line) []string {
	label := l.Name
	if l.Qty != "" && l.Qty != "1" {
		label = l.Qty + " x " + l.Name
	}
	var rows []string
	if displayWidth(label)+1+displayWidth(l.Amount) <= Width {
		rows = []string{kvRow(label, l.Amount)}
	} else {
		rows = []string{clip(label, Width), kvRow("", l.Amount)}
	}
	// ut-docs#3337: the optional detail row, indented under the line and
	// word-wrapped (wrapWords), never clipped — it carries the unit price
	// and VAT rate, which must reach paper whole.
	if l.Sub != "" {
		for _, r := range wrapWords(l.Sub, Width-len(subIndent)) {
			rows = append(rows, subIndent+r)
		}
	}
	return rows
}

// subIndent prefixes every Line.Sub row.
const subIndent = "  "

// kvRow right-aligns amount against label on one fixed-width row. Padding is
// computed from displayWidth, not byte length or rune count — Width tracks
// visible columns: a byte-based calculation under-pads any label/amount
// containing a multi-byte character (£, ä/ö/ü/ß, ar/fa/tr text,
// ut-docs#376), and a rune count under-pads one carrying a ZWNJ or a
// combining mark (fa receipt.change carries a ZWNJ, ut-docs#4685).
func kvRow(label, amount string) string {
	space := Width - displayWidth(label) - displayWidth(amount)
	if space < 1 {
		label = clip(label, Width-displayWidth(amount)-1)
		space = 1
	}
	return label + strings.Repeat(" ", space) + amount
}

// wrapRunes splits s into rows of at most max columns (displayWidth),
// keeping every character: Meta lines carry fiscal evidence (a TSE
// signature is 88 base64 chars, a serial 64 hex chars) that must reach paper
// whole (ut-docs#2880). A hard wrap, not a word wrap — the evidence has no
// spaces to break at. Each cut is clip's, so a zero-width rune stays on the
// row of the character before it (ut-docs#4685).
func wrapRunes(s string, max int) []string {
	if max <= 0 || displayWidth(s) <= max {
		return []string{s}
	}
	rows := make([]string, 0, displayWidth(s)/max+1)
	for displayWidth(s) > max {
		head := clip(s, max)
		rows = append(rows, head)
		s = s[len(head):]
	}
	return append(rows, s)
}

// wrapWords splits s into rows of at most max columns, breaking at spaces
// so a figure like "20.00%" never splits mid-number; a single word longer
// than max falls back to wrapRunes' hard wrap. Every non-space character
// is kept.
func wrapWords(s string, max int) []string {
	if max <= 0 || displayWidth(s) <= max {
		return []string{s}
	}
	var rows []string
	cur := ""
	for _, w := range strings.Fields(s) {
		switch {
		case cur == "":
			cur = w
		case displayWidth(cur)+1+displayWidth(w) <= max:
			cur += " " + w
		default:
			rows = append(rows, cur)
			cur = w
		}
		if displayWidth(cur) > max {
			parts := wrapRunes(cur, max)
			rows = append(rows, parts[:len(parts)-1]...)
			cur = parts[len(parts)-1]
		}
	}
	if cur != "" {
		rows = append(rows, cur)
	}
	return rows
}

// clip truncates s to at most max columns (displayWidth), never bytes —
// Width tracks visible columns, and a byte-based cut can split a multi-byte
// UTF-8 character (any non-ASCII locale string: ä/ö/ü/ß, ar/fa/tr text)
// mid-char, producing invalid UTF-8 on the printer. Zero-width runes right
// after the last kept character stay with it, so a combining mark is never
// cut off its base (ut-docs#4685). max <= 0 clips to empty rather than
// panicking — a caller computing max from column arithmetic (kvRow's
// re-clip when a row overflows) can legitimately land at or below zero.
func clip(s string, max int) string {
	if max <= 0 {
		return ""
	}
	cols := 0
	for i, r := range s {
		if zeroWidth(r) {
			continue
		}
		if cols == max {
			return s[:i]
		}
		cols++
	}
	return s
}

// encodeText prepares a string for the printer. utf8 passes through (many
// modern thermals accept it); ascii strips diacritics and replaces anything
// unmappable with '?' so column math and cheap CP437 printers stay sane;
// cp858 transcodes to code page 858 (ut-docs#1243) so currency symbols
// (€ → 0xD5, £ → 0x9C) print correctly on single-byte-codepage printers,
// with the same per-rune '?' fallback as ascii for anything CP858 lacks.
// Whatever the charset, control runes (Cc, U+2028/9, U+202A-E) are replaced
// by one space each and invalid UTF-8 bytes by '?' first (paperText,
// ut-docs#5847): free text can never reach the printer as a command.
func encodeText(s, charset string) []byte {
	s = paperText(s) // ut-docs#5847: before every charset arm
	switch charset {
	case "ascii":
		t := transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
		folded, _, err := transform.String(t, s)
		if err != nil {
			folded = s
		}
		out := make([]byte, 0, len(folded))
		for _, r := range folded {
			if zeroWidth(r) {
				continue // takes no column in displayWidth, so prints nothing (ut-docs#4685)
			}
			if r < 0x20 || r > 0x7e {
				out = append(out, '?')
				continue
			}
			out = append(out, byte(r))
		}
		return out
	case "cp858":
		// Per-rune EncodeRune rather than CodePage858.NewEncoder(): the
		// encoder errors (or substitutes 0x1A) on an unmappable rune, and
		// this branch must degrade to a visible '?' per rune instead —
		// never error or corrupt the stream — matching the ascii branch.
		//
		// Two deliberate differences from the ascii branch, confirmed at
		// review (ut-docs#1243) and left as-is because cp858 is a
		// transcode, not a sanitiser:
		//   - Control runes (C0/DEL/C1, ...) never get here: encodeText
		//     replaces them with spaces for every charset before this
		//     switch (ut-docs#5847), so free text cannot inject a printer
		//     command or a forged line.
		//   - Turkish still degrades. CP858 covers Western European letters
		//     natively (é→0x82, ü→0x81, ß→0xe1), but it has no 'ş' and —
		//     unlike CP850 — no 'ı', whose 0xD5 slot is exactly what CP858
		//     gives up to gain '€'. The fold below turns those into 's'/'i'
		//     rather than '?', but a Turkish shop still wants a Turkish code
		//     page, which is why DefaultCharset never selects cp858 for one.
		//
		// ut-docs#1728 added the fold. Until then this arm went straight to
		// '?' for anything CP858 lacks, and its own comment justified that
		// as "acceptable for an OPT-IN option labelled Western Europe".
		// Making cp858 a default removes that premise: a German or UK shop
		// that was printing fine over UTF-8 would suddenly lose everyday
		// typography — 'œ' (Bœuf), the curly quotes and en-dashes Excel and
		// Word put in imported catalogs, '…', '•' — all of which CP858
		// genuinely cannot encode (verified against charmap.CodePage858).
		// Trading a broken currency symbol for a receipt full of '?' is not
		// a fix, so unmappable runes are now folded to their closest
		// CP858-representable form first and '?' is the last resort only.
		return encodeCharmap(s, charmap.CodePage858)
	// win1250/win1257/win1253 (ut-docs#1733): same per-rune-transcode-or-fold
	// shape as cp858 above, extending currency-symbol coverage to markets
	// CP858 cannot reach without losing their own alphabet. Unlike CP858,
	// each of these already natively encodes the everyday Word/Excel
	// typography (en/em dash, curly quotes, bullet, ellipsis — verified
	// against their own EncodeRune) that charmapPunctuationFold exists to patch, so
	// they reuse the same fold table only for what's left: 'œ'/'Œ' and the
	// rest of foldToCharmap's decomposition step.
	case "win1250":
		return encodeCharmap(s, charmap.Windows1250)
	case "win1257":
		return encodeCharmap(s, charmap.Windows1257)
	case "win1253":
		return encodeCharmap(s, charmap.Windows1253)
	// win1254 (ut-docs#1775, market:tr): same per-rune-transcode-or-fold shape
	// as win1250/1257/1253 above, added later for Turkish — natively encodes
	// the Turkish alphabet plus '€'/'£'. Unlike those three, it ALSO natively
	// encodes 'œ'/'Œ' and the rest of the Word/Excel typography
	// charmapPunctuationFold exists to patch (verified against
	// charmap.Windows1254.EncodeRune — Windows-1254 is built on the same
	// Western European base as Windows-1252). That narrows what the fold
	// path is FOR here, but does not retire it: an item name carrying a
	// Central European/Baltic letter this page lacks (č/ā/ž/ą/ė/ū/Ž, …) still
	// reaches foldToCharmap's NFKD decomposition step exactly as it does for
	// win1250/1257/1253, same as ĳ/Ĳ/ŀ/Ŀ/№ still reach the explicit
	// punctuation table — win1254 is missing those too (independent review
	// finding, ut-docs#1775). Only the everyday Word/Excel typography subset
	// (dashes/quotes/bullet/ellipsis/œ/Œ) skips the fold and encodes
	// natively; '?' remains the last resort for a script this page genuinely
	// can't represent (Arabic, Farsi, CJK, …), same as every other arm here.
	case "win1254":
		return encodeCharmap(s, charmap.Windows1254)
	default: // "utf8" and the zero value — raw pass-through, unchanged
		return []byte(s)
	}
}

// Encodable reports whether s prints under charset without any rune
// degrading to the '?' last resort. Callers that carry translated text onto
// a single-byte-code-page printer (e.g. kitchen tickets, ut-docs#261/#1733)
// use this to decide whether the printer's own charset can actually render a
// locale's translation, rather than assuming any restricted charset means
// "Latin-only" — win1253 (Greek) legitimately renders Greek, for example.
//
// Checked rune-by-rune against the real encode/fold logic, NOT by scanning
// encodeText's OUTPUT bytes for '?' (independent review finding, ut-docs#1733):
// a literal '?' already present in s — a perfectly ordinary character in a
// translated string — is not a degraded rune, and a caller can never tell
// the two apart from the output alone.
func Encodable(s, charset string) bool {
	for _, r := range s {
		if !runeEncodable(r, charset) {
			return false
		}
	}
	return true
}

func runeEncodable(r rune, charset string) bool {
	if paperControl(r) {
		return true // encodeText turns it into a space, never a '?' (ut-docs#5847)
	}
	if r == '\u200c' || r == '\u200d' {
		return true // dropped by every arm, never degraded (ut-docs#4685)
	}
	switch charset {
	case "ascii":
		return r >= 0x20 && r <= 0x7e
	case "cp858":
		return charmapRuneEncodable(r, charmap.CodePage858)
	case "win1250":
		return charmapRuneEncodable(r, charmap.Windows1250)
	case "win1257":
		return charmapRuneEncodable(r, charmap.Windows1257)
	case "win1253":
		return charmapRuneEncodable(r, charmap.Windows1253)
	case "win1254":
		return charmapRuneEncodable(r, charmap.Windows1254)
	default: // "utf8" and the zero value — raw pass-through, always encodable
		return true
	}
}

// charmapRuneEncodable mirrors encodeCharmap's own per-rune decision: r
// encodes if cp has it natively, or if foldToCharmap can fold it to
// something other than the bare '?' last resort (that single-byte 0x3F
// sentinel is the only value foldToCharmap ever returns for a rune it truly
// cannot represent — no successful punctuation substitution or NFKD
// decomposition ever collapses to it).
func charmapRuneEncodable(r rune, cp *charmap.Charmap) bool {
	if _, ok := cp.EncodeRune(r); ok {
		return true
	}
	folded := foldToCharmap(r, cp)
	return !(len(folded) == 1 && folded[0] == '?')
}

// encodeCharmap transcodes s to cp per-rune, folding anything cp cannot
// encode via foldToCharmap rather than erroring or corrupting the stream.
//
// s is NFC-composed first, so a decomposed accent (e + U+0301, as macOS
// file names carry) encodes as the page's own 'é', and a zero-width rune
// left over is dropped, not printed as '?': kvRow padded it as zero columns
// (displayWidth), and a '?' would push the row one column past Width
// (ut-docs#4685).
func encodeCharmap(s string, cp *charmap.Charmap) []byte {
	out := make([]byte, 0, len(s))
	for _, r := range norm.NFC.String(s) {
		if zeroWidth(r) {
			continue
		}
		if b, ok := cp.EncodeRune(r); ok {
			out = append(out, b)
			continue
		}
		out = append(out, foldToCharmap(r, cp)...)
	}
	return out
}

// codepageSelectCmd returns the ESC/POS code-page selection command for a
// charset, or nil when no selection is sent. utf8 and ascii keep today's
// behaviour of never touching the printer's code-page state. Page numbers are
// Epson's own published ESC t reference: 19 = PC858 (Euro variant of PC850),
// 45 = WPC1250, 47 = WPC1253, 48 = WPC1254, 51 = WPC1257 — the same printers
// that accept ESC t 19 also accept the Windows-125x pages, which is what
// makes ut-docs#1733's (and #1775's) fix possible without new hardware.
func codepageSelectCmd(charset string) []byte {
	switch charset {
	case "cp858":
		return []byte{0x1b, 0x74, 0x13}
	case "win1250":
		return []byte{0x1b, 0x74, 45}
	case "win1253":
		return []byte{0x1b, 0x74, 47}
	case "win1254":
		return []byte{0x1b, 0x74, 48}
	case "win1257":
		return []byte{0x1b, 0x74, 51}
	default:
		return nil
	}
}

// RenderText lays the document out exactly like Render but as plain text —
// the receipt designer's live preview shows what the printer will produce,
// with the barcode as a placeholder row.
func RenderText(d Doc) string {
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

// RenderLabelWithUnitPrice produces one product/shelf label (docs:
// receipt-printing.md § label printing): name, price big, barcode, cut.
// Callers concatenate copies. unitPrice is an optional extra line
// (ut-docs#3391, e.g. "£6.67 per kg" for a pre-packed item) printed at
// normal size under the double-size price — the price line only fits
// Width/2 characters, too few for both — and omitted entirely when "".
func RenderLabelWithUnitPrice(name, price, unitPrice, code, charset string) []byte {
	var b bytes.Buffer
	enc := func(s string) []byte { return encodeText(s, charset) }
	b.Write(cmdInit)
	if cmd := codepageSelectCmd(charset); cmd != nil {
		b.Write(cmd) // once per label, before any text (ut-docs#1243)
	}
	b.Write(cmdAlignMid)
	b.Write(enc(clip(name, Width)))
	b.WriteByte('\n')
	b.Write(cmdDoubleOn)
	b.Write(enc(clip(price, Width/2)))
	b.WriteByte('\n')
	b.Write(cmdDoubleOff)
	if unitPrice != "" {
		b.Write(enc(clip(unitPrice, Width)))
		b.WriteByte('\n')
	}
	if barcodePrintable(code) {
		barcode(&b, code)
	} else if code != "" {
		b.Write(enc(clip(code, Width))) // too wide for bars: keep the code as text
		b.WriteByte('\n')
	}
	b.Write(cmdAlignLeft)
	b.Write(cmdFeedCut)
	return b.Bytes()
}

// charmapPunctuationFold maps typography a single-byte code page has no slot
// for onto the plain ASCII a receipt can actually print. These are the
// characters that reach a receipt through ordinary content rather than
// through an exotic alphabet: Word/Excel autocorrect puts curly quotes and
// en-dashes into imported catalogs and footer text, so a till whose shop
// name or "thank you" line came from a spreadsheet hits them on every single
// sale. Shared across cp858/win1250/win1257/win1253/win1254 (ut-docs#1733,
// #1775) — CP858 is the only one of the five that actually needs most of
// these (the Windows 125x pages already natively encode dashes/quotes/
// bullet/ellipsis), but the table costs nothing to share and 'œ'/'Œ' and the
// rest of the decomposition step in foldToCharmap are missing from all five
// alike.
var charmapPunctuationFold = map[rune]string{
	'\u2010': "-", '\u2011': "-", '\u2012': "-", '\u2013': "-", // hyphen, non-breaking hyphen, figure dash, en dash
	'\u2014': "-", '\u2015': "-", '\u2212': "-", // em dash, horizontal bar, minus sign
	'\u2018': "'", '\u2019': "'", '\u201b': "'", '\u2032': "'", // curly single quotes, prime
	'\u201a': ",",
	'\u201c': "\"", '\u201d': "\"", '\u201e': "\"", '\u201f': "\"", '\u2033': "\"",
	'\u2022': "*", '\u2023': "*", '\u2043': "-", // bullets
	'\u2026': "...",
	'\u2039': "<", '\u203a': ">",
	'\u2044': "/", '\u2116': "No.",
	// Letters with no Unicode decomposition of their own. 'œ'/'Œ' are French
	// LETTERS, not typographic ligatures like 'ﬁ', so NFKD leaves them
	// untouched and the fold below can't reach them — "Bœuf" printed "B?uf"
	// until this row existed (independent review, ut-docs#1728 finding 6).
	'\u0153': "oe", '\u0152': "OE", // œ Œ
	'\u0133': "ij", '\u0132': "IJ", // ĳ Ĳ (Dutch)
	'\u0140': "l", '\u013f': "L", // ŀ Ŀ (Catalan)
	'\u00a0': " ", '\u2007': " ", '\u2009': " ", '\u200a': " ", // no-break, figure, thin, hair space
	'\u202f': " ", '\u205f': " ",
}

// foldToCharmap renders one rune cp cannot encode as the closest thing it
// can, in three escalating steps: an explicit punctuation substitution, then
// a compatibility decomposition with combining marks stripped (which turns
// 'œ'→"oe", 'ﬁ'→"fi", and any accented letter cp lacks into its base
// letter), then '?' as the visible last resort — the same last resort this
// arm has always had, just reached far less often (ut-docs#1728, generalized
// to any single-byte code page in ut-docs#1733).
func foldToCharmap(r rune, cp *charmap.Charmap) []byte {
	if sub, ok := charmapPunctuationFold[r]; ok {
		return []byte(sub)
	}
	t := transform.Chain(norm.NFKD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
	folded, _, err := transform.String(t, string(r))
	if err == nil && folded != "" && folded != string(r) {
		out := make([]byte, 0, len(folded))
		ok := true
		for _, fr := range folded {
			b, enc := cp.EncodeRune(fr)
			if !enc {
				ok = false
				break
			}
			out = append(out, b)
		}
		if ok {
			return out
		}
	}
	return []byte{'?'}
}
