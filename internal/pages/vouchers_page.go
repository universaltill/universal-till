package pages

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// Gift vouchers page (ut-docs#4251): one manager page that lists every
// voucher this till knows about, shows one voucher's history, exports the
// list as CSV and — moved here from Settings > Data management — imports
// opening balances (the import API itself, POST /api/vouchers/import, is
// unchanged in import_vouchers_page.go).
//
// Read-only over vouchers/voucher_transactions (internal/data
// voucher_repo.go's ListVouchers/VoucherTransactions) except for one write:
// the manager balance correction, POST /vouchers/{id}/adjust (ut-docs#4253,
// AdjustVoucherBalance — on an additional till made on the main till's
// ledger first, voucher_sync_proxy.go adjustVoucherOnPrimary). Gated on
// "settings", the same action the import always used, server-side on every
// route. POST /vouchers/{id}/top-up (ut-docs#4252) writes nothing: it adds a
// top-up line to the cashier's basket, and the sale that pays for it credits
// the voucher (pos.CompleteSale → data.TopUpVoucher). On an additional till
// (ut-docs#4416) the voucher is first looked up on the main till, which
// must answer and accept top-ups; the till's own sale then books the credit
// locally and the journal replays it on the main till.
//
// Offline-first: everything reads the local database. On an additional
// till that local view is only the vouchers this till has seen (issued
// here, imported here, or redeemed here via the cross-till write-through,
// ADR-0084), so the page says so with a non-modal status banner rather
// than proxying to the main till.

// vouchersPageLimit bounds the on-screen list (the export is unbounded).
const vouchersPageLimit = 200

// vouchersExportHeader is the export's header row. code/balance/label are
// exactly the importer's own column names (catimport.ParseVoucherBalances),
// so the file round-trips; purpose lets the importer refuse single-purpose
// rows; the rest is ignored by the importer.
var vouchersExportHeader = []string{"code", "balance", "label", "original_amount", "status", "purpose", "created_at"}

// voucherRowView is one list row as the template needs it.
type voucherRowView struct {
	data.VoucherListRow
	DetailHref string // /vouchers/{id}, path-escaped
	SaleHref   string // /journal/{receipt} when the issuing sale is still on this till
	Imported   bool   // no issuing sale at all: an opening balance from the import
}

// voucherHistoryView is one history row as the template needs it.
type voucherHistoryView struct {
	data.VoucherHistoryRow
	SaleHref string
}

// voucherFilterFromQuery reads q/status. An unknown status falls back to
// "all" (it is a URL anyone can edit; ListVouchers itself refuses one).
func voucherFilterFromQuery(r *http.Request) data.VoucherFilter {
	q := r.URL.Query()
	f := data.VoucherFilter{Query: strings.TrimSpace(q.Get("q"))}
	if rs := []rune(f.Query); len(rs) > 100 {
		f.Query = string(rs[:100])
	}
	switch s := q.Get("status"); s {
	case "active", "redeemed", "void":
		f.Status = s
	}
	return f
}

// voucherFilterParams is the filter as URL parameters (q, status), empty
// values left out. The export link and the page address both use it, so a
// copied /vouchers?q=… URL and the CSV always describe the same list.
func voucherFilterParams(f data.VoucherFilter) url.Values {
	params := url.Values{}
	if f.Query != "" {
		params.Set("q", f.Query)
	}
	if f.Status != "" {
		params.Set("status", f.Status)
	}
	return params
}

func journalHref(receiptNo string) string {
	if receiptNo == "" {
		return ""
	}
	return "/journal/" + url.PathEscape(receiptNo)
}

// voucherPageRows is what /vouchers/{id} and its actions decide on.
type voucherPageRows struct {
	Shown, Judged data.Voucher
	FromPrimary   bool
	// BalanceKnown: Judged.BalanceMinor is the ledger of record's balance,
	// i.e. this till is not a replica (main/standalone: the ledger is local)
	// or the main till answered. False when the main till was asked and did
	// not answer (unreachable, non-200, 404) or was not asked at all
	// (askPrimary=false with a local row). A lagging local mirror is never
	// "known" (ut-docs#6044).
	BalanceKnown bool
}

// voucherForPage resolves /vouchers/{id}: the local row, else (additional
// till) the main till's; Judged is the row decisions are made on — the main
// till's when it answered (ut-docs#4416), else the local one. A voucher this
// till has no row for always asks the main till; askPrimary also asks when
// the local row exists. On the main till / a standalone till the lookup
// returns primaryLookupNotReplica without touching the network.
func voucherForPage(ctx context.Context, d *common.Deps, repo *data.POSRepo, id string, askPrimary bool) (voucherPageRows, error) {
	shown, err := repo.GetVoucherBalance(ctx, nil, id)
	var rows voucherPageRows
	var primary data.Voucher
	var primaryAnswered, asked bool
	var outcome primaryLookup
	if errors.Is(err, data.ErrVoucherNotFound) || (err == nil && askPrimary) {
		var pv data.Voucher
		pv, _, outcome = lookupVoucherOnPrimary(ctx, d, voucherProxyClient, id)
		asked = true
		if outcome == primaryLookupAnswered {
			primary, primaryAnswered = pv, true
		}
	}
	if errors.Is(err, data.ErrVoucherNotFound) && primaryAnswered {
		shown, err, rows.FromPrimary = primary, nil, true
	}
	if err != nil {
		return voucherPageRows{}, err
	}
	rows.Shown, rows.Judged = shown, shown
	if primaryAnswered {
		rows.Judged = primary
	}
	rows.BalanceKnown = asked && (outcome == primaryLookupNotReplica || outcome == primaryLookupAnswered)
	return rows, nil
}

func registerVouchers(mux *http.ServeMux, d *common.Deps) {
	repo := data.NewPOSRepo(d.Db)

	// listData builds the list block's data (shared by the page's first
	// render and the htmx fragment). ok=false means an error page was
	// already written.
	listData := func(w http.ResponseWriter, r *http.Request, f data.VoucherFilter) (map[string]any, bool) {
		f.Limit = vouchersPageLimit + 1 // one extra row tells us the list was cut
		rows, err := repo.ListVouchers(r.Context(), f)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return nil, false
		}
		truncated := len(rows) > vouchersPageLimit
		if truncated {
			rows = rows[:vouchersPageLimit]
		}
		// ut-docs#4416: an additional till lists only the vouchers it holds a
		// row for. A search that finds nothing here asks the main till for
		// that exact number, so a voucher sold elsewhere can still be opened
		// (and topped up or corrected) from this till.
		if len(rows) == 0 && strings.TrimSpace(f.Query) != "" {
			if pv, _, outcome := lookupVoucherOnPrimary(r.Context(), d, voucherProxyClient, strings.TrimSpace(f.Query)); outcome == primaryLookupAnswered && (f.Status == "" || pv.Status == f.Status) {
				rows = append(rows, data.VoucherListRow{Voucher: pv})
			}
		}
		views := make([]voucherRowView, 0, len(rows))
		for _, row := range rows {
			views = append(views, voucherRowView{
				VoucherListRow: row,
				DetailHref:     "/vouchers/" + url.PathEscape(row.ID),
				SaleHref:       journalHref(row.IssuedReceiptNo),
				Imported:       row.IssuedSaleID == "",
			})
		}
		exportHref := "/api/vouchers/export"
		if enc := voucherFilterParams(f).Encode(); enc != "" {
			exportHref += "?" + enc
		}
		return map[string]any{
			"vouchers":   views,
			"filtered":   f.Query != "" || f.Status != "",
			"truncated":  truncated,
			"limit":      vouchersPageLimit,
			"exportHref": exportHref,
		}, true
	}

	mux.HandleFunc("GET /vouchers", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "settings") {
			return
		}
		f := voucherFilterFromQuery(r)
		list, ok := listData(w, r, f)
		if !ok {
			return
		}
		page := map[string]any{
			"title":       httpx.T(httpx.RequestLocale(r), "vouchers.title"),
			"theme":       d.ResolvedTheme(r),
			"menuItems":   d.MenuSnapshot(),
			"SyncPrimary": d.SyncPrimaryURL(r.Context()),
			"q":           f.Query,
			"status":      f.Status,
			"list":        list,
		}
		httpx.Render("ui/pages/vouchers.html", page)(w, r)
	})

	// The list block alone, for the search box / status filter's htmx swap.
	// An htmx request also sets HX-Replace-Url to the page address carrying
	// the (normalized) filter, so the search and status stay in the URL
	// (ut-docs#4257). Replace, not push: every keystroke would otherwise add a
	// history entry. base.html's htmx config (historyCacheSize 0 +
	// refreshOnHistoryMiss) makes Back re-fetch /vouchers?q=…, which
	// GET /vouchers renders from q/status.
	mux.HandleFunc("GET /ui/vouchers/list", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "settings") {
			return
		}
		f := voucherFilterFromQuery(r)
		list, ok := listData(w, r, f)
		if !ok {
			return
		}
		if r.Header.Get("HX-Request") == "true" {
			href := "/vouchers"
			if enc := voucherFilterParams(f).Encode(); enc != "" {
				href += "?" + enc
			}
			w.Header().Set("HX-Replace-Url", href)
		}
		httpx.RenderBlock("ui/pages/vouchers.html", "vouchers_list", map[string]any{"list": list})(w, r)
	})

	mux.HandleFunc("GET /vouchers/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "settings") {
			return
		}
		// The id is operator-typed text: it only ever reaches SQL as a bound
		// parameter and the page through html/template's escaping.
		id := r.PathValue("id")
		// ut-docs#4416: on an additional till the main till's row is the
		// one top-ups and corrections are judged on, so it decides what the
		// page offers; a voucher this till has no row for yet is shown from
		// it (with this till's history, which is then empty).
		rows, err := voucherForPage(r.Context(), d, repo, id, canPerform(d, r, "settings"))
		if errors.Is(err, data.ErrVoucherNotFound) {
			httpx.RenderError(w, r, http.StatusNotFound, "vouchers.error.not_found", nil)
			return
		}
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return
		}
		v, judged, fromPrimary := rows.Shown, rows.Judged, rows.FromPrimary
		var hist []data.VoucherHistoryRow
		if !fromPrimary {
			hist, err = repo.VoucherTransactions(r.Context(), id)
		}
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "common.error.server", err)
			return
		}
		views := make([]voucherHistoryView, 0, len(hist))
		for _, h := range hist {
			views = append(views, voucherHistoryView{VoucherHistoryRow: h, SaleHref: journalHref(h.ReceiptNo)})
		}
		// The correction form (ut-docs#4253). Its expected balance is the
		// one the correction will be checked against: on an additional till
		// that is the main till's live balance when it answers (the
		// correction is made on its ledger, and a lagging local mirror
		// would otherwise refuse every correction as "balance changed").
		possible := judged.Status != "void" && judged.Purpose == data.VoucherPurposeMulti
		allowed := canPerform(d, r, "settings")
		expected := judged.BalanceMinor
		httpx.Render("ui/pages/voucher_detail.html", map[string]any{
			"title":     httpx.T(httpx.RequestLocale(r), "vouchers.title"),
			"theme":     d.ResolvedTheme(r),
			"menuItems": d.MenuSnapshot(),
			"voucher":   v,
			"history":   views,
			// ut-docs#4252: the Top up section. Same gate and the same
			// "possible" rule as the correction; an additional till shows the
			// form too (ut-docs#4416) — the POST asks the main till.
			"topUp": map[string]any{
				"allowed":  allowed,
				"possible": possible,
				"void":     judged.Status == "void",
				"href":     "/vouchers/" + url.PathEscape(id) + "/top-up",
			},
			// ut-docs#5740: print this voucher's gift slip again.
			"slip": map[string]any{
				"allowed":  allowed,
				"possible": judged.Status == "active" && judged.BalanceMinor > 0,
				"printer":  printerConfig(r.Context(), d).Enabled(),
				// ut-docs#6154: printerless Pi kiosk — no dialog to fall back on.
				"browserOff": browserPrintOff(d, r),
				"href":       "/vouchers/" + url.PathEscape(id) + "/print-slip",
				// ut-docs#6044: the slip prints a balance line only when the
				// balance is the ledger of record's; otherwise warn it shows
				// the original value only.
				"originalOnly": !rows.BalanceKnown,
			},
			"adjust": map[string]any{
				"allowed":  allowed,
				"possible": possible,
				"void":     judged.Status == "void",
				"id":       uuid.NewString(),
				"expected": expected,
				"done":     r.URL.Query().Get("adjusted") == "1",
				"href":     "/vouchers/" + url.PathEscape(id) + "/adjust",
			},
		})(w, r)
	})

	// POST /vouchers/{id}/adjust — a manager balance correction with a
	// reason (ut-docs#4253). No money moves; the correction is a signed
	// 'adjustment' ledger row plus an audit row (data.AdjustVoucherBalance).
	// Errors come back as an inline HTML fragment (non-2xx, text/html —
	// app.js swaps it into the form's message slot), success as
	// HX-Redirect / 303 back to the detail page.
	mux.HandleFunc("POST /vouchers/{id}/adjust", func(w http.ResponseWriter, r *http.Request) {
		// With auth on, an audited correction needs a named actor: a
		// session whose user id is empty is refused like a missing
		// permission (review MINOR-5). UT_AUTH=off (canPerform's escape
		// hatch) has no sessions, so it is exempt.
		if !canPerform(d, r, "settings") || (!auth.Disabled(os.Getenv("UT_AUTH")) && strings.TrimSpace(getSessionUserID(r)) == "") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		id := r.PathValue("id")
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err != nil {
			voucherAdjustMessage(w, r, http.StatusBadRequest, "vouchers.adjust.error.reload")
			return
		}
		adjID := strings.TrimSpace(r.PostFormValue("adjustment_id"))
		if _, err := uuid.Parse(adjID); err != nil {
			voucherAdjustMessage(w, r, http.StatusBadRequest, "vouchers.adjust.error.reload")
			return
		}
		expected, err := strconv.ParseInt(strings.TrimSpace(r.PostFormValue("expected_balance")), 10, 64)
		if err != nil {
			// The hidden field is the page's, not the manager's: an
			// unparseable one means a stale or tampered form (review NIT-3).
			voucherAdjustMessage(w, r, http.StatusBadRequest, "vouchers.adjust.error.reload")
			return
		}
		newBal, err := httpx.ParseMoneyMajorIn(r.PostFormValue("new_balance"), httpx.ActiveCurrency().Decimals, httpx.ResolveLocale(w, r))
		if err != nil {
			voucherAdjustMessage(w, r, http.StatusBadRequest, "vouchers.adjust.error.amount")
			return
		}
		in := data.VoucherAdjustment{
			ID:                   adjID,
			VoucherID:            id,
			ExpectedBalanceMinor: expected,
			NewBalanceMinor:      newBal,
			Reason:               r.PostFormValue("reason"),
			ActorUserID:          getSessionUserID(r),
		}

		// An additional till corrects on the main till's ledger first and
		// refuses outright when it can't (never a local-only correction).
		primaryAfter, isReplica, err := adjustVoucherOnPrimary(r.Context(), d, voucherProxyClient, in)
		if err == nil {
			if isReplica {
				if mErr := mirrorVoucherAdjustmentLocally(r.Context(), d, repo, in, primaryAfter); mErr != nil {
					// The main till's ledger has the correction, which is
					// what counts; a failed local mirror is a Problem to
					// look at (Warn lands on the Problems panel, same
					// plumbing as releaseVoucherOnPrimary), not a reason to
					// tell the manager it failed.
					logging.L().Warnf("voucher correction %s (%s): applied on the main till, local mirror failed — this till shows a stale balance until it is next corrected or synced: %v", logging.MaskVoucher(id), in.ID, mErr)
				}
			} else {
				_, _, err = repo.AdjustVoucherBalance(r.Context(), nil, in)
			}
		}
		if err != nil {
			status, key := voucherAdjustErrorKey(err)
			if status == http.StatusInternalServerError {
				logging.L().Errorf("voucher correction %s: %v", logging.MaskVoucher(id), err)
			}
			voucherAdjustMessage(w, r, status, key)
			return
		}
		target := "/vouchers/" + url.PathEscape(id) + "?adjusted=1"
		if r.Header.Get("HX-Request") == "true" {
			w.Header().Set("HX-Redirect", target)
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
	})

	// POST /vouchers/{id}/print-slip — print this voucher's gift slip again,
	// on its own, without a receipt (ut-docs#5740). Same gate as /adjust;
	// printability is judged on the main till's row when it answers
	// (voucherForPage), the slip's content on the shown row plus the
	// authoritative balance when known (ut-docs#6044). Outcome is an
	// inline fragment; every attempt that reached the printer (or was refused
	// by ADR-0124) is audited as voucher/<id>/slip_printed. With no receipt
	// printer the slip is handed to the browser's print dialog instead
	// (ut-docs#6152): 200 + X-UT-Response: print-slip + an OOB slip
	// fragment, audited {ok:true, via:"browser"} (the till can't see paper).
	mux.HandleFunc("POST /vouchers/{id}/print-slip", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") || (!auth.Disabled(os.Getenv("UT_AUTH")) && strings.TrimSpace(getSessionUserID(r)) == "") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		id := r.PathValue("id")
		rows, err := voucherForPage(r.Context(), d, repo, id, true)
		if errors.Is(err, data.ErrVoucherNotFound) {
			voucherAdjustMessage(w, r, http.StatusNotFound, "vouchers.error.not_found")
			return
		}
		if err != nil {
			logging.L().Errorf("voucher slip %s: %v", logging.MaskVoucher(id), err)
			voucherAdjustMessage(w, r, http.StatusInternalServerError, "common.error.server")
			return
		}
		if rows.Judged.Status != "active" || rows.Judged.BalanceMinor <= 0 {
			voucherAdjustMessage(w, r, http.StatusConflict, "vouchers.print_slip.not_printable")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		bal := slipBalance{Minor: rows.Judged.BalanceMinor, Known: rows.BalanceKnown}
		err = printVoucherSlipIn(ctx, d, rows.Shown, bal, time.Now())
		now := time.Now().UTC().Format(time.RFC3339)
		actor := getSessionUserID(r)
		// The attempt is audited even when the operator left the page
		// mid-print (request context cancelled) — the slip may already be
		// on paper (review of ut-docs#5740; cf. recordPrintFailureCtx).
		actx, acancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer acancel()
		switch {
		case errors.Is(err, errCustomerDocumentsSuppressed):
			_ = repo.InsertAudit(actx, nil, actor, "voucher", id, "slip_printed",
				map[string]any{"ok": false, "refused": "shadow_customer_documents"}, now, "")
			writeCustomerDocumentsRefused(w, r)
			return
		case errors.Is(err, errNoReceiptPrinter):
			if browserPrintOff(d, r) { // ut-docs#6154: a dialog that can't open; no slip, no audit row
				voucherAdjustMessage(w, r, http.StatusConflict, "vouchers.print_slip.no_printer")
				return
			}
			set := browserSlipSet{Lang: httpx.DefaultLocale(), Dir: slipDir(httpx.DefaultLocale()),
				Slips: []browserVoucherSlip{browserVoucherSlipFor(actx, d, rows.Shown, bal, time.Now())}}
			body, rerr := renderBrowserSlips("voucher_slip_print_response", httpx.RequestLocale(r), map[string]any{"Set": set})
			if rerr != nil {
				logging.L().Errorf("voucher slip %s: browser slip: %v", logging.MaskVoucher(id), rerr)
				voucherAdjustMessage(w, r, http.StatusInternalServerError, "common.error.server")
				return // no slip handed out, so no audit row
			}
			_ = repo.InsertAudit(actx, nil, actor, "voucher", id, "slip_printed",
				map[string]any{"ok": true, "via": "browser"}, now, "")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-UT-Response", "print-slip")
			_, _ = io.WriteString(w, string(body))
			return
		}
		_ = repo.InsertAudit(actx, nil, actor, "voucher", id, "slip_printed",
			map[string]any{"ok": err == nil, "balance_printed": balanceLinePrinted(rows.Shown, bal)}, now, "")
		if err != nil {
			logging.L().Warnf("voucher slip %s: print failed: %v", logging.MaskVoucher(id), err)
			voucherAdjustMessage(w, r, http.StatusBadGateway, "settings.printer.test_failed")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<span class="tag ok" role="status">✓ %s</span>`,
			html.EscapeString(httpx.T(httpx.RequestLocale(r), "vouchers.print_slip.done")))
	})

	// POST /vouchers/{id}/top-up — add value to an existing voucher as a
	// sale (ut-docs#4252). It checks the voucher BEFORE touching the basket,
	// then adds a top-up gift-voucher line (Code = this voucher, Price = the
	// amount) to the CASHIER's basket, d.Engine — never the self-order
	// kiosk's — and sends the manager to the sale screen to take payment.
	// Nothing is credited here: the paying sale does that in its own
	// transaction (pos.CompleteSale → data.TopUpVoucher, which re-checks
	// every rule). Errors are an inline fragment, like /adjust.
	//
	// An additional till (ut-docs#4416) asks the MAIN till for the voucher
	// and judges the main till's row (its balance), refusing with the
	// replica note when the main till is unreachable, doesn't know the
	// voucher is a top-up target (an older version omits accepts_top_up),
	// or answers anything unreadable; an unknown voucher is a 404. It then
	// seeds the local mirror so this till's own sale finds the voucher. The
	// sale credits the local mirror with a forced top-up and journals it;
	// the main till force-credits it on replay (applyJournal).
	mux.HandleFunc("POST /vouchers/{id}/top-up", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.RequestLocale(r)
		fail := func(status int, msg string) { voucherInlineMessage(w, status, msg) }
		if !canPerform(d, r, "settings") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		if d.Engine == nil {
			fail(http.StatusInternalServerError, httpx.T(locale, "common.error.server"))
			return
		}
		id := r.PathValue("id")
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		amountMsg := fmt.Sprintf(httpx.T(locale, "vouchers.top_up.error.amount"), httpx.FormatMoneyDisplay(pos.MaxVoucherIssueAmount.Minor(), locale))
		if err := r.ParseForm(); err != nil {
			fail(http.StatusBadRequest, amountMsg)
			return
		}
		amount, err := httpx.ParseMoneyMajorIn(r.PostFormValue("amount"), httpx.ActiveCurrency().Decimals, httpx.ResolveLocale(w, r))
		if err != nil || amount <= 0 || money.FromMinor(amount) > pos.MaxVoucherIssueAmount {
			fail(http.StatusBadRequest, amountMsg)
			return
		}
		var v data.Voucher
		isReplica := d.SyncPrimaryURL(r.Context()) != ""
		if isReplica {
			pv, acceptsTopUp, outcome := lookupVoucherOnPrimary(r.Context(), d, voucherProxyClient, id)
			switch {
			case outcome == primaryLookupNotFound:
				err = data.ErrVoucherNotFound
			case outcome != primaryLookupAnswered, !acceptsTopUp:
				fail(http.StatusConflict, httpx.T(locale, "vouchers.top_up.replica_note"))
				return
			default:
				v = pv
			}
		} else {
			v, err = repo.GetVoucherBalance(r.Context(), nil, id)
		}
		switch {
		case errors.Is(err, data.ErrVoucherNotFound):
			fail(http.StatusNotFound, httpx.T(locale, "vouchers.error.not_found"))
			return
		case err != nil:
			logging.L().Errorf("voucher top-up %s: %v", logging.MaskVoucher(id), err)
			fail(http.StatusInternalServerError, httpx.T(locale, "common.error.server"))
			return
		case v.Status == "void":
			fail(http.StatusConflict, httpx.T(locale, "vouchers.top_up.not_void"))
			return
		case v.Purpose != data.VoucherPurposeMulti:
			fail(http.StatusConflict, httpx.T(locale, "vouchers.top_up.not_single"))
			return
		case v.BalanceMinor > pos.MaxVoucherIssueAmount.Minor()-amount:
			fail(http.StatusBadRequest, amountMsg)
			return
		}
		// ut-docs#6919: the basket-changing part is one basket edit. The claim
		// starts only here, after the permission check and the replica's call
		// to the main till, so a slow lookup never holds up a tender's drain.
		if !d.Engine.BeginBasketEdit() {
			writeTenderInFlight(w, r)
			return
		}
		if tillRestartRefusesEdit(d) { // ut-docs#8118: same refusal as basketEdit
			writeTillRestarting(w, r)
			return
		}
		defer d.Engine.EndBasketEdit()
		if d.Engine.HasGiftVoucherCode(v.ID) {
			fail(http.StatusConflict, httpx.T(locale, "vouchers.top_up.error.in_sale"))
			return
		}
		if countGiftVoucherLines(d.Engine.Lines()) >= pos.MaxVoucherIssuesPerSale {
			fail(http.StatusConflict, fmt.Sprintf(httpx.T(locale, "pos.gift_voucher.error.too_many"), pos.MaxVoucherIssuesPerSale))
			return
		}
		// Last refusal passed: give this till's own sale a voucher row to
		// credit (INSERT OR IGNORE — a row this till already has, even a
		// stale or void one, is left alone; the forced top-up in
		// completeTender copes with it).
		if isReplica {
			if err := repo.EnsureVoucherLocalRow(r.Context(), nil, v); err != nil {
				logging.L().Errorf("voucher top-up %s: seed local mirror: %v", logging.MaskVoucher(id), err)
				fail(http.StatusInternalServerError, httpx.T(locale, "common.error.server"))
				return
			}
		}
		// The line's base is the shop's gift voucher item, resolved the way
		// the sale screen resolves a tile (its item-id code), so the line
		// is exactly what selling a voucher puts in the basket.
		itemID, ok, err := data.NewCatalogRepo(d.Db).ActiveGiftVoucherItemID(r.Context())
		if err != nil {
			logging.L().Errorf("voucher top-up %s: gift voucher item: %v", logging.MaskVoucher(id), err)
			fail(http.StatusInternalServerError, httpx.T(locale, "common.error.server"))
			return
		}
		var base pos.BasketLine
		if ok {
			base, ok = d.Engine.ResolveExact(data.ItemIDCode(itemID))
		}
		if !ok || !base.IsGiftVoucherItem() {
			fail(http.StatusConflict, httpx.T(locale, "vouchers.top_up.error.no_item"))
			return
		}
		_, err = d.Engine.AddGiftVoucherLine(base, money.FromMinor(amount), pos.GiftVoucherLine{
			Code:        v.ID,
			HolderLabel: boundGiftVoucherHolder(v.HolderLabel),
			Purpose:     data.VoucherPurposeMulti,
			TopUp:       true,
		})
		if errors.Is(err, pos.ErrGiftVoucherCodeInBasket) {
			fail(http.StatusConflict, httpx.T(locale, "vouchers.top_up.error.in_sale"))
			return
		}
		if err != nil {
			logging.L().Errorf("voucher top-up %s: add line: %v", logging.MaskVoucher(id), err)
			fail(http.StatusInternalServerError, httpx.T(locale, "common.error.server"))
			return
		}
		if r.Header.Get("HX-Request") == "true" {
			w.Header().Set("HX-Redirect", "/")
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})

	mux.HandleFunc("GET /api/vouchers/export", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		f := voucherFilterFromQuery(r) // Limit 0: the export is never cut to the page bound
		rows, err := repo.ListVouchers(r.Context(), f)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "common.error.server", "vouchers-export", err)
			return
		}
		// Same decimals the importer parses with (import_vouchers_page.go).
		decimals := httpx.ActiveCurrency().Decimals
		filename := "vouchers-" + time.Now().Format("2006-01-02") + ".csv"
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
		cw := csv.NewWriter(w)
		_ = cw.Write(vouchersExportHeader)
		for _, v := range rows {
			// code and label are operator-typed: csvSafe defuses a leading
			// formula trigger, and the importer strips that same "'" back
			// off (catimport.StripCSVDefuse). One lossy edge: a stored value
			// already shaped "'=X" comes back as "=X" (StripCSVDefuse doc,
			// ut-docs#321).
			_ = cw.Write([]string{
				csvSafe(v.ID),
				httpx.FormatMajorPlain(v.BalanceMinor, decimals),
				csvSafe(v.HolderLabel),
				httpx.FormatMajorPlain(v.OriginalAmountMinor, decimals),
				v.Status,
				v.Purpose,
				v.CreatedAt,
			})
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			logging.L().Warnf("[vouchers-export] write: %v", err)
		}
		_ = repo.InsertAudit(r.Context(), nil, getSessionUserID(r), "voucher", "-", "export",
			map[string]any{"rows": len(rows), "q": f.Query, "status": f.Status}, time.Now().UTC().Format(time.RFC3339), "")
	})
}

// voucherAdjustErrorKey maps a correction failure to its status and the
// localized message shown inline on the detail page (ut-docs#4253).
func voucherAdjustErrorKey(err error) (int, string) {
	switch {
	case errors.Is(err, errVoucherPrimaryUnreachable):
		return http.StatusServiceUnavailable, "vouchers.adjust.error.primary_unreachable"
	case errors.Is(err, errVoucherPrimaryUnknown):
		return http.StatusBadGateway, "vouchers.adjust.error.primary_unknown"
	case errors.Is(err, data.ErrVoucherNotFound):
		return http.StatusNotFound, "vouchers.error.not_found"
	case errors.Is(err, data.ErrVoucherAdjustmentInvalid):
		return http.StatusBadRequest, "vouchers.adjust.error.amount"
	case errors.Is(err, data.ErrVoucherAdjustmentReason):
		return http.StatusBadRequest, "vouchers.adjust.error.reason"
	case errors.Is(err, data.ErrVoucherAdjustmentNoChange):
		return http.StatusConflict, "vouchers.adjust.error.no_change"
	case errors.Is(err, data.ErrVoucherBalanceChanged):
		return http.StatusConflict, "vouchers.adjust.error.changed"
	case errors.Is(err, data.ErrVoucherNotActive):
		return http.StatusConflict, "vouchers.adjust.not_void"
	case errors.Is(err, data.ErrVoucherNotMultiPurpose):
		return http.StatusConflict, "vouchers.adjust.not_single"
	}
	return http.StatusInternalServerError, "common.error.server"
}

// voucherAdjustMessage writes the inline (non-modal) message fragment the
// correction form swaps into its message slot.
func voucherAdjustMessage(w http.ResponseWriter, r *http.Request, status int, key string) {
	voucherInlineMessage(w, status, httpx.T(httpx.RequestLocale(r), key))
}

// voucherInlineMessage writes an already-localized message as the inline
// fragment the detail page's forms swap into their message slot.
func voucherInlineMessage(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<div class="notice-block-warn" role="alert"><p>%s</p></div>`, html.EscapeString(msg))
}
