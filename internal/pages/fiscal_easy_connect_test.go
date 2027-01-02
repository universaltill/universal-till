package pages

import (
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/directivekey"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/hpke"
)

// The easy connection (ut-docs architecture/fiskaltrust-easy-connect.md): the
// cloud lists the shop's CashBoxes, a tap connects one, and my. can ask for the
// same. Everything runs against the fake cloud below.

const (
	ecList      = "/ui/settings/fiscal-provider/cashboxes"
	ecSelect    = "/api/settings/fiscal-provider/cashboxes/select"
	ecMarker    = "MARKER-key-that-must-not-leak"
	ecStore     = "store-ext-1"
	ecDevice    = "device-1"
	ecDirective = "connect_fiscal_provider"
	ecKeys      = "settings.fiscal_easy."

	ecDirectiveID = "5b0c2f5e-0000-4000-8000-000000000001"
)

// ecSeal is what the fake cloud binds the key to and puts in the answer.
type ecSeal struct {
	store, device, request, provider, env, cashbox, info string
	outerRequest, outerCashbox, outerEnv                 string
	inner                                                map[string]any
}

type ecCloud struct {
	mu          sync.Mutex
	list        string // body of the list answer
	listStatus  int
	selStatus   int
	selBody     string // a fixed select answer instead of a sealed key
	tamper      func(*ecSeal)
	beforeReply func()
	lists, sels int
	auth        []string
	requests    []string
	directives  []string // the directive_id of each select, "-" = none sent
}

func (c *ecCloud) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/stores/fiscal/provider-connect/cashboxes", func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.lists++
		c.auth = append(c.auth, r.Header.Get("Authorization"))
		w.WriteHeader(c.listStatus)
		_, _ = w.Write([]byte(c.list))
	})
	mux.HandleFunc("POST /api/v1/stores/fiscal/provider-connect/select", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Provider  string  `json:"provider"`
			CashboxID string  `json:"cashbox_id"`
			RequestID string  `json:"request_id"`
			Directive *string `json:"directive_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		c.mu.Lock()
		c.sels++
		c.requests = append(c.requests, in.RequestID)
		if in.Directive == nil {
			c.directives = append(c.directives, "-")
		} else {
			c.directives = append(c.directives, *in.Directive)
		}
		status, body, tamper, hook := c.selStatus, c.selBody, c.tamper, c.beforeReply
		c.mu.Unlock()
		if hook != nil {
			hook()
		}
		if body != "" {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
			return
		}
		s := ecSeal{store: ecStore, device: ecDevice, request: in.RequestID, provider: in.Provider, env: "sandbox", cashbox: in.CashboxID,
			info: "universaltill/fiscal-credential/v1", outerRequest: in.RequestID, outerCashbox: in.CashboxID, outerEnv: "sandbox",
			inner: map[string]any{"v": 1, "provider": in.Provider, "environment": "sandbox", "account_id": in.CashboxID, "access_token": ecMarker}}
		if tamper != nil {
			tamper(&s)
		}
		rep := directivekey.Shared().Report()
		raw, _ := base64.RawURLEncoding.DecodeString(rep["public_key"])
		pub, err := ecdh.X25519().NewPublicKey(raw)
		if err != nil {
			t.Error(err)
			return
		}
		pt, _ := json.Marshal(s.inner)
		aad := strings.Join([]string{s.store, s.device, s.request, s.provider, s.env, s.cashbox}, "\n")
		enc, ct, err := hpke.Seal(pub, []byte(s.info), []byte(aad), pt)
		if err != nil {
			t.Error(err)
			return
		}
		b64 := base64.RawURLEncoding.EncodeToString
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"provider": in.Provider, "environment": s.outerEnv,
			"cashbox_id": s.outerCashbox, "request_id": s.outerRequest, "credential_sealed": "v1." + rep["kid"] + "." + b64(enc) + "." + b64(ct)}})
	})
	return mux
}

func (c *ecCloud) counts() (lists, sels int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lists, c.sels
}

func ecError(code string) string {
	return `{"error":{"code":"` + code + `","message":"internal words ` + code + `"}}`
}

func ecReady() string {
	return `{"data":{"state":"ready","environment":"sandbox","company_name":"Example GmbH","cashboxes":[` +
		`{"cashbox_id":"` + cnAccountID + `","description":"Counter <1>","outlet_number":7},` +
		`{"cashbox_id":"` + pfOtherAccount + `","description":"","outlet_number":null}]}}`
}

type ecEnv struct {
	*saEnv
	cloud *ecCloud
}

func newECEnv(t *testing.T) *ecEnv {
	t.Helper()
	e := &ecEnv{saEnv: newSAEnv(t), cloud: &ecCloud{list: ecReady(), listStatus: 200, selStatus: 200}}
	srv := httptest.NewServer(e.cloud.handler(t))
	t.Cleanup(srv.Close)
	e.dp.Cfg.Marketplace = config.MarketplaceConfig{EndpointURL: srv.URL + "/api", StoreID: ecStore, MerchantToken: "device-credential", DeviceID: ecDevice}
	return e
}

func (e *ecEnv) tap(t *testing.T, id string) *httptest.ResponseRecorder {
	t.Helper()
	return e.req(t, "POST", ecSelect, url.Values{"cashbox_id": {id}})
}

// after follows the redirect of a tap and returns the page.
func (e *ecEnv) after(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	loc := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, "/ui/settings/fiscal-provider") {
		t.Fatalf("status %d Location %q", rec.Code, loc)
	}
	return e.page(t, loc)
}

func (e *ecEnv) directive(t *testing.T, p map[string]any) (string, error) {
	t.Helper()
	hook := buildCloudHooks(e.dp, nil).ShopSetup[ecDirective]
	if hook == nil {
		t.Fatalf("no handler for %s", ecDirective)
	}
	return hook(cloudsync.WithDirectiveID(t.Context(), ecDirectiveID), cloudsync.ShopSetupPayload(p))
}

func ecPayload(id string) map[string]any {
	return map[string]any{"provider": fiscal.ProviderFiskaltrust, "environment": "sandbox", "cashbox_id": id}
}

func ecOpenShift(t *testing.T, e *ecEnv) {
	t.Helper()
	if _, err := e.dp.Db.Exec(`INSERT OR IGNORE INTO registers(id,name,is_active) VALUES('regec','Front',1); INSERT INTO shifts(id,register_id,cashier_id,opened_at,opening_cash) VALUES('sec1','regec','own1',datetime('now'),0)`); err != nil {
		t.Error(err)
	}
}

var ecTagRe = regexp.MustCompile(`(?s)<script.*?</script>|<[^>]*>`)

// seen is the text a person can read on a page.
func seen(body string) string { return html.UnescapeString(ecTagRe.ReplaceAllString(body, " ")) }

// untouched fails when anything of the connection changed.
func (e *ecEnv) untouched(t *testing.T) {
	t.Helper()
	if acc, ok := cnStored(t); ok {
		t.Errorf("a connection was stored: %s", acc.AccountID)
	}
	if got := e.get(t, fiscal.SigningProviderKey("DE")); got != fiscal.ProviderNone {
		t.Errorf("provider %q", got)
	}
	if got := e.get(t, fiscal.SigningProviderEnvKey("DE")); got != "" {
		t.Errorf("environment %q", got)
	}
	if rows := cnAudit(t, e.dp, "credential_saved"); len(rows) != 0 {
		t.Errorf("audit %v", rows)
	}
}

func TestEasyConnect_CardsWhenTheCloudOffersIt(t *testing.T) {
	e := newECEnv(t)
	body := e.page(t, saPage)
	for _, want := range []string{`href="` + ecList + `"`, en("settings.fiscal_provider.none.name"), en("settings.fiscal_provider.fiskaltrust.name"), `href="` + connectPath + `"`, en(ecKeys + "by_hand")} {
		if !strings.Contains(body, want) {
			t.Errorf("cards: %q is missing", want)
		}
	}
	if strings.Contains(body, saPINField) {
		t.Error("a PIN field on the first screen")
	}
	if len(e.cloud.auth) == 0 || e.cloud.auth[0] != "Bearer device-credential" {
		t.Errorf("auth %q", e.cloud.auth)
	}
}

func TestEasyConnect_NotEnabledKeepsTodaysPage(t *testing.T) {
	e := newECEnv(t)
	linked := e.dp.Cfg.Marketplace
	e.dp.Cfg.Marketplace = config.MarketplaceConfig{} // no cloud: today's page
	plain := e.page(t, saPage)
	e.dp.Cfg.Marketplace = linked
	for name, answer := range map[string]struct {
		status int
		body   string
	}{"switch off": {404, ecError("not_enabled")}, "older cloud": {404, "404 page not found"}} {
		e.cloud.listStatus, e.cloud.list = answer.status, answer.body
		if got := e.page(t, saPage); got != plain {
			t.Errorf("%s: the page is not today's page", name)
		}
		if rec := e.req(t, "GET", ecList, nil); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != saPage {
			t.Errorf("%s: the list answers %d %q", name, rec.Code, rec.Header().Get("Location"))
		}
	}
	e.cloud.selStatus, e.cloud.selBody = 404, ecError("not_enabled")
	if rec := e.tap(t, cnAccountID); rec.Header().Get("Location") != saPage {
		t.Errorf("select: %q", rec.Header().Get("Location"))
	}
	e.untouched(t)
}

func TestEasyConnect_ListShowsNamesAndOutletsOnly(t *testing.T) {
	e := newECEnv(t)
	body := e.page(t, ecList)
	text := seen(body)
	for _, want := range []string{"Counter <1>", "7", "Example GmbH"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q is missing", want)
		}
	}
	if strings.Contains(text, cnAccountID) || strings.Contains(text, pfOtherAccount) {
		t.Error("a CashBox id is on the screen")
	}
	_, content, _ := strings.Cut(body, `class="fiscal-hw fiscal-easy"`)
	content, _, _ = strings.Cut(content, `id="easy-wait"`) // the frame around it has PIN panels of its own
	if content == "" || strings.Contains(content, `type="password"`) {
		t.Error("the list asks for a secret")
	}
	if n := strings.Count(body, `name="cashbox_id"`); n != 2 {
		t.Errorf("%d CashBox buttons, want 2", n)
	}
	if _, sels := e.cloud.counts(); sels != 0 {
		t.Error("a CashBox was chosen without a tap")
	}
}

// One CashBox is shown and tapped, never chosen silently.
func TestEasyConnect_OneCashBoxIsNotChosenSilently(t *testing.T) {
	e := newECEnv(t)
	e.cloud.list = `{"data":{"state":"ready","environment":"sandbox","company_name":"","cashboxes":[{"cashbox_id":"` + cnAccountID + `","description":"Only one","outlet_number":1}]}}`
	if body := e.page(t, ecList); !strings.Contains(body, "Only one") {
		t.Fatal("not shown")
	}
	if _, sels := e.cloud.counts(); sels != 0 {
		t.Fatal("chosen silently")
	}
	e.untouched(t)
}

func TestEasyConnect_ListStates(t *testing.T) {
	for state, key := range map[string]string{"no_cashbox": "state.no_cashbox", "not_tied": "state.not_tied", "waiting_stock": "state.unknown", "": "state.unknown"} {
		t.Run(state, func(t *testing.T) {
			e := newECEnv(t)
			e.cloud.list = `{"data":{"state":"` + state + `","environment":"sandbox","cashboxes":[]}}`
			if text := seen(e.page(t, ecList)); !strings.Contains(text, en(ecKeys+key)) {
				t.Fatalf("no sentence for %q", state)
			}
		})
	}
	if en(ecKeys+"state.unknown") != "Not ready yet. See Manage shop." {
		t.Error("the sentence for a state this till does not know is fixed by the contract")
	}
}

// ecCodes is the contract's error table.
var ecCodes = map[string]struct {
	status int
	text   string
}{
	"invalid_request":            {400, "Something went wrong. Try again."},
	"unauthorized":               {401, "Connect this till to your account first."},
	"device_credential_required": {403, "Connect this till to your account first."},
	"not_main_till":              {403, "Do this at the main till."},
	"cashbox_not_found":          {404, "This CashBox is not available. Choose again."},
	"no_till_key":                {409, "Try again in a minute."},
	"rate_limited":               {429, "Please wait a moment."},
	"provider_no_access":         {502, "We cannot open your fiskaltrust account. Contact us."},
	"provider_unavailable":       {503, "fiskaltrust does not answer. Try again later."},
	"not_configured":             {503, "fiskaltrust does not answer. Try again later."},
	"made_up_later":              {418, "Something went wrong. Try again."},
}

func TestEasyConnect_ErrorsInPlainWords(t *testing.T) {
	for code, want := range ecCodes {
		t.Run(code, func(t *testing.T) {
			e := newECEnv(t)
			check := func(what, body string) {
				t.Helper()
				if text := seen(body); !strings.Contains(text, want.text) || strings.Contains(text, code) || strings.Contains(text, "internal words") {
					t.Errorf("%s: want %q and no code", what, want.text)
				}
			}
			if code != "cashbox_not_found" { // select only
				e.cloud.listStatus, e.cloud.list = want.status, ecError(code)
				check("list", e.page(t, ecList))
				e.cloud.listStatus, e.cloud.list = 200, ecReady()
			}
			e.cloud.selStatus, e.cloud.selBody = want.status, ecError(code)
			check("select", e.after(t, e.tap(t, cnAccountID)))
			e.untouched(t)
		})
	}
}

func TestEasyConnect_NoInternet(t *testing.T) {
	e := newECEnv(t)
	e.dp.Cfg.Marketplace.EndpointURL = "http://127.0.0.1:1/api"
	const want = "No internet. Try again when you are online."
	if text := seen(e.page(t, ecList)); !strings.Contains(text, want) {
		t.Error("list: no sentence")
	}
	if text := seen(e.after(t, e.tap(t, cnAccountID))); !strings.Contains(text, want) {
		t.Error("select: no sentence")
	}
	e.untouched(t)
}

func TestEasyConnect_TapConnects(t *testing.T) {
	e := newECEnv(t)
	tests := 0
	e.onStatus = func(context.Context) { tests++ }
	e.page(t, ecList)
	rec := e.tap(t, cnAccountID)
	body := e.after(t, rec)
	text := seen(body)
	if !strings.Contains(text, en(ecKeys+"connected")) || !strings.Contains(text, "✓") || !strings.Contains(text, "Counter <1>") || !strings.Contains(text, "7") || strings.Contains(text, cnAccountID) {
		t.Fatalf("the last screen does not say connected with name and outlet: %s", text)
	}
	if tests != 1 {
		t.Errorf("%d connection tests, want 1", tests)
	}
	acc, ok := cnStored(t)
	if !ok || acc != (fiscal.CloudAccount{Provider: fiscal.ProviderFiskaltrust, AccountID: cnAccountID, AccessToken: ecMarker, Environment: "sandbox"}) {
		t.Fatalf("stored: %v, account %q env %q", ok, acc.AccountID, acc.Environment)
	}
	if e.get(t, fiscal.SigningProviderKey("DE")) != fiscal.ProviderFiskaltrust || e.get(t, fiscal.SigningProviderEnvKey("DE")) != "sandbox" {
		t.Error("provider or environment not set")
	}
	rows := cnAudit(t, e.dp, "credential_saved")
	if len(rows) != 1 || !strings.HasPrefix(rows[0], "own2 ") || !strings.Contains(rows[0], `"source":"picked"`) {
		t.Errorf("audit %v", rows)
	}
	if len(cnAudit(t, e.dp, "test_result")) != 1 {
		t.Error("the test is not in the audit")
	}
	if !strings.Contains(seen(e.page(t, saPage)), en(ecKeys+"connected")) {
		t.Error("the first screen does not show the connection")
	}
	// A second tap is a new request.
	e.tap(t, cnAccountID)
	if r := e.cloud.requests; len(r) != 2 || r[0] == r[1] || !accountIDRe.MatchString(r[0]) {
		t.Errorf("request ids %v", r)
	}
	e.noKeyAnywhere(t, body, rec.Body.String(), rec.Header().Get("Location"), e.page(t, saPage), e.page(t, ecList), e.page(t, connectPath))
}

// noKeyAnywhere: not in a page, the log, the audit or any setting.
func (e *ecEnv) noKeyAnywhere(t *testing.T, texts ...string) {
	t.Helper()
	texts = append(texts, e.logs.String())
	for _, q := range []string{`SELECT COALESCE(data_json,'') FROM audit_log`, `SELECT COALESCE(value,'') FROM settings`} {
		rows, err := e.dp.Db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			texts = append(texts, s)
		}
		_ = rows.Close()
	}
	for _, s := range texts {
		if strings.Contains(s, ecMarker) || strings.Contains(s, "credential_sealed") || strings.Contains(s, "v1."+directivekey.Shared().Report()["kid"]) {
			t.Fatal("the key, open or sealed, left the store")
		}
	}
}

// An answer for another request, device, shop, CashBox, provider or
// environment is never opened, and nothing changes.
func TestEasyConnect_OnlyTheAnswerToThisQuestionIsOpened(t *testing.T) {
	for name, tamper := range map[string]func(*ecSeal){
		"other request":        func(s *ecSeal) { s.request = pfOtherAccount },
		"other device":         func(s *ecSeal) { s.device = "device-2" },
		"other shop":           func(s *ecSeal) { s.store = "store-ext-2" },
		"other CashBox":        func(s *ecSeal) { s.cashbox = pfOtherAccount },
		"other purpose":        func(s *ecSeal) { s.info = "universaltill/plugin-secret/v1" },
		"live, sealed":         func(s *ecSeal) { s.env = "production" },
		"live, said":           func(s *ecSeal) { s.outerEnv = "production" },
		"all live":             func(s *ecSeal) { s.env, s.outerEnv, s.inner["environment"] = "production", "production", "production" },
		"request said":         func(s *ecSeal) { s.outerRequest = pfOtherAccount },
		"CashBox said":         func(s *ecSeal) { s.outerCashbox = pfOtherAccount },
		"CashBox inside":       func(s *ecSeal) { s.inner["account_id"] = pfOtherAccount },
		"provider inside":      func(s *ecSeal) { s.inner["provider"] = "other" },
		"live inside":          func(s *ecSeal) { s.inner["environment"] = "production" },
		"version inside":       func(s *ecSeal) { s.inner["v"] = 2 },
		"no key inside":        func(s *ecSeal) { s.inner["access_token"] = " " },
		"key too long inside":  func(s *ecSeal) { s.inner["access_token"] = strings.Repeat("x", maxTokenLen+1) },
		"line break in a key":  func(s *ecSeal) { s.inner["access_token"] = ecMarker + "\nX: y" },
		"unknown field inside": func(s *ecSeal) { s.inner = map[string]any{"v": 1} },
	} {
		t.Run(name, func(t *testing.T) {
			e := newECEnv(t)
			e.cloud.tamper = tamper
			rec := e.tap(t, cnAccountID)
			body := e.after(t, rec)
			if !strings.Contains(seen(body), "Something went wrong. Try again.") {
				t.Error("no sentence")
			}
			e.untouched(t)
			e.noKeyAnywhere(t, body, rec.Header().Get("Location"))
			if _, err := e.directive(t, ecPayload(cnAccountID)); err == nil || strings.Contains(err.Error(), ecMarker) {
				t.Errorf("directive: %v", err)
			}
			e.untouched(t)
		})
	}
}

// An open shift or sale refuses in clear words before the cloud is asked; both ways.
func TestEasyConnect_OpenShiftOrSaleRefusesFirst(t *testing.T) {
	for key, open := range map[string]func(*testing.T, *ecEnv){
		"settings.fiscal_provider.blocked.open_shift": ecOpenShift,
		"settings.fiscal_provider.blocked.open_sale": func(t *testing.T, e *ecEnv) {
			if _, err := e.dp.Db.Exec(`INSERT INTO held_sales (id, label, payload) VALUES ('h-1', 'Table 4', '{}')`); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(key, func(t *testing.T) {
			e := newECEnv(t)
			open(t, e)
			if body := e.after(t, e.tap(t, cnAccountID)); !strings.Contains(seen(body), en(key)) {
				t.Error("no clear reason on the screen")
			}
			_, err := e.directive(t, ecPayload(cnAccountID))
			ecRefused(t, err, strings.Replace(key, "settings.fiscal_provider.blocked.", "blocked_", 1), key)
			if _, sels := e.cloud.counts(); sels != 0 {
				t.Error("the cloud was asked for the key")
			}
			e.untouched(t)
		})
	}
}

// A shift that opens while the cloud answers still stops the change.
func TestEasyConnect_ShiftOpenedMeanwhile(t *testing.T) {
	e := newECEnv(t)
	e.cloud.beforeReply = func() { ecOpenShift(t, e) }
	if body := e.after(t, e.tap(t, cnAccountID)); !strings.Contains(seen(body), en("settings.fiscal_provider.blocked.open_shift")) {
		t.Error("no clear reason")
	}
	e.untouched(t)
}

func TestEasyConnect_LiveConnectionIsNeverReplaced(t *testing.T) {
	e := newECEnv(t)
	live := fiscal.CloudAccount{Provider: fiscal.ProviderFiskaltrust, AccountID: pfOtherAccount, AccessToken: "live-key", Environment: "production"}
	if err := fiscal.NewCloudAccountCredentialStore().Save(live); err != nil {
		t.Fatal(err)
	}
	if body := e.after(t, e.tap(t, cnAccountID)); !strings.Contains(seen(body), en(ecKeys+"error.test_only")) {
		t.Error("no clear reason")
	}
	_, err := e.directive(t, ecPayload(cnAccountID))
	ecRefused(t, err, "live_account_present", ecKeys+"error.test_only")
	if _, sels := e.cloud.counts(); sels != 0 {
		t.Error("the cloud was asked for the key")
	}
	if acc, _ := cnStored(t); acc != live {
		t.Error("the live connection changed")
	}
}

func TestEasyConnect_AnotherCashBoxEndsTheOldProof(t *testing.T) {
	e := newECEnv(t)
	e.tap(t, cnAccountID)
	if p := e.proof(t); p.StartReceiptAt == "" {
		t.Fatal("nothing proven for the first CashBox")
	}
	e.status = okAnswer() // the second one has not started yet
	e.tap(t, pfOtherAccount)
	if p := e.proof(t); p.StartReceiptAt != "" {
		t.Fatal("the proof of the first CashBox is still there")
	}
	if acc, _ := cnStored(t); acc.AccountID != pfOtherAccount {
		t.Fatal("not changed")
	}
}

// The key is there, but the service refused it: never "Connected".
func TestEasyConnect_FailedTestIsNotConnected(t *testing.T) {
	e := newECEnv(t)
	e.status = `{"status":"failed","step":"auth"}`
	text := seen(e.after(t, e.tap(t, cnAccountID)))
	if strings.Contains(text, en(ecKeys+"connected")) || !strings.Contains(text, en(ecKeys+"not_connected")) || !strings.Contains(text, en(connectKeyPfx+"step.auth")) {
		t.Fatalf("page: %s", text)
	}
	e.checkin(t, nil)
	// For my. "applied" means saved; the till's own report says if it works.
	if msg, err := e.directive(t, ecPayload(cnAccountID)); err != nil || msg != "saved" {
		t.Fatalf("directive: %q %v", msg, err)
	}
}

func TestEasyConnect_OnlyAnAdminAtTheMainTill(t *testing.T) {
	e := newECEnv(t)
	for _, pin := range []string{cnMgrPIN, saCashierPIN} {
		e.signIn(t, pin)
		for _, rec := range []*httptest.ResponseRecorder{e.req(t, "GET", ecList, nil), e.tap(t, cnAccountID)} {
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), en(saAdminKey)) {
				t.Errorf("%d for a person who is not an admin", rec.Code)
			}
		}
	}
	e.signIn(t, saOwner2PIN)
	e.set(t, "sync.primary_url", "http://192.0.2.1:8080")
	if text := seen(e.page(t, ecList)); !strings.Contains(text, "Do this at the main till.") {
		t.Error("additional till: no sentence on the list")
	}
	if text := seen(e.after(t, e.tap(t, cnAccountID))); !strings.Contains(text, "Do this at the main till.") {
		t.Error("additional till: no sentence after a tap")
	}
	_, err := e.directive(t, ecPayload(cnAccountID))
	ecRefused(t, err, "not_main_till", ecKeys+"error.not_main_till")
	if lists, sels := e.cloud.counts(); lists+sels != 0 {
		t.Error("an additional till asked the cloud")
	}
	e.untouched(t)
}

// Without a signed-in admin there is nobody to name: today's page, with its PIN.
func TestEasyConnect_AuthOffKeepsTodaysPage(t *testing.T) {
	e := newECEnv(t)
	t.Setenv("UT_AUTH", "off")
	e.h, e.token = e.mux, ""
	if !strings.Contains(e.page(t, saPage), saPINField) {
		t.Error("not today's page")
	}
	if rec := e.req(t, "GET", ecList, nil); rec.Header().Get("Location") != saPage {
		t.Error("the list is offered")
	}
	e.tap(t, cnAccountID)
	e.untouched(t)
}

func TestEasyConnect_BadIDNeverReachesTheCloud(t *testing.T) {
	e := newECEnv(t)
	for _, id := range []string{"", "x", "../" + cnAccountID} {
		e.after(t, e.tap(t, id))
		if _, err := e.directive(t, ecPayload(id)); err == nil {
			t.Errorf("directive took %q", id)
		}
	}
	if _, sels := e.cloud.counts(); sels != 0 {
		t.Error("the cloud was asked")
	}
	e.untouched(t)
}

func TestEasyConnect_DirectiveFromMy(t *testing.T) {
	e := newECEnv(t)
	msg, err := e.directive(t, ecPayload(cnAccountID))
	if err != nil || msg == "" || strings.Contains(msg, ecMarker) {
		t.Fatalf("%q %v", msg, err)
	}
	if acc, ok := cnStored(t); !ok || acc.AccountID != cnAccountID || acc.AccessToken != ecMarker {
		t.Fatal("not stored")
	}
	if e.get(t, fiscal.SigningProviderKey("DE")) != fiscal.ProviderFiskaltrust {
		t.Error("provider not set")
	}
	rows := cnAudit(t, e.dp, "credential_saved")
	if len(rows) != 1 || !strings.HasPrefix(rows[0], "system ") || !strings.Contains(rows[0], `"actor":"owner in my."`) || !strings.Contains(rows[0], `"source":"from_my"`) {
		t.Errorf("audit %v", rows)
	}
	if len(cnAudit(t, e.dp, "test_result")) != 1 {
		t.Error("no connection test")
	}
	e.noKeyAnywhere(t, msg)
}

// ecRefused: the message is a code of the contract's closed list and nothing
// else, because the cloud keeps only that; the key names this till's sentence.
func ecRefused(t *testing.T, err error, code, key string) {
	t.Helper()
	var re *cloudsync.ReasonError
	if !errors.As(err, &re) || re.Message != code || re.Key != key {
		t.Errorf("refusal %+v, want %s (%s)", err, code, key)
	}
}

func TestEasyConnect_DirectiveRefusals(t *testing.T) {
	e := newECEnv(t)
	invalid := func(what string, p map[string]any) {
		t.Helper()
		_, err := e.directive(t, p)
		ecRefused(t, err, "invalid_request", ecKeys+"error.invalid_request")
	}
	live := ecPayload(cnAccountID)
	live["environment"] = "production"
	invalid("live", live)
	other := ecPayload(cnAccountID)
	other["provider"] = "other"
	invalid("other provider", other)
	invalid("empty", map[string]any{})
	if _, sels := e.cloud.counts(); sels != 0 {
		t.Error("the cloud was asked")
	}
	for code, want := range map[string]string{"cashbox_not_found": "cashbox_not_found", "not_enabled": "not_enabled", "provider_no_access": "provider_no_access",
		"not_main_till": "not_main_till", "no_till_key": "no_till_key", "unauthorized": "unauthorized", "till_key_conflict": "till_key_conflict", "tie_ended": "tie_ended", "not_tied": "not_tied", "request_not_valid": "request_not_valid", "made_up_later": "invalid_request"} {
		e.cloud.selStatus, e.cloud.selBody = 403, ecError(code)
		_, err := e.directive(t, ecPayload(cnAccountID))
		if err == nil || err.Error() != want {
			t.Errorf("%s: %v", code, err)
		}
	}
	e.untouched(t)
}

// The CashBox is connected already: applied, and no key is asked for. Not even
// an open shift matters, because nothing changes.
func TestEasyConnect_DirectiveForTheConnectedCashBox(t *testing.T) {
	e := newECEnv(t)
	e.tap(t, cnAccountID)
	ecOpenShift(t, e)
	if msg, err := e.directive(t, ecPayload(cnAccountID)); err != nil || msg != "already connected" {
		t.Fatalf("%q %v", msg, err)
	}
	if _, sels := e.cloud.counts(); sels != 1 {
		t.Fatalf("%d questions for a key, want 1", sels)
	}
	if rows := cnAudit(t, e.dp, "credential_saved"); len(rows) != 1 {
		t.Fatalf("audit %v", rows)
	}
}

// The people at the till see once that the connection came from my.
func TestEasyConnect_NoticeAfterMy(t *testing.T) {
	e := newECEnv(t)
	registerIndex(e.mux, e.dp)
	const notice = `data-testid="fiscal-from-my"`
	has := func(want bool, when string) {
		t.Helper()
		body := e.page(t, "/")
		if strings.Contains(body, notice) != want || want && !strings.Contains(body, en(ecKeys+"from_my")) {
			t.Errorf("%s: notice shown = %v, want %v", when, !want, want)
		}
	}
	e.tap(t, cnAccountID)
	has(false, "a tap on this till")
	e.checkin(t, nil)
	if _, err := e.directive(t, ecPayload(pfOtherAccount)); err != nil {
		t.Fatal(err)
	}
	has(true, "picked in my.")
	const dismiss = "/api/settings/fiscal-provider/cashboxes/notice-seen"
	e.signIn(t, saCashierPIN)
	has(true, "a cashier sees it too")
	if rec := e.req(t, "POST", dismiss, nil); rec.Code != http.StatusForbidden {
		t.Errorf("a cashier dismissed it: %d", rec.Code)
	}
	e.signIn(t, saOwner2PIN)
	e.wantPost(t, dismiss, nil, http.StatusNoContent)
	has(false, "dismissed")
}

// A connection typed by hand was not tested yet: the passed test of the one
// before it does not count.
func TestEasyConnect_TypedConnectionIsNotConnectedUntilTested(t *testing.T) {
	e := newECEnv(t)
	e.tap(t, cnAccountID)
	form := saSave("sandbox", "")
	form.Set("account_id", pfOtherAccount)
	e.wantPost(t, connectAPI+"/save", form, http.StatusSeeOther)
	for _, p := range []string{saPage, ecList + "?done=1"} {
		if strings.Contains(seen(e.page(t, p)), "✓") {
			t.Errorf("%s shows an untested connection as connected", p)
		}
	}
	e.wantPost(t, connectAPI+"/test", nil, http.StatusSeeOther)
	if !strings.Contains(seen(e.page(t, saPage)), "✓") {
		t.Error("tested, and not shown as connected")
	}
}

// checkin is one check-in of the till; the directives of its answer run inside.
func (e *ecEnv) checkin(t *testing.T, directives func()) {
	t.Helper()
	started := buildCloudHooks(e.dp, nil).CheckinStarted
	if started == nil {
		t.Fatal("no check-in hook")
	}
	handled := started(t.Context())
	if directives != nil {
		directives()
	}
	handled()
}

// A change at the till refuses every wish from my. that was already waiting.
// No clock is compared: what the next check-in brings was waiting.
func TestEasyConnect_ChangeAtTheTillRefusesWaitingWishes(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *ecEnv){
		"tapped": func(t *testing.T, e *ecEnv) { e.tap(t, cnAccountID) },
		"typed": func(t *testing.T, e *ecEnv) {
			e.wantPost(t, connectAPI+"/save", saSave("sandbox", ""), http.StatusSeeOther)
		},
		"removed": func(t *testing.T, e *ecEnv) {
			e.tap(t, cnAccountID)
			e.wantPost(t, connectAPI+"/remove", url.Values{"owner_pin": {cnOwnerPIN}}, http.StatusSeeOther)
		},
		"provider None": func(t *testing.T, e *ecEnv) {
			e.wantPost(t, saAPI, saChoose(""), http.StatusSeeOther)
			e.wantPost(t, saAPI, url.Values{"provider": {fiscal.ProviderNone}, "owner_pin": {cnOwnerPIN}}, http.StatusSeeOther)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newECEnv(t)
			change(t, e)
			before, stored := cnStored(t)
			provider := e.get(t, fiscal.SigningProviderKey("DE"))
			_, asked := e.cloud.counts()
			e.checkin(t, func() {
				for range 2 {
					_, err := e.directive(t, ecPayload(pfOtherAccount))
					ecRefused(t, err, "replaced", ecKeys+"error.superseded")
				}
			})
			after, still := cnStored(t)
			if after != before || still != stored || e.get(t, fiscal.SigningProviderKey("DE")) != provider {
				t.Error("something changed")
			}
			if _, n := e.cloud.counts(); n != asked {
				t.Error("the cloud was asked for the key")
			}
			e.checkin(t, func() {
				if _, err := e.directive(t, ecPayload(pfOtherAccount)); err != nil {
					t.Errorf("a wish made afterwards: %v", err)
				}
			})
			e.checkin(t, func() { // a change from my. refuses no later wish from my.
				if _, err := e.directive(t, ecPayload(cnAccountID)); err != nil {
					t.Errorf("the next wish: %v", err)
				}
			})
		})
	}
}

// A change during a check-in: what that answer brings is refused, and the next
// answer too, because the question was asked before the change.
func TestEasyConnect_ChangeDuringACheckin(t *testing.T) {
	e := newECEnv(t)
	e.cloud.beforeReply = func() { e.wantPost(t, connectAPI+"/save", saSave("sandbox", ""), http.StatusSeeOther) }
	refused := func() {
		t.Helper()
		_, err := e.directive(t, ecPayload(pfOtherAccount))
		ecRefused(t, err, "replaced", ecKeys+"error.superseded")
	}
	e.checkin(t, refused)
	e.checkin(t, refused)
	if acc, _ := cnStored(t); acc.AccountID != cnAccountID {
		t.Error("the change made at the till is lost")
	}
	e.cloud.beforeReply = nil
	e.checkin(t, func() {
		if _, err := e.directive(t, ecPayload(pfOtherAccount)); err != nil {
			t.Errorf("a wish made afterwards: %v", err)
		}
	})
}

// The cloud can tell its own wish from a tap.
func TestEasyConnect_SelectNamesTheDirective(t *testing.T) {
	e := newECEnv(t)
	if _, err := e.directive(t, ecPayload(pfOtherAccount)); err != nil {
		t.Fatal(err)
	}
	e.tap(t, cnAccountID)
	if got := strings.Join(e.cloud.directives, " "); got != ecDirectiveID+" -" {
		t.Errorf("directive ids %q", got)
	}
}

// The tie ended between the list and the tap, or before the list.
func TestEasyConnect_NotTiedShowsTheState(t *testing.T) {
	e := newECEnv(t)
	sentence := en(ecKeys + "state.not_tied")
	e.cloud.selStatus, e.cloud.selBody = 409, ecError("not_tied")
	e.cloud.listStatus, e.cloud.list = 409, ecError("not_tied")
	for what, body := range map[string]string{"list": e.page(t, ecList), "tap": e.after(t, e.tap(t, cnAccountID))} {
		if strings.Count(seen(body), sentence) != 1 || strings.Contains(body, `<p class="error" role="alert"`) || strings.Contains(seen(body), "not_tied") {
			t.Errorf("%s: %s", what, seen(body))
		}
	}
	e.untouched(t)
}

// Live signing that is proven is changed at the till only, also while it is
// failing, and a till that cannot tell says no.
func TestEasyConnect_MyNeverReplacesProvenSigning(t *testing.T) {
	e := newECEnv(t)
	live := fiscal.CloudAccount{Provider: fiscal.ProviderFiskaltrust, AccountID: pfOtherAccount, AccessToken: "live-key", Environment: "production"}
	if err := fiscal.NewCloudAccountCredentialStore().Save(live); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	proof, _ := json.Marshal(fiscal.ProviderProof{Provider: live.Provider, AccountRef: fiscal.AccountRef(live.AccountID), Environment: live.Environment, StartReceiptAt: now, SelfTestAt: now})
	allowRealSigning(t, e.dp)
	e.set(t, fiscal.SigningProviderKey("DE"), live.Provider)
	e.set(t, fiscal.SigningProviderEnvKey("DE"), live.Environment)
	e.set(t, fiscal.SigningProviderProofKey("DE"), string(proof))
	e.set(t, fiscal.SigningDeviceConfiguredKey("DE"), "true")
	if ok, err := fiscal.ProvenForRealSigning(t.Context(), e.dp.Settings, "DE"); !ok || err != nil {
		t.Fatal("the test shop is not proven", err)
	}
	e.status = `{"status":"failed","step":"auth"}`
	for _, id := range []string{cnAccountID, pfOtherAccount} {
		_, err := e.directive(t, ecPayload(id))
		ecRefused(t, err, "change_at_till", ecKeys+"error.change_at_till")
	}
	// The stored connection is gone: the proof still says that it was live.
	if err := fiscal.NewCloudAccountCredentialStore().Save(fiscal.CloudAccount{Provider: live.Provider, AccountID: live.AccountID, AccessToken: "x", Environment: "sandbox"}); err != nil {
		t.Fatal(err)
	}
	_, err := e.directive(t, ecPayload(cnAccountID))
	ecRefused(t, err, "change_at_till", ecKeys+"error.change_at_till")
	if _, sels := e.cloud.counts(); sels != 0 {
		t.Error("the cloud was asked for the key")
	}
	if got := e.proof(t); !got.Complete() {
		t.Error("the proof is gone")
	}
}

// The repair after a key reset: the same CashBox again, a new key, the proof stays.
func TestEasyConnect_SameCashBoxAgainFetchesTheKeyAndKeepsTheProof(t *testing.T) {
	e := newECEnv(t)
	e.tap(t, cnAccountID)
	before := e.proof(t)
	if before.StartReceiptAt == "" {
		t.Fatal("nothing proven")
	}
	e.cloud.tamper = func(s *ecSeal) { s.inner["access_token"] = "new-key" }
	e.tap(t, cnAccountID)
	if acc, _ := cnStored(t); acc.AccessToken != "new-key" {
		t.Error("the new key was not stored")
	}
	if got := e.proof(t); got != before {
		t.Errorf("proof %+v, want %+v", got, before)
	}
	if _, sels := e.cloud.counts(); sels != 2 {
		t.Errorf("%d questions for a key", sels)
	}
}
