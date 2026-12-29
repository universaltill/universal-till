package pages

import (
	"bytes"
	"errors"
	"fmt"
	"html"
	"html/template"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/universaltill/universal-till/internal/clock"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/imaging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/print"
)

// designFromForm reads UNSAVED designer values (live preview posts these).
func designFromForm(r *http.Request) receiptDesign {
	rd := receiptDesign{
		Footer: strings.TrimSpace(r.Form.Get("footer")),
		// ut-docs#6179: lenient — the preview never refuses; only Save does.
		VoucherSlipText: lenientVoucherSlipText(r.Form.Get("voucher_slip_text")),
		ShowSKU:         r.Form.Get("show_sku") == "on",
		ShowStaff:       r.Form.Get("show_staff") == "on",
		ShowCustomer:    r.Form.Get("show_customer") == "on",
		ShowTax:         r.Form.Get("show_tax") == "on",
		ShowBarcode:     r.Form.Get("show_barcode") == "on",
		ShowLogo:        r.Form.Get("show_logo") == "on",
		LogoAlign:       normaliseLogoAlign(r.Form.Get("logo_align")),
		ShowVAT:         r.Form.Get("show_vat") == "on",
		// ut-docs#908: explicit either way — the designer always shows the
		// effective value (default included) and saves what is ticked.
		ShowTrackingQR: r.Form.Get("show_tracking_qr") == "on",
	}
	for _, f := range []string{"header1", "header2", "header3"} {
		if v := strings.TrimSpace(r.Form.Get(f)); v != "" {
			rd.Header = append(rd.Header, v)
		}
	}
	return rd
}

// sampleTrackingURL is the designer's sample order-tracking link
// (ut-docs#908): a fixed, never-resolving URL (RFC 2606 .invalid), so the
// preview and `make docs-shots` stay byte-stable and no real token is ever
// minted for a sample ticket.
const sampleTrackingURL = "https://example.invalid/o/sample"

// sampleReceiptDoc builds the designer's example ticket from a design.
// The labels (receipt number, payment methods, change, subtotal, tax, total)
// and the tracking caption follow locale, built from the same keys and
// helpers as a real receipt; item names, SKUs, quantities and amounts are
// fixed demo content. Callers pass the shop locale (httpx.DefaultLocale()),
// as real receipts do (ut-docs#4331, #4199).
func sampleReceiptDoc(storeName string, rd receiptDesign, locale string) print.Doc {
	line := func(name, sku, qty, amount string) print.Line {
		if rd.ShowSKU && sku != "" {
			name += " [" + sku + "]"
		}
		return print.Line{Name: name, Qty: qty, Amount: amount}
	}
	doc := print.Doc{
		StoreName: storeName,
		Header:    rd.Header,
		RTL:       httpx.IsRTL(locale),
		// clock.Now (not time.Now) so this sample ticket's date is byte-stable
		// under `make docs-shots` (ut-docs#930); real wall-clock everywhere else.
		Meta: []string{fmt.Sprintf(httpx.T(locale, "receipt.paper.receipt_no"), "000000123"), httpx.FormatDateTimeLatin(clock.Now(), httpx.DefaultLocale())},
		Lines: []print.Line{
			line("Apples", "SKU-001", "2", "£4.32"),
			line("Orange Juice 1L"+sampleStaffSuffix(rd), "SKU-002", "1", "£2.64"),
		},
		Payments: []print.KV{{Label: receiptMethodLabel(locale, "cash"), Amount: "£10.00"}, {Label: httpx.T(locale, "receipt.change"), Amount: "£3.04"}},
		// Card #8468 (tester round 3): every sale prints its order number
		// under the shop name (print_api.go, ADR-0259), so the sample shows
		// one too, with the same label: preview and real receipt are equal.
		OrderNo:    "42",
		OrderLabel: strings.TrimSpace(fmt.Sprintf(httpx.T(locale, "receipt.paper.order_no"), "")),
	}
	if rd.ShowTax {
		doc.Totals = []print.KV{
			{Label: httpx.T(locale, "basket.subtotal"), Amount: "£5.80"},
			{Label: httpx.T(locale, "basket.tax"), Amount: "£1.16"},
		}
	}
	doc.Totals = append(doc.Totals, print.KV{Label: httpx.T(locale, "receipt.paper.total"), Amount: "£6.96", Strong: true})
	if rd.ShowBarcode {
		doc.Barcode = "000000123"
	}
	if rd.ShowTrackingQR {
		doc.TrackingCaption = httpx.T(locale, "receipt.tracking.caption")
		doc.TrackingURL = sampleTrackingURL
		if png, err := qrcode.Encode(sampleTrackingURL, qrcode.Medium, 240); err == nil {
			doc.TrackingQR = print.RasterLogo(png)
		}
	}
	if rd.Footer != "" {
		doc.Footer = []string{rd.Footer}
	}
	if v := receiptVATLine(rd, locale); v != "" {
		doc.Footer = append(doc.Footer, v)
	}
	if rd.ShowCustomer {
		// A made-up customer, so the box visibly does something (like the staff suffix).
		doc.Meta = append(doc.Meta, "Sam Taylor", "12 Example Road", "Sampletown", "AB1 2CD")
	}
	return doc
}

// sampleVoucherSlip is the designer's example gift voucher slip
// (ut-docs#6179): fixed demo content like the sample receipt's amounts; the
// date uses clock.Now so `make docs-shots` stays byte-stable.
func sampleVoucherSlip(storeName string, rd receiptDesign, locale string) print.VoucherSlip {
	return print.VoucherSlip{
		StoreName: storeName,
		Header:    rd.Header,
		Voucher:   print.VoucherBlock{Label: httpx.T(locale, "catalog.item_type.gift_voucher"), Amount: "£25.00", Code: "GV-SAMPLE", Slip: true},
		Date:      fmt.Sprintf(httpx.T(locale, "receipt.vouchers.issued_on"), httpx.FormatDateLatin(clock.Now(), locale)),
		Text:      voucherSlipLines(rd.VoucherSlipText),
	}
}

// designerPreview is the live preview text: the sample receipt and, once the
// shop has typed slip text, the sample gift voucher slip under it. With no
// text it is the receipt alone, byte-identical to before ut-docs#6179.
func designerPreview(storeName string, rd receiptDesign, locale string) string {
	if rd.ShowLogo && rd.LogoAlign != "center" && rd.LogoAlign != "" && strings.TrimSpace(storeName) != "" && receiptLogoExists() {
		storeName = "" // the name is drawn beside the logo above the preview
	}
	out := print.RenderText(sampleReceiptDoc(storeName, rd, locale))
	if rd.VoucherSlipText != "" {
		out += "\n" + print.RenderVoucherSlipText(sampleVoucherSlip(storeName, rd, locale))
	}
	// A browser drops the leading spaces of the first line when htmx swaps
	// the text in; non-breaking spaces keep that line centred like the rest.
	return keepLeadingSpaces(out)
}

// designerPreviewHTML is designerPreview for the page: the same text, HTML
// escaped, with the rows the paper draws bold (shop name, order number,
// total; print.RenderPaper's Strong rows) in <b>, as the receipt on screen
// after a sale draws them (card #8468). The text a reader sees is exactly
// designerPreview's.
func designerPreviewHTML(storeName string, rd receiptDesign, locale string) template.HTML {
	text := designerPreview(storeName, rd, locale)
	name := storeName
	if rd.ShowLogo && rd.LogoAlign != "center" && rd.LogoAlign != "" && strings.TrimSpace(storeName) != "" && receiptLogoExists() {
		name = ""
	}
	strong := map[string]bool{}
	for _, r := range print.RenderPaper(sampleReceiptDoc(name, rd, locale)) {
		if r.Kind == print.PaperText && r.Strong {
			strong[strings.TrimSpace(r.Text)] = true
		}
	}
	lines := strings.Split(text, "\n")
	var b strings.Builder
	for i, l := range lines {
		if i > 0 {
			b.WriteByte('\n')
		}
		esc := html.EscapeString(l)
		if t := strings.Trim(l, " \u00a0"); t != "" && strong[t] {
			// keep the leading spaces outside the bold, as on paper
			lead := l[:len(l)-len(strings.TrimLeft(l, " \u00a0"))]
			esc = html.EscapeString(lead) + "<b>" + html.EscapeString(strings.TrimLeft(l, " \u00a0")) + "</b>"
		}
		b.WriteString(esc)
	}
	return template.HTML(b.String()) // #nosec G203 -- every piece escaped above
}

// keepLeadingSpaces turns the leading spaces of s into non-breaking spaces.
func keepLeadingSpaces(s string) string {
	trimmed := strings.TrimLeft(s, " ")
	return strings.Repeat("\u00a0", len(s)-len(trimmed)) + trimmed
}

// registerReceiptDesigner mounts the designer page, live preview, save and
// test print (docs: architecture/receipt-designer.md, G29).
//
// ut-docs#870: /api/receipt-designer/save and /api/receipt-designer/logo are
// mutating + audit-writing (same shape as the sites ut-docs#866 wired onto
// checkOrElevate), but stay on the flat canPerform gate below — they're only
// reachable from GET /receipt-designer, itself a flat-denied full-page
// redirect (not an HTMX form checkOrElevate's in-place dialog can attach
// to). Wiring the POST endpoints alone would offer a cashier an elevation
// dialog for a form they can never open. /logo also can't replay a
// multipart file upload through elevationHiddenField's hidden-<input>
// mechanism, so it needs its own design even once the page gate is solved.
func registerReceiptDesigner(mux *http.ServeMux, d *common.Deps) {
	posRepo := data.NewPOSRepo(d.Db)

	mux.HandleFunc("GET /receipt-designer", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			http.Redirect(w, r, "/settings", http.StatusSeeOther)
			return
		}
		rd := receiptDesignFromSettings(r.Context(), d)
		// The tracking box is greyed out while this till can show no
		// tracking link; the preview then has no block either.
		tracking := orderTrackingCloudBase(r.Context(), d) != ""
		preview := rd
		preview.ShowTrackingQR = rd.ShowTrackingQR && tracking
		header := make([]string, 3)
		copy(header, rd.Header)
		logoStat, logoErr := os.Stat(receiptLogoPath())
		logoV := int64(0)
		if logoErr == nil {
			logoV = logoStat.ModTime().Unix()
		}
		httpx.Render("ui/pages/receipt_designer.html", map[string]any{
			"title":     httpx.T(httpx.RequestLocale(r), "page.title.receipt_designer"),
			"theme":     d.ResolvedTheme(r),
			"menuItems": d.MenuSnapshot(),
			"D":         rd,
			"H1":        header[0], "H2": header[1], "H3": header[2],
			"HasLogo":           logoErr == nil,
			"ShopName":          shopNameOrEmpty(r.Context(), d),
			"LogoV":             logoV,
			"TrackingAvailable": tracking,
			"TrackingNote":      trackingQRNoteKey(r.Context(), d),
			"Preview":           designerPreviewHTML(shopNameOrEmpty(r.Context(), d), preview, httpx.DefaultLocale()),
			"SlipTextHint":      fmt.Sprintf(httpx.T(httpx.RequestLocale(r), "designer.receipt.voucher_slip_text_hint"), maxVoucherSlipTextLines, maxVoucherSlipTextRunes),
		})(w, r)
	})

	mux.HandleFunc("POST /api/receipt-designer/preview", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		_ = r.ParseForm()
		rd := designFromForm(r)
		rd.VATNumber = shopVATNumber(r.Context(), d)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(designerPreviewHTML(shopNameOrEmpty(r.Context(), d), rd, httpx.DefaultLocale())))
	})

	mux.HandleFunc("POST /api/receipt-designer/save", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		_ = r.ParseForm()
		// ut-docs#2979: the receipt design is shop-wide -- one batch through
		// the main till on an additional till, nothing written locally on a
		// refusal. The flat gate above is the whole authorization, so the
		// session user travels as an allowed actor (what an allowed
		// checkOrElevate would carry); the main till re-checks it.
		elev := elevationCheck{Outcome: allowed, ActorID: getSessionUserID(r)}
		// ut-docs#6179: the slip text is validated before anything is built
		// or sent, so a refusal saves nothing (not the header or footer
		// either) and an additional till never contacts the main till.
		slipText, slipErr := normalizeVoucherSlipText(r.Form.Get("voucher_slip_text"))
		if slipErr != nil {
			locale := httpx.ResolveLocale(w, r)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `<span class="muted">✗ %s</span>`, html.EscapeString(voucherSlipTextTooLongMsg(locale)))
			return
		}
		values := map[string]string{
			keyReceiptVoucherSlipText: slipText,
			keyReceiptHeader1:         strings.TrimSpace(r.Form.Get("header1")),
			keyReceiptHeader2:         strings.TrimSpace(r.Form.Get("header2")),
			keyReceiptHeader3:         strings.TrimSpace(r.Form.Get("header3")),
			keyReceiptFooter:          strings.TrimSpace(r.Form.Get("footer")),
			keyReceiptShowSKU:         fmt.Sprintf("%t", r.Form.Get("show_sku") == "on"),
			keyReceiptShowStaff:       fmt.Sprintf("%t", r.Form.Get("show_staff") == "on"),
			keyReceiptShowCustomer:    fmt.Sprintf("%t", r.Form.Get("show_customer") == "on"),
			keyReceiptShowTax:         fmt.Sprintf("%t", r.Form.Get("show_tax") == "on"),
			keyReceiptShowBarcode:     fmt.Sprintf("%t", r.Form.Get("show_barcode") == "on"),
			keyReceiptShowLogo:        fmt.Sprintf("%t", r.Form.Get("show_logo") == "on"),
			keyReceiptLogoAlign:       normaliseLogoAlign(r.Form.Get("logo_align")),
			keyReceiptShowVAT:         fmt.Sprintf("%t", r.Form.Get("show_vat") == "on"),
		}
		// ut-docs#908: saved explicitly, so the default
		// (receiptTrackingQRDefault) only applies until the first save —
		// but only while the box is live: it is disabled (never posted)
		// while this till can show no tracking link, and saving then must
		// keep the shop's stored choice (ut-docs#4260).
		if orderTrackingCloudBase(r.Context(), d) != "" {
			values[keyReceiptShowTrackingQR] = fmt.Sprintf("%t", r.Form.Get("show_tracking_qr") == "on")
		}
		if err := saveShopSettings(r.Context(), d, elev, values); err != nil {
			if respondSettingsSyncFragment(w, r, err) {
				return
			}
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "designer.receipt.save_failed", "designer", err)
			return
		}
		_ = posRepo.InsertAudit(r.Context(), nil, getSessionUserID(r), "settings", "receipt", "receipt_design_saved",
			nil, time.Now().UTC().Format(time.RFC3339), "")
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<span>✓ %s</span>`, httpx.T(locale, "designer.receipt.saved"))
	})

	// The uploaded logo as an image, for the on-screen receipt (ut-docs#7941
	// debug round): the same file the printer rasterises. 404 when none.
	mux.HandleFunc("GET /api/receipt-logo", func(w http.ResponseWriter, r *http.Request) {
		raw, err := os.ReadFile(receiptLogoPath())
		if err != nil || len(raw) == 0 {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", http.DetectContentType(raw))
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(raw)
	})

	// Logo upload (manager): PNG/JPEG/GIF, validated by actually encoding
	// it; remove=1 deletes. The raster prints only when show_logo is on.
	mux.HandleFunc("POST /api/receipt-designer/logo", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			common.LocalizedError(w, r, http.StatusBadRequest, "common.error.invalid_upload")
			return
		}
		if r.FormValue("remove") == "1" {
			receiptLogoMu.Lock()
			_ = os.Remove(receiptLogoPath())
			receiptLogoMu.Unlock()
			_ = posRepo.InsertAudit(r.Context(), nil, getSessionUserID(r), "settings", "receipt", "receipt_logo_removed",
				nil, time.Now().UTC().Format(time.RFC3339), "")
			fmt.Fprintf(w, `<span>✓ %s</span>`, httpx.T(locale, "designer.receipt.logo_removed"))
			return
		}
		file, _, err := r.FormFile("logo")
		if err != nil {
			common.LocalizedError(w, r, http.StatusBadRequest, "designer.receipt.logo_required")
			return
		}
		defer file.Close()
		src, err := io.ReadAll(io.LimitReader(file, 4<<20))
		if err != nil {
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `<span class="muted">✗ %s</span>`, httpx.T(locale, "designer.receipt.logo_invalid"))
			return
		}
		// A shop's own artwork is often 4096x4096 (ut-docs#7941): accept up to
		// that, scale it down to a receipt-sized PNG and store that, so print,
		// screen and backup all handle a small file. Re-encoding also drops
		// any metadata in the upload.
		raw, lerr := receiptLogoNormalise(src)
		if lerr != nil || print.RasterLogo(raw) == nil {
			w.WriteHeader(http.StatusUnprocessableEntity)
			key := "designer.receipt.logo_invalid"
			if errors.Is(lerr, imaging.ErrTooManyPixels) {
				key = "designer.receipt.logo_too_big"
			}
			fmt.Fprintf(w, `<span class="muted">✗ %s</span>`, httpx.T(locale, key))
			return
		}
		// The logo dir is never pre-created on a fresh install (unlike
		// item images, plugin uploads, and backups, which each MkdirAll
		// their own target dir) -- without this the FIRST logo upload
		// ever attempted on a new till fails with ENOENT.
		receiptLogoMu.Lock()
		defer receiptLogoMu.Unlock()
		if err := os.MkdirAll(filepath.Dir(receiptLogoPath()), 0o755); err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "designer.receipt.save_failed", "designer", err)
			return
		}
		if err := os.WriteFile(receiptLogoPath(), raw, 0o644); err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "designer.receipt.save_failed", "designer", err)
			return
		}
		_ = posRepo.InsertAudit(r.Context(), nil, getSessionUserID(r), "settings", "receipt", "receipt_logo_uploaded",
			map[string]any{"bytes": len(raw)}, time.Now().UTC().Format(time.RFC3339), "")
		fmt.Fprintf(w, `<span>✓ %s</span>`, httpx.T(locale, "designer.receipt.logo_saved"))
	})

	mux.HandleFunc("POST /api/receipt-designer/test", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		// ADR-0124 §3: the designer's test print is a receipt-shaped sample
		// with prices, so a suppressed market refuses it. The plain
		// printer test page (POST /api/print/test) stays available.
		if customerDocumentsSuppressed(r.Context(), d) {
			writeCustomerDocumentsRefused(w, r)
			return
		}
		_ = r.ParseForm()
		rd := designFromForm(r)
		rd.VATNumber = shopVATNumber(r.Context(), d)
		cfg := printerConfig(r.Context(), d)
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if !cfg.Enabled() {
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprintf(w, `<span class="muted">✗ %s</span>`, httpx.T(locale, "settings.printer.test_failed"))
			return
		}
		// The sample is the shop's receipt, so it (and the caption's charset
		// fallback) use the shop locale; locale above is for the UI messages.
		shopLocale := httpx.DefaultLocale()
		rd.ShowTrackingQR = rd.ShowTrackingQR && orderTrackingCloudBase(r.Context(), d) != ""
		doc := sampleReceiptDoc(shopNameOrEmpty(r.Context(), d), rd, shopLocale)
		doc.Charset = cfg.Charset
		if doc.TrackingCaption != "" {
			// Same charset fallback as a real receipt's caption.
			doc.TrackingCaption = kitchenTicketText(shopLocale, cfg.Charset, "receipt.tracking.caption")
		}
		doc.Logo = receiptLogoRaster(rd)
		// PrintDoc picks ESC/POS (thermal) or plain text via lp (a regular
		// printer like an HP) based on the configured printer type.
		if perr := print.PrintDoc(r.Context(), cfg, doc); perr != nil {
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprintf(w, `<span class="muted">✗ %s</span>`, httpx.T(locale, "settings.printer.test_failed"))
			return
		}
		fmt.Fprintf(w, `<span>✓ %s</span>`, httpx.T(locale, "settings.printer.test_ok"))
	})
}

// receiptLogoMaxPixels is the largest logo upload decoded (4096x4096); the
// general decode cap (imaging.MaxPixels) stays as it is for every other path.
const receiptLogoMaxPixels = 4096 * 4096

// receiptLogoMaxEdge is the longer edge of the stored logo; a thermal printer
// is at most ~576 dots wide, so 1024 is ample headroom for the screen receipt.
const receiptLogoMaxEdge = 1024

var receiptLogoFormats = map[string]bool{"png": true, "jpeg": true, "gif": true}

// receiptLogoNormalise decodes an uploaded logo (bounded), scales it down to
// receiptLogoMaxEdge and returns it re-encoded as PNG. A decode failure or an
// oversized image returns the error (imaging.ErrTooManyPixels is wrapped).
func receiptLogoNormalise(src []byte) ([]byte, error) {
	img, _, err := imaging.DecodeBoundedFormats(src, receiptLogoMaxPixels, receiptLogoFormats)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := png.Encode(&out, imaging.DownscaleMaxEdge(img, receiptLogoMaxEdge)); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// sampleStaffSuffix is the " (Alex)" the sample receipt shows on its second
// line while "Show who did each item" is ticked, so the box visibly does
// something in the preview (ut-docs#7941). Same format as a printed line.
func sampleStaffSuffix(rd receiptDesign) string {
	if rd.ShowStaff {
		return " (Alex)"
	}
	return ""
}

// receiptLogoExists reports whether a logo file has been uploaded.
func receiptLogoExists() bool {
	st, err := os.Stat(receiptLogoPath())
	return err == nil && !st.IsDir() && st.Size() > 0
}
