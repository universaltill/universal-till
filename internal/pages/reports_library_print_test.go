package pages

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/print"
	"github.com/universaltill/universal-till/reportspec"
)

// ut-docs#7947 (printing): a report prints the way its definition allows:
// "receipt" on the till's receipt printer (the X report's path, offline),
// "a4" as a print-friendly page.

func reportPrintDeps(t *testing.T) (*common.Deps, *http.ServeMux, func(method, path string, u auth.User) *httptest.ResponseRecorder) {
	t.Helper()
	dp := newDesignerTestDeps(t)
	t.Setenv("UT_AUTH", "on")
	mux := http.NewServeMux()
	registerReportsPage(mux, dp)
	day := time.Now().Format("2006-01-02")
	for _, q := range []string{
		`INSERT INTO items (id, sku, name, base_price) VALUES ('it-cut', 'CUT', 'Haircut', 1500), ('it-wax', 'WAX', 'Wax', 900)`,
		`INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, tax_total, total, created_at, local_date)
VALUES ('s1', 'R-s1', 'completed', 'sale', 'GBP', 3900, 0, 3900, '` + day + `T10:00:00Z', '` + day + `')`,
		`INSERT INTO sale_lines (id, sale_id, line_no, item_id, name_snapshot, quantity, unit_price, tax_rate_bp, tax_amount, total_before_tax, total_after_tax)
VALUES ('s1-l1', 's1', 1, 'it-cut', 'Haircut', 2, 1500, 0, 0, 3000, 3000), ('s1-l2', 's1', 2, 'it-wax', 'Wax', 1, 900, 0, 0, 900, 900)`,
	} {
		if _, err := dp.Db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return dp, mux, func(method, path string, u auth.User) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, auth.WithUser(httptest.NewRequest(method, path, nil), u))
		return rec
	}
}

var (
	rpManager = auth.User{ID: "m1", Role: "manager", DisplayName: "Morgan"}
	rpCashier = auth.User{ID: "c1", Role: "cashier", DisplayName: "Casey"}
)

// The result offers one Print button per style the definition allows.
func TestReportsLibrary_PrintButtonsFollowTheDefinition(t *testing.T) {
	_, _, do := reportPrintDeps(t)
	both := do("GET", "/ui/reports/library/run?id=builtin%3Asales_by_item&preset=today", rpManager).Body.String()
	for _, want := range []string{`hx-post="/api/reports/library/print?id=builtin%3Asales_by_item&amp;preset=today"`, "Print on the receipt printer",
		`href="/reports/library/print?id=builtin%3Asales_by_item&amp;preset=today"`, "Print on A4", `id="report-lib-print-msg"`} {
		if !strings.Contains(both, want) {
			t.Errorf("a receipt+a4 report lacks %q\n%s", want, both)
		}
	}
	a4 := do("GET", "/ui/reports/library/run?id=builtin%3Astock_low", rpManager).Body.String()
	if !strings.Contains(a4, `href="/reports/library/print?id=builtin%3Astock_low`) || strings.Contains(a4, "/api/reports/library/print") {
		t.Errorf("an a4-only report must offer A4 and no receipt print:\n%s", a4)
	}
}

func TestReportsLibrary_ReceiptPrint(t *testing.T) {
	dp, _, do := reportPrintDeps(t)
	p := newFakeKitchenPrinter(t)
	setNetworkPrinter(t, dp, p.addr)
	rec := do("POST", "/api/reports/library/print?id=builtin%3Asales_by_item&preset=today", rpManager)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Report sent to the receipt printer") {
		t.Fatalf("print = %d %s", rec.Code, rec.Body.String())
	}
	jobs := p.Settle(1)
	if len(jobs) != 1 {
		t.Fatalf("jobs = %d, want 1", len(jobs))
	}
	today := httpx.FormatDateLatin(time.Now(), httpx.DefaultLocale())
	for _, want := range []string{"Corner Shop", "Sales by item", today, "Printed", "Morgan", "Haircut", "Wax",
		httpx.FormatMoneyPrint(3000, "en", "utf8"), httpx.FormatMoneyPrint(3900, "en", "utf8"), "Total", "Sales value"} {
		if !strings.Contains(jobs[0], want) {
			t.Errorf("the slip lacks %q:\n%s", want, jobs[0])
		}
	}
	for _, bad := range []string{"sales_minor", "END OF DAY", string(print.DrawerKickBytes(2))} {
		if strings.Contains(jobs[0], bad) {
			t.Errorf("the slip must not contain %q", bad)
		}
	}
}

func TestReportsLibrary_ReceiptPrintRefusals(t *testing.T) {
	dp, _, do := reportPrintDeps(t)
	// No receipt printer: said plainly, never a silent success.
	rec := do("POST", "/api/reports/library/print?id=builtin%3Asales_by_item&preset=today", rpManager)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "receipt printer") {
		t.Errorf("printer off = %d %s", rec.Code, rec.Body.String())
	}
	p := newFakeKitchenPrinter(t)
	setNetworkPrinter(t, dp, p.addr)
	// A report whose definition does not allow the receipt printer.
	rec = do("POST", "/api/reports/library/print?id=builtin%3Astock_low", rpManager)
	if rec.Code != http.StatusForbidden {
		t.Errorf("a4-only report on the receipt printer = %d %s", rec.Code, rec.Body.String())
	}
	if rec = do("POST", "/api/reports/library/print?id=builtin%3Anope", rpManager); rec.Code != http.StatusNotFound {
		t.Errorf("unknown report = %d", rec.Code)
	}
	for _, path := range []string{"/api/reports/library/print?id=builtin%3Asales_by_item", "/reports/library/print?id=builtin%3Asales_by_item"} {
		method := "POST"
		if strings.HasPrefix(path, "/reports") {
			method = "GET"
		}
		if rec = do(method, path, rpCashier); rec.Code != http.StatusForbidden {
			t.Errorf("cashier %s %s = %d", method, path, rec.Code)
		}
	}
	if jobs := p.Settle(0); len(jobs) != 0 {
		t.Errorf("a refused print reached the printer: %d jobs", len(jobs))
	}
}

// A receipt is never cut short: more rows than a slip holds is refused whole.
func TestReportLibReceiptDoc_Layouts(t *testing.T) {
	cell := func(v int64) reportLibCell { return reportLibCell{Money: true, Value: v, M: money.FromMinor(v)} }
	v := reportLibView{Title: "Sales by item", Windowed: true, From: "2025-03-03", To: "2025-03-04",
		Columns: []string{"Item", "Sales value", "Items"}, GroupCols: 1,
		Rows:   []reportLibRow{{Label: "Haircut", Cells: []reportLibCell{cell(3000), {Value: 2, Q: 2}}}},
		Totals: []reportLibCell{cell(3000), {Value: 2, Q: 2}}}
	doc, err := buildReportLibReceiptDoc(v, "Corner Shop", "Morgan", "utf8", time.Date(2025, 3, 4, 15, 4, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	text := doc.StoreName + "\n" + strings.Join(doc.Meta, "\n") + "\n" + strings.Join(doc.Footer, "\n")
	for _, want := range []string{"Corner Shop", "Sales by item", "03/03/2025", "04/03/2025", "15:04", "Morgan", "Haircut", "Total"} {
		if !strings.Contains(text, want) {
			t.Errorf("doc lacks %q:\n%s", want, text)
		}
	}
	for _, line := range append(append([]string{}, doc.Meta...), doc.Footer...) {
		if print.DisplayWidth(line) > print.Width {
			t.Errorf("line wider than the roll (%d): %q", print.DisplayWidth(line), line)
		}
	}
	// Four figures per row: stacked, one figure per line under the name.
	wide := v
	wide.Columns = []string{"Staff", "Sales", "Items", "Lines", "Refunds"}
	wide.Rows = []reportLibRow{{Label: "A very long staff member name that will not fit on one line of paper", Cells: []reportLibCell{cell(1), cell(2), cell(3), cell(4)}}}
	wide.Totals = []reportLibCell{cell(1), cell(2), cell(3), cell(4)}
	doc, err = buildReportLibReceiptDoc(wide, "Corner Shop", "", "utf8", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range doc.Footer {
		if print.DisplayWidth(line) > print.Width {
			t.Errorf("stacked line wider than the roll: %q", line)
		}
	}
	if joined := strings.Join(doc.Footer, "\n"); !strings.Contains(joined, "Refunds") || !strings.Contains(joined, "Lines") {
		t.Errorf("stacked rows name each figure:\n%s", joined)
	}
	long := v
	long.Rows = make([]reportLibRow, reportspec.ReceiptMaxRows+1)
	if _, err := buildReportLibReceiptDoc(long, "S", "", "utf8", time.Now()); err == nil {
		t.Error("more rows than a slip holds must be refused")
	}
	long.Rows, long.Truncated = v.Rows, true
	if _, err := buildReportLibReceiptDoc(long, "S", "", "utf8", time.Now()); err == nil {
		t.Error("a result cut at its row limit must not be printed as if whole")
	}
}

// A4: a page of its own with a print stylesheet, the shop, the title, the
// period, the table and the totals; it asks the browser to print.
func TestReportsLibrary_A4Page(t *testing.T) {
	dp, _, do := reportPrintDeps(t)
	if err := dp.Settings.Set(t.Context(), "store.name", "Corner Shop"); err != nil {
		t.Fatal(err)
	}
	rec := do("GET", "/reports/library/print?id=builtin%3Asales_by_item&preset=today", rpManager)
	if rec.Code != http.StatusOK {
		t.Fatalf("a4 page = %d\n%.600s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"size: A4", `class="report-print-doc"`, "Corner Shop", "Sales by item", httpx.FormatDate(time.Now(), "en"),
		"Haircut", "£30.00", "£39.00", "Total", `data-action="print"`, "data-autoprint", "Morgan"} {
		if !strings.Contains(body, want) {
			t.Errorf("a4 page lacks %q", want)
		}
	}
	if strings.Contains(body, "hx-get=\"/ui/reports/library/run") {
		t.Error("the printed page carries the screen's controls")
	}
	// Not printable at all: a shop report whose definition says nothing.
	if _, err := dp.Db.Exec(`UPDATE report_definitions SET print = '[]' WHERE id = 'top_items'`); err != nil {
		t.Fatal(err)
	}
	if rec = do("GET", "/reports/library/print?id=builtin%3Atop_items", rpManager); rec.Code != http.StatusForbidden {
		t.Errorf("a report that is not printable = %d", rec.Code)
	}
	run := do("GET", "/ui/reports/library/run?id=builtin%3Atop_items", rpManager).Body.String()
	if strings.Contains(run, "library/print") {
		t.Errorf("a report that is not printable shows a Print button:\n%s", run)
	}
}
