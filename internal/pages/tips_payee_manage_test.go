package pages

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7306: Remove payee, Correct name (T13-T15 at handler level) and the
// re-check items R3, R4, R5.

var adminUser = &auth.User{ID: "adm7306", Role: "admin"}

// tipperUser holds worker_allocation and reports but not user_management.
var tipperUser = &auth.User{ID: "mgr1", Role: "tipper"}

func seedTipperRole(t *testing.T, exec func(string, ...any)) {
	t.Helper()
	exec(`INSERT INTO roles(role) VALUES('tipper')`)
	exec(`INSERT INTO role_permissions(role, action, granted) VALUES('tipper','worker_allocation',1),('tipper','reports',1)`)
}

func postPayeeAction(mux *http.ServeMux, id, action string, form url.Values, user *auth.User, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/reports/tips-payees/"+id+"/"+action, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	if user != nil {
		req = auth.WithUser(req, *user)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func newPayeeManageEnv(t *testing.T) (*http.ServeMux, *data.AuthRepo, func(q string, a ...any), *sql.DB) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	exec := func(q string, a ...any) {
		t.Helper()
		if _, err := dp.Db.Exec(q, a...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('adm7306','adm7306','Admin Seven','admin',1)`)
	seedTipperRole(t, exec)
	return mux, data.NewAuthRepo(dp.Db), exec, dp.Db
}

// T13 (handler): unreferenced payee deleted; audit row names ids only.
func TestT13_RemovePayeeHandler_UnreferencedDeleted(t *testing.T) {
	mux, ar, _, db := newPayeeManageEnv(t)
	_ = db
	id, _, _ := ar.EnsurePayee(t.Context(), "Mistaken Mo")
	rec := postPayeeAction(mux, id, "remove", url.Values{}, adminUser, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":true`) {
		t.Fatalf("code %d %s", rec.Code, rec.Body.String())
	}
	if _, ok, _ := ar.GetUser(t.Context(), id); ok {
		t.Fatal("row must be deleted")
	}
}

// T14 (handler): referenced payee anonymised, ledger name resolves to the
// translated Former worker text, the payout form no longer offers it as a
// name.
func TestT14_RemovePayeeHandler_ReferencedAnonymised(t *testing.T) {
	mux, ar, exec, db := newPayeeManageEnv(t)
	_ = db
	id, _, _ := ar.EnsurePayee(t.Context(), "Sam Jones")
	exec(`INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES('wa1','tip','',?,500,'2026-01-05T10:00:00Z','')`, id)
	rec := postPayeeAction(mux, id, "remove", url.Values{}, adminUser, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":false`) {
		t.Fatalf("code %d %s", rec.Code, rec.Body.String())
	}
	u, ok, _ := ar.GetUser(t.Context(), id)
	if !ok || u.DisplayName != "~"+id[:6] || !data.IsRetiredPayee(u) {
		t.Fatalf("row: %+v", u)
	}
	if strings.Contains(strings.ToLower(u.Username), "sam") {
		t.Fatalf("name left in the key: %q", u.Username)
	}
	// Audit rows carry ids only.
	var data1 string
	_ = db.QueryRow(`SELECT COALESCE(data_json,'') FROM audit_log WHERE entity_id=? AND action='tips_payee_anonymised'`, id).Scan(&data1)
	if strings.Contains(data1, "Sam") || strings.Contains(data1, "Former") {
		t.Fatalf("audit leaks a name: %q", data1)
	}
	// The tab: the retired row is not a payout target (form select) but is in
	// the Worker filter (history).
	tab := getWithUser(mux, "/ui/reports/tab/tips", adminUser).Body.String()
	i := strings.Index(tab, `name="cashier_id"`)
	if i < 0 || strings.Contains(tab[i:], `value="`+id+`"`) && strings.Index(tab[i:], `value="`+id+`"`) < strings.Index(tab[i:], "</select>") {
		t.Fatal("a retired payee must not be in the payout form's worker list")
	}
	if !strings.Contains(tab, `<option value="`+id+`"`) {
		t.Fatal("a retired payee must stay in the Worker filter")
	}
}

// T15 (handler): Correct name: one change, taken name refused, audit ids only.
func TestT15_CorrectNameHandler(t *testing.T) {
	mux, ar, _, db := newPayeeManageEnv(t)
	_ = db
	id, _, _ := ar.EnsurePayee(t.Context(), "Sam Jonse")
	_, _, _ = ar.EnsurePayee(t.Context(), "Other Person")
	rec := postPayeeAction(mux, id, "name", url.Values{"name": {" sam   jones "}}, adminUser, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"sam jones"`) {
		t.Fatalf("code %d %s", rec.Code, rec.Body.String())
	}
	if rec := postPayeeAction(mux, id, "name", url.Values{"name": {"other person"}}, adminUser, nil); rec.Code != http.StatusConflict {
		t.Fatalf("taken: %d %s", rec.Code, rec.Body.String())
	}
	if rec := postPayeeAction(mux, id, "name", url.Values{"name": {"  "}}, adminUser, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty: %d", rec.Code)
	}
	var n int
	var d string
	_ = db.QueryRow(`SELECT count(*), COALESCE(max(data_json),'') FROM audit_log WHERE entity_id=? AND action='tips_payee_corrected'`, id).Scan(&n, &d)
	if n != 1 || strings.Contains(d, "Sam") {
		t.Fatalf("audit rows=%d %q", n, d)
	}
}

// Permission, origin, main-till-only, unknown id.
func TestPayeeManage_PermissionOriginMainTillOnly(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	ar := data.NewAuthRepo(dp.Db)
	if _, err := dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('adm7306','adm7306','Admin Seven','admin',1)`); err != nil {
		t.Fatal(err)
	}
	seedTipperRole(t, func(q string, a ...any) {
		if _, err := dp.Db.Exec(q, a...); err != nil {
			t.Fatal(err)
		}
	})
	id, _, _ := ar.EnsurePayee(t.Context(), "Sam Jones")
	mgr := tipperUser // worker_allocation, not user_management
	for _, a := range []string{"name", "remove"} {
		if rec := postPayeeAction(mux, id, a, url.Values{"name": {"X"}}, mgr, nil); rec.Code != http.StatusForbidden {
			t.Errorf("%s as tipper: %d, want 403", a, rec.Code)
		}
		if rec := postPayeeAction(mux, id, a, url.Values{"name": {"X"}}, adminUser, map[string]string{"Sec-Fetch-Site": "cross-site"}); rec.Code != http.StatusForbidden {
			t.Errorf("%s cross-site: %d, want 403", a, rec.Code)
		}
		if rec := postPayeeAction(mux, "no-such", a, url.Values{"name": {"X"}}, adminUser, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s unknown id: %d, want 404", a, rec.Code)
		}
	}
	if u, ok, _ := ar.GetUser(t.Context(), id); !ok || u.DisplayName != "Sam Jones" {
		t.Fatalf("a refused request changed the row: %+v", u)
	}
	// An ordinary user id is never touched by these routes.
	if rec := postPayeeAction(mux, "adm7306", "remove", url.Values{}, adminUser, nil); rec.Code != http.StatusNotFound {
		t.Errorf("remove of a non-payee: %d, want 404", rec.Code)
	}
	if _, ok, _ := ar.GetUser(t.Context(), "adm7306"); !ok {
		t.Fatal("a non-payee user was deleted")
	}
	// A till that follows a main till refuses.
	if err := dp.Settings.Set(t.Context(), "sync.primary_url", "http://primary.example"); err != nil {
		t.Fatal(err)
	}
	if rec := postPayeeAction(mux, id, "remove", url.Values{}, adminUser, nil); rec.Code != http.StatusConflict {
		t.Errorf("replica: %d, want 409", rec.Code)
	}
	if _, ok, _ := ar.GetUser(t.Context(), id); !ok {
		t.Fatal("a replica removed a payee")
	}
}

// The tab offers the actions only to user_management on the main till, with
// the verb named in the dialog opener and the retention warning when paid.
func TestPayeeManage_CardAndDialogs(t *testing.T) {
	mux, ar, exec, db := newPayeeManageEnv(t)
	_ = db
	paid, _, _ := ar.EnsurePayee(t.Context(), "Paid Pat")
	_, _, _ = ar.EnsurePayee(t.Context(), "Unpaid Una")
	exec(`INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES('wa1','tip','',?,500,'2026-01-05T10:00:00Z','')`, paid)
	tab := getWithUser(mux, "/ui/reports/tab/tips", adminUser).Body.String()
	for _, want := range []string{"data-payee-remove", "data-payee-correct", "Remove payee", "Correct name", "Former worker", "UT.confirm("} {
		if !strings.Contains(tab, want) {
			t.Errorf("tab lacks %q", want)
		}
	}
	if !strings.Contains(tab, "may require you to keep the name with the tip records") {
		t.Error("a payee that payouts name needs the retention warning in its dialog")
	}
	mgrTab := getWithUser(mux, "/ui/reports/tab/tips", tipperUser).Body.String()
	if strings.Contains(mgrTab, "data-payee-remove") {
		t.Error("the actions must not be offered without user_management")
	}
}

// R3: the confirm sentence names the one-name rule; the answer returns the
// stored name (not the posted text), also on a reuse.
func TestR3_ConfirmNamesRuleAndAnswerReturnsStoredName(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, _ := newReportsPageTestDeps(t)
	mgr := &auth.User{ID: "mgr1", Role: "manager"}
	if rec := postPayee(mux, "ann   lee", mgr); !strings.Contains(rec.Body.String(), `"name":"ann lee"`) {
		t.Fatalf("created: want the normalised stored name: %s", rec.Body.String())
	}
	if rec := postPayee(mux, "ANN LEE", mgr); !strings.Contains(rec.Body.String(), `"name":"ann lee"`) || !strings.Contains(rec.Body.String(), `"created":false`) {
		t.Fatalf("reuse must return the existing payee's own name: %s", rec.Body.String())
	}
	b, _ := readEnLocale()
	if !strings.Contains(string(b), "that payee is used instead of a new one") {
		t.Error("the confirm sentence must name the reuse rule")
	}
}

// R5: the label is inserted with a function replacer ($& etc. stay literal).
func TestR5_LabelInsertedWithFunctionReplacer(t *testing.T) {
	b, err := readTipsSuggestPartial()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), ".replace('%s', label)") || strings.Contains(string(b), ".replace('%s', j.data.name)") {
		t.Error("a string replacement expands $& in a plugin label; use a function replacer")
	}
	if !strings.Contains(string(b), "function () { return label; }") || !strings.Contains(string(b), "function () { return j.data.name; }") {
		t.Error("both replacements must use a function replacer")
	}
}

// R5 (card): the Payout-only workers card inserts the typed / stored name into
// the confirm sentence with a function replacer, so "$&" or "$1" in a name
// stays literal (a string replacement would expand it).
func TestR5_CardTemplateUsesFunctionReplacer(t *testing.T) {
	mux, ar, _, _ := newPayeeManageEnv(t)
	_, _, _ = ar.EnsurePayee(t.Context(), "Dollar $& Dan")
	tab := getWithUser(mux, "/ui/reports/tab/tips", adminUser).Body.String()
	i := strings.Index(tab, "tips-payee-manage")
	if i < 0 {
		t.Fatal("card missing")
	}
	card := tab[i:]
	if strings.Contains(card, ".replace('%s', name)") || strings.Contains(card, ".replace('%s', b.getAttribute") {
		t.Error("a string replacement expands $& in a name; use a function replacer")
	}
	if strings.Count(card, ".replace('%s', function () { return name; })") != 1 ||
		strings.Count(card, ".replace('%s', function () { return b.getAttribute('data-name'); })") != 1 {
		t.Error("both the Correct and the Remove dialog texts must use a function replacer")
	}
	if strings.Count(card, ".replace(") != 2 {
		t.Errorf("unexpected extra .replace( in the card script: %d", strings.Count(card, ".replace("))
	}
	if !strings.Contains(card, "tone: 'neutral'") {
		t.Error("Correct name's confirm is not destructive: neutral tone")
	}
}

// ut-docs#7317: the card is a wrapping list, not a table, and its error line
// uses the error style (not the unstyled p.error).
func TestPayeeManage_CardLayoutNotATable(t *testing.T) {
	mux, ar, _, _ := newPayeeManageEnv(t)
	_, _, _ = ar.EnsurePayee(t.Context(), "Layout Lou")
	tab := getWithUser(mux, "/ui/reports/tab/tips", adminUser).Body.String()
	i := strings.Index(tab, "tips-payee-manage")
	j := strings.Index(tab[i:], "<script>")
	card := tab[i : i+j]
	if strings.Contains(card, "<table") || !strings.Contains(card, "payee-manage-list") {
		t.Error("the card must be the wrapping list")
	}
	if !strings.Contains(card, `class="field-error-msg payee-manage-error"`) {
		t.Error("the refusal text needs the error style")
	}
}

// The yuzde tab's payout form lists live payees but never a retired one.
func TestR4_YuzdeTabFormFiltersRetiredPayees(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	setReportsCountry(t, dp, "TR")
	ctx := t.Context()
	if _, err := dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('adm7306','adm7306','Admin Seven','admin',1)`); err != nil {
		t.Fatal(err)
	}
	ar := data.NewAuthRepo(dp.Db)
	live, _, _ := ar.EnsurePayee(ctx, "Live Lena")
	gone, _, _ := ar.EnsurePayee(ctx, "Gone Gus")
	if _, err := dp.Db.Exec(`INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note) VALUES('wa9','tip','',?,500,'2026-01-05T10:00:00Z','')`, gone); err != nil {
		t.Fatal(err)
	}
	if _, err := ar.RemovePayee(ctx, gone, "adm7306", time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	body := getWithUser(mux, "/ui/reports/tab/yuzde-usulu", adminUser).Body.String()
	if !strings.Contains(body, `value="`+live+`"`) {
		t.Fatalf("live payee must be offered: %s", body)
	}
	// The payout form's select; the Worker filter (name="cashier") still
	// lists everyone allocations name (ut-docs#7309).
	form := body[strings.Index(body, `name="cashier_id"`):]
	if j := strings.Index(form, "</select>"); j >= 0 {
		form = form[:j]
	}
	if strings.Contains(form, `value="`+gone+`"`) {
		t.Error("a retired payee must not be offered on the yuzde payout form")
	}
}

func readEnLocale() ([]byte, error) {
	if b, err := os.ReadFile("web/locales/en.json"); err == nil {
		return b, nil
	}
	return os.ReadFile("../../web/locales/en.json")
}
