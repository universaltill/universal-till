package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/enroll"
)

// ADR-0248 (ut-docs#7913), entry point 1: a rejoin code typed on the wizard's
// "I already set up my shop online" (Main till) field. The stub cloud follows
// the CONTRACT: 409 rejoin_confirm_required first, then with rejoin_device_id
// a 200 naming the target in data.device_id and data.rejoined.

const rejoinTillID = "till-the-old-tablet"

const rejoinConfirmReply = `{"data":{"till":{"device_id":"` + rejoinTillID + `","name":"Tablet <b>one</b>","role":"primary","main_till":true,"last_seen":"2026-11-26T10:00:00Z"},` +
	`"store":{"name":"Cloud Cafe","country":"GB","currency":"GBP","currency_decimals":2,"catalog_master":"cloud","had_main_till":true}},` +
	`"error":{"code":"rejoin_confirm_required","message":"x"}}`

const rejoinDoneReply = `{"data":{"store_id":"` + pairPageStore + `","merchant_id":"merchant-1","device_id":"` + rejoinTillID + `","device_token":"` + pairPageToken + `",` +
	`"rejoined":{"device_id":"` + rejoinTillID + `","name":"Tablet","role":"primary","main_till":true},` +
	`"store":{"name":"Cloud Cafe","country":"GB","currency":"GBP","currency_decimals":2,"catalog_master":"cloud","had_main_till":true}},"error":null}`

func confirmRejoinForm(extra url.Values) url.Values {
	f := url.Values{"code": {pairPageCode}, "name": {"Till 1"}, "confirm_rejoin": {"1"}, "rejoin_device_id": {rejoinTillID}}
	for k, v := range extra {
		f[k] = v
	}
	return f
}

func TestCloudPairRejoinCodeShowsNamedConfirmAndHoldsNothing(t *testing.T) {
	mux, _, stub, nonce := cloudWizard(t)
	stub.set(409, rejoinConfirmReply)
	rec := doCloudPair(mux, nonce, nil)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || rec.Header().Get("HX-Redirect") != "" {
		t.Fatalf("code=%d redirect=%q, want an in-place panel", rec.Code, rec.Header().Get("HX-Redirect"))
	}
	for _, want := range []string{
		`data-testid="setup-cloud-rejoin"`,
		`name="rejoin_device_id" value="` + rejoinTillID + `"`,
		`name="confirm_rejoin" value="1"`,
		"main till", "Cloud Cafe", "Rejoin as",
		`data-replace-cancel`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("panel lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "<b>one</b>") {
		t.Fatal("the cloud's till name was rendered as HTML")
	}
	if _, sent := stub.lastBody()["rejoin_device_id"]; sent {
		t.Fatal("the unconfirmed request already sent rejoin_device_id")
	}
	if page := getSetup(mux, "?lang=en", "en").Body.String(); strings.Contains(page, "step: 8") {
		t.Fatal("an unconfirmed rejoin held a pairing")
	}
}

func TestCloudPairRejoinConfirmSendsTargetAndKeepsTheCloudsIdentity(t *testing.T) {
	mux, d, stub, nonce := cloudWizard(t)
	stub.set(200, rejoinDoneReply)
	rec := postCloudPairForm(mux, nonce, confirmRejoinForm(nil))
	if rec.Header().Get("HX-Redirect") != "/setup" {
		t.Fatalf("confirm: code=%d body=%s", rec.Code, rec.Body.String())
	}
	b := stub.lastBody()
	if b["rejoin_device_id"] != rejoinTillID || b["first_till"] != true {
		t.Fatalf("sent = %v", b)
	}
	if _, ok := b["approval_key"].(map[string]any); !ok {
		t.Fatalf("a takeover must carry the install's approval key: %v", b)
	}
	// The wizard continues on "Your shop", with the cloud's till name; the
	// operator's typed name is replaced.
	page := getSetup(mux, "?lang=en", "en").Body.String()
	for _, want := range []string{"step: 8", "Cloud Cafe", `value="Tablet"`} {
		if !strings.Contains(page, want) {
			t.Errorf("GET /setup lacks %q", want)
		}
	}
	// Finishing persists the cloud's device id and name, M receipt prefix.
	fin := finalCloudPost(mux, nonce, nil)
	if fin.Code != http.StatusSeeOther {
		t.Fatalf("final post: code=%d body=%.300s", fin.Code, fin.Body.String())
	}
	get := func(k string) string { v, _, _ := d.Settings.Get(t.Context(), k); return v }
	if got := get("marketplace.device_id"); got != rejoinTillID {
		t.Errorf("device id = %q, want the cloud's %q", got, rejoinTillID)
	}
	if got := get("till.name"); got != "Tablet" {
		t.Errorf("till.name = %q, the cloud's row name wins over what was typed", got)
	}
	if get("marketplace.store_id") != pairPageStore || !enroll.HasCredentials(d.Cfg) {
		t.Error("the credential was not committed")
	}
	// had_main_till is forced true by the cloud: no repeated receipt numbers.
	if p := get("sync.receipt_prefix"); !regexp.MustCompile(`^M[0-9a-f]{8}-$`).MatchString(p) {
		t.Errorf("sync.receipt_prefix = %q, want the M<8hex>- series", p)
	}
}

func TestCloudPairRejoinStaleConfirmFieldsAreIgnoredWithoutTheButton(t *testing.T) {
	mux, _, stub, nonce := cloudWizard(t)
	stub.set(409, rejoinConfirmReply)
	form := url.Values{"code": {pairPageCode}, "name": {"Till 1"}, "rejoin_device_id": {rejoinTillID}}
	rec := postCloudPairForm(mux, nonce, form)
	if !strings.Contains(rec.Body.String(), `data-testid="setup-cloud-rejoin"`) {
		t.Fatalf("a stale hidden field must not count as a confirmation: %s", rec.Body.String())
	}
	if _, sent := stub.lastBody()["rejoin_device_id"]; sent {
		t.Fatal("rejoin_device_id travelled without confirm_rejoin=1")
	}
}

func TestCloudPairRejoinConfirmAnsweredWithConfirmAgainNeverLoops(t *testing.T) {
	mux, _, stub, nonce := cloudWizard(t)
	stub.set(409, rejoinConfirmReply)
	rec := postCloudPairForm(mux, nonce, confirmRejoinForm(nil))
	body := rec.Body.String()
	if strings.Contains(body, `data-testid="setup-cloud-rejoin"`) || !strings.Contains(body, "did not accept the rejoin") {
		t.Fatalf("looping or silent: %s", body)
	}
}

func TestCloudPairRejoinMismatchedAnswerIsRefusedAndHoldsNothing(t *testing.T) {
	mux, _, stub, nonce := cloudWizard(t)
	stub.set(200, strings.ReplaceAll(rejoinDoneReply, `"device_id":"`+rejoinTillID+`","name":"Tablet"`, `"device_id":"till-other","name":"Tablet"`))
	rec := postCloudPairForm(mux, nonce, confirmRejoinForm(nil))
	if rec.Header().Get("HX-Redirect") != "" {
		t.Fatalf("a mismatched answer was held: %s", rec.Body.String())
	}
	if page := getSetup(mux, "?lang=en", "en").Body.String(); strings.Contains(page, "step: 8") {
		t.Fatal("a mismatched answer held a pairing")
	}
}

func TestCloudPairRejoinRefusalsShowTheirOwnText(t *testing.T) {
	for code, want := range map[string]string{
		"rejoin_target_changed":           "has changed since",
		"rejoin_till_online":              "still connected",
		"rejoin_role_conflict":            "Another main till",
		"rejoin_needs_key":                "key",
		"rejoin_needs_owner":              "can only add a till",
		"start_over_till_online":          "cannot be started over",
		"start_over_code_first_till_only": "only works in the setup wizard",
	} {
		mux, _, stub, nonce := cloudWizard(t)
		stub.set(409, `{"data":null,"error":{"code":"`+code+`","message":"x"}}`)
		body := doCloudPair(mux, nonce, nil).Body.String()
		if !strings.Contains(body, want) {
			t.Errorf("%s: %q lacks %q", code, body, want)
		}
	}
}

func TestCloudPairRejoinGuardsAndRateLimitStayInForce(t *testing.T) {
	mux, _, stub, nonce := cloudWizard(t)
	stub.set(200, rejoinDoneReply)
	for name, mut := range map[string]func(*http.Request){
		"foreign origin": func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") },
		"rebound host":   func(r *http.Request) { r.Host = "evil.example:8080" },
	} {
		rec := httptestPost(mux, "/api/setup/cloud-pair", nonce, confirmRejoinForm(nil), mut)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: code = %d, want 403", name, rec.Code)
		}
	}
	if rec := httptestPost(mux, "/api/setup/cloud-pair", "", confirmRejoinForm(nil), nil); rec.Code != http.StatusForbidden {
		t.Errorf("no nonce: code = %d", rec.Code)
	}
	if n := stub.calls.Load(); n != 0 {
		t.Fatalf("a refused takeover reached the cloud (%d calls)", n)
	}
	prev := setupCloudPairLimiter.max
	setupCloudPairLimiter.max = 1
	t.Cleanup(func() { setupCloudPairLimiter.max = prev })
	postCloudPairForm(mux, nonce, confirmRejoinForm(nil))
	if rec := postCloudPairForm(mux, nonce, confirmRejoinForm(nil)); rec.Code != http.StatusTooManyRequests {
		t.Errorf("second takeover from one source: code = %d, want 429", rec.Code)
	}
}

func httptestPost(mux *http.ServeMux, path, nonce string, form url.Values, mut func(*http.Request)) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, cloudPairReq(path, nonce, form, mut))
	return rec
}
