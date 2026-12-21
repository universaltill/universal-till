package pages

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7946: the Customers page. The 403 rows for a cashier live in
// cashier_sale_only_test.go's saleOnlyRoutes.

func customersRig(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	dp := newDesignerTestDeps(t)
	dp.Menu = baseMenu
	t.Setenv("UT_AUTH", "on")
	// The quick-add cap is shared with the plugin customer field (one hourly
	// budget per user), so each rig starts with an empty one, whatever ran
	// before it under -shuffle.
	customerAdds = quickAddLimiter{}
	httpx.InitRailVisibility(menuPredicateChecker(dp))
	t.Cleanup(func() { httpx.InitRailVisibility(nil) })
	mux := http.NewServeMux()
	registerCustomers(mux, dp)
	at := time.Now().UTC().AddDate(0, 0, -3).Format("2006-01-02T15:04:05Z")
	for _, q := range []string{
		`INSERT INTO customers (id, name, phone, email, address, notes) VALUES ('c-pat','Pat Example','07700 900123','pat@example.com','1 High Street','Prefers a #2 fade')`,
		`INSERT INTO customers (id, name) VALUES ('c-lee','Lee Sample')`,
		`INSERT INTO sales (id, receipt_no, display_no, status, sale_type, subtotal, total, customer_id, created_at, completed_at) VALUES ('s-live','R-LIVE','D-LIVE','completed','sale',1500,1500,'c-pat','` + at + `','` + at + `')`,
	} {
		if _, err := dp.Db.Exec(q); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	if _, err := dp.Db.Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO reset_batches (id, created_at) VALUES ('rb1', ?)`, at); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO sales_archive (id, receipt_no, display_no, status, sale_type, tender_type, offline, sync_status, sync_attempts, currency, subtotal, discount_total, tax_total, total, rounding, created_at, completed_at, till_id, service_charge_amount, order_type, order_status, customer_id, reset_batch_id) VALUES ('s-arch','R-ARCH','D-ARCH','completed','sale','cash',0,'queued',0,'GBP',900,0,0,900,0,?,?,'',0,'','','c-pat','rb1')`, at, at); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO sale_lines (id, sale_id, line_no, item_id, name_snapshot, quantity, unit_price, line_discount, tax_rate_bp, tax_amount, total_before_tax, total_after_tax, staff_name) VALUES ('l1','s-live',1,'i1','Haircut',1,1500,0,0,0,1500,1500,'Sam')`); err != nil {
		t.Fatal(err)
	}
	return mux, dp
}

var custManager = auth.User{ID: "m1", Role: "manager"}

func custDo(mux *http.ServeMux, method, path string, form url.Values, hdr map[string]string) *httptest.ResponseRecorder {
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	req = auth.WithUser(req, custManager)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// custDoAs is custDo for another signed-in user (a cashier).
func custDoAs(mux *http.ServeMux, u auth.User, method, path string, form url.Values) *httptest.ResponseRecorder {
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	req = auth.WithUser(req, u)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestCustomersPage_ManagerListsNoStore(t *testing.T) {
	mux, _ := customersRig(t)
	rec := custDo(mux, http.MethodGet, "/customers", nil, nil)
	if rec.Code != 200 {
		t.Fatalf("status %d: %.400s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"Pat Example", "Lee Sample", `id="customers-intro"`, `href="/customers/c-pat"`} {
		if !strings.Contains(body, want) {
			t.Errorf("list lacks %q", want)
		}
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q", cc)
	}
	frag := custDo(mux, http.MethodGet, "/ui/customers/list?q=lee", nil, nil)
	if frag.Code != 200 || !strings.Contains(frag.Body.String(), "Lee Sample") || strings.Contains(frag.Body.String(), "Pat Example") {
		t.Fatalf("search fragment: %d %.300s", frag.Code, frag.Body.String())
	}
	if frag.Header().Get("Cache-Control") != "no-store" {
		t.Error("fragment must be no-store")
	}
	none := custDo(mux, http.MethodGet, "/ui/customers/list?q=zzzz", nil, nil)
	if !strings.Contains(none.Body.String(), "No customer matches this search.") {
		t.Errorf("no-match state missing: %.300s", none.Body.String())
	}
}

func TestCustomersPage_LoadMoreRow(t *testing.T) {
	mux, dp := customersRig(t)
	for i := 0; i < 55; i++ {
		if _, err := dp.Db.Exec(`INSERT INTO customers (id, name) VALUES (?, ?)`, fmt.Sprintf("bulk%02d", i), fmt.Sprintf("Zed %02d", i)); err != nil {
			t.Fatal(err)
		}
	}
	first := custDo(mux, http.MethodGet, "/customers?q=zed", nil, nil).Body.String()
	if !strings.Contains(first, `id="customers-more"`) || !strings.Contains(first, "offset=50") || strings.Contains(first, "Zed 50") {
		t.Fatalf("first page must show 50 rows and a load-more row to offset 50")
	}
	more := custDo(mux, http.MethodGet, "/ui/customers/list?q=zed&offset=50", nil, nil).Body.String()
	if !strings.Contains(more, "Zed 50") || !strings.Contains(more, "Zed 54") || strings.Contains(more, `id="customers-more"`) {
		t.Fatalf("second page must end the list: %.400s", more)
	}
}

func TestCustomerDetail_RendersNotesAndVisits(t *testing.T) {
	mux, _ := customersRig(t)
	rec := custDo(mux, http.MethodGet, "/customers/c-pat", nil, nil)
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"Pat Example", "pat@example.com", "1 High Street", "Haircut", "Sam", "D-LIVE", "D-ARCH", `href="/journal/R-LIVE"`, `href="tel:07700`} {
		if !strings.Contains(body, want) {
			t.Errorf("detail lacks %q", want)
		}
	}
	if strings.Contains(body, `/journal/R-ARCH`) {
		t.Error("an archived sale must not link to the journal")
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Error("detail must be no-store")
	}
	nf := custDo(mux, http.MethodGet, "/customers/nope", nil, nil)
	if nf.Code != 404 || !strings.Contains(nf.Body.String(), "There is no such customer on this till.") || !strings.Contains(nf.Body.String(), "<html") {
		t.Fatalf("unknown id: %d %.300s", nf.Code, nf.Body.String())
	}
}

func TestCustomerAddresses_PostRules(t *testing.T) {
	mux, dp := customersRig(t)
	count := func() (n int) {
		_ = dp.Db.QueryRow(`SELECT COUNT(*) FROM customer_address WHERE customer_id='c-pat'`).Scan(&n)
		return
	}
	setSetting(t, dp, "store.country", "GB")
	add := url.Values{"kind": {"address"}, "address_line1": {"9 New Street"}, "address_city": {"Leeds"}, "address_country": {"GB"}}
	if rec := custDo(mux, http.MethodPost, "/ui/customers/c-pat/addresses", add, map[string]string{"Origin": "https://evil.example.org"}); rec.Code != 403 || count() != 0 {
		t.Fatalf("cross-site: %d rows=%d", rec.Code, count())
	}
	if code, _, body := custPost(mux, "/ui/customers/c-pat/addresses", url.Values{"kind": {"address"}}); code != 400 || !strings.Contains(body, "Enter the first line of the address.") || count() != 0 {
		t.Fatalf("no line 1: %d rows=%d", code, count())
	}
	if code, loc, _ := custPost(mux, "/ui/customers/c-pat/addresses", add); code != http.StatusSeeOther || loc != "/customers/c-pat" || count() != 1 {
		t.Fatalf("add: %d %q rows=%d", code, loc, count())
	}
	var id string
	_ = dp.Db.QueryRow(`SELECT id FROM customer_address WHERE customer_id='c-pat'`).Scan(&id)
	// A second Delivery address replaces the first: it moves to history.
	add.Set("address_line1", "5 Elm Way")
	if code, _, _ := custPost(mux, "/ui/customers/c-pat/addresses", add); code != http.StatusSeeOther || count() != 2 {
		t.Fatalf("replace: %d rows=%d", code, count())
	}
	installRefPacks(t)
	page := custDo(mux, http.MethodGet, "/customers/c-pat/addresses/new", nil, nil).Body.String()
	for _, want := range []string{"Replaces", "5 Elm Way", "Also use for billing", `name="kind"`, `data-country-pick`, `value="United Kingdom"`, `<li role="option" data-code="FR" data-name="France">`, `name="address_country" value="GB"`} {
		if !strings.Contains(page, want) {
			t.Errorf("add form lacks %q", want)
		}
	}
	if code, _, _ := custPost(mux, "/ui/customers/c-pat/addresses/"+id+"/delete", nil); code != http.StatusNotFound {
		t.Fatalf("delete of a historic row = %d, want 404", code)
	}
	detail := custDo(mux, http.MethodGet, "/customers/c-pat", nil, nil).Body.String()
	if !strings.Contains(detail, "United Kingdom") || strings.Contains(detail, ">GB<") {
		t.Fatal("the card shows the country name, not the code")
	}
	if !strings.Contains(detail, "5 Elm Way") || !strings.Contains(detail, "Delete?") || strings.Contains(detail, "Correct this address") {
		t.Fatal("detail must show the current address with an inline Delete? strip and no correct/moved choice")
	}
	var cur string
	_ = dp.Db.QueryRow(`SELECT id FROM customer_address WHERE customer_id='c-pat' AND valid_to IS NULL`).Scan(&cur)
	edit := custDo(mux, http.MethodGet, "/customers/c-pat/addresses/"+cur+"/edit", nil, nil).Body.String()
	if !strings.Contains(edit, "5 Elm Way") || strings.Contains(edit, "data-addr-search") || strings.Contains(edit, "Replaces") {
		t.Fatal("edit in place: same fields, no search, no chip")
	}
	if code, _, _ := custPost(mux, "/ui/customers/c-pat/addresses/"+cur, url.Values{"kind": {"address"}, "address_line1": {"5 Elm Way, Flat 1"}}); code != http.StatusSeeOther || count() != 2 {
		t.Fatalf("edit: %d rows=%d", code, count())
	}
	if code, _, _ := custPost(mux, "/ui/customers/c-pat/addresses/"+cur+"/delete", nil); code != http.StatusSeeOther {
		t.Fatalf("delete = %d", code)
	}
	var open int
	_ = dp.Db.QueryRow(`SELECT COUNT(*) FROM customer_address WHERE customer_id='c-pat' AND valid_to IS NULL`).Scan(&open)
	if open != 0 || count() != 2 {
		t.Fatalf("after delete: current=%d rows=%d (history is kept)", open, count())
	}
}

func TestCustomers_ReplicaIsReadOnly(t *testing.T) {
	mux, dp := customersRig(t)
	if _, err := dp.Db.Exec(`INSERT INTO settings (key, value) VALUES ('sync.primary_url','http://main.invalid')`); err != nil {
		t.Fatal(err)
	}
	if code, loc, _ := custPost(mux, "/ui/customers/c-pat/addresses", url.Values{"kind": {"address"}, "address_line1": {"x"}}); code != http.StatusSeeOther || !strings.Contains(loc, "ae=replica") {
		t.Fatalf("replica POST: %d %q", code, loc)
	}
	var n int
	_ = dp.Db.QueryRow(`SELECT COUNT(*) FROM customer_address`).Scan(&n)
	if n != 0 {
		t.Fatalf("replica write added %d address rows", n)
	}
	body := custDo(mux, http.MethodGet, "/customers/c-pat", nil, nil).Body.String()
	if !strings.Contains(body, "sync-banner") || strings.Contains(body, "/addresses/new") || strings.Contains(body, "Delete?") {
		t.Fatal("replica detail must show the banner and no add or delete controls")
	}
}

var externalURL = regexp.MustCompile(`(?i)(?:src|href|action|hx-get|hx-post)="https?://([^"/]+)`)

func TestCustomerPages_NoExternalURLs(t *testing.T) {
	mux, _ := customersRig(t)
	for _, p := range []string{"/customers", "/ui/customers/list", "/customers/c-pat"} {
		body := custDo(mux, http.MethodGet, p, nil, nil).Body.String()
		if m := externalURL.FindStringSubmatch(body); m != nil {
			t.Errorf("%s references external host %q", p, m[1])
		}
	}
}

// ut-docs#7946 fix round: detail-page markup and formats.
func TestCustomerDetail_FormatsAndTabs(t *testing.T) {
	mux, _ := customersRig(t)
	body := custDo(mux, http.MethodGet, "/customers/c-pat", nil, nil).Body.String()
	// created_at is SQLite's datetime('now') default: rendered as a locale date, never raw.
	if regexp.MustCompile(`\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}`).MatchString(body) {
		t.Fatal("Customer since rendered the raw stored timestamp")
	}
	for _, want := range []string{`dir="ltr"`, `cust-head`, `<bdi>1 High Street</bdi>`, `data-cpanel="visits"`} {
		if !strings.Contains(body, want) {
			t.Errorf("detail page lacks %q", want)
		}
	}
}

func TestCustomersList_SearchKeptInURLAndEmptyHidesSearch(t *testing.T) {
	mux, dp := customersRig(t)
	req := httptest.NewRequest(http.MethodGet, "/ui/customers/list?q=lee", nil)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, auth.WithUser(req, custManager))
	if got := rec.Header().Get("HX-Replace-Url"); got != "/customers?q=lee" {
		t.Fatalf("HX-Replace-Url = %q", got)
	}
	if body := custDo(mux, http.MethodGet, "/customers", nil, nil).Body.String(); !strings.Contains(body, `name="q"`) || !strings.Contains(body, "Search") {
		t.Fatal("search box missing with customers present")
	}
	if _, err := dp.Db.Exec(`DELETE FROM customers`); err != nil {
		t.Fatal(err)
	}
	body := custDo(mux, http.MethodGet, "/customers", nil, nil).Body.String()
	if strings.Contains(body, `name="q"`) || !strings.Contains(body, "Add a customer by hand, or import a list.") || !strings.Contains(body, `href="/customers/new"`) || !strings.Contains(body, `href="/import"`) {
		t.Fatalf("empty state: search box must be hidden and offer Add customer and Import: %.400s", body)
	}
	if !strings.Contains(custDo(mux, http.MethodGet, "/customers?q=zz", nil, nil).Body.String(), `name="q"`) {
		t.Fatal("a filtered empty list keeps the search box")
	}
}
