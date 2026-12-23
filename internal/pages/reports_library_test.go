package pages

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
)

// ut-docs#7947 AC1/AC10: a manager opens Reports → Reports library, runs Sales
// by staff and taps a staff member for their lines; the Nobody line is shown
// apart with the note.
func TestReportsLibrary_ManagerRunsSalesByStaff(t *testing.T) {
	dp := newDesignerTestDeps(t)
	t.Setenv("UT_AUTH", "on")
	mux := http.NewServeMux()
	registerReportsPage(mux, dp)
	day := time.Now().Format("2006-01-02")
	db := dp.Db
	for _, q := range []string{
		`INSERT OR IGNORE INTO tax_codes (id, name, rate_basis_points, is_active) VALUES ('tax-0', 'Zero', 0, 1)`,
		`INSERT INTO items (id, sku, name, base_price, tax_code_id) VALUES ('it-cut', 'CUT', 'Haircut', 1500, 'tax-0')`,
		`INSERT INTO staff (id, name, sort) VALUES ('st-a', 'Ali', 1), ('st-b', 'Sam', 2)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for i, l := range []struct {
		id, staff string
		total     int64
	}{{"a1", "st-a", 1500}, {"a2", "st-a", 1500}, {"b1", "st-b", 2000}, {"n1", "", 500}} {
		if _, err := db.Exec(`INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, tax_total, total, created_at, local_date)
VALUES (?, ?, 'completed', 'sale', 'GBP', ?, 0, ?, ?, ?)`, l.id, "R-"+l.id, l.total, l.total, day+"T10:0"+string(rune('0'+i))+":00Z", day); err != nil {
			t.Fatal(err)
		}
		var sid any
		if l.staff != "" {
			sid = l.staff
		}
		if _, err := db.Exec(`INSERT INTO sale_lines (id, sale_id, line_no, item_id, name_snapshot, quantity, unit_price, tax_rate_bp, tax_amount, total_before_tax, total_after_tax, staff_id)
VALUES (?, ?, 1, 'it-cut', 'Haircut', 1, ?, 0, 0, ?, ?, ?)`, l.id+"-l1", l.id, l.total, l.total, l.total, sid); err != nil {
			t.Fatal(err)
		}
	}
	manager := auth.User{ID: "m1", Role: "manager"}
	get := func(path string) string {
		req := auth.WithUser(httptest.NewRequest(http.MethodGet, path, nil), manager)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d\n%.800s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	tab := get("/ui/reports/tab/library")
	if !strings.Contains(tab, "Sales by staff") || !strings.Contains(tab, "/ui/reports/library/run?id=builtin:sales_by_staff") {
		t.Fatalf("tab lists no Sales by staff:\n%s", tab)
	}
	run := get("/ui/reports/library/run?id=builtin%3Asales_by_staff")
	for _, want := range []string{"Ali", "£30.00", "Sam", "£20.00", "£50.00", "No one chosen", "£5.00", "/ui/reports/library/staff-lines?", "staff=st-a"} {
		if !strings.Contains(run, want) {
			t.Errorf("run missing %q\n%s", want, run)
		}
	}
	if strings.Index(run, "Ali") > strings.Index(run, "Sam") {
		t.Error("sorted by net, highest first")
	}
	lines := get("/ui/reports/library/staff-lines?staff=st-a&from=" + day + "&to=" + day)
	if strings.Count(lines, "Haircut") != 2 || !strings.Contains(lines, "/journal/R-a1") {
		t.Fatalf("drill-down:\n%s", lines)
	}
	// Owner check: the lines panel names whose lines it shows, and the tapped
	// staff button is the selected one (sent again out of band, like the
	// report chips); "No one chosen" is selected only when it was tapped.
	if n := strings.Count(run, `data-staff-pick`); n != 3 {
		t.Fatalf("run has %d staff buttons, want Ali, Sam and No one chosen:\n%s", n, run)
	}
	if strings.Contains(staffPicks(t, run), "selected") {
		t.Errorf("a fresh run marks a staff button as chosen:\n%s", run)
	}
	q := "&id=builtin%3Asales_by_staff&from=" + day + "&to=" + day
	lines = get("/ui/reports/library/staff-lines?staff=st-a" + q)
	if !strings.Contains(lines, "Ali · lines") {
		t.Errorf("the lines heading does not name Ali:\n%s", lines)
	}
	if got, want := staffPicks(t, lines), "id-st-a:selected:oob id-st-b:oob none:oob"; got != want {
		t.Errorf("after tapping Ali the buttons are %q, want %q\n%s", got, want, lines)
	}
	lines = get("/ui/reports/library/staff-lines?staff=" + q)
	if !strings.Contains(lines, "No one chosen · lines") {
		t.Errorf("the lines heading does not say No one chosen:\n%s", lines)
	}
	if got, want := staffPicks(t, lines), "id-st-a:oob id-st-b:oob none:selected:oob"; got != want {
		t.Errorf("after tapping No one chosen the buttons are %q, want %q\n%s", got, want, lines)
	}
	// Review finding 8: a chosen grouping travels with the staff button, so
	// the lines answer runs the report the same way and can tick the name.
	grouped := get("/ui/reports/library/run?id=builtin%3Asales_by_staff&group_by=staff")
	if m := staffPickRe.FindString(grouped); !strings.Contains(m, "group_by=staff") {
		t.Errorf("the staff button drops the chosen grouping: %s", m)
	}
	// A report the till cannot run is refused on its route, not only hidden.
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/reports/library/run?id=builtin%3Anope", nil), manager)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown report = %d", rec.Code)
	}
}

// R7 on screen: an archived Z with staff shows By staff with the Nobody row.
func TestEODTab_ShowsByStaff(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	if _, err := dp.Db.ExecContext(t.Context(), `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2026-01-01',
'{"day":"2026-01-01","sales_count":2,"net":3500,"staff":[{"staff_id":"st-a","name":"Ali","net":3000,"refunded":0,"qty":2,"lines":2},{"staff_id":"","name":"","net":500,"refunded":0,"qty":1,"lines":1}]}')`); err != nil {
		t.Fatal(err)
	}
	body := getReportsTab(t, mux, "eod", "").Body.String()
	for _, want := range []string{"By staff", "Ali", "£30.00", "No one chosen"} {
		if !strings.Contains(body, want) {
			t.Errorf("eod tab missing %q\n%s", want, body)
		}
	}
}

var staffPickRe = regexp.MustCompile(`(?s)<button[^>]*id="report-lib-staff-([A-Za-z0-9_-]+)"[^>]*data-staff-pick[^>]*>`)

// staffPicks lists the staff buttons of html in order: the id suffix, then
// ":selected" for the chosen one and ":oob" for an out-of-band swap.
func staffPicks(t *testing.T, html string) string {
	t.Helper()
	var out []string
	for _, m := range staffPickRe.FindAllStringSubmatch(html, -1) {
		s := m[1]
		if strings.Contains(m[0], `aria-current="true"`) {
			s += ":selected"
		}
		if strings.Contains(m[0], `hx-swap-oob="true"`) {
			s += ":oob"
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}
