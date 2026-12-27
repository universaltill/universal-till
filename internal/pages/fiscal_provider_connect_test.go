package pages

import (
	"bytes"
	"context"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

const (
	cnOwnerPIN  = "135790"
	cnMgrPIN    = "246801"
	cnAccountID = "3f2b8c1a-0d4e-4a7b-9c11-5e6d7f8a9b0c"
	cnToken     = "test-token-placeholder"
)

type cnEnv struct {
	mux  *http.ServeMux
	dp   *common.Deps
	logs *bytes.Buffer
}

// newCNEnv: flag on, market DE, owner + manager users, a signer answering the
// status ask with answer (nil = no signer), the provider chosen.
func newCNEnv(t *testing.T, answer func() string) *cnEnv {
	t.Helper()
	mux, dp := newFiscalSignDeps(t)
	i18n, err := config.NewI18n(filepath.Join("web", "locales"), "en")
	if err != nil {
		t.Fatal(err)
	}
	httpx.InitI18n(i18n, "en")
	dp.Cfg.DETSEProviderChoice = true
	dp.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	dp.AuthSvc = auth.NewService(dp.Db)
	registerFiscalProvider(mux, dp)
	registerFiscalProviderConnect(mux, dp)
	logs := &bytes.Buffer{}
	t.Cleanup(logging.CaptureForTest(logs))
	oh, _ := auth.HashPIN(cnOwnerPIN)
	mh, _ := auth.HashPIN(cnMgrPIN)
	if _, err := dp.Db.Exec(`INSERT INTO users(id,username,display_name,pin_hash,role) VALUES ('own1','own1','Owner',?, 'admin'), ('mgr1','mgr1','Manager',?, 'manager')`, oh, mh); err != nil {
		t.Fatal(err)
	}
	if answer != nil {
		seedStatusSigner(t, dp, "com.test.signer", true, answer)
	} else {
		// The page needs an installed, enabled signing plugin; this one does not answer the status ask.
		seedFiscalSignPluginRows(t, dp, "com.test.signer", true)
	}
	if err := dp.Settings.SetMany(context.Background(), map[string]string{fiscal.SigningProviderKey("DE"): fiscal.ProviderFiskaltrust}); err != nil {
		t.Fatal(err)
	}
	return &cnEnv{mux: mux, dp: dp, logs: logs}
}

func (e *cnEnv) do(t *testing.T, method, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func (e *cnEnv) save(t *testing.T, account, token, env, pin string) *httptest.ResponseRecorder {
	t.Helper()
	return e.do(t, "POST", connectAPI+"/save", url.Values{"account_id": {account}, "access_token": {token}, "environment": {env}, "owner_pin": {pin}})
}

func (e *cnEnv) post(t *testing.T, op, pin string) *httptest.ResponseRecorder {
	t.Helper()
	return e.do(t, "POST", connectAPI+"/"+op, url.Values{"owner_pin": {pin}, "details_checked": {"yes"}})
}

// follow asserts rec is a 303 (POST-redirect-GET, like the sibling provider
// page) and returns the body of the page it points at.
func (e *cnEnv) follow(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	loc := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, connectPath) {
		t.Fatalf("status %d Location %q, want 303 to %s", rec.Code, loc, connectPath)
	}
	return e.do(t, "GET", loc, nil).Body.String()
}

func cnStored(t *testing.T) (fiscal.CloudAccount, bool) {
	t.Helper()
	rec, ok, err := fiscal.NewCloudAccountCredentialStore().Load()
	if err != nil {
		t.Fatal(err)
	}
	return rec, ok
}

func cnAudit(t *testing.T, dp *common.Deps, action string) []string {
	t.Helper()
	rows, err := dp.Db.Query(`SELECT COALESCE(actor_id,'') || ' ' || entity_type || ' ' || entity_id || ' ' || data_json FROM audit_log WHERE entity_type = 'fiscal_provider' AND action = ?`, action)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		out = append(out, s)
	}
	return out
}

func okAnswer() string { return `{"status":"ok","environments":["sandbox"]}` }

func TestConnect_404WithoutFlagOrOutsideDE(t *testing.T) {
	e := newCNEnv(t, nil)
	for _, p := range []struct{ m, path string }{{"GET", connectPath}, {"POST", connectAPI + "/save"}, {"POST", connectAPI + "/remove"}, {"POST", connectAPI + "/test"}, {"POST", connectAPI + "/recover"}} {
		e.dp.Cfg.DETSEProviderChoice = false
		if rec := e.do(t, p.m, p.path, url.Values{}); rec.Code != 404 {
			t.Fatalf("flag off %s %s: %d", p.m, p.path, rec.Code)
		}
		e.dp.Cfg.DETSEProviderChoice = true
		e.dp.UpdateState(func(s *common.RuntimeState) { s.Country = "GB" })
		if rec := e.do(t, p.m, p.path, url.Values{}); rec.Code != 404 {
			t.Fatalf("non-DE %s %s: %d", p.m, p.path, rec.Code)
		}
		e.dp.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	}
}

func TestConnect_NoSignerShowsTheEmptyStateAndNoForm(t *testing.T) {
	e := newCNEnv(t, nil)
	rec := e.do(t, "GET", connectPath, nil)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, en("settings.fiscal_connect.unavailable")) {
		t.Fatalf("%d: %s", rec.Code, body)
	}
	if strings.Contains(body, `name="access_token"`) || strings.Contains(body, `name="owner_pin"`) {
		t.Fatal("no form without a signer")
	}
	if strings.Contains(e.do(t, "GET", "/ui/settings/fiscal-provider", nil).Body.String(), connectPath) {
		t.Fatal("the provider page links to Connect with no signer: an action that cannot work")
	}
	if rec := e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN); rec.Code != 409 {
		t.Fatalf("save with no signer: %d", rec.Code)
	}
	if _, ok := cnStored(t); ok {
		t.Fatal("a refused save stored a record")
	}
}

func TestConnect_PageHasDisclosureShadowNoticeNoAutofocusNoNativeDialogs(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	rec := e.do(t, "GET", connectPath, nil)
	body := rec.Body.String()
	for _, want := range []string{en("settings.fiscal_connect.disclosure"), en("settings.fiscal_provider.shadow_notice"), `/help/cloud-signing-connect`, `autocomplete="new-password"`, connectAPI + "/save", connectAPI + "/test"} {
		if !strings.Contains(body, want) {
			t.Fatalf("page lacks %q", want)
		}
	}
	// Only this page's own markup and script (the shell has its own dialogs).
	own := body[strings.Index(body, `class="fiscal-hw fiscal-connect"`):]
	own = own[:strings.Index(own, "</script>")]
	for _, banned := range []string{"autofocus", "showModal", "alert(", "<dialog", "window.confirm", "confirm('"} {
		if strings.Contains(own, banned) {
			t.Fatalf("page contains %q", banned)
		}
	}
	if strings.Contains(body, `name="access_token" value`) || strings.Contains(strings.ToLower(body), "compliant") || strings.Contains(body, "fiskaltrust") {
		t.Fatal("token value, a compliance word or the vendor name on the connect page")
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control %q", got)
	}
	if !strings.Contains(e.do(t, "GET", "/ui/settings/fiscal-provider", nil).Body.String(), connectPath) {
		t.Fatal("the provider page must link to Connect when a signer answers the status ask")
	}
}

func TestConnect_SaveNeedsTheOwnerPINAndValidInput(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	cases := []struct {
		name                  string
		acct, token, env, pin string
		want                  int
		wantKey               string
	}{
		{"no PIN", cnAccountID, cnToken, "sandbox", "", 403, "settings.fiscal_connect.pin_wrong"},
		{"wrong PIN", cnAccountID, cnToken, "sandbox", "000000", 403, "settings.fiscal_connect.pin_wrong"},
		{"manager PIN", cnAccountID, cnToken, "sandbox", cnMgrPIN, 403, "settings.fiscal_connect.pin_wrong"},
		{"bad uuid", "not-a-uuid", cnToken, "sandbox", cnOwnerPIN, 422, "settings.fiscal_connect.account_id.invalid"},
		{"no token and none stored", cnAccountID, "", "sandbox", cnOwnerPIN, 422, "settings.fiscal_connect.token.required"},
		{"production never offered", cnAccountID, cnToken, "production", cnOwnerPIN, 422, "settings.fiscal_connect.environment.invalid"},
	}
	for _, c := range cases {
		rec := e.save(t, c.acct, c.token, c.env, c.pin)
		if rec.Code != c.want || !strings.Contains(rec.Body.String(), en(c.wantKey)) {
			t.Fatalf("%s: %d %s", c.name, rec.Code, rec.Body.String())
		}
		if _, ok := cnStored(t); ok {
			t.Fatalf("%s stored a record", c.name)
		}
		if strings.Contains(rec.Body.String(), cnToken) || strings.Contains(rec.Body.String(), cnMgrPIN) {
			t.Fatalf("%s: the response echoes the token or a PIN", c.name)
		}
	}
}

func TestConnect_SaveStoresOnlyOnTheMainTillAndNeverEchoesTheToken(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	rec := e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	if loc := rec.Header().Get("Location"); rec.Code != 303 || loc != connectPath+"?msg=settings.fiscal_connect.saved" {
		t.Fatalf("save: %d Location %q, want 303 to %s?msg=settings.fiscal_connect.saved", rec.Code, loc, connectPath)
	}
	if body := e.follow(t, rec); !strings.Contains(body, en("settings.fiscal_connect.saved")) {
		t.Fatalf("the page after save lacks the saved message")
	}
	got, ok := cnStored(t)
	want := fiscal.CloudAccount{Provider: fiscal.ProviderFiskaltrust, AccountID: cnAccountID, AccessToken: cnToken, Environment: "sandbox"}
	if !ok || got != want {
		t.Fatalf("stored %+v ok=%v, want %+v", got, ok, want)
	}
	if v, _, _ := e.dp.Settings.Get(context.Background(), fiscal.SigningProviderEnvKey("DE")); v != "sandbox" {
		t.Fatalf("environment setting %q, want sandbox", v)
	}
	// It does not set the configured flag (ADR-0226 D4: held).
	if v, _, _ := e.dp.Settings.Get(context.Background(), "fiscal.signing_device_configured"); v != "" {
		t.Fatalf("fiscal.signing_device_configured = %q, must stay unset", v)
	}
	rows := cnAudit(t, e.dp, "credential_saved")
	if len(rows) != 1 || !strings.HasPrefix(rows[0], "own1 fiscal_provider ") {
		t.Fatalf("audit rows %v", rows)
	}
	// The token, the PIN and the account id appear nowhere: response, audit, settings, logs.
	for _, secret := range []string{cnToken, cnOwnerPIN} {
		for where, text := range map[string]string{"response": rec.Body.String(), "audit": strings.Join(rows, "\n"), "log": e.logs.String(), "location": rec.Header().Get("Location")} {
			if strings.Contains(text, secret) {
				t.Fatalf("%q found in %s", secret, where)
			}
		}
	}
	if strings.Contains(strings.Join(rows, ""), cnAccountID) {
		t.Fatal("the audit row carries the account id")
	}
	// A reload: account id prefilled, token empty with the chip, none in the HTML.
	page := e.do(t, "GET", connectPath, nil).Body.String()
	if !strings.Contains(page, cnAccountID) || !strings.Contains(page, en("settings.fiscal_connect.token.stored")) || strings.Contains(page, cnToken) {
		t.Fatalf("reload page wrong (token present or chip/account id missing)")
	}
}

func TestConnect_EmptyTokenWithAStoredTokenKeepsIt(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	other := "4f2b8c1a-0d4e-4a7b-9c11-5e6d7f8a9b0d"
	if rec := e.save(t, other, "", "sandbox", cnOwnerPIN); rec.Code != 303 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	got, _ := cnStored(t)
	if got.AccessToken != cnToken || got.AccountID != other {
		t.Fatalf("stored %+v, want the old token kept and the new account id", got)
	}
}

func TestConnect_RemoveNeedsPINAndDeletes(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	if rec := e.post(t, "remove", "000000"); rec.Code != 403 {
		t.Fatalf("wrong PIN: %d", rec.Code)
	}
	if _, ok := cnStored(t); !ok {
		t.Fatal("a wrong PIN removed the token")
	}
	rec := e.post(t, "remove", cnOwnerPIN)
	if loc := rec.Header().Get("Location"); rec.Code != 303 || loc != connectPath+"?msg=settings.fiscal_connect.removed" {
		t.Fatalf("remove: %d Location %q", rec.Code, loc)
	}
	if !strings.Contains(e.follow(t, rec), en("settings.fiscal_connect.removed")) {
		t.Fatal("the page after remove lacks the removed message")
	}
	if _, ok := cnStored(t); ok {
		t.Fatal("the token is still stored")
	}
	if v, _, _ := e.dp.Settings.Get(context.Background(), fiscal.SigningProviderEnvKey("DE")); v != "" {
		t.Fatalf("environment setting %q after remove", v)
	}
	if rows := cnAudit(t, e.dp, "credential_removed"); len(rows) != 1 {
		t.Fatalf("audit rows %v", rows)
	}
}

func TestConnect_SatelliteIsReadOnlyAndEveryPostRefused(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	if err := e.dp.Settings.SetMany(context.Background(), map[string]string{"sync.primary_url": "https://main.example.test"}); err != nil {
		t.Fatal(err)
	}
	page := e.do(t, "GET", connectPath, nil).Body.String()
	if !strings.Contains(page, en("settings.fiscal_connect.satellite_readonly")) {
		t.Fatal("no satellite banner")
	}
	for _, banned := range []string{`name="access_token"`, `name="owner_pin"`, `name="account_id"`, connectAPI, cnToken} {
		if strings.Contains(page, banned) {
			t.Fatalf("a satellite page contains %q", banned)
		}
	}
	for _, op := range []string{"save", "remove", "test", "recover"} {
		if rec := e.do(t, "POST", connectAPI+"/"+op, url.Values{"account_id": {cnAccountID}, "access_token": {"x"}, "environment": {"sandbox"}, "owner_pin": {cnOwnerPIN}}); rec.Code != 409 {
			t.Fatalf("satellite %s: %d", op, rec.Code)
		}
	}
	if got, _ := cnStored(t); got.AccessToken != cnToken {
		t.Fatal("a satellite changed the token")
	}
}

func TestConnect_TestNeedsAGrantedHostElseNoButton(t *testing.T) {
	e := newCNEnv(t, nil)
	seedStatusSigner(t, e.dp, "com.test.signer", false, okAnswer) // status subscriber, no net: grant
	page := e.do(t, "GET", connectPath, nil).Body.String()
	if strings.Contains(page, connectAPI+"/test") {
		t.Fatal("Test offered although the signer holds no granted host")
	}
	if rec := e.post(t, "test", ""); rec.Code != 409 {
		t.Fatalf("test with no granted host: %d", rec.Code)
	}
}

func TestConnect_TestResultsPerStep(t *testing.T) {
	steps := map[string]string{
		"auth":          `{"status":"failed","step":"auth"}`,
		"http_status":   `{"status":"failed","step":"http_status","http_status":503}`,
		"parse":         `{"status":"failed","step":"parse"}`,
		"not_permitted": `{"status":"failed","step":"not_permitted"}`,
		"no_credential": `{"status":"failed","step":"no_credential"}`,
	}
	for step, answer := range steps {
		e := newCNEnv(t, func() string { return answer })
		e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
		body := e.follow(t, e.post(t, "test", ""))
		if !strings.Contains(body, en("settings.fiscal_connect.test.failed")) || !strings.Contains(body, en("settings.fiscal_connect.step."+step)) {
			t.Fatalf("%s: %s", step, body)
		}
		if strings.Contains(body, cnToken) {
			t.Fatalf("%s: the result page carries the token", step)
		}
	}
}

// Seen in the sandbox: a wrong id or token is answered with 400, not 401.
func TestConnect_BadRequestAsksToCheckTheValues(t *testing.T) {
	e := newCNEnv(t, func() string { return `{"status":"failed","step":"http_status","http_status":400}` })
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	body := e.follow(t, e.post(t, "test", ""))
	if !strings.Contains(body, en("settings.fiscal_connect.step.request_refused")) || strings.Contains(body, en("settings.fiscal_connect.step.http_status")) {
		t.Fatalf("%s", body)
	}
}

func TestConnect_TestOKStoresLastResultAndOffersEnvironments(t *testing.T) {
	e := newCNEnv(t, func() string { return `{"status":"ok","environments":["sandbox","production"]}` })
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	if strings.Contains(e.do(t, "GET", connectPath, nil).Body.String(), `value="production"`) {
		t.Fatal("production offered before the plugin reported it")
	}
	if body := e.follow(t, e.post(t, "test", "")); !strings.Contains(body, en("settings.fiscal_connect.test.ok")) {
		t.Fatalf("no ok result: %s", body)
	}
	page := e.do(t, "GET", connectPath, nil).Body.String()
	if !strings.Contains(page, `value="production"`) || !strings.Contains(page, en("settings.fiscal_connect.test.last")) {
		t.Fatal("after a test reporting both environments the page must offer both and show the last test")
	}
}

func TestConnect_TestWithNoCredentialOrProviderNotChosenDoesNotAskThePlugin(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	if body := e.follow(t, e.post(t, "test", "")); !strings.Contains(body, en("settings.fiscal_connect.step.no_credential")) {
		t.Fatalf("no_credential not shown: %s", body)
	}
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	if err := e.dp.Settings.SetMany(context.Background(), map[string]string{fiscal.SigningProviderKey("DE"): fiscal.ProviderNone}); err != nil {
		t.Fatal(err)
	}
	if body := e.follow(t, e.post(t, "test", "")); !strings.Contains(body, en("settings.fiscal_connect.step.provider_inactive")) {
		t.Fatalf("provider_inactive not shown: %s", body)
	}
}

func TestConnect_RecoveryOnlyWhileFailedModeAndNeedsOwnerPIN(t *testing.T) {
	failed := true
	e := newCNEnv(t, func() string {
		if failed {
			return `{"status":"ok","failed_mode":true}`
		}
		return `{"status":"ok","failed_mode":false}`
	})
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	if strings.Contains(e.do(t, "GET", connectPath, nil).Body.String(), "/recover") {
		t.Fatal("the recovery button exists before any failed-mode report")
	}
	if rec := e.post(t, "recover", cnOwnerPIN); rec.Code != 409 {
		t.Fatalf("recover without failed mode: %d", rec.Code)
	}
	e.post(t, "test", "") // reports failed_mode:true
	page := e.do(t, "GET", connectPath, nil).Body.String()
	if !strings.Contains(page, connectAPI+"/recover") || !strings.Contains(page, en("settings.fiscal_connect.failed_mode")) {
		t.Fatal("failed mode reported: the recovery card must show")
	}
	if rec := e.post(t, "recover", ""); rec.Code != 403 {
		t.Fatalf("recover without PIN: %d", rec.Code)
	}
	if rec := e.post(t, "recover", cnMgrPIN); rec.Code != 403 {
		t.Fatalf("recover with a manager PIN: %d", rec.Code)
	}
	if rows := cnAudit(t, e.dp, "recovery_requested"); len(rows) != 0 {
		t.Fatalf("a refused recovery was audited as requested: %v", rows)
	}
	rec := e.post(t, "recover", cnOwnerPIN)
	if body := e.follow(t, rec); !strings.Contains(body, en("settings.fiscal_connect.recover.ok")) {
		t.Fatalf("recover ok not shown after the redirect: %s", body)
	}
	rows := cnAudit(t, e.dp, "recovery_requested")
	if len(rows) != 1 || !strings.HasPrefix(rows[0], "own1 ") || strings.Contains(rows[0], cnToken) {
		t.Fatalf("audit rows %v", rows)
	}
	res := cnAudit(t, e.dp, "recovery_result")
	if len(res) != 1 || !strings.HasPrefix(res[0], "own1 fiscal_provider ") || !strings.Contains(res[0], `"ok":true`) || strings.Contains(res[0], cnToken) {
		t.Fatalf("recovery_result audit rows %v, want one with ok:true and no secret", res)
	}
	failed = false
	if strings.Contains(e.do(t, "GET", connectPath, nil).Body.String(), connectAPI+"/recover") {
		t.Fatal("the recovery card must disappear once the failure state is cleared")
	}
}

func TestConnect_ChoosingTheCloudProviderNeedsASigner(t *testing.T) {
	e := newCNEnv(t, nil)
	if err := e.dp.Settings.SetMany(context.Background(), map[string]string{fiscal.SigningProviderKey("DE"): fiscal.ProviderNone}); err != nil {
		t.Fatal(err)
	}
	form := url.Values{"provider": {fiscal.ProviderFiskaltrust}, "owner_pin": {cnOwnerPIN}}
	if rec := e.do(t, "POST", "/api/settings/fiscal-provider", form); rec.Code != 409 {
		t.Fatalf("no signer: %d", rec.Code)
	}
	seedStatusSigner(t, e.dp, "com.test.signer", true, okAnswer)
	if rec := e.do(t, "POST", "/api/settings/fiscal-provider", form); rec.Code != 303 {
		t.Fatalf("with a signer: %d %s", rec.Code, rec.Body.String())
	}
	if p, _ := fiscal.ActiveProvider(context.Background(), fiscalSettingsReader(e.dp), "DE"); p != fiscal.ProviderFiskaltrust {
		t.Fatalf("active provider %q", p)
	}
}

// A caller without the owner role (here: no session at all) is refused
// server-side on every POST, whatever PIN it posts.
func TestConnect_NonOwnerSessionRefusedOnEveryPost(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	t.Setenv("UT_AUTH", "on")
	for _, op := range []string{"save", "remove", "test", "recover"} {
		rec := e.do(t, "POST", connectAPI+"/"+op, url.Values{"account_id": {cnAccountID}, "access_token": {cnToken}, "environment": {"sandbox"}, "owner_pin": {cnOwnerPIN}})
		if rec.Code != 403 {
			t.Fatalf("%s without the owner role: %d", op, rec.Code)
		}
	}
	if _, ok := cnStored(t); ok {
		t.Fatal("a non-owner stored a token")
	}
}

// A reload of the page after Test must not ask the signer again: the result
// is shown from the stored last test (M2, POST-redirect-GET).
func TestConnect_ReloadAfterTestDoesNotAskTheSignerAgain(t *testing.T) {
	e := newCNEnv(t, nil)
	sg := seedStatusSigner(t, e.dp, "com.test.signer", true, okAnswer)
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	rec := e.post(t, "test", "")
	body := e.follow(t, rec)
	if sg.requests.Load() != 1 {
		t.Fatalf("signer asked %d times by one Test, want 1", sg.requests.Load())
	}
	for i := 0; i < 2; i++ {
		if again := e.do(t, "GET", rec.Header().Get("Location"), nil).Body.String(); !strings.Contains(again, en("settings.fiscal_connect.test.ok")) {
			t.Fatalf("reload %d lost the stored result: %s", i, again)
		}
	}
	if sg.requests.Load() != 1 || !strings.Contains(body, en("settings.fiscal_connect.test.ok")) {
		t.Fatalf("reloads asked the signer: %d requests", sg.requests.Load())
	}
}

func TestConnect_FailedRecoveryIsShownAfterTheRedirectAndAudited(t *testing.T) {
	phase := 0
	e := newCNEnv(t, func() string {
		if phase == 0 {
			return `{"status":"ok","failed_mode":true}`
		}
		return `{"status":"failed","step":"http_status"}`
	})
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	e.post(t, "test", "")
	phase = 1
	body := e.follow(t, e.post(t, "recover", cnOwnerPIN))
	if !strings.Contains(body, en("settings.fiscal_connect.recover.failed")) || !strings.Contains(body, en("settings.fiscal_connect.step.http_status")) {
		t.Fatalf("failed recovery not shown: %s", body)
	}
	res := cnAudit(t, e.dp, "recovery_result")
	if len(res) != 1 || !strings.Contains(res[0], `"ok":false`) || !strings.Contains(res[0], `"step":"http_status"`) {
		t.Fatalf("recovery_result rows %v", res)
	}
}

// A real satellite holds no record: the read-only view must not ask for a
// token on a screen without fields (M3).
func TestConnect_SatelliteWithNoRecordShowsNoEnterTokenPrompt(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	if err := e.dp.Settings.SetMany(context.Background(), map[string]string{"sync.primary_url": "https://main.example.test"}); err != nil {
		t.Fatal(err)
	}
	page := e.do(t, "GET", connectPath, nil).Body.String()
	if !strings.Contains(page, en("settings.fiscal_connect.satellite_readonly")) {
		t.Fatal("no satellite banner")
	}
	for _, banned := range []string{"settings.fiscal_connect.step.no_credential", en("settings.fiscal_connect.step.no_credential"), en("settings.fiscal_connect.token.stored")} {
		if strings.Contains(page, banned) {
			t.Fatalf("satellite page contains %q", banned)
		}
	}
}

func TestConnect_TooLongTokenGetsItsOwnMessage(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	rec := e.save(t, cnAccountID, strings.Repeat("a", maxTokenLen+1), "sandbox", cnOwnerPIN)
	body := rec.Body.String()
	if rec.Code != 422 || !strings.Contains(body, en("settings.fiscal_connect.token.too_long")) || strings.Contains(body, en("settings.fiscal_connect.token.required")) {
		t.Fatalf("%d %s", rec.Code, body)
	}
}

// The last-test time follows the request locale's date order (L1).
func TestConnect_LastTestTimeIsLocalised(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	at := time.Now().UTC().Add(-time.Hour)
	writeFiscalStatusLast(context.Background(), e.dp, providerStatusLast{At: at, Status: "ok"})
	want := httpx.FormatDateTime(at.Local(), "en")
	page := e.do(t, "GET", connectPath, nil).Body.String()
	if !strings.Contains(page, want) {
		t.Fatalf("page lacks the localised time %q", want)
	}
}

// Two overlapping Test/Recover presses: the second is refused (409) and never
// reaches the signer, so two recovery receipts can never be sent (M1).
func TestConnect_OnlyOneTestOrRecoverAtATime(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e := newCNEnv(t, func() string {
		once.Do(func() { close(started) })
		<-release
		return okAnswer()
	})
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- e.post(t, "test", "") }()
	<-started
	rec := e.post(t, "test", "")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), en("settings.fiscal_connect.step.busy")) {
		t.Fatalf("second press while one runs: %d %s", rec.Code, rec.Body.String())
	}
	close(release)
	if first := <-done; first.Code != 303 {
		t.Fatalf("first press: %d", first.Code)
	}
}

// L8: two overlapping recovery presses must send exactly one recovery receipt;
// the second is refused as busy before it reaches the signer.
func TestConnect_OverlappingRecoverSendsOneRecoveryReceipt(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var recoverAsks int32
	e := newCNEnv(t, func() string {
		once.Do(func() { close(started) })
		atomic.AddInt32(&recoverAsks, 1)
		<-release
		return `{"status":"ok","failed_mode":false}`
	})
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	writeFiscalStatusLast(context.Background(), e.dp, providerStatusLast{At: time.Now().UTC(), Status: "ok", FailedMode: true})
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- e.post(t, "recover", cnOwnerPIN) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first recovery never reached the signer")
	}
	rec := e.post(t, "recover", cnOwnerPIN)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), en("settings.fiscal_connect.step.busy")) {
		t.Fatalf("second overlapping recover: %d %s", rec.Code, rec.Body.String())
	}
	close(release)
	if first := <-done; first.Code != 303 {
		t.Fatalf("first recover: %d", first.Code)
	}
	if got := atomic.LoadInt32(&recoverAsks); got != 1 {
		t.Fatalf("signer asked %d times for recovery, want 1", got)
	}
}

// ADR-0241 Decision 4.5 (ut-docs#7874): the connection test may be repeated
// by staff and every attempt and answer is journaled, like the recovery.
func TestConnect_EveryTestAttemptIsJournaledWithItsAnswer(t *testing.T) {
	answers := []string{`{"status":"failed","step":"auth"}`, `{"status":"ok"}`}
	n := 0
	e := newCNEnv(t, func() string { a := answers[n]; n++; return a })
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	e.post(t, "test", "")
	e.post(t, "test", "")
	if rows := cnAudit(t, e.dp, "test_requested"); len(rows) != 2 {
		t.Fatalf("test_requested rows: %v", rows)
	}
	res := cnAudit(t, e.dp, "test_result")
	if len(res) != 2 {
		t.Fatalf("test_result rows: %v", res)
	}
	joined := strings.Join(res, "\n")
	if !strings.Contains(joined, `"ok":false`) || !strings.Contains(joined, `"step":"auth"`) || !strings.Contains(joined, `"ok":true`) {
		t.Fatalf("test_result rows lack the answers: %v", res)
	}
	if strings.Contains(joined, cnToken) {
		t.Fatal("the journal carries the token")
	}
}

// Review M1 (ut-docs#7874): a raised needs-recover flag survives a Test and
// is offered for recovery; only the accepted recovery clears it.
func TestConnect_NeedsRecoverSurvivesTestAndIsClearedOnlyByRecover(t *testing.T) {
	e := newCNEnv(t, func() string { return `{"status":"ok"}` })
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	noteFiscalSigningFailed(context.Background(), e.dp)
	if l, _ := fiscalStatusLast(context.Background(), e.dp); !l.NeedsRecover {
		t.Fatal("flag not raised")
	}
	e.post(t, "test", "")
	if l, _ := fiscalStatusLast(context.Background(), e.dp); !l.NeedsRecover || !l.OK() {
		t.Fatalf("a passing test must keep the flag: %+v", l)
	}
	if rec := e.post(t, "recover", cnOwnerPIN); rec.Code != http.StatusSeeOther {
		t.Fatalf("recover must be offered while the flag is set, got %d", rec.Code)
	}
	if l, _ := fiscalStatusLast(context.Background(), e.dp); l.NeedsRecover || l.FailedMode {
		t.Fatalf("an accepted recovery must clear the flag: %+v", l)
	}
}

// Review N1 (ut-docs#7874): a Recover pressed with no Test ever pressed shows
// the recovery result only, never a made-up "the test did not pass" line, on
// success and on failure.
func TestConnect_RecoverWithoutAnyTestShowsNoTestResult(t *testing.T) {
	for _, tc := range []struct {
		name, answer, want string
	}{
		{"ok", `{"status":"ok"}`, en("settings.fiscal_connect.recover.ok")},
		{"failed", `{"status":"failed","step":"http_status"}`, en("settings.fiscal_connect.recover.failed")},
	} {
		e := newCNEnv(t, func() string { return tc.answer })
		e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
		noteFiscalSigningFailed(context.Background(), e.dp)
		body := e.follow(t, e.post(t, "recover", cnOwnerPIN))
		if !strings.Contains(body, tc.want) {
			t.Fatalf("%s: recovery result not shown: %s", tc.name, body)
		}
		if strings.Contains(body, en("settings.fiscal_connect.test.failed")) || strings.Contains(body, en("settings.fiscal_connect.test.ok")) {
			t.Fatalf("%s: page shows a test result although no test was pressed", tc.name)
		}
		if !strings.Contains(body, en("settings.fiscal_connect.test.never")) {
			t.Fatalf("%s: page should still say no test was run", tc.name)
		}
	}
}

// ut-docs#7925: the account field says where the owner finds the CashBox id,
// and that hint stays linked to the field when the id was refused.
func TestConnect_AccountIDFieldSaysWhereToFindIt(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	help := template.HTMLEscapeString(en("settings.fiscal_connect.account_id.help"))
	if help == "settings.fiscal_connect.account_id.help" {
		t.Fatal("settings.fiscal_connect.account_id.help is missing from en.json")
	}
	body := e.do(t, "GET", connectPath, nil).Body.String()
	if !strings.Contains(body, `<p class="muted" id="connect-account-id-help">`+help+`</p>`) {
		t.Fatalf("page lacks the account id hint %q", help)
	}
	if !strings.Contains(body, `aria-describedby="connect-account-id-help"`) {
		t.Fatal("the account id input does not point at its hint")
	}
	if strings.Contains(body, "fiskaltrust") {
		t.Fatal("the hint names the vendor")
	}
	rec := e.save(t, "not-a-uuid", cnToken, "sandbox", cnOwnerPIN)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad id: status %d", rec.Code)
	}
	if b := rec.Body.String(); !strings.Contains(b, `aria-describedby="connect-account-id-help connect-error"`) || !strings.Contains(b, `aria-invalid="true"`) {
		t.Fatal("a refused id must keep the hint and add the error to aria-describedby")
	}
}

// With the page on by default, a DE shop with no working signer must be told why
// the cloud and managed providers are unavailable and what to do next.
func TestFiscalProviderPage_UnavailableCardsSayWhy(t *testing.T) {
	e := newCNEnv(t, nil) // no signer plugin answering
	body := e.do(t, "GET", "/ui/settings/fiscal-provider", nil).Body.String()
	for _, want := range []string{
		`data-testid="fiscal-cloud-unavailable"`,
		httpx.T("en", "settings.fiscal_provider.cloud.reason"),
		httpx.T("en", "settings.fiscal_provider.fiskaly.reason"),
		`href="/plugins"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("empty state missing %q", want)
		}
	}
}

// The page and its POSTs answer 404 on the same terms as the tile: no signing plugin, no page.
func TestFiscalProviderPage_404WithoutASigningPlugin(t *testing.T) {
	e := newCNEnv(t, nil)
	// No provider chosen yet: only an enabled signer opens the page.
	if err := e.dp.Settings.SetMany(context.Background(), map[string]string{fiscal.SigningProviderKey("DE"): fiscal.ProviderNone}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dp.Db.Exec(`UPDATE plugins SET is_active = 0`); err != nil {
		t.Fatal(err)
	}
	if rec := e.do(t, "GET", connectPath, nil); rec.Code != 404 {
		t.Errorf("GET connect without an enabled signer = %d, want 404", rec.Code)
	}
	if rec := e.do(t, "POST", "/api/settings/fiscal-provider/signing", url.Values{"state": {"off"}, "owner_pin": {cnOwnerPIN}}); rec.Code != 404 {
		t.Errorf("POST signing switch without an enabled signer = %d, want 404", rec.Code)
	}
	if rec := e.do(t, "GET", "/ui/settings/fiscal-provider", nil); rec.Code != 404 {
		t.Errorf("GET without an enabled signer = %d, want 404", rec.Code)
	}
	if rec := e.do(t, "POST", "/api/settings/fiscal-provider", url.Values{"provider": {fiscal.ProviderNone}, "owner_pin": {cnOwnerPIN}}); rec.Code != 404 {
		t.Errorf("POST without an enabled signer = %d, want 404", rec.Code)
	}
}

// ut-docs#8212: after a successful test the connect page reminds the shop to
// register the till and TSE itself; before any test it stays quiet.
func TestConnect_ReminderOnlyAfterSuccessfulTest(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	seedActiveTaxDePlugin(t, e.dp.Db)
	if _, err := e.dp.Db.Exec(`INSERT INTO registers (id, name, is_active) VALUES ('reg-rem', 'Reminder Till', 1)`); err != nil {
		t.Fatal(err)
	}
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	if body := e.do(t, "GET", connectPath, nil).Body.String(); strings.Contains(body, "fiscal-register-reminder") {
		t.Fatalf("no test yet: reminder must be absent")
	}
	body := e.follow(t, e.post(t, "test", ""))
	if !strings.Contains(body, `data-testid="fiscal-register-reminder"`) || !strings.Contains(body, "Reminder Till") {
		t.Fatalf("after ok test the reminder must show: %s", body)
	}
}

// ut-docs#8212: a FAILED last test must not show the reminder.
func TestConnect_ReminderAbsentAfterFailedTest(t *testing.T) {
	e := newCNEnv(t, func() string { return `{"status":"failed","step":"auth"}` })
	seedActiveTaxDePlugin(t, e.dp.Db)
	if _, err := e.dp.Db.Exec(`INSERT INTO registers (id, name, is_active) VALUES ('reg-rem', 'Reminder Till', 1)`); err != nil {
		t.Fatal(err)
	}
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	body := e.follow(t, e.post(t, "test", ""))
	if strings.Contains(body, "fiscal-register-reminder") {
		t.Fatalf("failed test: reminder must be absent: %s", body)
	}
}

func TestConnect_TestOKButQueueNotReadyIsNotShownAsAccepted(t *testing.T) {
	e := newCNEnv(t, func() string {
		return `{"status":"ok","queue_state":"out_of_service","queue_reason":"bad_request"}`
	})
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	body := e.follow(t, e.post(t, "test", ""))
	if strings.Contains(body, en("settings.fiscal_connect.test.ok")) {
		t.Fatalf("a queue that is not started must not read as accepted: %s", body)
	}
	for _, want := range []string{
		en("settings.fiscal_connect.queue.not_started"), "bad_request",
		en("settings.fiscal_connect.queue.label"), en("settings.fiscal_connect.queue.state.out_of_service"),
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("page lacks %q: %s", want, body)
		}
	}
}

func TestConnect_TestOKWithQueueReadyShowsAcceptedAndReady(t *testing.T) {
	e := newCNEnv(t, func() string { return `{"status":"ok","queue_state":"ready"}` })
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	body := e.follow(t, e.post(t, "test", ""))
	if !strings.Contains(body, en("settings.fiscal_connect.test.ok")) || !strings.Contains(body, en("settings.fiscal_connect.queue.state.ready")) || strings.Contains(body, en("settings.fiscal_connect.queue.not_started")) {
		t.Fatalf("ready queue page wrong: %s", body)
	}
}

func TestConnect_TestOKWithoutQueueStateKeepsTheOldResult(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	body := e.follow(t, e.post(t, "test", ""))
	if !strings.Contains(body, en("settings.fiscal_connect.test.ok")) || strings.Contains(body, en("settings.fiscal_connect.queue.label")) {
		t.Fatalf("absent queue_state must keep the old result and show no queue line: %s", body)
	}
}

// A hostile reason is dropped by the sanitiser before rendering (and
// html/template would escape it anyway): neither form reaches the page.
func TestConnect_HostileQueueReasonNeverReachesThePage(t *testing.T) {
	e := newCNEnv(t, func() string {
		return `{"status":"ok","queue_state":"out_of_service","queue_reason":"<script>alert(1)</script>"}`
	})
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	body := e.follow(t, e.post(t, "test", ""))
	if strings.Contains(body, "<script>alert(1)") || strings.Contains(body, "&lt;script&gt;alert(1)") || strings.Contains(body, en("settings.fiscal_connect.queue.reason.code")) {
		t.Fatalf("hostile reason reached the page: %s", body)
	}
}

func TestConnect_AccountFieldIsLabelledCashBoxId(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	body := e.do(t, "GET", connectPath, nil).Body.String()
	if !strings.Contains(body, "CashBox id") || strings.Contains(body, "Account id") {
		t.Fatalf("the field must read CashBox id: %s", body)
	}
}

func TestConnect_UnavailablePageSaysNotAvailableOnThisTill(t *testing.T) {
	e := newCNEnv(t, nil)
	e.dp.Cfg.DETSEProviderChoice = false
	for _, p := range []string{connectPath, "/ui/settings/fiscal-provider"} {
		rec := e.do(t, "GET", p, nil)
		if rec.Code != 404 || !strings.Contains(rec.Body.String(), en("settings.fiscal_provider.unavailable.needs_signer")) {
			t.Fatalf("%s: %d, want 404 with the not-available message: %s", p, rec.Code, rec.Body.String())
		}
	}
}

func TestConnect_InitialOperationSentIsNeutralNotAWarning(t *testing.T) {
	e := newCNEnv(t, func() string { return `{"status":"ok","queue_state":"initial_operation_sent"}` })
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	body := e.follow(t, e.post(t, "test", ""))
	if strings.Contains(body, en("settings.fiscal_connect.queue.not_started")) || !strings.Contains(body, en("settings.fiscal_connect.test.ok")) || !strings.Contains(body, en("settings.fiscal_connect.queue.state.initial_operation_sent")) {
		t.Fatalf("initial_operation_sent must show test ok plus the neutral line, no not-started warning: %s", body)
	}
}

func TestConnect_NotStartedShowsTheAddOnReasonCodeVerbatim(t *testing.T) {
	e := newCNEnv(t, func() string {
		return `{"status":"ok","queue_state":"out_of_service","queue_reason":"queue_stopped"}`
	})
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	body := e.follow(t, e.post(t, "test", ""))
	label := en("settings.fiscal_connect.queue.reason.code")
	if label == "settings.fiscal_connect.queue.reason.code" {
		t.Fatal("settings.fiscal_connect.queue.reason.code is missing from en.json")
	}
	if !strings.Contains(body, `<bdi dir="ltr">queue_stopped</bdi>`) || !strings.Contains(body, label) {
		t.Fatalf("not-started line lacks the reason code: %s", body)
	}
}

func TestConnect_NotStartedWithoutReasonShowsNoReasonLabel(t *testing.T) {
	e := newCNEnv(t, func() string { return `{"status":"ok","queue_state":"out_of_service"}` })
	e.save(t, cnAccountID, cnToken, "sandbox", cnOwnerPIN)
	body := e.follow(t, e.post(t, "test", ""))
	if !strings.Contains(body, en("settings.fiscal_connect.queue.not_started")) || strings.Contains(body, en("settings.fiscal_connect.queue.reason.code")) {
		t.Fatalf("not-started without a reason: want the headline and no reason label: %s", body)
	}
}

// A signer that is enabled but marked broken does not open the page either.
func TestFiscalProviderPage_404WithABrokenSigningPlugin(t *testing.T) {
	e := newCNEnv(t, nil)
	if err := e.dp.Settings.SetMany(context.Background(), map[string]string{fiscal.SigningProviderKey("DE"): fiscal.ProviderNone}); err != nil {
		t.Fatal(err)
	}
	if rec := e.do(t, "GET", "/ui/settings/fiscal-provider", nil); rec.Code != 200 {
		t.Fatalf("GET with an enabled signer = %d, want 200", rec.Code)
	}
	if _, err := e.dp.Db.Exec(`UPDATE plugins SET install_state = 'broken'`); err != nil {
		t.Fatal(err)
	}
	if rec := e.do(t, "GET", "/ui/settings/fiscal-provider", nil); rec.Code != 404 {
		t.Errorf("GET with a broken signer = %d, want 404", rec.Code)
	}
}

// ADR-0226 Decision 6: "none" is a valid permanent state. A shop that already
// chose a provider keeps the page while its signing add-on is missing, so the
// owner can still switch back to none; after that the page is gone again.
func TestFiscalProviderPage_StaysReachableWhileAProviderIsChosen(t *testing.T) {
	e := newCNEnv(t, nil) // provider fiskaltrust stored
	if _, err := e.dp.Db.Exec(`UPDATE plugins SET is_active = 0`); err != nil {
		t.Fatal(err)
	}
	if rec := e.do(t, "GET", "/ui/settings/fiscal-provider", nil); rec.Code != 200 {
		t.Fatalf("GET with a chosen provider and no signer = %d, want 200", rec.Code)
	}
	if rec := e.do(t, "POST", "/api/settings/fiscal-provider", url.Values{"provider": {fiscal.ProviderNone}, "owner_pin": {cnOwnerPIN}}); rec.Code == 404 {
		t.Fatalf("switching back to none must be possible, got 404")
	}
	cur, err := fiscal.ActiveProvider(context.Background(), fiscalSettingsReader(e.dp), "DE")
	if err != nil || cur != fiscal.ProviderNone {
		t.Fatalf("provider after switching back = %q %v, want none", cur, err)
	}
	if rec := e.do(t, "GET", "/ui/settings/fiscal-provider", nil); rec.Code != 404 {
		t.Errorf("GET after none with no signer = %d, want 404", rec.Code)
	}
}

// ut-docs#8922: "signing card" was stored, but this build has no card driver.
// Without a card there is nothing to export, so the owner gets out; a card
// that was set up here must be read first, and the page says why.
func TestFiscalProvider_LeaveCardWithoutDriver(t *testing.T) {
	leave := func(t *testing.T, to string, drivers []string, stored map[string]string) (string, string, *cnEnv) {
		t.Helper()
		old := signingDrivers
		signingDrivers = func() []string { return drivers }
		t.Cleanup(func() { signingDrivers = old })
		e := newCNEnv(t, func() string { return `{"status":"ok"}` })
		set := map[string]string{fiscal.SigningProviderKey("DE"): fiscal.ProviderHardware}
		for k, v := range stored {
			set[k] = v
		}
		if err := e.dp.Settings.SetMany(context.Background(), set); err != nil {
			t.Fatal(err)
		}
		rec := e.do(t, http.MethodPost, "/api/settings/fiscal-provider", url.Values{"provider": {to}, "owner_pin": {cnOwnerPIN}})
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
		cur, err := fiscal.ActiveProvider(context.Background(), fiscalSettingsReader(e.dp), "DE")
		if err != nil {
			t.Fatal(err)
		}
		return cur, rec.Header().Get("Location"), e
	}
	for _, to := range []string{fiscal.ProviderNone, fiscal.ProviderFiskaltrust} {
		t.Run("no card, to "+to, func(t *testing.T) {
			if cur, loc, _ := leave(t, to, nil, nil); cur != to {
				t.Errorf("still %q, sent to %s", cur, loc)
			}
		})
	}
	for name, tc := range map[string]struct {
		drivers []string
		stored  map[string]string
	}{
		"serial stored":             {nil, map[string]string{keySDSerial: "abc"}},
		"setup finished":            {nil, map[string]string{keySDSetupAt: "2020-01-01T00:00:00Z"}},
		"card marked as set up":     {nil, map[string]string{fiscal.SigningDeviceConfiguredKey("DE"): "true"}},
		"card marked with 1":        {nil, map[string]string{fiscal.SigningDeviceConfiguredKey("DE"): "1"}},
		"driver there, card is not": {[]string{"simulator"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			cur, loc, e := leave(t, fiscal.ProviderNone, tc.drivers, tc.stored)
			if cur != fiscal.ProviderHardware || !strings.Contains(loc, "blocked.card_unreadable") || strings.Contains(loc, "open_transaction") {
				t.Fatalf("now %q, sent to %s", cur, loc)
			}
			if body := e.do(t, http.MethodGet, loc, nil).Body.String(); !strings.Contains(body, "cannot read the signing card") {
				t.Error("the page does not say why")
			}
		})
	}
}

// A mark that cannot be read must never look like "no card was set up".
func TestProvider_CardMarkUnreadableKeepsTheCard(t *testing.T) {
	e := newCNEnv(t, func() string { return "" })
	old := signingDrivers
	signingDrivers = func() []string { return nil }
	t.Cleanup(func() { signingDrivers = old })
	if _, err := e.dp.Db.Exec(`ALTER TABLE settings RENAME TO settings_gone`); err != nil {
		t.Fatal(err)
	}
	got, err := providerBoundaryBlockers(t.Context(), e.dp, fiscal.ProviderHardware, fiscal.ProviderNone)
	if err == nil {
		t.Fatalf("blockers %v and no error, want the read error", got)
	}
}
