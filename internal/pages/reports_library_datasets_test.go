package pages

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/reportspec"
)

// ut-docs#7947 T3: every name a report can show has an English label, so no
// column is headed with a catalogue id such as "net_ex_vat_minor".
func TestReportsLibrary_EveryCatalogueNameHasALabel(t *testing.T) {
	for _, ds := range reportspec.Datasets {
		names := []string{}
		for _, d := range ds.Dims {
			names = append(names, d.Name)
		}
		for _, m := range ds.Measures {
			names = append(names, m.Name)
		}
		for _, n := range names {
			k, ok := reportLibColKeys[n]
			if !ok {
				t.Errorf("%s.%s has no column label", ds.ID, n)
				continue
			}
			if got := httpx.T("en", k); got == "" || got == k {
				t.Errorf("%s.%s: key %s is not in en.json", ds.ID, n, k)
			}
		}
	}
}

// The standard reports run from the page on a free till: sales with a total
// row whose average is the ratio of the totals, and stock with no period.
func TestReportsLibrary_ManagerRunsStandardReports(t *testing.T) {
	dp := newDesignerTestDeps(t)
	t.Setenv("UT_AUTH", "on")
	mux := http.NewServeMux()
	registerReportsPage(mux, dp)
	day := time.Now().Format("2006-01-02")
	for _, q := range []string{
		`INSERT INTO categories (id, name) VALUES ('c-hot', 'Hot drinks')`,
		`INSERT INTO items (id, sku, name, base_price, category_id) VALUES ('it-tea', 'TEA', 'Tea', 200, 'c-hot')`,
		`INSERT INTO stock_locations (id, name) VALUES ('loc-t3', 'Shop floor')`,
		`INSERT INTO inventory (id, item_id, location_id, quantity) VALUES ('inv-tea', 'it-tea', 'loc-t3', 2.5)`,
		`INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, tax_total, total, created_at, local_date)
VALUES ('s1', 'R-s1', 'completed', 'sale', 'GBP', 400, 0, 400, '` + day + `T10:00:00Z', '` + day + `'),
       ('s2', 'R-s2', 'completed', 'sale', 'GBP', 200, 0, 200, '` + day + `T10:05:00Z', '` + day + `')`,
		`INSERT INTO sale_lines (id, sale_id, line_no, item_id, name_snapshot, quantity, unit_price, tax_rate_bp, tax_amount, total_before_tax, total_after_tax)
VALUES ('s1-l1', 's1', 1, 'it-tea', 'Tea', 2, 200, 0, 0, 400, 400), ('s2-l1', 's2', 1, 'it-tea', 'Tea', 1, 200, 0, 0, 200, 200)`,
	} {
		if _, err := dp.Db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	manager := auth.User{ID: "m1", Role: "manager"}
	get := func(path string) string {
		t.Helper()
		req := auth.WithUser(httptest.NewRequest(http.MethodGet, path, nil), manager)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d\n%.800s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	tab := get("/ui/reports/tab/library")
	for _, want := range []string{"Sales summary", "Best-selling items", "Low stock", "Stock value by category"} {
		if !strings.Contains(tab, want) {
			t.Errorf("tab does not list %q", want)
		}
	}
	if strings.Contains(tab, "Needs a till update") {
		t.Errorf("a packed template shows Needs a till update:\n%s", tab)
	}
	over := get("/ui/reports/library/run?id=builtin%3Asales_over_time&preset=today")
	for _, want := range []string{"Average sale", "£6.00", "£3.00"} {
		if !strings.Contains(over, want) {
			t.Errorf("sales_over_time missing %q\n%s", want, over)
		}
	}
	top := get("/ui/reports/library/run?id=builtin%3Atop_items")
	if !strings.Contains(top, "Tea") || strings.Contains(top, "units_sold") {
		t.Errorf("top_items:\n%s", top)
	}
	low := get("/ui/reports/library/run?id=builtin%3Astock_low")
	for _, want := range []string{"Tea", "On hand", "2.5", "This report has no period"} {
		if !strings.Contains(low, want) {
			t.Errorf("stock_low missing %q\n%s", want, low)
		}
	}
	if strings.Contains(low, `type="date"`) || strings.Contains(low, "2500") {
		t.Errorf("a stock report has no period and shows units, not thousandths:\n%s", low)
	}
}
