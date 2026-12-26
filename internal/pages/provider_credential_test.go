package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/cardreaders"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paybroker"
)

// ADR-0260 (card #8204): the Stripe App connection on the till.

type appCloud struct {
	srv      *httptest.Server
	hits     atomic.Int32
	live     atomic.Bool
	denyCode atomic.Int32
}

// appShop wires a fake cloud broker, the credential gate and the shop's
// credential source for dp, and resets the in-memory token around the test.
func appShop(t *testing.T, dp *common.Deps, source string, live bool) *appCloud {
	t.Helper()
	c := &appCloud{}
	c.live.Store(live)
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.hits.Add(1)
		if st := int(c.denyCode.Load()); st != 0 {
			w.WriteHeader(st)
			return
		}
		exp := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
		fmt.Fprintf(w, `{"token":"app_tok_SECRET","expires_at":%q,"livemode":%v,"account_label":"Shop"}`, exp, c.live.Load())
	}))
	t.Cleanup(c.srv.Close)
	paybroker.SetTargetResolver(func(context.Context) (paybroker.Target, bool) {
		return paybroker.Target{BaseURL: c.srv.URL + "/api", Bearer: "dev-1"}, true
	})
	wireCredentialGate(dp)
	wireProviderSource(dp)
	t.Cleanup(func() {
		paybroker.SetTargetResolver(nil)
		paybroker.SetCredentialGate(nil)
		paybroker.SetProviderSource(testProviderSource)
		data.SetSettingWriteHook("payments.stripe.credential_source", nil)
	})
	if err := dp.Settings.Set(context.Background(), "payments.stripe.credential_source", source); err != nil {
		t.Fatal(err)
	}
	return c
}

func listAnswer(rows ...string) func(map[string]any) (json.RawMessage, error) {
	return func(p map[string]any) (json.RawMessage, error) {
		if p["op"] != "list" {
			return json.RawMessage(`{"readers":[]}`), nil
		}
		return json.RawMessage(`{"readers":[` + strings.Join(rows, ",") + `]}`), nil
	}
}

func rdr(id, label, status string, live bool) string {
	return fmt.Sprintf(`{"reader_id":%q,"label":%q,"device_type":"bbpos_wisepos_e","status":%q,"location":"tml_1","livemode":%v,"serial_number":"SER123"}`, id, label, status, live)
}

func stripeRows(t *testing.T, dp *common.Deps) []data.CardReader {
	t.Helper()
	rows, err := data.NewCardReaderRepo(dp.Db).ListActiveByMethod(context.Background(), "stripe")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestAutoAdd_OneOnlineReader_OneRow_RunTwiceStillOne(t *testing.T) {
	mux, dp := authRig(t)
	cloud := appShop(t, dp, "app", false)
	rp := seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rp.readersAnswer = listAnswer(rdr("tmr_FRONT1", "Front", "online", false), rdr("tmr_OLD", "Old", "offline", false))
	var logs syncLogBuf
	restore := logging.CaptureForTest(&logs)
	defer restore()

	for i := 0; i < 2; i++ {
		rec := postReaderForm(t, mux, "/settings/card-readers/find", "manager", url.Values{})
		if rec.Code != http.StatusOK {
			t.Fatalf("find #%d = %d: %s", i, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "app_tok_SECRET") || strings.Contains(rec.Body.String(), "SER123") {
			t.Fatalf("the page echoed a secret or a serial number")
		}
	}
	rows := stripeRows(t, dp)
	if len(rows) != 1 {
		t.Fatalf("run twice must still be one row, got %d: %+v", len(rows), rows)
	}
	r := rows[0]
	if r.ReaderRef != "tmr_FRONT1" || r.Name != "Front" || r.Kind != data.CardReaderKindCloud ||
		r.Transport != data.CardReaderTransportInternet || r.Mode != "test" || r.Source != data.CardReaderSourceFound || r.PluginID != "com.universaltill.payment-stripe" {
		t.Errorf("row wrong: %+v", r)
	}
	// the list call carried the token and the mode, nothing else leaked
	calls := rp.readerCalls()
	if len(calls) != 2 || calls[0]["op"] != "list" || calls[0]["host_credential"] != "app_tok_SECRET" || calls[0]["host_mode"] != "test" {
		t.Errorf("list payload wrong: %+v", calls)
	}
	if cloud.hits.Load() != 1 {
		t.Errorf("the token must be pulled once and reused: %d pulls", cloud.hits.Load())
	}
	if strings.Contains(logs.String(), "app_tok_SECRET") {
		t.Errorf("the token reached the log")
	}
}

func TestFind_LiveShopNeverAutoAdds_SeveralShowPicker_OwnKeyNoToken(t *testing.T) {
	// live shop, one online reader: not added, offered
	mux, dp := authRig(t)
	appShop(t, dp, "app", true)
	rp := seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rp.readersAnswer = listAnswer(rdr("tmr_LIVE1", "Counter", "online", true))
	rec := postReaderForm(t, mux, "/settings/card-readers/find", "manager", url.Values{})
	if len(stripeRows(t, dp)) != 0 {
		t.Fatalf("a live shop never auto-adds")
	}
	if !strings.Contains(rec.Body.String(), `data-testid="card-reader-found-add"`) || !strings.Contains(rec.Body.String(), "tmr_LIVE1") {
		t.Errorf("the owner must be offered the reader to pick: %s", rec.Body.String())
	}
	if c := rp.readerCalls(); len(c) != 1 || c[0]["host_mode"] != "live" {
		t.Errorf("live token must go with host_mode live: %+v", c)
	}

	// picking it adds it with mode live (the form is re-checked against the provider)
	rec = postReaderForm(t, mux, "/settings/card-readers/found", "manager", url.Values{"reader_ref": {"tmr_LIVE1"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("add found = %d: %s", rec.Code, rec.Body.String())
	}
	if rows := stripeRows(t, dp); len(rows) != 1 || rows[0].Mode != "live" {
		t.Fatalf("picked reader: %+v", rows)
	}
	// a reader the provider did not list is refused
	rec = postReaderForm(t, mux, "/settings/card-readers/found", "manager", url.Values{"reader_ref": {"tmr_MADEUP"}})
	if rec.Code != http.StatusUnprocessableEntity || len(stripeRows(t, dp)) != 1 {
		t.Errorf("an unlisted reader must be refused: %d", rec.Code)
	}
}

func TestFind_SeveralOnlineTestReaders_ShowPickerNoAutoAdd(t *testing.T) {
	mux, dp := authRig(t)
	appShop(t, dp, "app", false)
	rp := seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rp.readersAnswer = listAnswer(rdr("tmr_A1", "A", "online", false), rdr("tmr_B1", "B", "online", false))
	rec := postReaderForm(t, mux, "/settings/card-readers/find", "manager", url.Values{})
	if len(stripeRows(t, dp)) != 0 {
		t.Fatalf("several readers must not auto-add")
	}
	if strings.Count(rec.Body.String(), `data-testid="card-reader-found-row"`) != 2 {
		t.Errorf("both readers must be in the picker")
	}
}

func TestFind_OwnKey_NoTokenAndTestReaderStillAutoAdds(t *testing.T) {
	mux, dp := authRig(t)
	cloud := appShop(t, dp, "own", false)
	rp := seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rp.readersAnswer = listAnswer(rdr("tmr_OWN1", "Bench", "online", false))
	postReaderForm(t, mux, "/settings/card-readers/find", "manager", url.Values{})
	if c := rp.readerCalls(); len(c) != 1 || c[0]["host_credential"] != nil || c[0]["host_mode"] != nil {
		t.Errorf("an own-key shop must never send a host credential: %+v", c)
	}
	if cloud.hits.Load() != 0 {
		t.Errorf("an own-key shop never calls the credential op")
	}
	if len(stripeRows(t, dp)) != 1 {
		t.Errorf("a test-mode reader of an own key is auto-added")
	}
}

// auditSources returns the data_json of every card_reader_added audit row.
func auditSources(t *testing.T, dp *common.Deps) []string {
	t.Helper()
	rows, err := dp.Db.Query(`SELECT data_json FROM audit_log WHERE entity_type = 'card_reader' AND action = 'card_reader_added' ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// ADR-0260 §5 (card #8228): the audit row says how the reader got added.
func TestFind_AutoAddAuditCarriesSourceAuto(t *testing.T) {
	mux, dp := authRig(t)
	if _, err := dp.Db.Exec(`INSERT INTO users(id, username, display_name, pin_hash, role) VALUES ('manager-1','manager1','Manager One','x','manager')`); err != nil {
		t.Fatal(err)
	}
	appShop(t, dp, "app", false)
	rp := seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rp.readersAnswer = listAnswer(rdr("tmr_AUTO1", "Front", "online", false))
	postReaderForm(t, mux, "/settings/card-readers/find", "manager", url.Values{})
	got := auditSources(t, dp)
	if len(got) != 1 || !strings.Contains(got[0], `"source":"auto"`) || !strings.Contains(got[0], `"found":true`) {
		t.Fatalf("want one card_reader_added audit with source auto and found true, got %v", got)
	}
}

func TestFind_ManualPickAuditCarriesSourceManual(t *testing.T) {
	mux, dp := authRig(t)
	if _, err := dp.Db.Exec(`INSERT INTO users(id, username, display_name, pin_hash, role) VALUES ('manager-1','manager1','Manager One','x','manager')`); err != nil {
		t.Fatal(err)
	}
	appShop(t, dp, "app", false)
	rp := seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rp.readersAnswer = listAnswer(rdr("tmr_A1", "A", "online", false), rdr("tmr_B1", "B", "online", false))
	postReaderForm(t, mux, "/settings/card-readers/find", "manager", url.Values{})
	if got := auditSources(t, dp); len(got) != 0 {
		t.Fatalf("several readers must not audit an add on Find: %v", got)
	}
	rec := postReaderForm(t, mux, "/settings/card-readers/found", "manager", url.Values{"reader_ref": {"tmr_B1"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("pick = %d: %s", rec.Code, rec.Body.String())
	}
	got := auditSources(t, dp)
	if len(got) != 1 || !strings.Contains(got[0], `"source":"manual"`) || !strings.Contains(got[0], `"found":true`) {
		t.Fatalf("want one card_reader_added audit with source manual and found true, got %v", got)
	}
}

func TestFind_ReplicaTillNeverGetsAToken(t *testing.T) {
	mux, dp := authRig(t)
	cloud := appShop(t, dp, "app", false)
	if err := dp.Settings.Set(context.Background(), "sync.primary_url", "http://main.local:8080"); err != nil {
		t.Fatal(err)
	}
	rp := seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rp.readersAnswer = listAnswer(rdr("tmr_R1", "R", "online", false))
	postReaderForm(t, mux, "/settings/card-readers/find", "manager", url.Values{})
	if cloud.hits.Load() != 0 {
		t.Fatalf("a replica asked the cloud for a token")
	}
	if c := rp.readerCalls(); len(c) == 1 && c[0]["host_credential"] != nil {
		t.Fatalf("a replica passed a token to the plugin")
	}
}

func TestAdd_TypedLabelIsNotAReaderID_OffersFoundReaders(t *testing.T) {
	mux, dp := authRig(t)
	appShop(t, dp, "app", false)
	rp := seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rp.readersAnswer = listAnswer(rdr("tmr_REAL1", "Real", "online", false))
	rec := postReaderForm(t, mux, "/settings/card-readers", "manager", url.Values{"name": {"Mine"}, "method_key": {"stripe"}, "reader_ref": {"TESTS710"}})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("typed label = %d, want 422", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Not a reader id") || !strings.Contains(body, "tmr_REAL1") || !strings.Contains(body, `data-testid="card-reader-found-add"`) {
		t.Errorf("must say Not a reader id and offer the real reader: %s", body)
	}
	if len(stripeRows(t, dp)) != 0 {
		t.Errorf("the typed label must not be saved, and the offer must not auto-add")
	}
}

func TestTender_ReaderModeMismatch_RefusedWithNoPluginCall(t *testing.T) {
	mux, dp := pickerRig(t)
	appShop(t, dp, "app", true) // the shop is LIVE
	rp := seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rp.state = stateAnswer(nil)
	if _, err := data.NewCardReaderRepo(dp.Db).Create(context.Background(), data.CardReader{
		Name: "Sandbox", MethodKey: "stripe", PluginID: rp.PluginID, ReaderRef: "tmr_TEST1", Mode: data.CardReaderModeTest}); err != nil {
		t.Fatal(err)
	}
	scan(t, dp)
	rec := postTender(t, mux, tenderBody(leg("stripe", 120, "")))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if code, _ := errCode(t, rec.Body.String()); code != "reader_mode_mismatch" {
		t.Errorf("code %q", code)
	}
	if n := len(rp.authCalls()); n != 0 {
		t.Errorf("a mismatch must make no plugin (Stripe) call, got %d authorize calls", n)
	}
}

func TestTender_AppShop_AuthorizeCarriesTokenOnlyOnThatCall(t *testing.T) {
	mux, dp := pickerRig(t)
	appShop(t, dp, "app", false)
	rp := seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rp.state = stateAnswer(nil)
	addReader(t, dp, rp, "Front", "tmr_OK1")
	scan(t, dp)
	rec := postTender(t, mux, tenderBody(leg("stripe", 120, "")))
	if rec.Code != http.StatusOK {
		t.Fatalf("tender = %d: %s", rec.Code, rec.Body.String())
	}
	calls := rp.authCalls()
	if len(calls) != 1 || calls[0].Payload["host_credential"] != "app_tok_SECRET" || calls[0].Payload["host_mode"] != "test" {
		t.Fatalf("authorize must carry host_credential + host_mode: %+v", calls)
	}
	if strings.Contains(rec.Body.String(), "app_tok_SECRET") {
		t.Errorf("the token must not reach the cashier's answer")
	}
}

func TestTender_AppShop_InvalidHostCredentialDropsTokenAndShowsLabel(t *testing.T) {
	mux, dp := pickerRig(t)
	cloud := appShop(t, dp, "app", false)
	rp := seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rp.state = stateAnswer(nil)
	rp.answer = func(int) string { return "DECLINE:invalid_host_credential" }
	addReader(t, dp, rp, "Front", "tmr_OK1")
	scan(t, dp)
	rec := postTender(t, mux, tenderBody(leg("stripe", 120, "")))
	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	rp.answer = nil
	rec = postTender(t, mux, tenderBody(leg("stripe", 120, "")))
	if rec.Code != http.StatusOK {
		t.Fatalf("retry = %d: %s", rec.Code, rec.Body.String())
	}
	if cloud.hits.Load() != 2 {
		t.Errorf("a refused token must be pulled again: %d pulls", cloud.hits.Load())
	}
}

func TestTender_AppShop_CloudDown_SaleStillAnswersQuickly(t *testing.T) {
	mux, dp := pickerRig(t)
	cloud := appShop(t, dp, "app", false)
	cloud.denyCode.Store(429)
	rp := seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rp.state = stateAnswer(nil)
	addReader(t, dp, rp, "Front", "tmr_OK1")
	scan(t, dp)
	start := time.Now()
	rec := postTender(t, mux, tenderBody(leg("stripe", 120, "")))
	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if time.Since(start) > paybroker.CredentialTimeout+2*time.Second {
		t.Errorf("the sale waited too long for the token")
	}
	// Review 2026-12-14 T1: no token for an app shop = the cashier is told the
	// connection needs attention, and the plugin is never asked (so it can
	// never use an old pasted key).
	if !strings.Contains(rec.Body.String(), "connection needs attention") {
		t.Errorf("cashier message must say the connection needs attention: %s", rec.Body.String())
	}
	if c := rp.authCalls(); len(c) != 0 {
		t.Errorf("an app shop without a token must never reach the plugin: %+v", c)
	}
}

// Review 2026-12-14 T1, other side: a shop on its own pasted key keeps today's
// behaviour (the plugin is asked, no token, no marker).
func TestTender_OwnKeyShop_UnchangedNoTokenNoMarker(t *testing.T) {
	mux, dp := pickerRig(t)
	cloud := appShop(t, dp, "own", false)
	rp := seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rp.state = stateAnswer(nil)
	addReader(t, dp, rp, "Front", "tmr_OK1")
	scan(t, dp)
	rec := postTender(t, mux, tenderBody(leg("stripe", 120, "")))
	if rec.Code != http.StatusOK {
		t.Fatalf("tender = %d: %s", rec.Code, rec.Body.String())
	}
	c := rp.authCalls()
	if len(c) != 1 || c[0].Payload["host_credential"] != nil || c[0].Payload["host_credential_required"] != nil {
		t.Errorf("own-key payload must carry neither token nor marker: %+v", c)
	}
	if cloud.hits.Load() != 0 {
		t.Errorf("an own-key shop never asks the cloud for a token")
	}
}

// The marker tells the plugin never to fall back to its stored key.
func TestTender_AppShop_PayloadCarriesRequiredMarker(t *testing.T) {
	mux, dp := pickerRig(t)
	appShop(t, dp, "app", false)
	rp := seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rp.state = stateAnswer(nil)
	addReader(t, dp, rp, "Front", "tmr_OK1")
	scan(t, dp)
	postTender(t, mux, tenderBody(leg("stripe", 120, "")))
	if c := rp.authCalls(); len(c) != 1 || c[0].Payload["host_credential_required"] != true {
		t.Errorf("app payload must carry host_credential_required: %+v", c)
	}
}

// Review 2026-12-14 T2: a split tender whose second leg is declined reverses
// the first leg; that refund must carry the token too.
func TestTender_AppShop_ReversalCarriesToken(t *testing.T) {
	mux, dp := pickerRig(t)
	appShop(t, dp, "app", false)
	rp := seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rp.state = stateAnswer(nil)
	rp.answer = func(n int) string {
		if n == 2 {
			return "DECLINE"
		}
		return ""
	}
	a := addReader(t, dp, rp, "A", "tmr_A")
	b := addReader(t, dp, rp, "B", "tmr_B")
	scan(t, dp)
	postTender(t, mux, tenderBody(leg("stripe", 60, a.ID), leg("stripe", 60, b.ID)))
	refunds := rp.refundCalls()
	if len(refunds) != 1 || refunds[0]["host_credential"] != "app_tok_SECRET" || refunds[0]["host_mode"] != "test" {
		t.Fatalf("the reversal must carry the app token: %+v", refunds)
	}
}

func TestWithHostCredential_EveryStripeOpGetsTheTokenOwnKeyNone(t *testing.T) {
	_, dp := pickerRig(t)
	appShop(t, dp, "app", false)
	seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", false)
	ctx := context.Background()
	for _, suffix := range []string{"authorize", "readers", "refund"} {
		out, err := withHostCredential(ctx, dp, "stripe", suffix, map[string]any{"amount": 1})
		if err != nil || out["host_credential"] != "app_tok_SECRET" || out["host_credential_required"] != true {
			t.Errorf("%s: %+v %v", suffix, out, err)
		}
	}
	if out, err := withHostCredential(ctx, dp, "stripe", "requested", map[string]any{"amount": 1}); err != nil || out["host_credential"] != nil {
		t.Errorf("non-call event must not get a token: %+v %v", out, err)
	}
	if out, err := withHostCredential(ctx, dp, "other", "refund", map[string]any{}); err != nil || out["host_credential"] != nil {
		t.Errorf("another method never gets a token: %+v %v", out, err)
	}
	if err := dp.Settings.Set(ctx, "payments.stripe.credential_source", "own"); err != nil {
		t.Fatal(err)
	}
	if out, err := withHostCredential(ctx, dp, "stripe", "refund", map[string]any{}); err != nil || out["host_credential"] != nil || out["host_credential_required"] != nil {
		t.Errorf("own key: %+v %v", out, err)
	}
}

// Review 2026-12-14 T4 (older plugin): a Stripe 401 answered as
// invalid_secret_key for an app shop is a dead token: drop it, pull a new one.
func TestTender_AppShop_InvalidSecretKeyAlsoDropsToken(t *testing.T) {
	mux, dp := pickerRig(t)
	cloud := appShop(t, dp, "app", false)
	rp := seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rp.state = stateAnswer(nil)
	rp.answer = func(int) string { return "DECLINE:invalid_secret_key" }
	addReader(t, dp, rp, "Front", "tmr_OK1")
	scan(t, dp)
	if rec := postTender(t, mux, tenderBody(leg("stripe", 120, ""))); rec.Code != http.StatusPaymentRequired {
		t.Fatalf("status %d", rec.Code)
	}
	rp.answer = nil
	if rec := postTender(t, mux, tenderBody(leg("stripe", 120, ""))); rec.Code != http.StatusOK {
		t.Fatalf("retry = %d: %s", rec.Code, rec.Body.String())
	}
	if cloud.hits.Load() != 2 {
		t.Errorf("a dead token must be pulled again: %d pulls", cloud.hits.Load())
	}
}

// An own-key shop's invalid_secret_key must NOT touch the token (there is none).
func TestNoteHostCredentialDecline_OwnKeyKeepsToken(t *testing.T) {
	_, dp := pickerRig(t)
	cloud := appShop(t, dp, "own", false)
	ctx := context.Background()
	noteHostCredentialDecline(ctx, dp, "stripe", "invalid_secret_key")
	_ = cloud
	if err := dp.Settings.Set(ctx, "payments.stripe.credential_source", "app"); err != nil {
		t.Fatal(err)
	}
	if _, err := paybroker.HostCredential(ctx, "stripe"); err != nil {
		t.Fatal(err)
	}
	noteHostCredentialDecline(ctx, dp, "stripe", "no_secret_key") // unrelated code
	if _, err := paybroker.HostCredential(ctx, "stripe"); err != nil || cloud.hits.Load() != 1 {
		t.Errorf("an unrelated decline must keep the token: hits %d err %v", cloud.hits.Load(), err)
	}
}

// Tester 2026-12-14: the explicit GetByRef guard, not the DB unique
// constraint, makes the second add a no-op (without it Create errors).
func TestAddFoundReader_SecondCallReturnsExistingWithoutError(t *testing.T) {
	_, dp := authRig(t)
	ctx := context.Background()
	r := cardreaders.ListedReader{ID: "tmr_FRONT1", Label: "Front"}
	first, added, err := addFoundReader(ctx, dp, "stripe", "com.universaltill.payment-stripe", "test", r)
	if err != nil || !added || first == nil {
		t.Fatalf("first: %v %v", added, err)
	}
	second, added, err := addFoundReader(ctx, dp, "stripe", "com.universaltill.payment-stripe", "test", r)
	if err != nil {
		t.Fatalf("the second add must not reach Create (unique error): %v", err)
	}
	if added || second == nil || second.ID != first.ID {
		t.Errorf("second add must return the existing row unchanged: %+v added=%v", second, added)
	}
}

// Tester F3: no Stripe plugin installed says so, not "could not reach".
func TestFind_NoPlugin_SaysPluginNotInstalled(t *testing.T) {
	mux, dp := authRig(t)
	appShop(t, dp, "app", false)
	rec := postReaderForm(t, mux, "/settings/card-readers/find", "manager", url.Values{})
	body := rec.Body.String()
	if !strings.Contains(body, "not installed") || strings.Contains(body, "Could not reach the card account") {
		t.Errorf("no plugin must say it is not installed: %s", body)
	}
}

// Tester: a typed label reaches the real message even before the plugin is installed.
func TestAdd_TypedLabelWithNoPlugin_SaysNotAReaderID(t *testing.T) {
	mux, dp := authRig(t)
	appShop(t, dp, "app", false)
	// the readers-capable provider decides which refs are reader ids (a method
	// with no readers hook takes free-text refs)
	seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rec := postReaderForm(t, mux, "/settings/card-readers", "manager", url.Values{"name": {"Mine"}, "method_key": {"stripe"}, "reader_ref": {"TESTS710"}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "Not a reader id") {
		t.Errorf("%d %s", rec.Code, rec.Body.String())
	}
}

// Tester: core never logs or audits the plugin payload carrying the token.
func TestTender_AppShop_TokenNeverInLogsOrAudit(t *testing.T) {
	mux, dp := pickerRig(t)
	appShop(t, dp, "app", false)
	rp := seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rp.state = stateAnswer(nil)
	rp.answer = func(int) string { return "DECLINE:invalid_host_credential" }
	addReader(t, dp, rp, "Front", "tmr_OK1")
	scan(t, dp)
	var logs syncLogBuf
	restore := logging.CaptureForTest(&logs)
	defer restore()
	postTender(t, mux, tenderBody(leg("stripe", 120, "")))
	if strings.Contains(logs.String(), "app_tok_SECRET") {
		t.Errorf("the token reached the log")
	}
	rows, err := dp.Db.Query(`SELECT COALESCE(details,'') FROM audit_log`)
	if err != nil {
		t.Skipf("audit_log shape: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var d string
		_ = rows.Scan(&d)
		if strings.Contains(d, "app_tok_SECRET") {
			t.Errorf("the token reached the audit log: %s", d)
		}
	}
}

func TestFoundReaderName_BoundedAndFallsBackToIDEnd(t *testing.T) {
	long := foundReaderName(strings.Repeat("W", 80), "tmr_X")
	if n := len([]rune(long)); n > data.MaxCardReaderNameLen {
		t.Errorf("name %q is %d runes", long, n)
	}
	if got := foundReaderName("", "tmr_ABCDEFGHIJ"); got != "Card reader EFGHIJ" {
		t.Errorf("got %q", got)
	}
	_ = cardreaders.MaxLabelRunes
}

// The name is the reader's own label; a long one is cut at a word boundary
// with an ellipsis, never mid-word and never with a dangling bracket.
func TestFoundReaderName_IsTheOwnLabelCutAtAWordBoundary(t *testing.T) {
	if got := foundReaderName("Front counter", "tmr_X"); got != "Front counter" {
		t.Errorf("a short label is used as is, got %q", got)
	}
	got := foundReaderName("FAKE Counter reader (simulated WisePOS E)", "tmr_X")
	full := "FAKE Counter reader (simulated WisePOS E)"
	stem := strings.TrimSuffix(got, "…")
	if stem == got || !strings.HasPrefix(full, stem) || (full[len(stem)] != ' ') {
		t.Errorf("long label must end at a word boundary with an ellipsis, got %q", got)
	}
	if n := len([]rune(got)); n > data.MaxCardReaderNameLen || strings.HasSuffix(got, "(simul") {
		t.Errorf("bad cut %q (%d runes)", got, n)
	}
}

// syncLogBuf is a goroutine-safe log capture.
type syncLogBuf struct {
	mu strings.Builder
	l  atomic.Bool
}

func (b *syncLogBuf) Write(p []byte) (int, error) {
	for !b.l.CompareAndSwap(false, true) {
	}
	defer b.l.Store(false)
	return b.mu.Write(p)
}

func (b *syncLogBuf) String() string {
	for !b.l.CompareAndSwap(false, true) {
	}
	defer b.l.Store(false)
	return b.mu.String()
}

// ut-docs#8214 (R4): a write of the shop's credential source drops the held
// token, through the real wiring (wireCredentialGate), whichever way it lands.

func authorizePayload(t *testing.T, dp *common.Deps) map[string]any {
	t.Helper()
	out, err := withHostCredential(context.Background(), dp, "stripe", "authorize", map[string]any{})
	if err != nil {
		t.Fatalf("withHostCredential: %v", err)
	}
	return out
}

func TestCredentialSourceWrite_DropsHeldToken(t *testing.T) {
	ctx := context.Background()
	writes := map[string]func(dp *common.Deps) error{
		"set_setting directive": func(dp *common.Deps) error {
			return dp.Settings.Set(ctx, "payments.stripe.credential_source", "app")
		},
		// set_till_setting refuses this key until its registry entry lands
		// (ut-docs#8214 slice R1); SetFromCloud and SetMany are the other
		// repo paths a later directive or a local save takes.
		"SetFromCloud": func(dp *common.Deps) error {
			return dp.Settings.SetFromCloud(ctx, "payments.stripe.credential_source", "app", nil, nil, "")
		},
		"SetMany": func(dp *common.Deps) error {
			return dp.Settings.SetMany(ctx, map[string]string{"payments.stripe.credential_source": "app"})
		},
	}
	for name, write := range writes {
		t.Run(name, func(t *testing.T) {
			_, dp := pickerRig(t)
			cloud := appShop(t, dp, "app", false)
			seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", false)
			authorizePayload(t, dp)
			authorizePayload(t, dp)
			if cloud.hits.Load() != 1 {
				t.Fatalf("token must be held: %d pulls", cloud.hits.Load())
			}
			if err := write(dp); err != nil {
				t.Fatal(err)
			}
			authorizePayload(t, dp)
			if cloud.hits.Load() != 2 {
				t.Errorf("a credential-source write must drop the held token: %d pulls", cloud.hits.Load())
			}
		})
	}
}

func TestCredentialSourceResentApp_DropsHeldToken(t *testing.T) {
	_, dp := pickerRig(t)
	cloud := appShop(t, dp, "app", false)
	seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", false)
	authorizePayload(t, dp)
	if err := dp.Settings.Set(context.Background(), "payments.stripe.credential_source", "app"); err != nil { // identical value
		t.Fatal(err)
	}
	authorizePayload(t, dp)
	if cloud.hits.Load() != 2 {
		t.Errorf("an identical app re-send (another account) must drop the token: %d pulls", cloud.hits.Load())
	}
}

func TestUnrelatedSettingWrite_KeepsHeldToken(t *testing.T) {
	_, dp := pickerRig(t)
	cloud := appShop(t, dp, "app", false)
	seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", false)
	authorizePayload(t, dp)
	if err := dp.Settings.Set(context.Background(), "pos.allow_negative_inventory", "true"); err != nil {
		t.Fatal(err)
	}
	authorizePayload(t, dp)
	if cloud.hits.Load() != 1 {
		t.Errorf("an unrelated write must keep the token: %d pulls", cloud.hits.Load())
	}
}

func TestCredentialSourceWrite_AppToOwn_NoHostCredential(t *testing.T) {
	_, dp := pickerRig(t)
	appShop(t, dp, "app", false)
	seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", false)
	if authorizePayload(t, dp)["host_credential"] == nil {
		t.Fatal("an app shop must carry a token")
	}
	if err := dp.Settings.Set(context.Background(), "payments.stripe.credential_source", "own"); err != nil {
		t.Fatal(err)
	}
	p := authorizePayload(t, dp)
	if p["host_credential"] != nil || p["host_credential_required"] != nil {
		t.Errorf("after app to own the payload must carry no token or marker: %+v", p)
	}
}

// A provider core has never heard of ("demo") connects and gets its token
// injected with no core change: everything comes from its own payment entry
// config and its own settings.
func TestSecondProvider_DemoGetsItsOwnTokenFromItsOwnSetting(t *testing.T) {
	_, dp := authRig(t)
	cloud := appShop(t, dp, "own", true)
	seedReaderPlugin(t, dp, "com.test.demo", "demo", false)
	seedReaderPlugin(t, dp, "com.test.other", "other", false)
	ctx := context.Background()
	// nothing says "app" yet: no token, no marker
	out, err := withHostCredential(ctx, dp, "demo", "authorize", map[string]any{"amount": 1})
	if err != nil || out["host_credential"] != nil {
		t.Fatalf("own key: %v %v", out, err)
	}
	if err := data.NewPluginRepo(dp.Db).UpsertPluginSettingScoped(ctx, "com.test.demo", "credential_source", `"app"`, "global", false); err != nil {
		t.Fatal(err)
	}
	out, err = withHostCredential(ctx, dp, "demo", "authorize", map[string]any{"amount": 1})
	if err != nil || out["host_credential"] != "app_tok_SECRET" || out["host_mode"] != "live" || out["host_credential_required"] != true {
		t.Fatalf("demo app shop must carry its token: %v %v", out, err)
	}
	// another provider is unaffected, and demo's token is its own slot
	if out, err := withHostCredential(ctx, dp, "other", "authorize", map[string]any{"amount": 1}); err != nil || out["host_credential"] != nil {
		t.Fatalf("a second provider must not borrow the first's source: %v %v", out, err)
	}
	if !paybroker.CredentialHealth("demo").Held || paybroker.CredentialHealth("other").Held {
		t.Fatal("one slot per provider")
	}
	if cloud.hits.Load() != 1 {
		t.Fatalf("pulls = %d", cloud.hits.Load())
	}
	// a plugin without a connect declaration never gets a token, whatever it says
	if err := data.NewPluginRepo(dp.Db).UpsertPluginSettingScoped(ctx, "com.test.other", "credential_source", `"app"`, "global", false); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`UPDATE plugin_entries SET config_json='' WHERE plugin_id='com.test.other'`); err != nil {
		t.Fatal(err)
	}
	if out, _ := withHostCredential(ctx, dp, "other", "authorize", map[string]any{}); out["host_credential"] != nil {
		t.Fatal("no connect declaration, no token")
	}
}

// A reader whose provider says nothing about on or off line (Teya's terminal
// list has no such field) gets no status tag: "Offline" only when the provider
// says offline (ut-docs#8548, rehearsal 2026-12-24).
func TestFind_NoStatusFromTheProviderShowsNoStatus(t *testing.T) {
	mux, dp := authRig(t)
	appShop(t, dp, "app", true)
	rp := seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rp.readersAnswer = listAnswer(rdr("tmr_SILENT", "Silent", "", true), rdr("tmr_DOWN", "Down", "offline", true), rdr("tmr_UP", "Up", "online", true))
	body := postReaderForm(t, mux, "/settings/card-readers/find", "manager", url.Values{}).Body.String()
	row := func(id string) string {
		i := strings.Index(body, `data-reader-ref="`+id+`"`)
		if i < 0 {
			t.Fatalf("no row for %s: %s", id, body)
		}
		j := strings.Index(body[i:], `data-testid="card-reader-found-add"`)
		if j < 0 {
			j = len(body) - i
		}
		return body[i : i+j]
	}
	if s := row("tmr_SILENT"); strings.Contains(s, ">Offline<") || strings.Contains(s, ">Online<") {
		t.Errorf("no status from the provider must show none: %s", s)
	}
	if !strings.Contains(row("tmr_DOWN"), ">Offline<") || !strings.Contains(row("tmr_UP"), ">Online<") {
		t.Errorf("a status the provider gives must be shown")
	}
}
