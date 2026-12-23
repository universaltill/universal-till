package pages

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/httpx"
)

// Owner check of ut-docs#7947: revenue per item, the chosen report's chip,
// and days in the shop's date format.

func reportFixesDeps(t *testing.T) (get func(path string) string, day string) {
	t.Helper()
	dp := newDesignerTestDeps(t)
	t.Setenv("UT_AUTH", "on")
	mux := http.NewServeMux()
	registerReportsPage(mux, dp)
	day = time.Now().Format("2006-01-02")
	for _, q := range []string{
		`INSERT INTO items (id, sku, name, base_price) VALUES ('it-cut', 'CUT', 'Haircut', 1500), ('it-wax', 'WAX', 'Wax', 900)`,
		`INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, tax_total, total, created_at, local_date)
VALUES ('s1', 'R-s1', 'completed', 'sale', 'GBP', 3900, 0, 3900, '` + day + `T10:00:00Z', '` + day + `'),
       ('r1', 'R-r1', 'completed', 'return', 'GBP', 900, 0, 900, '` + day + `T11:00:00Z', '` + day + `')`,
		`INSERT INTO sale_lines (id, sale_id, line_no, item_id, name_snapshot, quantity, unit_price, tax_rate_bp, tax_amount, total_before_tax, total_after_tax)
VALUES ('s1-l1', 's1', 1, 'it-cut', 'Haircut', 2, 1500, 0, 0, 3000, 3000), ('s1-l2', 's1', 2, 'it-wax', 'Wax', 1, 900, 0, 0, 900, 900),
       ('r1-l1', 'r1', 1, 'it-wax', 'Wax', 1, 900, 0, 0, 900, 900)`,
	} {
		if _, err := dp.Db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	manager := auth.User{ID: "m1", Role: "manager"}
	return func(path string) string {
		t.Helper()
		req := auth.WithUser(httptest.NewRequest(http.MethodGet, path, nil), manager)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d\n%.800s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}, day
}

// A barber shop reads revenue per service: the packed Sales by item report
// shows each item's sales value (refund lines subtracted) beside its units.
func TestReportsLibrary_SalesByItemShowsRevenue(t *testing.T) {
	get, _ := reportFixesDeps(t)
	if tab := get("/ui/reports/tab/library"); !strings.Contains(tab, "Sales by item") {
		t.Fatalf("the library does not list Sales by item:\n%s", tab)
	}
	run := get("/ui/reports/library/run?id=builtin%3Asales_by_item&preset=today")
	// Haircut 2 x 15.00; Wax sold 9.00 and refunded 9.00; total 30.00.
	for _, want := range []string{"Haircut", "£30.00", "Wax", "£0.00", "Sales value"} {
		if !strings.Contains(run, want) {
			t.Errorf("sales_by_item missing %q\n%s", want, run)
		}
	}
	if strings.Contains(run, "sales_minor") {
		t.Errorf("a column is headed with a catalogue id:\n%s", run)
	}
}

var libChipRe = regexp.MustCompile(`(?s)<button[^>]*class="chip"[^>]*run\?id=([a-z_:]+)"[^>]*>`)

// selectedChips lists the report ids whose chip is marked as the chosen one in
// the report list of html.
func selectedChips(t *testing.T, html string) (all, chosen []string) {
	t.Helper()
	i := strings.Index(html, `id="report-lib-chips"`)
	if i < 0 {
		t.Fatalf("no report chip list (#report-lib-chips):\n%.1500s", html)
	}
	list := html[i:]
	if j := strings.Index(list, "</div>"); j > 0 {
		list = list[:j]
	}
	for _, m := range libChipRe.FindAllStringSubmatch(list, -1) {
		all = append(all, m[1])
		if strings.Contains(m[0], `aria-current="true"`) {
			chosen = append(chosen, m[1])
		}
	}
	return all, chosen
}

// The chosen report's chip is the selected one: running a report sends the
// chip list again (an out-of-band swap) with that report marked, so the first
// chip does not stay green.
func TestReportsLibrary_ChosenChipIsSelected(t *testing.T) {
	get, _ := reportFixesDeps(t)
	all, chosen := selectedChips(t, get("/ui/reports/tab/library"))
	if len(all) < 3 || len(chosen) != 1 || chosen[0] != all[0] {
		t.Fatalf("the tab marks %v of %v; want the first only", chosen, all)
	}
	run := get("/ui/reports/library/run?id=builtin%3Atop_items")
	if !strings.Contains(run, `id="report-lib-chips" hx-swap-oob="true"`) {
		t.Fatalf("running a report does not send the chip list again:\n%.1500s", run)
	}
	all2, chosen := selectedChips(t, run)
	if len(all2) != len(all) || len(chosen) != 1 || chosen[0] != "builtin:top_items" {
		t.Fatalf("after choosing top_items the list marks %v of %v", chosen, all2)
	}
	// Changing the period of the chosen report keeps it chosen.
	_, chosen = selectedChips(t, get("/ui/reports/library/run?id=builtin%3Asales_summary&preset=yesterday"))
	if len(chosen) != 1 || chosen[0] != "builtin:sales_summary" {
		t.Fatalf("after a period change the list marks %v", chosen)
	}
}

// A day, and a week (its Monday), are shown in the shop's date format like the
// rest of the till, never as 2026-11-23; a month as month/year.
func TestReportsLibrary_DaysInTheShopsDateFormat(t *testing.T) {
	get, day := reportFixesDeps(t)
	now := time.Now()
	run := get("/ui/reports/library/run?id=builtin%3Asales_over_time&preset=today")
	want := httpx.FormatDate(now, "en")
	if !strings.Contains(run, "<td>"+want+"</td>") {
		t.Errorf("day row is not shown as %s:\n%s", want, run)
	}
	if strings.Contains(run, "<td>"+day) {
		t.Errorf("a row still shows the ISO day %s", day)
	}
	monday := now.AddDate(0, 0, -((int(now.Weekday()) + 6) % 7))
	run = get("/ui/reports/library/run?id=builtin%3Asales_over_time&preset=today&group_by=week")
	if want := httpx.FormatDate(monday, "en"); !strings.Contains(run, "<td>"+want+"</td>") {
		t.Errorf("week row is not shown as %s:\n%s", want, run)
	}
	run = get("/ui/reports/library/run?id=builtin%3Asales_over_time&preset=today&group_by=month")
	if want := now.Format("01/2006"); !strings.Contains(run, "<td>"+want+"</td>") || strings.Contains(run, "<td>"+now.Format("2006-01")+"</td>") {
		t.Errorf("month row is not shown as %s:\n%s", want, run)
	}
	if got := reportLibDimValue("de-DE", "day", "2025-03-04"); got != "04.03.2025" {
		t.Errorf("de-DE day = %q", got)
	}
	if got := reportLibDimValue("en", "day", "not-a-date"); got != "not-a-date" {
		t.Errorf("an unreadable day must show as it is, got %q", got)
	}
}

// Review finding 2: a report with no group-by (Sales summary) has one row of
// figures and no label column, so each figure sits under its own heading.
func TestReportsLibrary_UngroupedReportHasNoLabelCell(t *testing.T) {
	get, _ := reportFixesDeps(t)
	run := get("/ui/reports/library/run?id=builtin%3Asales_summary")
	head := run[strings.Index(run, "<thead>"):strings.Index(run, "</thead>")]
	body := run[strings.Index(run, "<tbody>"):strings.Index(run, "</tbody>")]
	if th, td := strings.Count(head, "<th ")+strings.Count(head, "<th>"), strings.Count(body, "<td"); th == 0 || th != td {
		t.Fatalf("%d headings but %d cells in the row:\n%s", th, td, run)
	}
	if strings.Contains(run, "<tfoot>") {
		t.Errorf("an ungrouped report's one row is already the total:\n%s", run)
	}
}
