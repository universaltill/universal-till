package pages

import (
	"context"
	"encoding/base64"
	"html"
	"html/template"
	"strings"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/print"
)

// receiptPaperExtras is what the paper rows cannot carry as text: the
// images a screen draws where the printer draws rasters.
type receiptPaperExtras struct {
	// LogoURL / LogoAlign: the designer's logo, drawn like the designer
	// preview does (above the text, or beside the shop name).
	LogoURL   string
	LogoAlign string
	// TSEQR / TrackingQR: PNG data URIs for the fiscal QR and the order
	// tracking QR; "" = the slot stays empty (the text rows still show the
	// tracking link).
	TSEQR      template.URL
	TrackingQR template.URL
}

// receiptPaperHTML draws a receipt document as the paper it prints on
// (owner 2026-12-16: "the receipt is not like the receipt designer"): the
// rows are print.RenderPaper's, the same rows RenderText — and so the
// designer preview and a plain-text printer — writes, in a fixed-width
// column. Only the barcode placeholder becomes real bars, and the QR slots
// become images. Every text is HTML-escaped. The paper is always
// left-to-right: its columns and amounts are laid out by character count.
func receiptPaperHTML(doc print.Doc, ex receiptPaperExtras) template.HTML {
	var b strings.Builder
	b.WriteString(receiptPaperStyle)
	b.WriteString(`<div class="receipt-paper" dir="ltr" data-testid="receipt-paper">`)
	if ex.LogoURL != "" {
		side := ex.LogoAlign == "left" || ex.LogoAlign == "right"
		if side && strings.TrimSpace(doc.StoreName) != "" {
			// Logo beside the name, as the designer preview and RasterBrand.
			b.WriteString(`<div class="receipt-paper-brand receipt-paper-brand--` + html.EscapeString(ex.LogoAlign) + `">`)
			b.WriteString(`<img class="receipt-paper-logo" src="` + html.EscapeString(ex.LogoURL) + `" alt="">`)
			b.WriteString(`<strong class="receipt-paper-name">` + html.EscapeString(doc.StoreName) + `</strong></div>`)
			doc.StoreName = ""
		} else {
			b.WriteString(`<div class="receipt-paper-logo-row"><img class="receipt-paper-logo" src="` + html.EscapeString(ex.LogoURL) + `" alt=""></div>`)
		}
	}
	inPre := false
	open := func() {
		if !inPre {
			b.WriteString(`<pre class="receipt-paper-text">`)
			inPre = true
		}
	}
	closePre := func() {
		if inPre {
			b.WriteString(`</pre>`)
			inPre = false
		}
	}
	for _, r := range print.RenderPaper(doc) {
		switch r.Kind {
		case print.PaperText:
			open()
			if r.Strong {
				b.WriteString(`<b>` + html.EscapeString(r.Text) + "</b>\n")
			} else {
				b.WriteString(html.EscapeString(r.Text) + "\n")
			}
		case print.PaperBarcode, print.PaperVoucherBarcode:
			svg := httpx.Code128SVG(r.Code)
			if svg == "" {
				if r.Kind == print.PaperBarcode { // keep the paper's placeholder row
					open()
					b.WriteString(html.EscapeString(r.Text) + "\n")
				}
				continue
			}
			closePre()
			b.WriteString(`<div class="receipt-paper-bars barcode">` + string(svg) + `</div>`)
		case print.PaperTSEQR:
			if ex.TSEQR != "" {
				closePre()
				b.WriteString(`<div class="receipt-paper-qr"><img src="` + html.EscapeString(string(ex.TSEQR)) + `" alt="" width="140" height="140"></div>`)
			}
		case print.PaperTrackingQR:
			if ex.TrackingQR != "" {
				closePre()
				b.WriteString(`<div class="receipt-paper-qr" data-testid="receipt-tracking-qr"><img src="` + html.EscapeString(string(ex.TrackingQR)) + `" alt="" width="160" height="160"></div>`)
			}
		}
	}
	closePre()
	b.WriteString(`</div>`)
	return template.HTML(b.String()) //nolint:gosec // every text above is html.EscapeString'd; SVG comes from httpx.Code128SVG
}

// receiptPaperStyle travels with every paper, so any page showing one (the
// post-sale view, the journal) draws it the same: the designer preview's
// look (white paper, dashed edge, fixed-width text), centred and scaled to
// its column — 42 columns of ~0.6em need 25.2em, so the font follows the
// paper's own width (cqi), never above 1rem; the .8rem line is the
// fallback for a browser without container units. On paper (browser print)
// the edge and the scroll go.
const receiptPaperStyle = `<style>
.receipt-paper{container-type:inline-size;background:#fff;color:#111;border:1px dashed #d1d5db;padding:.8rem;margin-inline:auto;width:100%;max-width:28rem;box-sizing:border-box}
.receipt-paper-text{margin:0;font-family:ui-monospace,"SFMono-Regular",Menlo,Consolas,"Liberation Mono",monospace;font-size:.8rem;font-size:min(1rem,3.75cqi);line-height:1.3;white-space:pre;overflow-x:auto;color:inherit;background:transparent;border:0;padding:0}
.receipt-paper-text b{font-weight:700}
.receipt-paper-bars{text-align:center;margin-block:.2rem 0}
.receipt-paper-bars svg{max-width:100%;height:44px}
.receipt-paper-qr{text-align:center;margin-block:.3rem}
.receipt-paper-qr img{max-width:160px;width:60%;height:auto}
.receipt-paper-logo-row{text-align:center;margin-block-end:.4rem}
.receipt-paper-logo{max-width:9rem;max-height:4.5rem}
.receipt-paper-brand{display:flex;align-items:center;justify-content:space-between;gap:.8rem;margin-block-end:.4rem}
.receipt-paper-brand--right{flex-direction:row-reverse}
.receipt-paper-name{font-size:1.2rem;overflow-wrap:anywhere}
@media print{.receipt-paper{border:0;padding:0;max-width:none}.receipt-paper-text{overflow:visible}}
</style>`

// qrDataURI is a PNG data URI of payload, "" when it cannot be encoded.
func qrDataURI(payload string, size int) template.URL {
	if payload == "" {
		return ""
	}
	png, err := qrcode.Encode(payload, qrcode.Medium, size)
	if err != nil {
		return ""
	}
	return template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(png)) //nolint:gosec // our own PNG
}

// receiptPaperForSale is the paper of a completed sale exactly as it prints
// (customerReceiptDoc: the shop's language, or a self-order customer's), for
// the screen. ok is false when the document cannot be built; the caller
// then falls back to the older on-screen card rather than showing nothing.
func receiptPaperForSale(ctx context.Context, d *common.Deps, receiptNo, customerLocale string) (template.HTML, print.Doc, bool) {
	doc, err := customerReceiptDoc(ctx, d, receiptNo, customerLocale)
	if err != nil {
		return "", print.Doc{}, false
	}
	rd := receiptDesignFromSettings(ctx, d)
	ex := receiptPaperExtras{LogoURL: receiptLogoURL(rd), LogoAlign: rd.LogoAlign}
	if len(doc.TSEQR) > 0 {
		repo := data.NewPOSRepo(d.Db)
		if sale, found, _ := repo.GetSaleDetail(ctx, receiptNo); found {
			if ev, ok, evErr := repo.GetFiscalReceiptEvidence(ctx, sale.ID); evErr == nil && ok {
				ex.TSEQR = qrDataURI(ev.QRPayload, 140)
			}
		}
	}
	if doc.TrackingURL != "" {
		ex.TrackingQR = qrDataURI(doc.TrackingURL, 160)
	}
	return receiptPaperHTML(doc, ex), doc, true
}

// withSalePaper puts the sale's paper on the post-sale screen in place of
// the older receipt card (owner 2026-12-16): the same document the printer
// prints, built from the shop's receipt designer settings. A self-order
// customer's own language (ut-docs#4730) becomes the browser-print copy,
// as the thermal print uses it. If the document cannot be built, the view
// model is left unchanged and the older card renders.
func withSalePaper(ctx context.Context, d *common.Deps, receiptNo, customerLocale string) receiptOpt {
	return func(m map[string]any) {
		screen, _, ok := receiptPaperForSale(ctx, d, receiptNo, "")
		if !ok {
			return
		}
		m["Paper"] = screen
		if customerLocale == "" || customerLocale == httpx.DefaultLocale() || !httpx.InstalledLocale(customerLocale) {
			return
		}
		if cp, _, cok := receiptPaperForSale(ctx, d, receiptNo, customerLocale); cok && cp != screen {
			m["PrintCopy"] = cp
			m["PrintCopyLocale"] = customerLocale
			m["PrintCopyDir"] = "ltr" // the paper is always left-to-right
		}
	}
}

// journalReceiptPaper is the journal's "Receipt as printed" panel: the same
// paper as the post-sale screen; "" where customer documents are
// suppressed (ADR-0124) or the document cannot be built.
func journalReceiptPaper(ctx context.Context, d *common.Deps, receiptNo string) template.HTML {
	if customerDocumentsSuppressed(ctx, d) {
		return ""
	}
	h, _, ok := receiptPaperForSale(ctx, d, receiptNo, "")
	if !ok {
		return ""
	}
	return h
}
