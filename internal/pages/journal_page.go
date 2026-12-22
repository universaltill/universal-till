package pages

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/ui"
)

// journalRefunds derives the refund links/chips for a page of journal rows
// (ut-docs#7064). A read failure only drops them: the journal, and the sale
// that triggered the mini-journal push, never fail over a status lookup.
func journalRefunds(ctx context.Context, d *common.Deps, entries []data.SaleJournalEntry) map[string]*data.JournalRefund {
	refunds, err := data.NewPOSRepo(d.Db).JournalRefunds(ctx, entries)
	if err != nil {
		logging.L().Warnf("journal: refund status unavailable: %v (ut-docs#7064)", err)
		return nil
	}
	return refunds
}

func registerJournal(mux *http.ServeMux, d *common.Deps) {
	// Full journal page — receipts/sync history lives here, off the sale screen
	// (real tills keep the checkout screen for the transaction only).
	mux.HandleFunc("/journal", func(w http.ResponseWriter, r *http.Request) {
		_, invoicingOn := sellerConfig(r.Context(), d)
		httpx.Render("ui/pages/journal.html", map[string]any{
			"title":       httpx.T(httpx.RequestLocale(r), "page.title.journal"),
			"theme":       d.ResolvedTheme(r),
			"menuItems":   d.MenuSnapshot(),
			"InvoicingOn": invoicingOn && canPerform(d, r, "reports"),
			"CustomerQ":   strings.TrimSpace(r.URL.Query().Get("customer")),
		})(w, r)
	})

	// Sale detail: lines, payments, totals, sync state for one receipt.
	mux.HandleFunc("/journal/{receipt}", func(w http.ResponseWriter, r *http.Request) {
		sale, found, err := data.NewPOSRepo(d.Db).GetSaleDetail(r.Context(), r.PathValue("receipt"))
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "journal.error.server", err)
			return
		}
		if !found {
			http.NotFound(w, r)
			return
		}
		// Cross-links for refunds: a sale lists its returns; a return
		// points back at its original receipt.
		repo := data.NewPOSRepo(d.Db)
		returns, _ := repo.ReturnReceiptsFor(r.Context(), sale.ID)
		original, _, _ := repo.OriginalReceiptFor(r.Context(), sale.ID)
		// ut-docs#7064: refund status chip; a lookup failure drops only the chip.
		refund, rfErr := repo.JournalRefundFor(r.Context(), sale.ID, sale.Total, sale.SaleType)
		if rfErr != nil {
			logging.L().Warnf("journal: refund status unavailable: %v (ut-docs#7064)", rfErr)
			refund = nil
		}
		// Invoicing (G31): show the issue form / existing invoice link
		// only when the seller identity is configured.
		_, invoicingOn := sellerConfig(r.Context(), d)
		invKind := "invoice"
		if sale.SaleType == "return" {
			invKind = "credit_note"
		}
		inv, hasInvoice, _ := data.NewInvoiceRepo(d.Db).BySale(r.Context(), sale.ID, invKind)
		// ut-docs#4256: per issued voucher, its page link (path-escaped —
		// a code may hold any printable character, "/" included) and
		// whether it was voided, as the printed receipt marks it (#4224).
		// A read error only loses the void marks, never the page.
		voucherHrefs := make(map[string]string, len(sale.VoucherIssues))
		for _, vi := range sale.VoucherIssues {
			voucherHrefs[vi.VoucherID] = "/vouchers/" + url.PathEscape(vi.VoucherID)
		}
		for _, p := range sale.Payments {
			if p.VoucherID != "" {
				voucherHrefs[p.VoucherID] = "/vouchers/" + url.PathEscape(p.VoucherID)
			}
		}
		voidVouchers := map[string]bool{}
		// ut-docs#4252: a top-up this sale made, taken back by voiding the
		// sale, is marked like a void voucher (the voucher itself lives on).
		voidTopUps := map[string]bool{}
		// ut-docs#5838: the slip setting also gates the read, as the receipt
		// doc reads issued vouchers whatever the ledger rows say.
		slipsOn := printerConfig(r.Context(), d).VoucherSlip
		var slipCount int
		if len(sale.VoucherIssues) > 0 || slipsOn {
			vs, vErr := repo.VouchersIssuedInSale(r.Context(), sale.ID)
			if vErr == nil {
				for _, v := range vs {
					voidVouchers[v.ID] = v.Status == "void"
				}
			}
			tops, tErr := repo.VoucherTopUpsInSale(r.Context(), sale.ID)
			if tErr == nil {
				for _, t := range tops {
					voidTopUps[t.VoucherID] = t.Reversed
				}
			}
			if vErr == nil && tErr == nil {
				slipCount = slipBearingVouchers(vs, tops)
			}
		}
		// ut-docs#6566: a payment taken on a registry card reader shows the
		// reader's name while the row still exists; else the stored id as ever.
		readerNames := map[string]string{}
		readerRepo := data.NewCardReaderRepo(d.Db)
		for _, p := range sale.Payments {
			if p.TerminalID == "" || readerNames[p.TerminalID] != "" {
				continue
			}
			if c, err := readerRepo.GetByRef(r.Context(), p.Method, p.TerminalID); err == nil && c.Name != "" {
				readerNames[p.TerminalID] = c.Name
			}
		}
		saleCustomerID, saleCustomerName, _ := repo.SaleCustomer(r.Context(), sale.ID)
		httpx.Render("ui/pages/journal_detail.html", map[string]any{
			// Payment method names as the tender screen shows them (plugin
			// test 2026-12-20: "Zahlungen: zvt").
			"MethodLabels":    paymentMethodLabels(r.Context(), d, httpx.RequestLocale(r)),
			"CustomerID":      saleCustomerID,
			"CustomerName":    saleCustomerName,
			"CanOpenCustomer": canPerform(d, r, "data_management"),
			// ut-docs#7941: per line, whether "Refund this line" shows.
			"RefundLine":  journalRefundableLines(r.Context(), repo, sale),
			"ReaderNames": readerNames,
			"title":       fmt.Sprintf(httpx.T(httpx.RequestLocale(r), "page.title.receipt_detail"), sale.ReceiptNo),
			"theme":       d.ResolvedTheme(r),
			"menuItems":   d.MenuSnapshot(),
			"Sale":        sale,
			"Returns":     returns,
			"Original":    original,
			"Refund":      refund,
			"InvoicingOn": invoicingOn,
			"HasInvoice":  hasInvoice,
			"Invoice":     inv,
			// ut-docs#4256: a voucher number links to its page only for
			// someone that page (settings-gated) will actually open for.
			"CanViewVouchers": canPerform(d, r, "settings"),
			"VoucherHrefs":    voucherHrefs,
			"VoidVouchers":    voidVouchers,
			"VoidTopUps":      voidTopUps,
			// ut-docs#5838: second print button, only when a reprint would
			// print at least one voucher slip.
			"ReprintNoSlips": slipsOn && slipCount > 0,
			// Owner 2026-12-16: the receipt exactly as it prints (the post-sale
			// screen's paper); never where customer documents are suppressed
			// (ADR-0124).
			"Paper": journalReceiptPaper(r.Context(), d, sale.ReceiptNo),
		})(w, r)
	})

	mux.HandleFunc("/ui/journal", func(w http.ResponseWriter, r *http.Request) {
		repo := data.NewPOSRepo(d.Db)
		limit := 5
		if r.URL.Query().Get("limit") == "full" {
			limit = 100
		}

		// Enrolled tills drive the filter dropdown, the staleness lines, and
		// (S6, ut-docs#550 review) validate the "till" param below. A lookup
		// failure degrades to "no enrolled tills" rather than failing the
		// whole page (same defensive style as elsewhere here). The roster
		// itself DOES sync down to every replica (ut-docs#405 —
		// internal/data/sync_admin_repo.go's adminTables "tills" entry):
		// only bearer_hash/last_seen_at are redacted on a replica's copy. A
		// replica's own sales table, by contrast, never accumulates
		// siblings' sales — replicas push their own sales one-way up to the
		// primary and never receive siblings' sales back down, so a filter
		// asking for another till's sales can only ever come up empty there
		// (see the IsReplica/ExplicitCrossTillOnReplica handling below).
		tills, err := data.NewTillsRepo(d.Db).ListTills(r.Context())
		if err != nil {
			tills = nil
		}
		validTill := make(map[string]bool, len(tills))
		for _, t := range tills {
			validTill[t.ID] = true
		}

		// day (S5): validate strict YYYY-MM-DD before it ever reaches the
		// SQL date(?) comparison in ListSalesJournal — an invalid value is
		// treated as "no day filter" rather than silently matching nothing.
		day := r.URL.Query().Get("day")
		if day != "" {
			if _, err := time.Parse("2006-01-02", day); err != nil {
				day = ""
			}
		}

		// till: distinguish "operator loaded the bare page" from
		// "operator explicitly picked a filter" via Query().Has, not
		// Get() == "" — an empty query-string value ("This till" picked
		// from the dropdown) and an absent param (bare page load) are
		// otherwise indistinguishable (B3, ut-docs#550 review). Absent, and
		// (S6) present-but-unrecognized, both fall back to the pre-#550
		// default: every till's sales, no filter — matching ListRecentSales
		// (still used by the sale-screen mini-widget, internal/pages/pos_api.go)
		// and this page's own pre-#550 behavior.
		q := r.URL.Query()
		hasTillParam := q.Has("till")
		tillParam := q.Get("till")
		// Search by either number (ut-docs#6663): bounded, trimmed free text
		// that only ever reaches a bound SQL parameter.
		search := strings.TrimSpace(q.Get("q"))
		if len([]rune(search)) > 32 {
			search = string([]rune(search)[:32])
		}
		f := data.SalesJournalFilter{Limit: limit, Day: day, Search: search}
		// One customer's sales (owner 2026-12-13): from the customer page's
		// "Purchases in the journal" link. The id only reaches a bound parameter.
		customerID, customerName := strings.TrimSpace(q.Get("customer")), ""
		if len(customerID) > 64 {
			customerID = ""
		}
		if customerID != "" {
			f.CustomerID = customerID
			customerName, _ = repo.CustomerName(r.Context(), customerID)
		}
		selectedTill := "all"
		switch {
		case !hasTillParam:
			f.AllTills = true
		case tillParam == "":
			// "This till" explicitly selected from the dropdown.
			selectedTill = ""
		case tillParam == "all":
			f.AllTills = true
		case validTill[tillParam]:
			f.TillID = tillParam
			selectedTill = tillParam
		default:
			// S6: an unrecognized till id would otherwise filter to a dead
			// id the <select> can't even display as selected, silently
			// desyncing the control from what's actually shown. Fall back
			// to all-tills instead.
			f.AllTills = true
		}

		entries, truncated, err := repo.ListSalesJournal(r.Context(), f)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "journal.error.server", "journal", err)
			return
		}

		// B2: only warn when the operator explicitly asked for cross-till
		// data (tillParam present and not the "This till" sentinel) AND
		// this till is a replica — a replica's local sales table can never
		// satisfy that ask (see the comment above ListTills). The bare
		// default view already shows only local data on a replica, which is
		// honest by construction and needs no notice.
		isReplica := d.SyncPrimaryURL(r.Context()) != ""
		explicitCrossTillOnReplica := isReplica && hasTillParam && tillParam != ""

		locale := httpx.ResolveLocale(w, r)
		funcs := httpx.FuncsFor(locale)
		journalView, err := ui.NewJournalView(funcs)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "journal.error.server", "journal", err)
			return
		}
		_ = journalView.Render(w, ui.JournalViewData{
			Entries:                    entries,
			ShowFilters:                true,
			Tills:                      tills,
			SelectedTill:               selectedTill,
			Day:                        day,
			Search:                     search,
			CustomerID:                 customerID,
			CustomerName:               customerName,
			IsReplica:                  isReplica,
			ExplicitCrossTillOnReplica: explicitCrossTillOnReplica,
			Truncated:                  truncated,
			Refunds:                    journalRefunds(r.Context(), d, entries),
			MethodLabels:               paymentMethodLabels(r.Context(), d, locale),
		})
	})
}

// journalRefundableLines is, per line of the sale, whether the sale page
// offers "Refund this line" (ut-docs#7941): only on a completed sale (the
// refund page refuses anything else) and only where something is left to
// give back, on the refund page's own basis (refundableLines). nil = no
// column at all (a return, a voided sale, or a lookup failure). Gift vouchers
// are never sale lines, so they never get a button.
func journalRefundableLines(ctx context.Context, repo *data.POSRepo, sale data.SaleDetail) []bool {
	if sale.SaleType != "sale" || sale.Status != "completed" || len(sale.Lines) == 0 {
		return nil
	}
	returned, err := repo.ReturnedQuantities(ctx, sale.ID)
	if err != nil {
		return nil
	}
	returnedByLine, err := repo.ReturnedQuantitiesByOriginalLine(ctx, sale.ID)
	if err != nil {
		return nil
	}
	views := refundableLines(sale, returned, returnedByLine)
	out := make([]bool, len(sale.Lines))
	some := false
	for _, v := range views {
		if v.Index >= 0 && v.Index < len(out) && v.Remaining > 0 {
			out[v.Index] = true
			some = true
		}
	}
	if !some {
		return nil
	}
	return out
}
