package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/paybroker"
)

// payment_connect (ADR-0198 s3.2 amendment, ADR-0260 amendment 2b): a payment
// plugin's route to the cloud's app-till connect flow, with the manager
// approval and the local effects kept in core.

type fakeConnectBackend struct {
	mu        sync.Mutex
	avail     bool
	source    map[string]string
	saveErr   error
	audits    []string
	auditBy   []string
	lastPayld map[string]any
	loaded    bool
	forgot    bool
}

const connTestPlugin = "com.test.payplugin"

// OwnsProvider: connTestPlugin owns demo, demo2 and demo3 (and "undeclared", which
// declares no connect flow); "com.test.rival" owns nothing.
func (f *fakeConnectBackend) OwnsProvider(_ context.Context, pluginID, provider string) bool {
	return pluginID == connTestPlugin && (provider == "demo" || provider == "demo2" || provider == "demo3" || provider == "undeclared")
}
func (f *fakeConnectBackend) Declared(_ context.Context, pluginID, provider string) bool {
	return f.OwnsProvider(context.Background(), pluginID, provider) && provider != "undeclared"
}
func (f *fakeConnectBackend) Health(context.Context, string, string) paybroker.Health {
	return paybroker.Health{}
}
func (f *fakeConnectBackend) LoadToken(context.Context, string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loaded = true
	return nil
}
func (f *fakeConnectBackend) ForgetToken(string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.forgot = true
}
func (f *fakeConnectBackend) Available(context.Context) bool { return f.avail }
func (f *fakeConnectBackend) CredentialSource(_ context.Context, _, p string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.source[p]
}
func (f *fakeConnectBackend) SetCredentialSource(_ context.Context, _, p, s string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return f.saveErr
	}
	f.source[p] = s
	return nil
}
func (f *fakeConnectBackend) Audit(_ context.Context, by ConnectApproval, _ string, action string, payload map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.audits = append(f.audits, action)
	f.auditBy = append(f.auditBy, by.By)
	f.lastPayld = payload
}

type connectCloud struct {
	mu   sync.Mutex
	reqs []string
}

func (c *connectCloud) n() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.reqs) }

func connectFixture(t *testing.T, answers map[string]string) (*fakeConnectBackend, *connectCloud) {
	t.Helper()
	cc := &connectCloud{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		cc.mu.Lock()
		cc.reqs = append(cc.reqs, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery+" "+string(b))
		cc.mu.Unlock()
		for suffix, ans := range answers {
			if strings.HasSuffix(r.URL.Path, suffix) {
				_, _ = io.WriteString(w, ans)
				return
			}
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	paybroker.SetTargetResolver(func(context.Context) (paybroker.Target, bool) {
		return paybroker.Target{BaseURL: srv.URL + "/api", Bearer: "cred"}, true
	})
	t.Cleanup(func() { paybroker.SetTargetResolver(nil) })
	fb := &fakeConnectBackend{avail: true, source: map[string]string{}}
	SetConnectBackend(fb)
	t.Cleanup(func() { SetConnectBackend(nil) })
	return fb, cc
}

var okApproval = &ConnectApproval{By: "u_mgr", Role: "manager"}

const startAns = `{"flow_id":"f1","install_url":"https://marketplace.stripe.com/x?state=S","expires_in":600}`

func TestConnect_StartNeedsApproval(t *testing.T) {
	_, cc := connectFixture(t, map[string]string{"/start": startAns})
	if _, err := runPaymentConnect(context.Background(), connTestPlugin, nil, "demo", "start", nil); !errors.Is(err, errConnectDenied) {
		t.Fatalf("no approval: got %v", err)
	}
	if cc.n() != 0 {
		t.Fatalf("a refused call must send nothing, sent %d", cc.n())
	}
	out, err := runPaymentConnect(context.Background(), connTestPlugin, okApproval, "demo", "start", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var a map[string]any
	_ = json.Unmarshal(out, &a)
	if a["flow_id"] != "f1" || a["install_url"] == "" || a["expires_in"] != float64(600) {
		t.Errorf("answer %s", out)
	}
}

func TestConnect_ConfirmDisconnectNeedApprovalCancelAndStatusDoNot(t *testing.T) {
	_, cc := connectFixture(t, map[string]string{"/status": `{"state":"waiting"}`})
	for _, op := range []string{"confirm", "disconnect"} {
		if _, err := runPaymentConnect(context.Background(), connTestPlugin, nil, "demo", op, []byte(`{"flow_id":"f1"}`)); !errors.Is(err, errConnectDenied) {
			t.Errorf("%s without approval: %v", op, err)
		}
	}
	if cc.n() != 0 {
		t.Fatalf("sent %d", cc.n())
	}
	for _, op := range []string{"status", "cancel"} {
		if _, err := runPaymentConnect(context.Background(), connTestPlugin, nil, "demo", op, []byte(`{"flow_id":"f1"}`)); err != nil {
			t.Errorf("%s without approval must work: %v", op, err)
		}
	}
}

func TestConnect_RefusedOnATillThatMayNotConnect(t *testing.T) {
	fb, cc := connectFixture(t, nil)
	fb.avail = false // additional till, kiosk or reader app
	for _, op := range []string{"start", "status", "confirm", "cancel", "disconnect"} {
		if _, err := runPaymentConnect(context.Background(), connTestPlugin, okApproval, "demo", op, []byte(`{"flow_id":"f1"}`)); !errors.Is(err, errConnectDenied) {
			t.Errorf("%s: %v", op, err)
		}
	}
	if cc.n() != 0 {
		t.Errorf("sent %d", cc.n())
	}
}

func TestConnect_UnknownProviderOrOpRefused(t *testing.T) {
	_, cc := connectFixture(t, nil)
	if _, err := runPaymentConnect(context.Background(), connTestPlugin, okApproval, "other", "start", nil); !errors.Is(err, errConnectDenied) {
		t.Errorf("a provider the plugin does not own: %v", err)
	}
	if _, err := runPaymentConnect(context.Background(), connTestPlugin, okApproval, "demo", "refund", nil); !errors.Is(err, errConnectDenied) {
		t.Errorf("op: %v", err)
	}
	if cc.n() != 0 {
		t.Errorf("sent %d", cc.n())
	}
}

func TestConnect_ConfirmSetsSourceAndAuditsTheApprover(t *testing.T) {
	fb, _ := connectFixture(t, map[string]string{"/confirm": `{"account_label":"Cafe","account_suffix":"ab12","mode":"test","livemode":false}`})
	out, err := runPaymentConnect(context.Background(), connTestPlugin, okApproval, "demo", "confirm", []byte(`{"flow_id":"f1","has_own_key":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if fb.source["demo"] != "app" {
		t.Errorf("source %q", fb.source["demo"])
	}
	if len(fb.audits) != 1 || fb.audits[0] != "connection_made" || fb.auditBy[0] != "u_mgr" {
		t.Errorf("audit %v %v", fb.audits, fb.auditBy)
	}
	var a map[string]any
	_ = json.Unmarshal(out, &a)
	if a["account_label"] != "Cafe" || a["account_suffix"] != "ab12" || a["replaced_source"] != "key" {
		t.Errorf("answer %s", out)
	}
}

func TestConnect_ConfirmSaveFailureKeepsTheFlowAndSaysSo(t *testing.T) {
	fb, _ := connectFixture(t, map[string]string{"/confirm": `{"account_label":"Cafe","account_suffix":"ab12","mode":"test"}`})
	fb.saveErr = errors.New("disk")
	out, err := runPaymentConnect(context.Background(), connTestPlugin, okApproval, "demo", "confirm", []byte(`{"flow_id":"f1"}`))
	if err == nil {
		t.Fatalf("want an error, got %s", out)
	}
	if string(connectErrorAnswer(err)) != `{"error":{"code":"save_failed"}}` {
		t.Errorf("answer %s", connectErrorAnswer(err))
	}
}

func TestConnect_StatusConnectedRecoversOnceAndAuditsAsSystem(t *testing.T) {
	fb, _ := connectFixture(t, map[string]string{"/status": `{"state":"connected","account_label":"Cafe","account_suffix":"ab12","mode":"live"}`})
	for i := 0; i < 2; i++ {
		out, err := runPaymentConnect(context.Background(), connTestPlugin, nil, "demo", "status", []byte(`{"flow_id":"f1"}`))
		if err != nil {
			t.Fatal(err)
		}
		var a map[string]any
		_ = json.Unmarshal(out, &a)
		if a["state"] != "connected" || a["credential_source"] != "app" {
			t.Errorf("answer %s", out)
		}
		if _, has := a["health"]; !has {
			t.Errorf("no health in %s", out)
		}
	}
	if fb.source["demo"] != "app" || len(fb.audits) != 1 || fb.auditBy[0] != "system" {
		t.Errorf("source=%q audits=%v by=%v (recovery audits once, as system)", fb.source["demo"], fb.audits, fb.auditBy)
	}
}

func TestConnect_StatusNeverCarriesATokenOrUnknownFields(t *testing.T) {
	connectFixture(t, map[string]string{"/status": `{"state":"waiting","access_token":"tok_SECRET","install":{"state":"x"}}`})
	out, err := runPaymentConnect(context.Background(), connTestPlugin, nil, "demo", "status", []byte(`{"flow_id":"f1"}`))
	if err != nil || strings.Contains(string(out), "SECRET") {
		t.Fatalf("%s %v", out, err)
	}
}

func TestConnect_DisconnectFlipsSourceToKeyOrNone(t *testing.T) {
	for _, tc := range []struct{ body, want string }{{`{"has_own_key":true}`, "key"}, {`{}`, "none"}, {`{"has_own_key":false}`, "none"}} {
		fb, _ := connectFixture(t, nil)
		fb.source["demo"] = "app"
		out, err := runPaymentConnect(context.Background(), connTestPlugin, okApproval, "demo", "disconnect", []byte(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		if fb.source["demo"] != tc.want || !strings.Contains(string(out), `"credential_source":"`+tc.want+`"`) {
			t.Errorf("%s: source %q answer %s", tc.body, fb.source["demo"], out)
		}
		if len(fb.audits) != 1 || fb.audits[0] != "connection_ended" {
			t.Errorf("audit %v", fb.audits)
		}
	}
}

func TestConnect_DisconnectCloudFailureChangesNothing(t *testing.T) {
	fb, _ := connectFixture(t, nil)
	paybroker.SetTargetResolver(func(context.Context) (paybroker.Target, bool) { return paybroker.Target{}, false })
	fb.source["demo"] = "app"
	if _, err := runPaymentConnect(context.Background(), connTestPlugin, okApproval, "demo", "disconnect", []byte(`{}`)); err == nil {
		t.Fatal("want error")
	}
	if fb.source["demo"] != "app" || len(fb.audits) != 0 {
		t.Errorf("source %q audits %v", fb.source["demo"], fb.audits)
	}
}

func TestConnect_ErrorAnswerKeepsTheCloudCode(t *testing.T) {
	err := &paybroker.HTTPError{Status: 409, Code: "account_already_connected"}
	if string(connectErrorAnswer(err)) != `{"error":{"code":"account_already_connected"}}` {
		t.Errorf("%s", connectErrorAnswer(err))
	}
	if string(connectErrorAnswer(paybroker.ErrOffline)) != `{"error":{"code":"offline"}}` {
		t.Errorf("%s", connectErrorAnswer(paybroker.ErrOffline))
	}
}

func TestConnect_BadRequestBody(t *testing.T) {
	connectFixture(t, nil)
	if _, err := runPaymentConnect(context.Background(), connTestPlugin, okApproval, "demo", "confirm", []byte(`{`)); !errors.Is(err, errConnectBadRequest) {
		t.Errorf("got %v", err)
	}
	if _, err := runPaymentConnect(context.Background(), connTestPlugin, okApproval, "demo", "confirm", []byte(`{}`)); !errors.Is(err, errConnectBadRequest) {
		t.Errorf("confirm needs a flow_id: %v", err)
	}
}

func TestConnect_APluginMayConnectOnlyItsOwnProvider(t *testing.T) {
	_, cc := connectFixture(t, map[string]string{"/start": startAns})
	if _, err := runPaymentConnect(context.Background(), "com.test.rival", okApproval, "demo", "start", nil); !errors.Is(err, errConnectDenied) {
		t.Fatalf("another plugin's provider: %v", err)
	}
	if cc.n() != 0 {
		t.Errorf("sent %d", cc.n())
	}
}

func TestConnect_AnyOwnedProviderWorksAndAnUndeclaredOrUnsupportedOneIsNotSupported(t *testing.T) {
	fb, cc := connectFixture(t, map[string]string{"/start": startAns, "/confirm": `{"account_label":"D","account_suffix":"9","mode":"test"}`})
	// Owned but declaring no connect flow: clean not_supported, nothing sent.
	_, err := runPaymentConnect(context.Background(), connTestPlugin, okApproval, "undeclared", "start", nil)
	if !errors.Is(err, paybroker.ErrNotSupported) || string(connectErrorAnswer(err)) != `{"error":{"code":"not_supported"}}` || cc.n() != 0 {
		t.Fatalf("undeclared: %v sent=%d", err, cc.n())
	}
	for _, p := range []string{"demo", "demo2", "demo3"} {
		if _, err := runPaymentConnect(context.Background(), connTestPlugin, okApproval, p, "start", nil); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if _, err := runPaymentConnect(context.Background(), connTestPlugin, okApproval, p, "confirm", []byte(`{"flow_id":"f"}`)); err != nil {
			t.Fatal(err)
		}
		if fb.source[p] != "app" {
			t.Errorf("%s source %q", p, fb.source[p])
		}
		if !strings.Contains(strings.Join(cc.reqs, "|"), "/api/v1/integrations/"+p+"/app/till/start") {
			t.Errorf("%s: generic route not used: %v", p, cc.reqs)
		}
	}
	if !fb.loaded {
		t.Error("first token not asked for")
	}
	if _, err := runPaymentConnect(context.Background(), connTestPlugin, okApproval, "demo", "disconnect", nil); err != nil || !fb.forgot {
		t.Errorf("disconnect: %v forgot=%v", err, fb.forgot)
	}
}

// ADR-0266 E266-4: an adopted connection is audited as system WITH the
// original approver the cloud echoes ("unknown" when it echoes none), and the
// confirm sends the approver so the cloud can.
func TestConnect_AdoptionAuditsTheOriginalApprover(t *testing.T) {
	fb, _ := connectFixture(t, map[string]string{"/status": `{"state":"connected","account_suffix":"ab12","mode":"live","confirmed_by":"u_mgr"}`})
	if _, err := runPaymentConnect(context.Background(), connTestPlugin, nil, "demo", "status", []byte(`{"flow_id":"f1"}`)); err != nil {
		t.Fatal(err)
	}
	if len(fb.audits) != 1 || fb.auditBy[0] != "system" || fb.lastPayld["approved_by"] != "u_mgr" {
		t.Fatalf("audit %v by %v payload %v", fb.audits, fb.auditBy, fb.lastPayld)
	}

	fb2, _ := connectFixture(t, map[string]string{"/status": `{"state":"connected","account_suffix":"ab12","mode":"live"}`})
	if _, err := runPaymentConnect(context.Background(), connTestPlugin, nil, "demo", "status", []byte(`{"flow_id":"f1"}`)); err != nil {
		t.Fatal(err)
	}
	if fb2.lastPayld["approved_by"] != "unknown" {
		t.Fatalf("payload %v, want approved_by unknown when the cloud echoes none", fb2.lastPayld)
	}

	_, cc := connectFixture(t, map[string]string{"/confirm": `{"account_label":"Cafe","account_suffix":"ab12","mode":"test"}`})
	if _, err := runPaymentConnect(context.Background(), connTestPlugin, okApproval, "demo", "confirm", []byte(`{"flow_id":"f1"}`)); err != nil {
		t.Fatal(err)
	}
	cc.mu.Lock()
	defer cc.mu.Unlock()
	found := false
	for _, r := range cc.reqs {
		if strings.Contains(r, `"approved_by":"u_mgr"`) {
			found = true
		}
	}
	if !found {
		t.Fatalf("the confirm did not carry the approver: %v", cc.reqs)
	}
}

// Card 8433: no token pull and no warning for a relay provider.
func TestLoadFirstToken_RelayProviderPullsNothing(t *testing.T) {
	paybroker.SetCustodySource(func(p string) string {
		if p == "demo" {
			return "relay"
		}
		return ""
	})
	t.Cleanup(func() { paybroker.SetCustodySource(nil) })
	fb := &fakeConnectBackend{avail: true, source: map[string]string{}}
	loadFirstToken(context.Background(), fb, connTestPlugin, "demo")
	if fb.loaded {
		t.Fatal("a relay provider must not pull a token")
	}
	loadFirstToken(context.Background(), fb, connTestPlugin, "demo2")
	if !fb.loaded {
		t.Fatal("a token provider still pulls")
	}
}

// Card 8548: a relay provider's payment calls go only to the plugin that owns
// the provider (its own payment entry key); no backend refuses all.
func TestRelayCallOwnedOnlyByTheProvidersPlugin(t *testing.T) {
	paybroker.SetCustodySource(func(p string) string {
		if p == "demo" {
			return "relay"
		}
		return ""
	})
	t.Cleanup(func() { paybroker.SetCustodySource(nil); SetConnectBackend(nil) })
	SetConnectBackend(nil)
	if relayCallAllowed(context.Background(), connTestPlugin, "demo") {
		t.Fatal("no backend: a relay call must be refused")
	}
	SetConnectBackend(&fakeConnectBackend{avail: true, source: map[string]string{}})
	if !relayCallAllowed(context.Background(), connTestPlugin, "demo") {
		t.Fatal("the owning plugin must reach its relay")
	}
	if relayCallAllowed(context.Background(), "com.test.rival", "demo") {
		t.Fatal("another plugin must not reach the provider's relay")
	}
	if !relayCallAllowed(context.Background(), "com.test.rival", "stripe") {
		t.Fatal("a token provider keeps its own rules (binding, matrix): not refused here")
	}
}

// A view's status look must answer before the view's own deadline, whatever
// the cloud does: the plugin then draws "still waiting" instead of being cut
// off (the live till logged "ui.view.ask: context deadline exceeded" every few
// seconds while a pairing code was open).
func TestConnect_StatusAnswersBeforeTheCallersDeadline(t *testing.T) {
	fb := &fakeConnectBackend{avail: true, source: map[string]string{}}
	SetConnectBackend(fb)
	t.Cleanup(func() { SetConnectBackend(nil) })
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select { // a cloud slower than any view deadline
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	paybroker.SetTargetResolver(func(context.Context) (paybroker.Target, bool) {
		return paybroker.Target{BaseURL: srv.URL + "/api", Bearer: "cred"}, true
	})
	t.Cleanup(func() { paybroker.SetTargetResolver(nil) })

	ctx, cancel := context.WithTimeout(t.Context(), 1200*time.Millisecond) // the view ask's deadline
	defer cancel()
	began := time.Now()
	out, err := runPaymentConnect(ctx, connTestPlugin, nil, "demo", "status", []byte(`{"flow_id":"f1"}`))
	took := time.Since(began)
	if ctx.Err() != nil {
		t.Fatalf("the status look outlived the caller's deadline (took %v)", took)
	}
	if took > 1200*time.Millisecond-connectReplyMargin+150*time.Millisecond {
		t.Errorf("took %v: must stop a margin (%v) before the deadline", took, connectReplyMargin)
	}
	if err == nil {
		t.Fatalf("want an error answer, got %s", out)
	}
	if got := string(connectErrorAnswer(err)); got != `{"error":{"code":"timeout"}}` {
		t.Errorf("answer = %s, want the timeout code", got)
	}
	// A changing op is never cut short by the caller's deadline budget.
	if connectBudget(ctx, "start") != connectCallTimeout {
		t.Error("start keeps its full budget")
	}
}
