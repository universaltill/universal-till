package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/fiscal"
)

// Owner decision 2027-01-02: the signing setup pages open for a signed-in admin
// only, and that admin types no PIN to choose, save a test connection or test.

const (
	saOwner2PIN  = "975310"
	saCashierPIN = "864200"
	saPINField   = `name="owner_pin"`
	saAPI        = "/api/settings/fiscal-provider"
	saPage       = "/ui/settings/fiscal-provider"
	saAdminKey   = "settings.fiscal_provider.admin_sign_in"
)

type saEnv struct {
	*pfEnv
	h     http.Handler
	token string // who presses the buttons ("" = nobody signed in)
}

// newSAEnv: real sessions in front of the pages, the admin own2 signed in, no
// provider chosen yet.
func newSAEnv(t *testing.T) *saEnv {
	t.Helper()
	e := &saEnv{pfEnv: newPFEnv(t)}
	t.Setenv("UT_AUTH", "on")
	h2, _ := auth.HashPIN(saOwner2PIN)
	hc, _ := auth.HashPIN(saCashierPIN)
	if _, err := e.dp.Db.Exec(`INSERT INTO users(id,username,display_name,pin_hash,role) VALUES ('own2','own2','Owner 2',?, 'super_admin'), ('cash1','cash1','Cashier',?, 'cashier')`, h2, hc); err != nil {
		t.Fatal(err)
	}
	e.set(t, fiscal.SigningProviderKey("DE"), fiscal.ProviderNone)
	e.h = auth.Middleware(e.mux, e.dp.AuthSvc)
	e.signIn(t, saOwner2PIN)
	return e
}

func (e *saEnv) signIn(t *testing.T, pin string) {
	t.Helper()
	_, token, err := e.dp.AuthSvc.Login(t.Context(), pin)
	if err != nil {
		t.Fatal(err)
	}
	e.token = token
}

func (e *saEnv) send(req *http.Request) *httptest.ResponseRecorder {
	if e.token != "" {
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: e.token})
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func (e *saEnv) req(t *testing.T, method, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return e.send(req)
}

func (e *saEnv) page(t *testing.T, path string) string {
	t.Helper()
	rec := e.req(t, "GET", path, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d", path, rec.Code)
	}
	return rec.Body.String()
}

// wantPost posts without a PIN unless form has one.
func (e *saEnv) wantPost(t *testing.T, path string, form url.Values, want int) *httptest.ResponseRecorder {
	t.Helper()
	rec := e.req(t, "POST", path, form)
	if rec.Code != want {
		t.Fatalf("POST %s %v: %d, want %d", path, form, rec.Code, want)
	}
	return rec
}

func saChoose(pin string) url.Values {
	return url.Values{"provider": {fiscal.ProviderFiskaltrust}, "owner_pin": {pin}}
}

func saSave(env, pin string) url.Values {
	return url.Values{"account_id": {cnAccountID}, "access_token": {cnToken}, "environment": {env}, "owner_pin": {pin}}
}

// formOf cuts the form that posts to action out of a page.
func formOf(t *testing.T, body, action string) string {
	t.Helper()
	i := strings.Index(body, `action="`+action+`"`)
	if i < 0 {
		t.Fatalf("no form for %s", action)
	}
	body = body[i:]
	return body[:strings.Index(body, "</form>")]
}

func TestSigningSetup_AdminTypesNoPIN(t *testing.T) {
	e := newSAEnv(t)
	e.status = okAnswer() // only the test environment
	if strings.Contains(formOf(t, e.page(t, saPage), saAPI), saPINField) {
		t.Fatal("Choose asks a signed-in admin for a PIN")
	}
	e.wantPost(t, saAPI, saChoose(""), http.StatusSeeOther)
	if got := e.get(t, fiscal.SigningProviderKey("DE")); got != fiscal.ProviderFiskaltrust {
		t.Fatalf("provider %q", got)
	}
	var n int
	if err := e.dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'changed' AND actor_id = 'own2' AND data_json LIKE '%"actor":"own2"%'`).Scan(&n); err != nil || n != 1 {
		t.Fatal("the audit does not name the signed-in admin for the choice")
	}
	if strings.Contains(e.page(t, connectPath), saPINField) {
		t.Fatal("the connect page asks a signed-in admin for a PIN")
	}
	rec := e.wantPost(t, connectAPI+"/save", saSave("sandbox", ""), http.StatusSeeOther)
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, connectKeyPfx+"saved") {
		t.Fatalf("Location %q", loc)
	}
	e.wantPost(t, connectAPI+"/test", nil, http.StatusSeeOther)
	for _, action := range []string{"credential_saved", "test_requested"} {
		if rows := cnAudit(t, e.dp, action); len(rows) != 1 || !strings.HasPrefix(rows[0], "own2 ") {
			t.Fatalf("%s audit %v, want the signed-in admin", action, rows)
		}
	}
}

// Page and every POST, whatever PIN is typed: others are told that an admin
// must sign in, and nothing happens.
func TestSigningSetup_OthersAreToldAnAdminMustSignIn(t *testing.T) {
	for who, pin := range map[string]string{"manager": cnMgrPIN, "cashier": saCashierPIN} {
		t.Run(who, func(t *testing.T) {
			e := newSAEnv(t)
			e.signIn(t, pin)
			check := func(what string, rec *httptest.ResponseRecorder) {
				t.Helper()
				body := rec.Body.String()
				if rec.Code != http.StatusForbidden || !strings.Contains(body, en(saAdminKey)) || strings.Contains(body, saPINField) {
					t.Fatalf("%s: %d, want the refusal that names the admin sign-in", what, rec.Code)
				}
			}
			for _, p := range []string{saPage, connectPath} {
				check(p, e.req(t, "GET", p, nil))
			}
			form := saSave("sandbox", cnOwnerPIN)
			form.Set("provider", fiscal.ProviderFiskaltrust)
			form.Set("state", "off")
			for _, p := range []string{saAPI, saAPI + "/signing", connectAPI + "/save", connectAPI + "/remove", connectAPI + "/test", connectAPI + "/recover", connectAPI + "/start"} {
				check(p, e.req(t, "POST", p, form))
			}
			if _, ok := cnStored(t); ok {
				t.Fatal("a connection was stored")
			}
			if got := e.get(t, fiscal.SigningProviderKey("DE")); got != fiscal.ProviderNone {
				t.Fatalf("provider %q", got)
			}
		})
	}
}

// A manager granted the permission by hand is still not an admin.
func TestSigningSetup_PermissionAloneIsNotEnough(t *testing.T) {
	e := newSAEnv(t)
	if _, err := e.dp.Db.Exec(`INSERT OR REPLACE INTO role_permissions(role, action, granted) VALUES ('manager', ?, 1)`, fiscalProviderAction); err != nil {
		t.Fatal(err)
	}
	e.signIn(t, cnMgrPIN)
	e.wantPost(t, saAPI, saChoose(cnOwnerPIN), http.StatusForbidden)
	e.wantPost(t, connectAPI+"/save", saSave("sandbox", cnOwnerPIN), http.StatusForbidden)
}

// The row in the Administration tree loads its page with htmx, which drops a
// 403 body: the browser is sent to the page, which says why.
func TestSigningSetup_TreeRowLeadsToTheRefusalPage(t *testing.T) {
	e := newSAEnv(t)
	e.signIn(t, cnMgrPIN)
	req := httptest.NewRequest("GET", saPage, nil)
	req.Header.Set("HX-Request", "true")
	rec := e.send(req)
	if rec.Code != http.StatusForbidden || rec.Header().Get("HX-Redirect") != saPage {
		t.Fatalf("%d HX-Redirect %q", rec.Code, rec.Header().Get("HX-Redirect"))
	}
}

func TestSigningSetup_SignedOutOrDemotedIsRefusedAtOnce(t *testing.T) {
	e := newSAEnv(t)
	if _, err := e.dp.Db.Exec(`UPDATE users SET role = 'manager' WHERE id = 'own2'`); err != nil {
		t.Fatal(err)
	}
	e.wantPost(t, connectAPI+"/save", saSave("sandbox", ""), http.StatusForbidden)
	e.signIn(t, cnOwnerPIN)
	e.dp.AuthSvc.Logout(t.Context(), e.token)
	e.wantPost(t, connectAPI+"/save", saSave("sandbox", ""), http.StatusUnauthorized)
	if _, ok := cnStored(t); ok {
		t.Fatal("a connection was stored")
	}
}

func TestSigningSetup_TheRestStillAsksEachTime(t *testing.T) {
	e := newSAEnv(t)
	allowRealSigning(t, e.dp)
	e.wantPost(t, saAPI, saChoose(""), http.StatusSeeOther)
	e.wantPost(t, connectAPI+"/save", saSave("sandbox", ""), http.StatusSeeOther)

	if !strings.Contains(formOf(t, e.page(t, connectPath), connectAPI+"/remove"), saPINField) {
		t.Fatal("remove has no PIN field")
	}
	for _, pin := range []string{"", "000000", cnMgrPIN} {
		e.wantPost(t, connectAPI+"/remove", url.Values{"owner_pin": {pin}}, http.StatusForbidden)
	}
	if _, ok := cnStored(t); !ok {
		t.Fatal("removed without the owner PIN")
	}

	page := e.page(t, saPage)
	for _, action := range []string{saAPI + "/signing", saAPI} { // the second is "None": it stops signing
		if !strings.Contains(formOf(t, page, action), saPINField) {
			t.Fatalf("%s has no PIN field", action)
		}
	}
	for _, state := range []string{"off", "on"} {
		e.wantPost(t, saAPI+"/signing", url.Values{"state": {state}}, http.StatusForbidden)
	}
	e.wantPost(t, saAPI, url.Values{"provider": {fiscal.ProviderNone}}, http.StatusForbidden)

	// Recovery, while the signer reported a failure.
	writeFiscalStatusLast(t.Context(), e.dp, providerStatusLast{At: time.Now(), Status: "ok", NeedsRecover: true, NeedsRecoverAt: time.Now(), FailedMode: true, Environments: []string{"sandbox", "production"}})
	if !strings.Contains(formOf(t, e.page(t, connectPath), connectAPI+"/recover"), saPINField) {
		t.Fatal("recover has no PIN field")
	}
	e.wantPost(t, connectAPI+"/recover", nil, http.StatusForbidden)

	// Start receipt, with a live account.
	e.wantPost(t, connectAPI+"/save", saSave("production", cnOwnerPIN), http.StatusSeeOther)
	if !canStartQueue(t.Context(), e.dp) {
		t.Fatal("the start receipt is not offered: nothing tested")
	}
	if !strings.Contains(formOf(t, e.page(t, connectPath), connectAPI+"/start"), saPINField) {
		t.Fatal("start has no PIN field")
	}
	e.wantPost(t, connectAPI+"/start", url.Values{"details_checked": {"yes"}}, http.StatusForbidden)

	// Each PIN counts once: after a right one, the next press asks again.
	e.wantPost(t, saAPI+"/signing", url.Values{"state": {"off"}, "owner_pin": {cnOwnerPIN}}, http.StatusSeeOther)
	e.wantPost(t, saAPI+"/signing", url.Values{"state": {"on"}}, http.StatusForbidden)
}

func TestSigningSetup_RealSalesOffStillAsks(t *testing.T) {
	e := newSAEnv(t)
	e.set(t, fiscal.KeySystemOfRecord, "true")
	e.mux.HandleFunc("POST /api/test/real-sales", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if _, ok := realSalesOffApprover(w, r, e.dp, fiscal.KeySystemOfRecord, fiscal.KeySystemOfRecord, fiscal.KeySystemOfRecord, "false"); ok {
			w.WriteHeader(http.StatusAccepted)
		}
	})
	if rec := e.req(t, "POST", "/api/test/real-sales", nil); rec.Code == http.StatusAccepted {
		t.Fatal("real sales went off without a PIN")
	}
	e.wantPost(t, "/api/test/real-sales", url.Values{"override_pin": {cnOwnerPIN}}, http.StatusAccepted)
}

// A live connection always asks: saving one, and replacing one.
func TestSigningSetup_LiveConnectionAsks(t *testing.T) {
	e := newSAEnv(t) // the signer offers the live environment after a test
	e.wantPost(t, saAPI, saChoose(""), http.StatusSeeOther)
	e.wantPost(t, connectAPI+"/save", saSave("sandbox", ""), http.StatusSeeOther)
	e.wantPost(t, connectAPI+"/test", nil, http.StatusSeeOther)
	saveForm := func(body string) string { return formOf(t, body, connectAPI+"/save") }
	const hidden = `id="connect-pin-live" hidden`
	if f := saveForm(e.page(t, connectPath)); !strings.Contains(f, hidden) || !strings.Contains(f, "disabled") {
		t.Fatal("the PIN field for the live choice must be there, out of sight and off")
	}
	// Without the PIN the form comes back with the field and what was typed.
	form := saSave("production", "")
	form.Set("account_id", pfOtherAccount)
	body := e.wantPost(t, connectAPI+"/save", form, http.StatusForbidden).Body.String()
	f := saveForm(body)
	if !strings.Contains(f, saPINField) || strings.Contains(f, hidden) || strings.Contains(f, "disabled") || !strings.Contains(f, pfOtherAccount) || !strings.Contains(body, en("settings.fiscal_connect.pin_wrong")) {
		t.Fatal("the form must come back with the PIN field, the typed id and the PIN message")
	}
	if strings.Contains(body, cnToken) {
		t.Fatal("the token is echoed")
	}
	e.wantPost(t, connectAPI+"/save", saSave("production", cnMgrPIN), http.StatusForbidden)
	if acc, _ := cnStored(t); acc.Environment != "sandbox" || acc.AccountID != cnAccountID {
		t.Fatalf("stored %q %q", acc.Environment, acc.AccountID)
	}
	e.wantPost(t, connectAPI+"/save", saSave("production", cnOwnerPIN), http.StatusSeeOther)
	if rows := cnAudit(t, e.dp, "credential_saved"); len(rows) != 2 || !strings.HasPrefix(rows[1], "own1 ") {
		t.Fatalf("audit %v, want the owner whose PIN was typed", rows)
	}
	if f := saveForm(e.page(t, connectPath)); !strings.Contains(f, saPINField) || strings.Contains(f, hidden) {
		t.Fatal("a stored live connection shows the PIN field")
	}
	e.wantPost(t, connectAPI+"/save", saSave("sandbox", ""), http.StatusForbidden)
}

func TestSigningSetup_LockoutStillCounts(t *testing.T) {
	e := newSAEnv(t)
	e.wantPost(t, connectAPI+"/save", saSave("sandbox", ""), http.StatusSeeOther)
	for range 5 {
		e.wantPost(t, connectAPI+"/remove", url.Values{"owner_pin": {"000000"}}, http.StatusForbidden)
	}
	e.wantPost(t, connectAPI+"/remove", url.Values{"owner_pin": {cnOwnerPIN}}, http.StatusForbidden)
}

// With sign-in switched off there is no person: every press asks, as before.
func TestSigningSetup_AuthOffStillAsks(t *testing.T) {
	e := newSAEnv(t)
	t.Setenv("UT_AUTH", "off")
	e.h, e.token = e.mux, ""
	if !strings.Contains(formOf(t, e.page(t, saPage), saAPI), saPINField) || !strings.Contains(formOf(t, e.page(t, connectPath), connectAPI+"/save"), saPINField) {
		t.Fatal("no PIN field without a session")
	}
	e.wantPost(t, saAPI, saChoose(""), http.StatusForbidden)
	e.wantPost(t, connectAPI+"/save", saSave("sandbox", ""), http.StatusForbidden)
	e.wantPost(t, connectAPI+"/save", saSave("sandbox", cnOwnerPIN), http.StatusSeeOther)
}
