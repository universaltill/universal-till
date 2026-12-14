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
	paybroker.ResetHostCredential()
	t.Cleanup(func() {
		paybroker.SetTargetResolver(nil)
		paybroker.SetCredentialGate(nil)
		paybroker.ResetHostCredential()
	})
	if err := dp.Settings.Set(context.Background(), stripeCredentialSourceSetting, source); err != nil {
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
	if r.ReaderRef != "tmr_FRONT1" || r.Name != "Card reader (Front)" || r.Kind != data.CardReaderKindCloud ||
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
	rp.answer = func(int) string { return "DECLINE:no_secret_key" }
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
	if c := rp.authCalls(); len(c) != 1 || c[0].Payload["host_credential"] != nil {
		t.Errorf("without a token the plugin gets none: %+v", c)
	}
}

func TestFoundReaderName_BoundedAndFallsBackToIDEnd(t *testing.T) {
	long := foundReaderName(strings.Repeat("W", 80), "tmr_X")
	if n := len([]rune(long)); n > data.MaxCardReaderNameLen {
		t.Errorf("name %q is %d runes", long, n)
	}
	if got := foundReaderName("", "tmr_ABCDEFGHIJ"); got != "Card reader (EFGHIJ)" {
		t.Errorf("got %q", got)
	}
	_ = cardreaders.MaxLabelRunes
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
