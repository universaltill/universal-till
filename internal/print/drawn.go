package print

import (
	"bytes"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"unicode"

	"github.com/universaltill/universal-till/internal/print/textraster"
)

// The drawn layout (ADR-0294): the same sections as Render, in the same
// order, with text drawn into a picture and the logo, barcode, QR blocks,
// drawer kick and cut left as printer commands. Every label and amount is its
// own cell, so nothing in a name can move or reorder an amount.

// drawnStyle is one kind of row: its text and its line pitch in dots.
type drawnStyle struct {
	text  textraster.Style
	pitch int
}

var (
	drawnBody  = drawnStyle{textraster.Style{Px: 24, Weight: textraster.Regular}, 36}
	drawnBold  = drawnStyle{textraster.Style{Px: 24, Weight: textraster.Bold}, 36}
	drawnShop  = drawnStyle{textraster.Style{Px: 44, Weight: textraster.Bold}, 64}
	drawnOrder = drawnStyle{textraster.Style{Px: 48, Weight: textraster.Bold}, 68}
)

const (
	drawnRulePitch = 12
	drawnCellGap   = 16    // least space between a label and its amount
	drawnMinLabel  = 96    // a narrower label column gets its own rows instead
	drawnSubIndent = 24    // Line.Sub, like subIndent
	drawnMaxRows   = 16000 // two metres of paper; beyond it, print as text
)

var errDrawnTooTall = errors.New("drawn job is longer than 2 m of paper")

// newEngine is replaced by tests that force a drawing failure.
var newEngine = textraster.New

// drawing builds one drawn job. The first failure is kept in err and every
// later step does nothing.
type drawing struct {
	out    bytes.Buffer
	engine *textraster.Engine
	canvas *textraster.Canvas
	rtl    bool
	rows   int // dot rows already flushed
	err    error
}

// renderDrawn draws d on paper width dots wide.
func renderDrawn(d Doc, width int) (job []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			// Only a runtime error's message is known to hold no receipt text.
			if re, ok := r.(runtime.Error); ok {
				job, err = nil, fmt.Errorf("drawing panicked: %v", re)
				return
			}
			job, err = nil, fmt.Errorf("drawing panicked: %T", r)
		}
	}()
	engine, err := newEngine()
	if err != nil {
		return nil, err
	}
	d = paperDoc(d) // ut-docs#5847: control characters never reach the layout
	// paperDoc leaves the order number to encodeText, which we do not use.
	d.OrderNo, d.OrderLabel = paperText(d.OrderNo), paperText(d.OrderLabel)

	p := &drawing{engine: engine, canvas: textraster.NewCanvas(width), rtl: d.RTL}
	p.out.Write(cmdInit)
	if cmd := codepageSelectCmd(d.Charset); cmd != nil {
		p.out.Write(cmd)
	}
	if d.KickDrawer {
		p.out.Write(DrawerKickBytes(d.DrawerPin))
	}
	p.out.Write(cmdAlignLeft)
	p.doc(d)
	p.flush()
	p.out.Write(cmdFeedCut)
	if p.err != nil {
		return nil, p.err
	}
	return p.out.Bytes(), nil
}

func (p *drawing) doc(d Doc) {
	switch {
	case len(d.Brand) > 0:
		p.native(func() {
			p.out.Write(d.Brand)
			p.out.WriteByte('\n')
		})
	case len(d.Logo) > 0:
		p.centredRaster(d.Logo)
	}
	if len(d.Brand) == 0 {
		p.centre(d.StoreName, drawnShop)
	}
	for _, h := range d.Header {
		p.centre(h, drawnBody)
	}
	p.centre(d.TestLine, drawnBold)
	if no := strings.TrimSpace(d.OrderNo); no != "" {
		p.centre(d.OrderLabel, drawnBody)
		p.centre(no, drawnOrder)
	}
	p.rule()
	for _, m := range d.Meta {
		p.plain(m)
	}
	p.rule()
	for _, l := range d.Lines {
		p.saleLine(l)
	}
	p.rule()

	for _, t := range d.Totals {
		st := drawnBody
		if t.Strong {
			st = drawnBold
		}
		p.pair(t.Label, p.base(t.Label), t.Amount, st)
	}
	if len(d.Payments) > 0 {
		p.blank()
		for _, kv := range d.Payments {
			p.pair(kv.Label, p.base(kv.Label), kv.Amount, drawnBody)
		}
	}
	if len(d.PaymentSlip) > 0 {
		p.blank()
		for _, l := range d.PaymentSlip {
			p.plain(l)
		}
	}
	if len(d.Vouchers) > 0 {
		p.blank()
		p.rule()
		p.start(d.VoucherHeading, drawnBold, 0)
		for _, v := range d.Vouchers {
			p.voucher(v)
		}
		p.rule()
	}
	if d.Barcode != "" {
		p.blank()
		p.native(func() {
			p.out.Write(cmdAlignMid)
			barcode(&p.out, d.Barcode)
		})
	}
	if len(d.TSEQR) > 0 {
		p.blank()
		p.centredRaster(d.TSEQR)
	}
	if len(d.TrackingQR) > 0 {
		p.blank()
		p.centre(d.TrackingCaption, drawnBody)
		p.centredRaster(d.TrackingQR)
	}
	if len(d.Footer) > 0 {
		p.blank()
		for _, f := range d.Footer {
			if isRuleText(f) {
				p.rule()
				continue
			}
			p.centre(f, drawnBody)
		}
	}
	if strings.TrimSpace(d.TestLine) != "" {
		p.blank()
		p.centre(d.TestLine, drawnBold)
	}
}

// saleLine draws "qty × name" and its amount. The quantity and the name sit in
// their own isolates, so neither can rearrange the other: without them
// "2 x Latte" on a right-to-left line reads "x Latte 2".
func (p *drawing) saleLine(l Line) {
	label := l.Name
	base := p.base(label)
	if l.Qty != "" && l.Qty != "1" {
		times := " x "
		if p.rtl {
			times, base = " × ", textraster.BaseRTL
		}
		label = "\u2066" + balanceIsolates(l.Qty) + "\u2069" + times + "\u2068" + keepNumberOrder(balanceIsolates(l.Name)) + "\u2069"
		if !p.rtl {
			base = p.base(label)
		}
	}
	p.pair(label, base, l.Amount, drawnBody)
	p.start(l.Sub, drawnBody, drawnSubIndent)
}

// voucher mirrors writeVoucherESC.
func (p *drawing) voucher(v VoucherBlock) {
	p.blank()
	p.pair(v.Label, p.base(v.Label), v.Amount, drawnBody)
	p.start(v.Holder, drawnBody, 0)
	p.start(v.Balance, drawnBody, 0)
	if v.BalanceAmount != "" {
		p.pair(v.BalanceLabel, p.base(v.BalanceLabel), v.BalanceAmount, drawnBody)
	}
	p.centre(v.Void, drawnBody)
	if v.Void == "" && barcodePrintable(v.Code) {
		p.native(func() {
			p.out.Write(cmdAlignMid)
			barcode(&p.out, v.Code)
		})
		return
	}
	p.centre(v.Code, drawnBody)
}

// base is the direction of a text cell: a cell with no Arabic letter (a date,
// a phone number, a card ending) keeps left-to-right order.
func (p *drawing) base(s string) textraster.Base {
	if !strings.ContainsFunc(s, func(r rune) bool { return isArabic(r) && unicode.IsLetter(r) }) {
		return textraster.BaseLTR
	}
	if p.rtl {
		return textraster.BaseRTL
	}
	return textraster.BaseFirstStrong
}

func (p *drawing) layout(s string, st drawnStyle, base textraster.Base, width int) []textraster.Line {
	if p.err != nil {
		return nil
	}
	lines, err := p.engine.Layout(s, st.text, base, width)
	if err != nil {
		p.err = err
	}
	return lines
}

// row reserves a row of pitch dots and returns its top; ok is false once the
// job has failed.
func (p *drawing) row(pitch int) (top int, ok bool) {
	if p.err == nil && p.rows+p.canvas.Height()+pitch > drawnMaxRows {
		p.err = errDrawnTooTall
	}
	if p.err != nil {
		return 0, false
	}
	return p.canvas.Advance(pitch), true
}

// startX and endX place a cell width dots wide at the reading start or end of
// the paper, indent dots in.
func (p *drawing) startX(width, indent int) int {
	if p.rtl {
		return p.canvas.Width() - indent - width
	}
	return indent
}

func (p *drawing) endX(width int) int {
	if p.rtl {
		return 0
	}
	return p.canvas.Width() - width
}

func (p *drawing) draw(ln textraster.Line, x, top int, st drawnStyle) {
	p.engine.Draw(p.canvas, ln, x, top+st.pitch*7/10)
}

// centre draws s centred, wrapped; empty text draws nothing.
func (p *drawing) centre(s string, st drawnStyle) {
	for _, ln := range p.layout(keepNumberOrder(s), st, p.base(s), p.canvas.Width()) {
		if top, ok := p.row(st.pitch); ok {
			p.draw(ln, (p.canvas.Width()-ln.Width)/2, top, st)
		}
	}
}

// start draws s from the reading start edge, wrapped.
func (p *drawing) start(s string, st drawnStyle, indent int) {
	for _, ln := range p.layout(keepNumberOrder(s), st, p.base(s), p.canvas.Width()-indent) {
		if top, ok := p.row(st.pitch); ok {
			p.draw(ln, p.startX(ln.Width, indent), top, st)
		}
	}
}

// plain is a Meta or payment-slip row; a row of dashes is a rule.
func (p *drawing) plain(s string) {
	if isRuleText(s) {
		p.rule()
		return
	}
	p.start(s, drawnBody, 0)
}

func isRuleText(s string) bool {
	s = strings.TrimSpace(s)
	return s != "" && strings.Trim(s, "-") == ""
}

// paperOrder keeps an amount's parts in the order they are written.
// FormatMoneyPaper builds it for paper read left to right, but the bidi rules
// would move a number written after an Arabic currency sign to its other side;
// each part in its own left-to-right isolate stays where it is.
func paperOrder(amount string) string {
	if !strings.ContainsFunc(amount, isArabic) {
		return amount
	}
	parts := strings.Split(amount, " ")
	for i, part := range parts {
		if part != "" {
			parts[i] = "\u2066" + balanceIsolates(part) + "\u2069"
		}
	}
	return strings.Join(parts, " ")
}

// pair draws a label and its amount. The amount keeps its paper order
// (paperOrder) and stays on the first row; a long label wraps in the room beside
// it. An amount too wide to share a row takes its own rows after the label.
func (p *drawing) pair(label string, base textraster.Base, amount string, st drawnStyle) {
	paper := p.canvas.Width()
	amounts := p.layout(paperOrder(amount), st, textraster.BaseLTR, paper)
	room := paper
	if len(amounts) == 1 {
		room = paper - amounts[0].Width - drawnCellGap
	}
	shared := len(amounts) == 1 && room >= drawnMinLabel
	if !shared {
		room = paper
	}
	labels := p.layout(keepNumberOrder(label), st, base, room)
	rows := len(labels)
	if shared {
		rows = max(rows, 1)
	}
	for i := range rows {
		top, ok := p.row(st.pitch)
		if !ok {
			return
		}
		if i < len(labels) {
			p.draw(labels[i], p.startX(labels[i].Width, 0), top, st)
		}
		if i == 0 && shared {
			p.draw(amounts[0], p.endX(amounts[0].Width), top, st)
		}
	}
	if !shared {
		for _, ln := range amounts {
			if top, ok := p.row(st.pitch); ok {
				p.draw(ln, p.endX(ln.Width), top, st)
			}
		}
	}
	if len(labels) == 0 && len(amounts) == 0 {
		p.blank()
	}
}

func (p *drawing) blank() { p.row(drawnBody.pitch) }

func (p *drawing) rule() {
	if top, ok := p.row(drawnRulePitch); ok {
		p.canvas.Fill(0, top+drawnRulePitch/2-1, p.canvas.Width(), 2)
	}
}

// flush sends the picture drawn so far.
func (p *drawing) flush() {
	rasterBands(&p.out, p.canvas)
	p.rows += p.canvas.Height()
	p.canvas.Reset()
}

// native sends printer commands between two parts of the picture and leaves
// the printer left-aligned for the next band.
func (p *drawing) native(write func()) {
	p.flush()
	write()
	p.out.Write(cmdAlignLeft)
}

func (p *drawing) centredRaster(block []byte) {
	p.native(func() {
		p.out.Write(cmdAlignMid)
		p.out.Write(block)
		p.out.WriteByte('\n')
	})
}

// balanceIsolates drops isolate characters without a partner, so a name cannot
// close or leave open the isolate put around it.
func balanceIsolates(s string) string {
	runes := []rune(s)
	drop := make([]bool, len(runes))
	var open []int
	for i, r := range runes {
		switch r {
		case '\u2066', '\u2067', '\u2068':
			open = append(open, i)
		case '\u2069':
			if len(open) == 0 {
				drop[i] = true
			} else {
				open = open[:len(open)-1]
			}
		}
	}
	for _, i := range open {
		drop[i] = true
	}
	if !slices.Contains(drop, true) {
		return s
	}
	var b strings.Builder
	for i, r := range runes {
		if !drop[i] {
			b.WriteRune(r)
		}
	}
	return b.String()
}
