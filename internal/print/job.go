package print

import (
	"slices"
	"strings"

	"github.com/universaltill/universal-till/internal/logging"
)

// RenderJob produces the bytes a thermal printer is sent for d (ADR-0294). A
// job holding Arabic-script text is drawn on the till as a picture, because
// printers cannot join the letters or order the line; every other job is
// exactly Render(d). If drawing fails the job prints on the text path: a poor
// receipt beats no receipt.
func RenderJob(d Doc) []byte {
	if !needsDrawing(d) {
		return Render(d)
	}
	job, err := renderDrawn(d, rasterMaxWidth)
	if err != nil {
		// The error never carries the receipt's text: it can hold a
		// customer's name.
		logging.L().Warnf("print: could not draw the job, sending it as text: %v", err)
		return Render(d)
	}
	return job
}

// needsDrawing reports whether any text Render would print holds an
// Arabic-script character. It looks at characters only, never at a country or
// a language (ADR-0121 §11).
func needsDrawing(d Doc) bool {
	if d.TextOnly {
		return false
	}
	has := func(ss ...string) bool {
		return slices.ContainsFunc(ss, func(s string) bool { return strings.ContainsFunc(s, isArabic) })
	}
	if len(d.Brand) == 0 && has(d.StoreName) {
		return true
	}
	if has(d.TestLine) || has(d.Header...) || has(d.Meta...) || has(d.PaymentSlip...) || has(d.Footer...) {
		return true
	}
	if strings.TrimSpace(d.OrderNo) != "" && has(d.OrderNo, d.OrderLabel) {
		return true
	}
	for _, l := range d.Lines {
		if has(l.Name, l.Qty, l.Amount, l.Sub) {
			return true
		}
	}
	for _, kvs := range [][]KV{d.Totals, d.Payments} {
		for _, kv := range kvs {
			if has(kv.Label, kv.Amount) {
				return true
			}
		}
	}
	if len(d.Vouchers) > 0 && has(d.VoucherHeading) {
		return true
	}
	for _, v := range d.Vouchers {
		if has(v.Label, v.Amount, v.Holder, v.Balance, v.BalanceLabel, v.BalanceAmount, v.Code, v.Void) {
			return true
		}
	}
	return len(d.TrackingQR) > 0 && has(d.TrackingCaption)
}

// isArabic reports a character of the Arabic script blocks. Two code points
// inside them draw nothing and never trigger: U+061C (the Arabic letter mark,
// a bidi mark) and U+FEFF (the byte-order mark, which imported catalogues
// carry).
func isArabic(r rune) bool {
	switch {
	case r == 0x061c || r == 0xfeff:
		return false
	case r >= 0x0600 && r <= 0x06ff, r >= 0x0750 && r <= 0x077f, r >= 0x08a0 && r <= 0x08ff:
		return true
	}
	return r >= 0xfb50 && r <= 0xfdff || r >= 0xfe70 && r <= 0xfefc
}
