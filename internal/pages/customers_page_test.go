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
	for _, want := range []string{"Pat Example", "pat@example.com", "1 High Street", "Prefers a #2 fade", "Haircut", "Sam", "D-LIVE", "D-ARCH", `href="/journal/R-LIVE"`, `href="/settings#settings-data"`} {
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

func TestCustomerNotes_PostRules(t *testing.T) {
	mux, dp := customersRig(t)
	notesOf := func() string {
		var n string
		_ = dp.Db.QueryRow(`SELECT COALESCE(notes,'') FROM customers WHERE id='c-pat'`).Scan(&n)
		return n
	}
	secret := "ALLERGIC-TO-LATEX-xyz"
	// cross-site
	rec := custDo(mux, http.MethodPost, "/ui/customers/c-pat/notes", url.Values{"notes": {secret}}, map[string]string{"Origin": "https://evil.example.org"})
	if rec.Code != 403 || notesOf() != "Prefers a #2 fade" {
		t.Fatalf("cross-site: %d notes=%q", rec.Code, notesOf())
	}
	// too long
	rec = custDo(mux, http.MethodPost, "/ui/customers/c-pat/notes", url.Values{"notes": {strings.Repeat("a", 2001)}}, nil)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "Not saved. Notes can be at most 2000 characters.") || notesOf() != "Prefers a #2 fade" {
		t.Fatalf("too long: %d notes=%q body=%.200s", rec.Code, notesOf(), rec.Body.String())
	}
	// invalid UTF-8: 400 (not 500), stored notes untouched and still shown
	rec = custDo(mux, http.MethodPost, "/ui/customers/c-pat/notes", url.Values{"notes": {"bad\xff"}}, nil)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "Not saved. The notes contain characters") || !strings.Contains(rec.Body.String(), "Prefers a #2 fade") || notesOf() != "Prefers a #2 fade" {
		t.Fatalf("invalid utf-8: %d notes=%q body=%.300s", rec.Code, notesOf(), rec.Body.String())
	}
	// ok
	rec = custDo(mux, http.MethodPost, "/ui/customers/c-pat/notes", url.Values{"notes": {secret}}, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Notes saved.") || notesOf() != secret {
		t.Fatalf("save: %d notes=%q body=%.200s", rec.Code, notesOf(), rec.Body.String())
	}
	// audit row carries no text
	var n int
	var payload, entity string
	if err := dp.Db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(data_json),''), COALESCE(MAX(entity_id),'') FROM audit_log WHERE action='customer_notes_updated'`).Scan(&n, &payload, &entity); err != nil {
		t.Fatal(err)
	}
	if n != 1 || entity != "c-pat" || strings.Contains(payload, secret) || (payload != "" && payload != "null") {
		t.Fatalf("audit n=%d entity=%q payload=%q", n, entity, payload)
	}
	var leaks int
	_ = dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE data_json LIKE ? OR entity_id LIKE ? OR action LIKE ?`, "%"+secret+"%", "%"+secret+"%", "%"+secret+"%").Scan(&leaks)
	if leaks != 0 {
		t.Fatal("note text leaked into audit_log")
	}
	// unknown customer
	if rec = custDo(mux, http.MethodPost, "/ui/customers/nope/notes", url.Values{"notes": {"x"}}, nil); rec.Code != 404 {
		t.Fatalf("unknown: %d", rec.Code)
	}
}

func TestCustomers_ReplicaIsReadOnly(t *testing.T) {
	mux, dp := customersRig(t)
	if _, err := dp.Db.Exec(`INSERT INTO settings (key, value) VALUES ('sync.primary_url','http://main.invalid')`); err != nil {
		t.Fatal(err)
	}
	rec := custDo(mux, http.MethodPost, "/ui/customers/c-pat/notes", url.Values{"notes": {"changed"}}, nil)
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "Not saved. This till follows a main till") || !strings.Contains(rec.Body.String(), "Prefers a #2 fade") {
		t.Fatalf("replica POST: %d %.300s", rec.Code, rec.Body.String())
	}
	var n string
	_ = dp.Db.QueryRow(`SELECT notes FROM customers WHERE id='c-pat'`).Scan(&n)
	if n != "Prefers a #2 fade" {
		t.Fatalf("replica write changed notes: %q", n)
	}
	body := custDo(mux, http.MethodGet, "/customers/c-pat", nil, nil).Body.String()
	if !strings.Contains(body, "sync-banner") || strings.Contains(body, `name="notes"`) || strings.Contains(body, `hx-post="/ui/customers`) {
		t.Fatal("replica detail must show the banner and no notes form")
	}
	if !strings.Contains(body, "Prefers a #2 fade") {
		t.Fatal("replica detail still shows the notes read-only")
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
func TestCustomerDetail_FormatsAndNotesField(t *testing.T) {
	mux, _ := customersRig(t)
	body := custDo(mux, http.MethodGet, "/customers/c-pat", nil, nil).Body.String()
	// created_at is SQLite's datetime('now') default: rendered as a locale date, never raw.
	if regexp.MustCompile(`\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}`).MatchString(body) {
		t.Fatal("Customer since rendered the raw stored timestamp")
	}
	for _, want := range []string{`data-osk-enter="newline"`, `dir="auto"`, `page-head-wrap`, `<bdi>1 High Street</bdi>`, `min-block-size:44px`} {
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
