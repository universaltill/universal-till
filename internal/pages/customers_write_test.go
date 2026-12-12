package pages

import (
	"github.com/universaltill/universal-till/internal/addresslookup"
	"github.com/universaltill/universal-till/internal/auth"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// ut-docs#8120 slice 1: add, edit and remove a customer by hand.

func custPost(mux *http.ServeMux, path string, f url.Values) (int, string, string) {
	rec := custDo(mux, http.MethodPost, path, f, map[string]string{"Origin": "http://example.com"})
	return rec.Code, rec.Header().Get("Location"), rec.Body.String()
}

func TestCustomerAdd_SavesRedirectsToDetailAndKeepsConsentUnticked(t *testing.T) {
	mux, dp := customersRig(t)
	code, loc, body := custPost(mux, "/ui/customers", url.Values{"name": {"Robin Hood"}, "phone": {"07700 900555"}, "email": {"robin@example.com"}})
	if code != http.StatusSeeOther || !strings.HasPrefix(loc, "/customers/") {
		t.Fatalf("add = %d %q %.200s, want 303 to the new customer", code, loc, body)
	}
	var consent int
	var name string
	if err := dp.Db.QueryRow(`SELECT name, marketing_consent FROM customers WHERE id = ?`, strings.TrimPrefix(loc, "/customers/")).Scan(&name, &consent); err != nil {
		t.Fatal(err)
	}
	if name != "Robin Hood" || consent != 0 {
		t.Fatalf("saved name=%q consent=%d, want Robin Hood and unticked", name, consent)
	}
}

func TestCustomerAdd_RefusedFieldsKeepWhatWasTyped(t *testing.T) {
	mux, _ := customersRig(t)
	code, _, body := custPost(mux, "/ui/customers", url.Values{"name": {"Robin"}, "email": {"not-an-email"}})
	if code != http.StatusBadRequest || !strings.Contains(body, "That email address looks wrong.") || !strings.Contains(body, `value="Robin"`) || !strings.Contains(body, `value="not-an-email"`) {
		t.Fatalf("bad email = %d %.300s", code, body)
	}
	if code, _, body = custPost(mux, "/ui/customers", url.Values{"name": {" "}}); code != http.StatusBadRequest || !strings.Contains(body, "Enter a name for the customer") {
		t.Fatalf("empty name = %d", code)
	}
}

func TestCustomerAdd_DuplicateEmailWarnsThenSavesAnywayOnConfirm(t *testing.T) {
	mux, dp := customersRig(t)
	f := url.Values{"name": {"Another Pat"}, "email": {"PAT@example.com"}}
	code, _, body := custPost(mux, "/ui/customers", f)
	if code != http.StatusConflict || !strings.Contains(body, "Pat Example") || !strings.Contains(body, "Save anyway") {
		t.Fatalf("duplicate = %d %.300s, want a warning naming Pat Example", code, body)
	}
	var n int
	_ = dp.Db.QueryRow(`SELECT COUNT(*) FROM customers WHERE name = 'Another Pat'`).Scan(&n)
	if n != 0 {
		t.Fatal("the warning must not save")
	}
	f.Set("confirm_duplicate", "1")
	if code, _, _ = custPost(mux, "/ui/customers", f); code != http.StatusSeeOther {
		t.Fatalf("save anyway = %d", code)
	}
}

func TestCustomerEdit_FormPrefilledSavesAndStaleSaveIsRefused(t *testing.T) {
	mux, dp := customersRig(t)
	rec := custDo(mux, http.MethodGet, "/customers/c-pat/edit", nil, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `value="Pat Example"`) || !strings.Contains(rec.Body.String(), `value="07700 900123"`) {
		t.Fatalf("edit form = %d %.300s", rec.Code, rec.Body.String())
	}
	if code, loc, _ := custPost(mux, "/ui/customers/c-pat", url.Values{"name": {"Pat Renamed"}, "phone": {"07700 900123"}, "updated_at": {""}}); code != http.StatusSeeOther || loc != "/customers/c-pat" {
		t.Fatalf("edit = %d %q", code, loc)
	}
	var name string
	_ = dp.Db.QueryRow(`SELECT name FROM customers WHERE id = 'c-pat'`).Scan(&name)
	if name != "Pat Renamed" {
		t.Fatalf("name = %q", name)
	}
	// The same form again carries the old (empty) token: someone saved first.
	code, _, body := custPost(mux, "/ui/customers/c-pat", url.Values{"name": {"Lost Edit"}, "updated_at": {""}})
	if code != http.StatusConflict || !strings.Contains(body, "Nothing was saved") {
		t.Fatalf("stale = %d %.200s", code, body)
	}
	if code, _, _ := custPost(mux, "/ui/customers/missing", url.Values{"name": {"X"}}); code != http.StatusNotFound {
		t.Fatalf("missing customer = %d", code)
	}
}

func TestCustomers_ReplicaTillCannotAddOrEdit(t *testing.T) {
	mux, dp := customersRig(t)
	if _, err := dp.Db.Exec(`INSERT OR REPLACE INTO settings (key, value) VALUES ('sync.primary_url', 'http://main.local:8080')`); err != nil {
		t.Fatal(err)
	}
	for path, form := range map[string]url.Values{"/ui/customers": {"name": {"X"}}, "/ui/customers/c-pat": {"name": {"Y"}}} {
		if code, _, body := custPost(mux, path, form); code != http.StatusConflict || !strings.Contains(body, "follows a main till") {
			t.Errorf("%s on a replica = %d, want 409", path, code)
		}
	}
	list := custDo(mux, http.MethodGet, "/customers", nil, nil).Body.String()
	if strings.Contains(list, `href="/customers/new"`) || strings.Contains(list, "data-customer-remove") {
		t.Error("a replica list must not offer Add, Edit or Remove")
	}
}

func TestCustomers_ListAndDetailShowAddEditRemove(t *testing.T) {
	mux, _ := customersRig(t)
	list := custDo(mux, http.MethodGet, "/customers", nil, nil).Body.String()
	for _, want := range []string{`href="/customers/new"`, `href="/customers/c-pat/edit"`, `data-customer-remove="c-pat"`, "Remove customer", "Import customers"} {
		if !strings.Contains(list, want) {
			t.Errorf("list lacks %q", want)
		}
	}
	detail := custDo(mux, http.MethodGet, "/customers/c-pat", nil, nil).Body.String()
	for _, want := range []string{`href="/customers/c-pat/edit"`, `data-customer-remove="c-pat"`, "Their past sales stay in your reports without a name"} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail lacks %q", want)
		}
	}
}

func TestCustomerAdd_CrossSiteRefused(t *testing.T) {
	mux, _ := customersRig(t)
	rec := custDo(mux, http.MethodPost, "/ui/customers", url.Values{"name": {"X"}}, map[string]string{"Origin": "http://evil.example"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site add = %d, want 403", rec.Code)
	}
}

func TestCustomerAddressLookup_ManagerOnlyOnlyCountryAndPostcodeGoOut(t *testing.T) {
	mux, dp := customersRig(t)
	setSetting(t, dp, "store.country", "GB")
	f := &fakeFinder{res: addresslookup.Result{Postcode: "M1 1AE", Exact: true, Addresses: []addresslookup.Address{{Street: "Newton Street", Number: "113", City: "Manchester", Postcode: "M1 1AE"}}}}
	withFinder(t, f)
	hdr := map[string]string{"Origin": "http://example.com"}
	rec := custDo(mux, http.MethodPost, "/ui/customers/address-lookup", url.Values{"postcode": {"M1 1AE"}, "name": {"Secret Person"}}, hdr)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"street":"Newton Street"`) || f.got != [2]string{"GB", "M1 1AE"} {
		t.Fatalf("lookup = %d %s got=%v, want only GB + M1 1AE sent", rec.Code, rec.Body.String(), f.got)
	}
	if rec := custDoAs(mux, auth.User{ID: "c1", Role: "cashier"}, http.MethodPost, "/ui/customers/address-lookup", url.Values{"postcode": {"M1 1AE"}}); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier lookup = %d, want 403", rec.Code)
	}
}

func TestCustomerSlice3_FormSavesBusinessAndDeliveryAndDetailShowsThem(t *testing.T) {
	mux, dp := customersRig(t)
	code, loc, body := custPost(mux, "/ui/customers", url.Values{"name": {"Dana Brewer"}, "billing_company": {"Brewer & Sons Ltd"}, "vat_number": {"gb123456789"},
		"billing_line1": {"1 Mill Lane"}, "billing_line3": {"Quarry Hill"}, "billing_city": {"Leeds"}, "billing_postcode": {"LS2 7AA"}, "billing_country": {"gb"}, "billing_contact": {"Accounts Team"},
		"address_line1": {"Unit 4 Dock Road"}, "address_line2": {"Yard B"}, "delivery_phone": {"0113 496 0000"}, "delivery_instructions": {"Door code 4821"}})
	if code != http.StatusSeeOther {
		t.Fatalf("save = %d %.300s", code, body)
	}
	detail := custDo(mux, http.MethodGet, loc, nil, nil).Body.String()
	for _, want := range []string{"Billing address", "Brewer &amp; Sons Ltd", "GB123456789", "Accounts Team", "Delivery address", "Unit 4 Dock Road", "Yard B", "Quarry Hill", "LS2 7AA", "Door code 4821"} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail lacks %q", want)
		}
	}
	// A bad VAT number keeps what was typed and names the field.
	code, _, body = custPost(mux, "/ui/customers", url.Values{"name": {"X"}, "vat_number": {"<b>"}})
	if code != http.StatusBadRequest || !strings.Contains(body, "The VAT number can only contain") {
		t.Fatalf("bad vat = %d", code)
	}
	_ = dp
}

func TestCustomerSlice3_VisitNotesAddOnSaleAndLooseDeleteAndReplica(t *testing.T) {
	mux, dp := customersRig(t)
	if code, loc, _ := custPost(mux, "/ui/customers/c-pat/visit-notes", url.Values{"sale_id": {"s-live"}, "note": {"asked for the long cut"}}); code != http.StatusSeeOther || !strings.HasPrefix(loc, "/customers/c-pat") {
		t.Fatalf("note on a sale = %d %q", code, loc)
	}
	if code, _, _ := custPost(mux, "/ui/customers/c-pat/visit-notes", url.Values{"note": {"phoned about delivery"}}); code != http.StatusSeeOther {
		t.Fatalf("loose note = %d", code)
	}
	if code, loc, _ := custPost(mux, "/ui/customers/c-pat/visit-notes", url.Values{"sale_id": {"s-live"}, "note": {" "}}); code != http.StatusSeeOther || !strings.Contains(loc, "vn=invalid") {
		t.Fatalf("empty note = %d %q", code, loc)
	}
	detail := custDo(mux, http.MethodGet, "/customers/c-pat", nil, nil).Body.String()
	for _, want := range []string{"asked for the long cut", "phoned about delivery", "Add a note to this visit", "Delete note"} {
		if !strings.Contains(detail, want) {
			t.Errorf("detail lacks %q", want)
		}
	}
	var noteID string
	_ = dp.Db.QueryRow(`SELECT id FROM customer_visit_notes WHERE sale_id IS NULL`).Scan(&noteID)
	if code, _, _ := custPost(mux, "/ui/customers/c-pat/visit-notes/"+noteID+"/delete", nil); code != http.StatusSeeOther {
		t.Fatalf("delete = %d", code)
	}
	if rec := custDo(mux, http.MethodPost, "/ui/customers/c-pat/visit-notes", url.Values{"note": {"x"}}, map[string]string{"Origin": "http://evil.example"}); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site note = %d", rec.Code)
	}
	if _, err := dp.Db.Exec(`INSERT OR REPLACE INTO settings (key, value) VALUES ('sync.primary_url', 'http://main.local:8080')`); err != nil {
		t.Fatal(err)
	}
	if code, loc, _ := custPost(mux, "/ui/customers/c-pat/visit-notes", url.Values{"note": {"on a replica"}}); code != http.StatusSeeOther || !strings.Contains(loc, "vn=replica") {
		t.Fatalf("replica note = %d %q", code, loc)
	}
	var n int
	_ = dp.Db.QueryRow(`SELECT COUNT(*) FROM customer_visit_notes WHERE note = 'on a replica'`).Scan(&n)
	if n != 0 {
		t.Fatal("a replica must not write notes")
	}
	if body := custDo(mux, http.MethodGet, "/customers/c-pat", nil, nil).Body.String(); strings.Contains(body, "Delete note") || strings.Contains(body, "Add a note to this visit") {
		t.Error("a replica detail must not offer note writes")
	}
}
