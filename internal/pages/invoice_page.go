package pages

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/print"
)

// VAT invoices + credit notes (G31, docs: architecture/invoicing.md).
// The engine lives in the host (numbering + refund coupling are
// transactional core); presentation becomes pluggable later.

const (
	keyInvoiceSellerName    = "invoice.seller_name"
	keyInvoiceSellerAddress = "invoice.seller_address"
	keyInvoiceSellerVATNo   = "invoice.seller_vat_no"
)

// invoiceSeller is the seller snapshot stored on every invoice.
type invoiceSeller struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	VATNo   string `json:"vat_no"`
}

// sellerConfig reads the seller identity; ok=false hides the whole feature.
func sellerConfig(ctx context.Context, d *common.Deps) (invoiceSeller, bool) {
	get := func(k string) string {
		v, _, _ := d.Settings.Get(ctx, k)
		return strings.TrimSpace(v)
	}
	s := invoiceSeller{
		Name:    get(keyInvoiceSellerName),
		Address: get(keyInvoiceSellerAddress),
		VATNo:   get(keyInvoiceSellerVATNo),
	}
	return s, s.Name != ""
}

// vatBand is one per-rate row of the invoice's VAT table.
type vatBand struct {
	RateBP int   `json:"rate_bp"`
	Net    int64 `json:"net"`
	Tax    int64 `json:"tax"`
	Gross  int64 `json:"gross"`
}

// vatBreakdown aggregates a sale's lines by their RECORDED tax rate —
// the sale's own tax signature, never today's settings. A whole-sale
// discount (sale_discounts, not folded into any line) is prorated across
// the bands so the invoice total equals what the customer actually paid,
// and every charge — which since ADR-0061 carries its own VAT — is
// apportioned into the bands through pos.ApportionChargesTax (each at its
// own basis, ut-docs#4301), the SAME shared function the tender path and fiscal.sign.ask use, so the
// invoice can never declare a different VAT on the charge than the sale
// actually collected. Every band's Net+Tax == Gross, and the bands' gross
// sums to sale.Total, both before and after this ADR.
//
// The math itself lives in pos.VATBandsForSale (extracted verbatim from
// here, ut-docs#1003) so the day-close Z-report's per-rate breakdown runs
// the SAME per-sale banding — this is now just the data.SaleDetail adapter.
func vatBreakdown(sale data.SaleDetail) []vatBand {
	inclusive := saleIsTaxInclusive(sale)
	lines := make([]pos.VATLine, 0, len(sale.Lines)+len(sale.VoucherIssues))
	for _, l := range sale.Lines {
		lines = append(lines, pos.VATLine{RateBP: l.TaxRateBP, LineTotal: l.LineTotal, TaxAmount: l.TaxAmount})
	}
	// Single-purpose voucher issues (ut-docs#1037) were taxed by this sale
	// (they are inside its tax_total) but have no line row — declare them
	// here exactly as the day-close does (eodVATLinesForSale), so the
	// invoice's VAT table shows the tax the sale actually collected. A
	// multi-purpose issue carries no Purpose on the detail and stays out,
	// as before (a 0% liability, in no band).
	for _, vi := range sale.VoucherIssues {
		if vi.Purpose == data.VoucherPurposeSingle && vi.VATRateBP != nil {
			lines = append(lines, singlePurposeVoucherVATLine(*vi.VATRateBP, vi.Amount, inclusive))
		}
	}
	bands := pos.VATBandsForSale(lines, sale.DiscountTotal, inclusive, pos.SaleChargesForBanding(sale.Charges, sale.ServiceCharge, sale.ServiceChargeTaxBasisBP))
	out := make([]vatBand, 0, len(bands))
	for _, b := range bands {
		out = append(out, vatBand{RateBP: b.RateBP, Net: b.Net, Tax: b.Tax, Gross: b.Gross})
	}
	return out
}

// issueInvoice creates an invoice (or credit note) for a sale.
func issueInvoice(ctx context.Context, d *common.Deps, sale data.SaleDetail, kind, origInvoiceID, name, address, vatNo, actor string) (data.InvoiceRow, error) {
	seller, ok := sellerConfig(ctx, d)
	if !ok {
		return data.InvoiceRow{}, fmt.Errorf("seller details not configured")
	}
	sellerJSON, _ := json.Marshal(seller)
	bands := vatBreakdown(sale)
	breakdownJSON, _ := json.Marshal(bands)
	var net, tax int64
	for _, b := range bands {
		net, tax = net+b.Net, tax+b.Tax
	}
	// ut-docs#72 / ADR-0061: GrossTotal must match the receipt/sale total or
	// the issued invoice understates what was charged. The service charge
	// used to be added here as an untaxed lump because vatBreakdown had no
	// band for it; since ADR-0061 it IS apportioned into the bands (with its
	// own VAT), so it is already inside net+tax -- adding it again here
	// would double-count it.
	gross := net + tax
	series, _, _ := d.Settings.Get(ctx, "sync.receipt_prefix")
	row, err := data.NewInvoiceRepo(d.Db).Create(ctx, data.InvoiceInput{
		Series: strings.TrimSpace(series), Kind: kind, SaleID: sale.ID,
		OriginalInvoiceID: origInvoiceID,
		CustomerName:      name, CustomerAddress: address, CustomerVATNo: vatNo,
		SellerJSON: string(sellerJSON),
		NetTotal:   net, TaxTotal: tax, GrossTotal: gross,
		VATBreakdownJSON: string(breakdownJSON),
		IssuedAt:         time.Now().UTC().Format(time.RFC3339), IssuedBy: actor,
	})
	if err != nil {
		return data.InvoiceRow{}, err
	}
	audit := "invoice_issued"
	if kind == "credit_note" {
		audit = "credit_note_issued"
	}
	_ = data.NewPOSRepo(d.Db).InsertAudit(ctx, nil, actor, "invoice", row.DisplayNo, audit,
		map[string]any{"sale": sale.ReceiptNo, "gross": row.GrossTotal},
		time.Now().UTC().Format(time.RFC3339), "")
	return row, nil
}

// maybeIssueCreditNote runs after a completed refund: if the ORIGINAL
// sale carries an invoice and no credit note exists yet, one is issued
// automatically in the same series (docs: invoicing.md).
func maybeIssueCreditNote(ctx context.Context, d *common.Deps, refundReceiptNo, originalSaleID, actor string) {
	// ADR-0124 §3: a credit note is a customer document; a forbidden market
	// issues none, even for a sale invoiced before the gate applied.
	if originalSaleID == "" || customerDocumentsSuppressed(ctx, d) {
		return
	}
	repo := data.NewInvoiceRepo(d.Db)
	orig, found, err := repo.BySale(ctx, originalSaleID, "invoice")
	if err != nil || !found {
		return
	}
	posRepo := data.NewPOSRepo(d.Db)
	refund, found, err := posRepo.GetSaleDetail(ctx, refundReceiptNo)
	if err != nil || !found {
		return
	}
	if _, exists, _ := repo.BySale(ctx, refund.ID, "credit_note"); exists {
		return
	}
	if _, err := issueInvoice(ctx, d, refund, "credit_note", orig.ID,
		orig.CustomerName, orig.CustomerAddress, orig.CustomerVATNo, actor); err != nil {
		logging.L().Errorf("credit note for %s: %v", refundReceiptNo, err)
	}
}

// buildInvoiceDoc renders an invoice/credit note for the thermal printer.
func buildInvoiceDoc(ctx context.Context, d *common.Deps, inv data.InvoiceRow, sale data.SaleDetail) print.Doc {
	locale := httpx.DefaultLocale()
	T := func(k string) string { return httpx.T(locale, k) }
	var seller invoiceSeller
	_ = json.Unmarshal([]byte(inv.SellerJSON), &seller)
	var bands []vatBand
	_ = json.Unmarshal([]byte(inv.VATBreakdownJSON), &bands)

	// A VAT/TRN-registered seller issues a "Tax Invoice" (FTA/UAE, EU, Turkey
	// all require that wording); an unregistered seller issues a plain invoice.
	title := T("invoice.doc_title")
	if seller.VATNo != "" {
		title = T("invoice.doc_tax_title")
	}
	if inv.Kind == "credit_note" {
		title = T("invoice.doc_credit_title")
	}
	header := []string{seller.Name}
	if seller.Address != "" {
		header = append(header, seller.Address)
	}
	if seller.VATNo != "" {
		header = append(header, T("invoice.vat_no")+": "+seller.VATNo)
	}
	header = append(header, "")
	header = append(header, T("invoice.bill_to")+": "+inv.CustomerName)
	if inv.CustomerAddress != "" {
		header = append(header, inv.CustomerAddress)
	}
	if inv.CustomerVATNo != "" {
		header = append(header, T("invoice.vat_no")+": "+inv.CustomerVATNo)
	}

	// Same locale this function already uses for the money lines below —
	// unlike the sale receipt/Z-report, this printed invoice already
	// digit-substitutes money by locale rather than forcing Latin, so the
	// date follows the same (pre-existing) convention rather than
	// introducing a new, inconsistent one (ut-docs#1130 review finding).
	issuedAt := inv.IssuedAt
	if t, err := time.Parse(time.RFC3339, inv.IssuedAt); err == nil {
		issuedAt = httpx.FormatDate(t.Local(), locale)
	}
	meta := []string{inv.DisplayNo, T("invoice.for_sale") + " " + sale.ReceiptNo, issuedAt}
	if supply := timeOfSupply(sale.CreatedAt, inv.IssuedAt, locale); supply != "" {
		meta = append(meta, T("invoice.time_of_supply")+": "+supply)
	}
	if inv.Kind == "credit_note" && inv.OriginalInvoiceID != "" {
		meta = append(meta, T("invoice.credits")+" "+inv.OriginalInvoiceID)
	}

	doc := print.Doc{
		StoreName: title,
		Header:    header,
		Meta:      meta,
		Barcode:   inv.DisplayNo,
		Charset:   printerConfig(ctx, d).Charset,
		RTL:       httpx.IsRTL(locale),
	}
	for _, l := range sale.Lines {
		doc.Lines = append(doc.Lines, print.Line{
			Name:   l.Name,
			Qty:    formatQty(l.Qty),
			Amount: httpx.FormatMoneyPaper(l.LineTotal, locale),
			// " - ", not the on-screen " · ": an ascii-charset printer
			// would print the middle dot as '?'.
			Sub: invoiceLineSub(l, locale, " - ", false),
		})
	}
	for _, b := range bands {
		doc.Totals = append(doc.Totals, print.KV{
			Label:  fmt.Sprintf("%s %s: %s + %s", T("invoice.vat"), httpx.FormatPercentBP(int64(b.RateBP), locale), httpx.FormatMoneyPaper(b.Net, locale), httpx.FormatMoneyPaper(b.Tax, locale)),
			Amount: httpx.FormatMoneyPaper(b.Gross, locale),
		})
	}
	doc.Totals = append(doc.Totals,
		print.KV{Label: T("invoice.net"), Amount: httpx.FormatMoneyPaper(inv.NetTotal, locale)},
		print.KV{Label: T("invoice.tax"), Amount: httpx.FormatMoneyPaper(inv.TaxTotal, locale)},
		print.KV{Label: T("invoice.total"), Amount: httpx.FormatMoneyPaper(inv.GrossTotal, locale)},
	)
	return doc
}

func registerInvoices(mux *http.ServeMux, d *common.Deps) {
	posRepo := data.NewPOSRepo(d.Db)
	invRepo := data.NewInvoiceRepo(d.Db)

	// Seller identity (manager). Configuring it turns the feature on.
	// ut-docs#866: checkOrElevate/InsertAuditElevated (#557/#796) — same
	// mechanism as settings_page.go's own sites. ParseForm moved ahead of
	// the gate solely so override_pin is readable (ut-docs#796 convention).
	mux.HandleFunc("POST /api/settings/invoice", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		sellerName := strings.TrimSpace(r.Form.Get("seller_name"))
		sellerAddress := strings.TrimSpace(r.Form.Get("seller_address"))
		sellerVATNo := strings.TrimSpace(r.Form.Get("seller_vat_no"))
		for k, v := range map[string]string{keyInvoiceSellerName: sellerName, keyInvoiceSellerAddress: sellerAddress} {
			if err := rejectRealSalesOn(r.Context(), d, k, v); errors.Is(err, errShopDetailsMissing) {
				httpx.RenderError(w, r, http.StatusConflict, "fiscaldevice.error.shop_details_missing", nil)
				return
			} else if err != nil {
				common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "settings.error.save_failed", "invoice_settings", err)
				return
			}
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			locale := httpx.ResolveLocale(w, r)
			renderElevationPrompt(w, r, "/api/settings/invoice", "#invoice-settings-msg",
				httpx.T(locale, "elevation.summary.invoice_seller"),
				[]elevationHiddenField{
					{Name: "seller_name", Value: sellerName},
					{Name: "seller_address", Value: sellerAddress},
					{Name: "seller_vat_no", Value: sellerVATNo},
				}, elev)
			return
		}
		// ut-docs#2979: shop-wide -- one batch through the main till on an
		// additional till; a refusal writes nothing and is not audited.
		if err := saveShopSettings(r.Context(), d, elev, map[string]string{
			keyInvoiceSellerName:    sellerName,
			keyInvoiceSellerAddress: sellerAddress,
			keyInvoiceSellerVATNo:   sellerVATNo,
		}); err != nil {
			if respondSettingsSyncError(w, r, err) {
				return
			}
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "settings.error.save_failed", "invoice_settings", err)
			return
		}
		settingsAudit(r, posRepo, elev, "settings", "invoice", "invoice_seller_updated", nil)
		settingsRespondSaved(w, r, elev)
	})

	// Issue an invoice for a completed sale (idempotent: an existing
	// invoice is returned, never duplicated).
	mux.HandleFunc("POST /api/invoices/issue", func(w http.ResponseWriter, r *http.Request) {
		// ADR-0124 §3: an invoice is a customer document; a forbidden market
		// issues none. Rendering an older invoice is #3170.
		if customerDocumentsSuppressed(r.Context(), d) {
			writeCustomerDocumentsRefused(w, r)
			return
		}
		_ = r.ParseForm()
		locale := httpx.ResolveLocale(w, r)
		receiptNo := strings.TrimSpace(r.Form.Get("receipt_no"))
		name := strings.TrimSpace(r.Form.Get("customer_name"))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if receiptNo == "" || name == "" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `<span class="muted">✗ %s</span>`, httpx.T(locale, "invoice.customer_required"))
			return
		}
		sale, found, err := posRepo.GetSaleDetail(r.Context(), receiptNo)
		if err != nil || !found || sale.SaleType != "sale" || sale.Status != "completed" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `<span class="muted">✗ %s</span>`, httpx.T(locale, "invoice.not_invoiceable"))
			return
		}
		if existing, ok, _ := invRepo.BySale(r.Context(), sale.ID, "invoice"); ok {
			fmt.Fprintf(w, `<span>✓ %s <a href="/invoice/%s"><strong>%s</strong></a></span>`,
				httpx.T(locale, "invoice.already_issued"), existing.DisplayNo, existing.DisplayNo)
			return
		}
		inv, err := issueInvoice(r.Context(), d, sale, "invoice", "",
			name, strings.TrimSpace(r.Form.Get("customer_address")),
			strings.TrimSpace(r.Form.Get("customer_vat_no")), getSessionUserID(r))
		if err != nil {
			logging.L().Errorf("[invoice] issue: %v", err)
			w.WriteHeader(http.StatusConflict)
			fmt.Fprintf(w, `<span class="muted">✗ %s</span>`, httpx.T(locale, "invoice.error.issue_failed"))
			return
		}
		// Best-effort thermal print, same posture as receipts. Tracked on
		// d.AsyncWork (ut-docs#425), same reasoning as printReceiptAsync.
		d.AsyncWork.Add(1)
		go func() {
			defer logging.RecoverAndLog("pages.invoiceAsync")
			defer d.AsyncWork.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cfg := printerConfig(ctx, d)
			if !cfg.Enabled() || customerDocumentsSuppressed(ctx, d) {
				return
			}
			_ = print.PrintDoc(ctx, cfg, buildInvoiceDoc(ctx, d, inv, sale))
		}()
		fmt.Fprintf(w, `<span>✓ %s <a href="/invoice/%s"><strong>%s</strong></a></span>`,
			httpx.T(locale, "invoice.issued"), inv.DisplayNo, inv.DisplayNo)
	})

	// Invoice register (manager): date-range list + accountant CSV.
	mux.HandleFunc("GET /invoices", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "reports") {
			http.Redirect(w, r, "/journal", http.StatusSeeOther)
			return
		}
		if _, on := sellerConfig(r.Context(), d); !on {
			http.Redirect(w, r, "/settings", http.StatusSeeOther)
			return
		}
		from := strings.TrimSpace(r.URL.Query().Get("from"))
		to := strings.TrimSpace(r.URL.Query().Get("to"))
		// ut-docs#1321: a bare page load (no ?from=/?to= at all) used to
		// mean "every invoice ever issued" — fine for a new pilot shop, an
		// unbounded full-history scan for one that's been trading a few
		// years. Default `from` to the start of the current calendar month;
		// an explicit ?from=/?to= still overrides this entirely.
		//
		// `to` stays OPEN: an open end can never hide a just-issued
		// invoice, and List/Totals still get an indexed range scan from
		// `from`. `from`/`to` are LOCAL calendar dates (the pickers below
		// show them as typed); invoiceUTCBounds converts both to the UTC
		// instants issued_at is stored in (ut-docs#3300 — comparing the
		// local date string directly hid the first local hour(s) of a
		// month east of UTC).
		// The register's rows show the issued date in local time too
		// (`date`, not `dateUTC`), so a row's date always matches the
		// local day it is filtered under.
		if from == "" && to == "" {
			now := invoiceNow().In(invoiceLoc())
			from = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).Format("2006-01-02")
		}
		fromUTC, toUTC := invoiceUTCBounds(from, to)
		list, err := invRepo.List(r.Context(), fromUTC, toUTC)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "invoice.error.server", err)
			return
		}
		net, tax, gross, err := invRepo.Totals(r.Context(), fromUTC, toUTC)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "invoice.error.server", err)
			return
		}
		httpx.Render("ui/pages/invoices.html", map[string]any{
			"title":     httpx.T(httpx.RequestLocale(r), "page.title.invoices"),
			"theme":     d.ResolvedTheme(r),
			"menuItems": d.MenuSnapshot(),
			"Items":     list,
			"From":      from,
			"To":        to,
			"NetSum":    net,
			"TaxSum":    tax,
			"GrossSum":  gross,
		})(w, r)
	})

	// Accountant handoff: the same range as CSV (credit notes negative).
	mux.HandleFunc("GET /api/invoices/export", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "reports") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		from := strings.TrimSpace(r.URL.Query().Get("from"))
		to := strings.TrimSpace(r.URL.Query().Get("to"))
		fromUTC, toUTC := invoiceUTCBounds(from, to)
		list, err := invRepo.List(r.Context(), fromUTC, toUTC)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "invoice.error.server", "invoice", err)
			return
		}
		decimals := httpx.ActiveCurrency().Decimals
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition",
			`attachment; filename="invoices-`+time.Now().UTC().Format("2006-01-02")+`.csv"`)
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"Invoice", "Kind", "Issued", "Customer", "Customer VAT no",
			"Receipt", "Net", "VAT", "Gross"})
		for _, it := range list {
			sign := int64(1)
			if it.Kind == "credit_note" {
				sign = -1
			}
			// CustomerName/CustomerVATNo are free-typed by whoever issues an
			// invoice. DisplayNo/ReceiptNo LOOK system-generated but aren't
			// fully: both embed sync.receipt_prefix (data/invoice_repo.go,
			// pos_repo.go's nextReceiptNo), a setting writable as free text
			// via the generic /api/settings/upsert with no allowlist — so
			// they need csvSafe too (ut-docs#195 review). Kind/IssuedAt are
			// genuine Go literals/RFC3339 timestamps; the amounts are
			// legitimately signed (a credit note's gross is negative), so
			// blanket-sanitizing the whole row would corrupt them into text
			// instead of numbers — csvSafe stays field-scoped, not row-wide.
			_ = cw.Write([]string{csvSafe(it.DisplayNo), it.Kind, it.IssuedAt, csvSafe(it.CustomerName),
				csvSafe(it.CustomerVATNo), csvSafe(it.ReceiptNo),
				minorToDecimal(sign*it.NetTotal, decimals),
				minorToDecimal(sign*it.TaxTotal, decimals),
				minorToDecimal(sign*it.GrossTotal, decimals)})
		}
		cw.Flush()
		_ = posRepo.InsertAudit(r.Context(), nil, getSessionUserID(r), "invoice", "-", "invoices_exported",
			map[string]any{"rows": len(list), "from": from, "to": to},
			time.Now().UTC().Format(time.RFC3339), "")
	})

	// On-screen invoice — the browser-printable "PDF" of v1.
	mux.HandleFunc("GET /invoice/{display_no}", func(w http.ResponseWriter, r *http.Request) {
		inv, found, err := invRepo.ByDisplayNo(r.Context(), r.PathValue("display_no"))
		if err != nil || !found {
			http.NotFound(w, r)
			return
		}
		sale, _, err := posRepo.GetSaleDetailByID(r.Context(), inv.SaleID)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "invoice.error.server", err)
			return
		}
		var seller invoiceSeller
		_ = json.Unmarshal([]byte(inv.SellerJSON), &seller)
		var raw []vatBand
		_ = json.Unmarshal([]byte(inv.VATBreakdownJSON), &raw)
		type bandView struct {
			Rate            string
			Net, Tax, Gross int64
		}
		// ut-docs#3337: the band rates and the per-line unit-price/rate
		// detail row are formatted Go-side in the request's locale
		// (ut-docs#4176: the percent too, not just the money).
		locale := httpx.RequestLocale(r)
		bands := make([]bandView, 0, len(raw))
		for _, b := range raw {
			bands = append(bands, bandView{
				Rate: httpx.FormatPercentBPDisplay(int64(b.RateBP), locale),
				Net:  b.Net, Tax: b.Tax, Gross: b.Gross,
			})
		}
		type lineView struct {
			Name      string
			Qty       float64
			LineTotal int64
			Sub       string
		}
		lines := make([]lineView, 0, len(sale.Lines))
		for _, l := range sale.Lines {
			lines = append(lines, lineView{Name: l.Name, Qty: l.Qty, LineTotal: l.LineTotal,
				Sub: invoiceLineSub(l, locale, " · ", true)})
		}
		origDisplay := ""
		if inv.OriginalInvoiceID != "" {
			if o, ok, _ := invRepo.ByID(r.Context(), inv.OriginalInvoiceID); ok {
				origDisplay = o.DisplayNo
			}
		}
		httpx.Render("ui/pages/invoice.html", map[string]any{
			"title":        inv.DisplayNo,
			"theme":        d.ResolvedTheme(r),
			"menuItems":    d.MenuSnapshot(),
			"Inv":          inv,
			"Sale":         sale,
			"Seller":       seller,
			"Bands":        bands,
			"Lines":        lines,
			"TimeOfSupply": timeOfSupply(sale.CreatedAt, inv.IssuedAt, locale),
			"OrigDisplay":  origDisplay,
			"IsCreditNote": inv.Kind == "credit_note",
		})(w, r)
	})
}

// invoiceLineUnitNet is a line's unit price excluding VAT:
// (LineTotal - TaxAmount) / Qty, from the line's RECORDED figures (the same
// net vatBreakdown bands, ut-docs#3337). Rounded half away from zero — the
// rule money.Money.MulQty already uses for qty-scaled amounts. ok=false for
// a zero quantity (nothing to divide by).
func invoiceLineUnitNet(l data.SaleDetailLine) (int64, bool) {
	if l.Qty == 0 {
		return 0, false
	}
	return int64(math.Round(float64(l.LineTotal-l.TaxAmount) / l.Qty)), true
}

// invoiceLineSub is the detail row under an invoice line (ut-docs#3337):
// unit price excl. VAT and the line's own recorded VAT rate. Shared by the
// thermal invoice (buildInvoiceDoc) and the on-screen one so both say the
// same thing; sep differs only because a thermal printer's charset may not
// carry the middle dot.
func invoiceLineSub(l data.SaleDetailLine, locale, sep string, display bool) string {
	unit, ok := invoiceLineUnitNet(l)
	if !ok {
		return ""
	}
	money := httpx.FormatMoneyPaper
	if display {
		money = httpx.FormatMoney
	}
	s := httpx.T(locale, "invoice.unit_price") + ": " + money(unit, locale)
	// ut-docs#3337 review (S2): a discounted line's net÷qty figure is the
	// post-discount effective price, not the catalogue unit price — label
	// it rather than let it pass as the undiscounted unit price an
	// accountant would expect "unit price" to mean.
	if l.LineDiscount != 0 {
		s += " (" + httpx.T(locale, "invoice.after_discount") + ")"
	}
	pct := httpx.FormatPercentBP(int64(l.TaxRateBP), locale)
	if display {
		pct = httpx.FormatPercentBPDisplay(int64(l.TaxRateBP), locale)
	}
	return s + sep + httpx.T(locale, "invoice.vat") + " " + pct
}

// timeOfSupply returns the sale's own date (the time of supply), formatted
// exactly as the invoice's issue date is, but only when that formatted date
// differs from the issue date's — a same-day invoice needs no second date
// (ut-docs#3337). An unparseable timestamp yields "" rather than a raw,
// unformatted string the reader can't compare against the issue date.
func timeOfSupply(saleCreatedAt, issuedAt, locale string) string {
	sold, err := time.Parse(time.RFC3339, saleCreatedAt)
	if err != nil {
		return ""
	}
	issued, err := time.Parse(time.RFC3339, issuedAt)
	if err != nil {
		return ""
	}
	supply := httpx.FormatDate(sold.Local(), locale)
	if supply == httpx.FormatDate(issued.Local(), locale) {
		return ""
	}
	return supply
}

func formatQty(q float64) string {
	if q == float64(int64(q)) {
		return fmt.Sprintf("%d", int64(q))
	}
	return fmt.Sprintf("%.3g", q)
}

// invoiceNow / invoiceLoc are the register's clock and the shop's timezone,
// injectable so tests can pin "00:30 on the 1st in UTC+1" (ut-docs#3300):
// setting TZ inside a test doesn't move time.Local once it is loaded.
var (
	invoiceNow = time.Now // `to` is open, so reportNow's +1s pad buys nothing
	invoiceLoc = func() *time.Location { return time.Local }
)

// invoiceUTCBounds turns the register's from/to filters — LOCAL calendar
// dates, as the type="date" pickers send them — into the UTC RFC3339 bounds
// invoices.issued_at is stored in (ut-docs#3300). Comparing a local date
// string against UTC timestamps hid invoices whenever the local and UTC
// dates disagreed: east of UTC, the first local hour(s) of a day are still
// the previous UTC date. `from` becomes the UTC instant of local midnight;
// `to` becomes the last whole second before the NEXT local midnight
// (AddDate, not +24h, so a 23- or 25-hour DST day is right), which
// InvoiceRepo's inclusive prefix bound (invoiceRangeBound) then covers to
// the end of that second. Empty stays open; anything that isn't a plain
// date passes through unchanged, as before.
func invoiceUTCBounds(from, to string) (string, string) {
	loc := invoiceLoc()
	if d, err := time.ParseInLocation("2006-01-02", from, loc); err == nil {
		from = d.UTC().Format(time.RFC3339)
	}
	if d, err := time.ParseInLocation("2006-01-02", to, loc); err == nil {
		to = d.AddDate(0, 0, 1).Add(-time.Second).UTC().Format(time.RFC3339)
	}
	return from, to
}
