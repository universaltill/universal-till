package pages

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/print"
	"github.com/universaltill/universal-till/reportspec"
)

// Printing a library report (ut-docs#7947). The definition says how it may be
// printed (reportspec.Definition.Print); both routes check that again, and
// the reports permission, on every request.
//
//   - "receipt": POST /api/reports/library/print prints on the till's receipt
//     printer through print.PrintDoc, the X and Z reports' path: local, so it
//     works offline. It is a staff report, not a customer document: the
//     receipt policy (ADR-0089) and its ADR-0124 override are about customer
//     receipts and are not consulted by print.PrintDoc.
//   - "a4": GET /reports/library/print is a page of its own with a print
//     stylesheet (A4) that asks the browser to print.
//
// A print is the report as it is now (a fresh run), never the screen's copy.

// reportLibPrintTimeout bounds one receipt print, as the X report's.
const reportLibPrintTimeout = 15 * time.Second

// errReceiptTooLong: the result has more rows than one slip holds, or was cut
// at its row limit. Refused whole; a slip is never cut short.
var errReceiptTooLong = errors.New("report too long for a receipt")

// reportLibPrintedBy is the name of whoever asked for the print ("" when the
// till runs without sign-in).
func reportLibPrintedBy(r *http.Request) string {
	u, ok := auth.FromContext(r.Context())
	if !ok {
		return ""
	}
	if n := strings.TrimSpace(u.DisplayName); n != "" {
		return n
	}
	return u.Username
}

func reportLibPrintCell(c reportLibCell, loc, charset string) string {
	switch {
	case c.Blank:
		return ""
	case c.Money && c.Value < 0:
		return "-" + httpx.FormatMoneyPrint(-c.Value, loc, charset)
	case c.Money:
		return httpx.FormatMoneyPrint(c.Value, loc, charset)
	}
	return httpx.FormatQtyLatin(c.Q, loc)
}

// buildReportLibReceiptDoc lays a run out for the receipt printer
// (print.Width columns). Pure. The shop's locale and Latin digits, as every
// printed report. Layout by the number of figures per row:
//
//	no grouping  one line per figure: name left, value right
//	1 figure     one line per row: name left, value right
//	2 figures    a heading line and one line per row, two right-aligned columns
//	3 or more    the row's name, then one indented line per figure
func buildReportLibReceiptDoc(v reportLibView, storeName, printedBy, charset string, now time.Time) (print.Doc, error) {
	if v.Truncated || len(v.Rows) > reportspec.ReceiptMaxRows {
		return print.Doc{}, errReceiptTooLong
	}
	loc := httpx.DefaultLocale()
	T := func(k string) string { return httpx.T(loc, k) }
	date := func(iso string) string {
		if t, ok := httpx.ParseStoredDate(iso); ok {
			return httpx.FormatDateLatin(t, loc)
		}
		return iso
	}
	// TextOnly: padded report columns are not drawn yet (ut-docs#8892 A2).
	doc := print.Doc{StoreName: storeName, Charset: charset, TextOnly: true, Meta: []string{print.Clip(v.Title, print.Width)}}
	if v.Windowed {
		doc.Meta = append(doc.Meta, fmt.Sprintf(T("reports.library.window"), date(v.From), date(v.To)))
	} else {
		doc.Meta = append(doc.Meta, print.Clip(T("reports.library.print.stock_now"), print.Width))
	}
	doc.Meta = append(doc.Meta, fmt.Sprintf(T("reports.library.print.printed_at"), httpx.FormatDateTimeLatin(now, loc)))
	if printedBy != "" {
		doc.Meta = append(doc.Meta, footerRow(T("reports.library.print.printed_by"), print.Clip(printedBy, print.Width-12)))
	}
	measures := v.Columns[min(v.GroupCols, len(v.Columns)):]
	val := func(c reportLibCell) string { return reportLibPrintCell(c, loc, charset) }
	stacked := func(cells []reportLibCell) {
		for i, c := range cells {
			if i < len(measures) && !c.Blank {
				doc.Footer = append(doc.Footer, footerRow("  "+measures[i], val(c)))
			}
		}
	}
	two := func(label string, cells []reportLibCell) string {
		vals := make([]string, 0, len(cells))
		for _, c := range cells {
			vals = append(vals, val(c))
		}
		return footerRow(label, printReportCols(vals))
	}
	total := T("reports.library.total")
	switch {
	case v.GroupCols == 0:
		// Totals only: the single row is the whole report.
		cells := v.Totals
		if len(v.Rows) == 1 {
			cells = v.Rows[0].Cells
		}
		for i, c := range cells {
			if i < len(measures) && !c.Blank {
				doc.Footer = append(doc.Footer, footerRow(measures[i], val(c)))
			}
		}
	case len(measures) == 1:
		doc.Footer = append(doc.Footer, footerRow(v.Columns[0], measures[0]), strings.Repeat("-", print.Width))
		for _, row := range v.Rows {
			doc.Footer = append(doc.Footer, footerRow(row.Label, val(row.Cells[0])))
		}
		if len(v.Rows) > 0 && !v.Totals[0].Blank {
			doc.Footer = append(doc.Footer, strings.Repeat("-", print.Width), footerRow(total, val(v.Totals[0])))
		}
	case len(measures) == 2:
		doc.Footer = append(doc.Footer, footerRow(v.Columns[0], printReportCols([]string{print.Clip(measures[0], printReportColWidth+3), print.Clip(measures[1], printReportColWidth)})),
			strings.Repeat("-", print.Width))
		for _, row := range v.Rows {
			doc.Footer = append(doc.Footer, two(row.Label, row.Cells))
		}
		if len(v.Rows) > 0 {
			doc.Footer = append(doc.Footer, strings.Repeat("-", print.Width), two(total, v.Totals))
		}
	default:
		for _, row := range v.Rows {
			doc.Footer = append(doc.Footer, print.Clip(row.Label, print.Width))
			stacked(row.Cells)
		}
		if len(v.Rows) > 0 {
			doc.Footer = append(doc.Footer, strings.Repeat("-", print.Width), total)
			stacked(v.Totals)
		}
	}
	if len(v.Rows) == 0 && v.GroupCols > 0 {
		doc.Footer = append(doc.Footer, T("reports.none"))
	}
	if v.IsStaff && v.Nobody.Lines > 0 {
		doc.Footer = append(doc.Footer, "", footerRow(T("reports.eod.staff_nobody"), val(reportLibCell{Money: true, Value: v.Nobody.Net.Minor(), M: v.Nobody.Net})))
	}
	return doc, nil
}

func writeReportLibPrintError(w http.ResponseWriter, r *http.Request, status int, key string, cause error) {
	if cause != nil && status >= http.StatusInternalServerError {
		logging.L().Errorf("reports library print: %v", cause)
	}
	writeHTML(w, status, "<div class='error' role='alert'>"+html.EscapeString(httpx.T(httpx.RequestLocale(r), key))+"</div>")
}

func registerReportsLibraryPrint(mux *http.ServeMux, d *common.Deps) {
	// Receipt printer.
	mux.HandleFunc("POST /api/reports/library/print", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "reports") {
			return
		}
		res, id, _, ok := runReportLib(d, w, r)
		if !ok {
			return
		}
		if !res.Entry.Def.Prints(reportspec.PrintReceipt) {
			writeReportLibPrintError(w, r, http.StatusForbidden, "reports.library.print.not_allowed", nil)
			return
		}
		ctx := r.Context()
		// print.PrintDoc answers nil for a printer that is off, so that is
		// refused here or it would look like success.
		cfg, cerr := printerConfigChecked(ctx, d)
		if cerr != nil || !cfg.Enabled() {
			writeReportLibPrintError(w, r, http.StatusBadGateway, "reports.library.print.failed", cerr)
			return
		}
		view := reportLibViewOf(httpx.DefaultLocale(), id, res, true)
		doc, err := buildReportLibReceiptDoc(view, shopNameOrEmpty(ctx, d), reportLibPrintedBy(r), cfg.Charset, time.Now())
		if err != nil {
			writeReportLibPrintError(w, r, http.StatusBadRequest, "reports.library.print.too_long", nil)
			return
		}
		doc.TestLine = testShopLine(ctx, d, httpx.DefaultLocale())
		pctx, cancel := context.WithTimeout(ctx, reportLibPrintTimeout)
		defer cancel()
		if err := print.PrintDoc(pctx, cfg, doc); err != nil {
			writeReportLibPrintError(w, r, http.StatusBadGateway, "reports.library.print.failed", err)
			return
		}
		writeHTML(w, http.StatusOK, "<span role='status'>✓ "+html.EscapeString(httpx.T(httpx.RequestLocale(r), "reports.library.print.ok"))+"</span>")
	})

	// A4: a page of its own, printed by the browser.
	mux.HandleFunc("GET /reports/library/print", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "reports") {
			return
		}
		res, id, _, ok := runReportLib(d, w, r)
		if !ok {
			return
		}
		if !res.Entry.Def.Prints(reportspec.PrintA4) {
			httpx.RenderError(w, r, http.StatusForbidden, "reports.library.print.not_allowed", nil)
			return
		}
		loc := httpx.ResolveLocale(w, r)
		v := reportLibViewOf(loc, id, res, false)
		httpx.Render("ui/pages/report_print.html", map[string]any{
			"title":     v.Title,
			"theme":     d.ResolvedTheme(r),
			"menuItems": d.MenuSnapshot(),
			"Shop":      shopNameOrEmpty(r.Context(), d),
			"V":         v,
			"PrintedAt": httpx.FormatDateTime(time.Now(), loc),
			"PrintedBy": reportLibPrintedBy(r),
		})(w, r)
	})
}
