package pages

import (
	"bytes"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#8120 slice 1: add / edit customer.

func cfCount(t *testing.T, dp *common.Deps, q string, args ...any) int {
	t.Helper()
	var n int
	if err := dp.Db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func cfCustomers(t *testing.T, dp *common.Deps) int {
	return cfCount(t, dp, `SELECT COUNT(*) FROM customers`)
}

func cfReplica(t *testing.T, dp *common.Deps) {
	t.Helper()
	if _, err := dp.Db.Exec(`INSERT INTO settings (key, value) VALUES ('sync.primary_url','http://main.invalid')`); err != nil {
		t.Fatal(err)
	}
}

func TestCustomerCreate_NameOnlyRedirectsToDetail(t *testing.T) {
	mux, dp := customersRig(t)
	rec := custDo(mux, http.MethodPost, "/ui/customers", url.Values{"name": {"  Zoë  "}}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status %d: %.300s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	if !regexp.MustCompile(`^/customers/[0-9a-f-]{36}$`).MatchString(loc) {
		t.Fatalf("Location = %q", loc)
	}
	if got := custDo(mux, http.MethodGet, "/ui/customers/list?q=zoë", nil, nil).Body.String(); !strings.Contains(got, "Zoë") {
		t.Fatalf("search does not find the new customer: %.300s", got)
	}
	if d := custDo(mux, http.MethodGet, loc, nil, nil); d.Code != 200 || !strings.Contains(d.Body.String(), "Zoë") {
		t.Fatalf("detail: %d", d.Code)
	}
	if n := cfCount(t, dp, `SELECT COUNT(*) FROM audit_log WHERE action='customer_created'`); n != 1 {
		t.Fatalf("audit rows = %d", n)
	}
}

func TestCustomerCreate_FieldErrorsKeepInputs(t *testing.T) {
	mux, dp := customersRig(t)
	before := cfCustomers(t, dp)
	rec := custDo(mux, http.MethodPost, "/ui/customers", url.Values{"name": {"Kept Name"}, "email": {"a@"}, "phone": {"07700 900999"}, "address": {"bad\xff"}}, nil)
	body := rec.Body.String()
	if rec.Code != 400 {
		t.Fatalf("status %d", rec.Code)
	}
	for _, want := range []string{"Not saved. Check the fields marked below.", "Enter an email address like name@example.com", "This field contained characters that cannot be stored", `value="Kept Name"`, `value="07700 900999"`, `aria-invalid="true"`} {
		if !strings.Contains(body, want) {
			t.Errorf("re-render lacks %q", want)
		}
	}
	if strings.Contains(body, "\xff") || strings.Contains(body, "�") {
		t.Error("invalid UTF-8 was echoed back")
	}
	if cfCustomers(t, dp) != before {
		t.Fatal("a refused save wrote a row")
	}
	// blank name
	if rec := custDo(mux, http.MethodPost, "/ui/customers", url.Values{"name": {"   "}}, nil); rec.Code != 400 || !strings.Contains(rec.Body.String(), "Enter a name on one line") {
		t.Fatalf("blank name: %d", rec.Code)
	}
}

func TestCustomerCreate_DuplicateWarnsThenSaveAnyway(t *testing.T) {
	mux, dp := customersRig(t)
	before := cfCustomers(t, dp)
	form := url.Values{"name": {"Another Pat"}, "email": {" PAT@example.com "}}
	rec := custDo(mux, http.MethodPost, "/ui/customers", form, nil)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "This may be a customer you already have") || !strings.Contains(body, `href="/customers/c-pat"`) || !strings.Contains(body, "Pat Example") {
		t.Fatalf("warning: %d %.500s", rec.Code, body)
	}
	if !strings.Contains(body, `name="confirm_duplicate"`) || strings.Index(body, ">Save<") > strings.Index(body, `name="confirm_duplicate"`) {
		t.Error("Save anyway must exist and come after Save")
	}
	if cfCustomers(t, dp) != before {
		t.Fatal("warning must not save")
	}
	form.Set("confirm_duplicate", "1")
	if rec := custDo(mux, http.MethodPost, "/ui/customers", form, nil); rec.Code != 303 {
		t.Fatalf("save anyway: %d", rec.Code)
	}
	if cfCustomers(t, dp) != before+1 {
		t.Fatal("save anyway did not save")
	}
}

func TestCustomerEdit_OwnEmailIsNotADuplicate(t *testing.T) {
	mux, dp := customersRig(t)
	rec := custDo(mux, http.MethodPost, "/ui/customers/c-pat", url.Values{"name": {"Pat Example"}, "email": {"pat@example.com"}, "phone": {"07700 900123"}, "address": {"2 Low Road"}}, nil)
	if rec.Code != 303 || rec.Header().Get("Location") != "/customers/c-pat" {
		t.Fatalf("edit: %d %q %.300s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	var addr string
	_ = dp.Db.QueryRow(`SELECT address FROM customers WHERE id='c-pat'`).Scan(&addr)
	if addr != "2 Low Road" {
		t.Fatalf("address = %q", addr)
	}
	var payload string
	_ = dp.Db.QueryRow(`SELECT data_json FROM audit_log WHERE action='customer_updated'`).Scan(&payload)
	if payload != `{"fields":["address"]}` {
		t.Fatalf("audit = %q", payload)
	}
	// the form pre-fills
	g := custDo(mux, http.MethodGet, "/customers/c-pat/edit", nil, nil).Body.String()
	for _, want := range []string{`value="Pat Example"`, `value="pat@example.com"`, "2 Low Road", `action="/ui/customers/c-pat"`} {
		if !strings.Contains(g, want) {
			t.Errorf("edit form lacks %q", want)
		}
	}
}

func TestCustomerEdit_SharedUnchangedEmailDoesNotWarn(t *testing.T) {
	mux, dp := customersRig(t)
	if _, err := dp.Db.Exec(`INSERT INTO customers (id, name, email) VALUES ('c-twin','Pat Twin','pat@example.com')`); err != nil {
		t.Fatal(err)
	}
	rec := custDo(mux, http.MethodPost, "/ui/customers/c-twin", url.Values{"name": {"Pat Twin"}, "email": {"pat@example.com"}, "phone": {"07700 900777"}, "marketing_consent": {"1"}}, nil)
	if rec.Code != 303 || rec.Header().Get("Location") != "/customers/c-twin" {
		t.Fatalf("edit: %d %q %.300s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	// changing the email onto another customer's still warns
	rec = custDo(mux, http.MethodPost, "/ui/customers/c-twin", url.Values{"name": {"Pat Twin"}, "email": {"PAT@example.com"}, "phone": {"07700 900777"}, "marketing_consent": {"1"}}, nil)
	if rec.Code != 303 {
		t.Fatalf("case-only change of the same email must not warn: %d", rec.Code)
	}
	if _, err := dp.Db.Exec(`INSERT INTO customers (id, name, email) VALUES ('c-new','Other','other@example.com')`); err != nil {
		t.Fatal(err)
	}
	rec = custDo(mux, http.MethodPost, "/ui/customers/c-twin", url.Values{"name": {"Pat Twin"}, "email": {"other@example.com"}}, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "/customers/c-new") {
		t.Fatalf("changed email onto another customer should warn: %d", rec.Code)
	}
}

func TestCustomerEdit_MissingOrErased404(t *testing.T) {
	mux, dp := customersRig(t)
	if _, err := dp.Db.Exec(`INSERT INTO customers (id, name) VALUES ('shell','')`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"nope", "shell"} {
		if rec := custDo(mux, http.MethodGet, "/customers/"+id+"/edit", nil, nil); rec.Code != 404 {
			t.Errorf("GET edit %s: %d", id, rec.Code)
		}
		if rec := custDo(mux, http.MethodPost, "/ui/customers/"+id, url.Values{"name": {"X"}}, nil); rec.Code != 404 {
			t.Errorf("POST %s: %d", id, rec.Code)
		}
	}
}

func TestCustomerForms_CashierForbidden(t *testing.T) {
	mux, dp := customersRig(t)
	before := cfCustomers(t, dp)
	for _, rt := range [][2]string{{"GET", "/customers/new"}, {"GET", "/customers/c-pat/edit"}, {"POST", "/ui/customers"}, {"POST", "/ui/customers/c-pat"}} {
		var req *http.Request
		if rt[0] == "POST" {
			req = httptest.NewRequest("POST", rt[1], strings.NewReader(url.Values{"name": {"Hacked"}}.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req = httptest.NewRequest("GET", rt[1], nil)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, auth.WithUser(req, auth.User{ID: "c1", Role: "cashier"}))
		if rec.Code != 403 {
			t.Errorf("%s %s: %d", rt[0], rt[1], rec.Code)
		}
	}
	var name string
	_ = dp.Db.QueryRow(`SELECT name FROM customers WHERE id='c-pat'`).Scan(&name)
	if cfCustomers(t, dp) != before || name != "Pat Example" {
		t.Fatal("a cashier wrote")
	}
}

func TestCustomerForms_ReplicaRefuses409NoAudit(t *testing.T) {
	mux, dp := customersRig(t)
	cfReplica(t, dp)
	before := cfCustomers(t, dp)
	for _, p := range []string{"/ui/customers", "/ui/customers/c-pat"} {
		rec := custDo(mux, http.MethodPost, p, url.Values{"name": {"Changed"}}, nil)
		if rec.Code != 409 || !strings.Contains(rec.Body.String(), "Not saved. This till follows a main till") || strings.Contains(rec.Body.String(), "<form id=\"customer-form\"") {
			t.Errorf("POST %s: %d %.200s", p, rec.Code, rec.Body.String())
		}
	}
	if cfCustomers(t, dp) != before || cfCount(t, dp, `SELECT COUNT(*) FROM audit_log WHERE entity_type='customer'`) != 0 {
		t.Fatal("a replica wrote or audited")
	}
	for _, p := range []string{"/customers/new", "/customers/c-pat/edit"} {
		b := custDo(mux, http.MethodGet, p, nil, nil).Body.String()
		if !strings.Contains(b, "sync-banner") || strings.Contains(b, `id="customer-form"`) {
			t.Errorf("GET %s: banner/no-form wrong", p)
		}
	}
	for _, p := range []string{"/customers", "/customers/c-pat"} {
		b := custDo(mux, http.MethodGet, p, nil, nil).Body.String()
		if strings.Contains(b, "/customers/new") || strings.Contains(b, "/edit") {
			t.Errorf("%s offers add/edit on a replica", p)
		}
	}
}

func TestCustomerForms_CrossSitePost403(t *testing.T) {
	mux, dp := customersRig(t)
	before := cfCustomers(t, dp)
	for _, p := range []string{"/ui/customers", "/ui/customers/c-pat"} {
		rec := custDo(mux, http.MethodPost, p, url.Values{"name": {"Evil"}}, map[string]string{"Origin": "https://evil.example.org"})
		if rec.Code != 403 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	if cfCustomers(t, dp) != before {
		t.Fatal("cross-site write")
	}
}

func TestCustomerForms_NoPIIInAuditOrLogs(t *testing.T) {
	mux, dp := customersRig(t)
	var buf bytes.Buffer
	oldW, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	oldSlog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { log.SetOutput(oldW); log.SetFlags(oldFlags); slog.SetDefault(oldSlog) })
	secrets := []string{"Qwerty-Name-9X", "qwerty-mail-9x@example.com", "0791 TELSECRET", "Addr-Secret-9X", "PC-9X"}
	custDo(mux, http.MethodPost, "/ui/customers", url.Values{"name": {secrets[0]}, "email": {secrets[1]}, "phone": {"07911 654321"}, "address": {secrets[3]}, "postcode": {secrets[4]}, "marketing_consent": {"1"}}, nil)
	custDo(mux, http.MethodPost, "/ui/customers/c-pat", url.Values{"name": {secrets[0] + "2"}, "email": {"bad" + secrets[0]}}, nil)
	custDo(mux, http.MethodPost, "/ui/customers/c-pat", url.Values{"name": {secrets[0] + "3"}, "phone": {secrets[2]}}, nil)
	custDo(mux, http.MethodPost, "/ui/customers/c-pat", url.Values{"name": {secrets[0] + "4"}}, nil)
	var all strings.Builder
	rows, _ := dp.Db.Query(`SELECT COALESCE(data_json,'')||entity_id||action FROM audit_log`)
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		all.WriteString(s)
	}
	rows.Close()
	all.WriteString(buf.String())
	for _, s := range append(secrets, "07911 654321", "bad"+secrets[0]) {
		if strings.Contains(all.String(), s) {
			t.Errorf("value %q leaked into audit/logs", s)
		}
	}
}

func TestCustomerForms_NoStoreAndConsentUnticked(t *testing.T) {
	mux, _ := customersRig(t)
	for _, p := range []string{"/customers/new", "/customers/c-pat/edit"} {
		rec := custDo(mux, http.MethodGet, p, nil, nil)
		if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d cc=%q", p, rec.Code, rec.Header().Get("Cache-Control"))
		}
		b := rec.Body.String()
		if strings.Contains(b, "autofocus") || strings.Contains(b, "showModal") || regexp.MustCompile(`<input[^>]*marketing_consent[^>]*checked`).MatchString(b) {
			t.Errorf("%s: autofocus, modal or pre-ticked consent", p)
		}
		if !strings.Contains(b, `name="marketing_consent"`) {
			t.Errorf("%s: consent checkbox missing", p)
		}
	}
}

func TestCustomerConsent_TickKeepsThenShowsOnDetail(t *testing.T) {
	mux, _ := customersRig(t)
	if rec := custDo(mux, http.MethodPost, "/ui/customers/c-pat", url.Values{"name": {"Pat Example"}, "marketing_consent": {"1"}}, nil); rec.Code != 303 {
		t.Fatalf("tick: %d %.200s", rec.Code, rec.Body.String())
	}
	d := custDo(mux, http.MethodGet, "/customers/c-pat", nil, nil).Body.String()
	if !strings.Contains(d, "Marketing messages") || !strings.Contains(d, "Yes, recorded") {
		t.Fatalf("detail lacks consent row")
	}
	e := custDo(mux, http.MethodGet, "/customers/c-pat/edit", nil, nil).Body.String()
	if !regexp.MustCompile(`<input[^>]*marketing_consent[^>]*checked`).MatchString(e) || !strings.Contains(e, "Recorded on") {
		t.Fatal("edit form must show the stored consent ticked")
	}
	if g := custDo(mux, http.MethodGet, "/customers/c-lee", nil, nil).Body.String(); !strings.Contains(g, ">Not recorded<") {
		t.Fatal("detail of a customer without consent says Not recorded")
	}
}

func TestCustomersList_OffersAddEverywhere(t *testing.T) {
	mux, dp := customersRig(t)
	if b := custDo(mux, http.MethodGet, "/customers", nil, nil).Body.String(); !strings.Contains(b, `href="/customers/new"`) {
		t.Error("list lacks Add customer")
	}
	if b := custDo(mux, http.MethodGet, "/ui/customers/list?q=zzzz", nil, nil).Body.String(); !strings.Contains(b, `href="/customers/new"`) {
		t.Error("no-match state lacks Add customer")
	}
	if b := custDo(mux, http.MethodGet, "/customers/c-pat", nil, nil).Body.String(); !strings.Contains(b, `href="/customers/c-pat/edit"`) {
		t.Error("detail lacks Edit")
	}
	_, _ = dp.Db.Exec(`DELETE FROM customers`)
	if b := custDo(mux, http.MethodGet, "/customers", nil, nil).Body.String(); !strings.Contains(b, "Add one, import them") || !strings.Contains(b, `href="/customers/new"`) {
		t.Error("empty state lacks Add")
	}
}
