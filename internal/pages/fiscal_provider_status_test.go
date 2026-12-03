package pages

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/netreach"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

const statusHost = "signer.example.test"

// statusSigner seeds an active fiscal.sign.ask owner that also holds the
// status hook and the net grant for statusHost, answering with answer.
// requests counts what the plugin was asked; the last request body is kept.
type statusSigner struct {
	id       string
	requests atomic.Int32
	lastReq  atomic.Value
}

func seedStatusSigner(t *testing.T, dp *common.Deps, id string, grantHost bool, answer func() string) *statusSigner {
	t.Helper()
	seedFiscalSignPluginRows(t, dp, id, true)
	if _, err := dp.Db.Exec(`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES (?, ?, ?, 'status', 1)`, "hook-status-"+id, id, fiscalProviderStatusAskEvent); err != nil {
		t.Fatal(err)
	}
	if grantHost {
		if _, err := dp.Db.Exec(`INSERT INTO plugin_permissions (id, plugin_id, permission, granted) VALUES (?, ?, ?, 1)`, "perm-net-"+id, id, "net:"+statusHost); err != nil {
			t.Fatal(err)
		}
	}
	s := &statusSigner{id: id}
	h := func(_ context.Context, ev plugins.Event) (json.RawMessage, error) {
		s.requests.Add(1)
		s.lastReq.Store(string(ev.Payload))
		return json.RawMessage(answer()), nil
	}
	if _, err := plugins.SharedBus(dp.Db).SubscribeWithHandler(context.Background(), id, []string{fiscalProviderStatusAskEvent}, h); err != nil {
		t.Fatal(err)
	}
	return s
}

func statusDeps(t *testing.T) *common.Deps {
	t.Helper()
	_, dp := newFiscalSignDeps(t)
	dp.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	return dp
}

func TestFiscalProviderStatus_NoSubscriberMeansNoAction(t *testing.T) {
	dp := statusDeps(t)
	if fiscalStatusAvailable(context.Background(), dp) {
		t.Fatal("no signer: the status ask must not be available")
	}
	if fiscalStatusCanTest(context.Background(), dp) {
		t.Fatal("no signer: Test must not be offered")
	}
}

func TestFiscalProviderStatus_TestNeedsAGrantedHost(t *testing.T) {
	dp := statusDeps(t)
	seedStatusSigner(t, dp, "com.test.signer", false, func() string { return `{"status":"ok"}` })
	ctx := context.Background()
	if !fiscalStatusAvailable(ctx, dp) {
		t.Fatal("a signer holding the status hook makes the ask available")
	}
	if fiscalStatusCanTest(ctx, dp) {
		t.Fatal("a signer with no granted net host: Test must not be offered")
	}
}

func TestFiscalProviderStatus_OnlyTheActiveSignerIsAsked(t *testing.T) {
	dp := statusDeps(t)
	// A plugin holding only the status hook, not the fiscal.sign.ask hook, is not the active signer.
	if _, err := dp.Db.Exec(`INSERT INTO plugin_catalog (id, version, name, runtime, entrypoint, package_url, sha256, min_pos_version, api_version, published_at) VALUES ('com.test.other','1.0.0','o','wasm','./p.wasm','u','x','0.0.1','1.0',datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO plugins (id, name, version, install_state, entrypoint, runtime, is_active, trust_level) VALUES ('com.test.other','o','1.0.0','installed','./p.wasm','wasm',1,'trusted')`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES ('h-o','com.test.other',?, 'status',1)`, fiscalProviderStatusAskEvent); err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int32
	h := func(context.Context, plugins.Event) (json.RawMessage, error) {
		asked.Add(1)
		return json.RawMessage(`{"status":"ok"}`), nil
	}
	if _, err := plugins.SharedBus(dp.Db).SubscribeWithHandler(context.Background(), "com.test.other", []string{fiscalProviderStatusAskEvent}, h); err != nil {
		t.Fatal(err)
	}
	if fiscalStatusAvailable(context.Background(), dp) {
		t.Fatal("not the active fiscal.sign.ask owner: not available")
	}
	if res := askFiscalProviderStatus(context.Background(), dp, "test"); res.Available || asked.Load() != 0 {
		t.Fatalf("a non-signer was asked: %+v asked=%d", res, asked.Load())
	}
}

func TestFiscalProviderStatus_ParsesOnlyDocumentedFieldsAndIgnoresTheRest(t *testing.T) {
	dp := statusDeps(t)
	s := seedStatusSigner(t, dp, "com.test.signer", true, func() string {
		return `{"status":"ok","step":"","http_status":200,"host":"` + statusHost + `","environments":["sandbox","bogus"],"failed_mode":true,"access_token":"test-token-placeholder","body":"raw secret body"}`
	})
	res := askFiscalProviderStatus(context.Background(), dp, "test")
	if !res.Available || !res.OK || res.Step != "" || res.HTTPStatus != 200 || res.Host != statusHost || !res.FailedMode {
		t.Fatalf("result %+v", res)
	}
	if len(res.Environments) != 1 || res.Environments[0] != "sandbox" {
		t.Fatalf("environments %v, want only [sandbox]", res.Environments)
	}
	if got, _ := s.lastReq.Load().(string); got != `{"op":"test"}` {
		t.Fatalf("request %q, want {\"op\":\"test\"}", got)
	}
	// The struct carries no place for the rest of the answer.
	b, _ := json.Marshal(res)
	for _, banned := range []string{"test-token-placeholder", "raw secret body"} {
		if strings.Contains(string(b), banned) {
			t.Fatalf("result carries %q: %s", banned, b)
		}
	}
}

func TestFiscalProviderStatus_FailedStepsPassThroughAndUnknownIsParse(t *testing.T) {
	for _, step := range []string{"no_credential", "http_status", "auth", "parse", "not_permitted"} {
		dp := statusDeps(t)
		seedStatusSigner(t, dp, "com.test.signer", true, func() string { return `{"status":"failed","step":"` + step + `"}` })
		res := askFiscalProviderStatus(context.Background(), dp, "test")
		if res.OK || res.Step != step {
			t.Fatalf("step %s: %+v", step, res)
		}
	}
	dp := statusDeps(t)
	seedStatusSigner(t, dp, "com.test.signer", true, func() string { return `{"status":"failed","step":"<script>"}` })
	if res := askFiscalProviderStatus(context.Background(), dp, "test"); res.OK || res.Step != "parse" {
		t.Fatalf("unknown step must read as parse: %+v", res)
	}
	dp = statusDeps(t)
	seedStatusSigner(t, dp, "com.test.signer", true, func() string { return `not json` })
	if res := askFiscalProviderStatus(context.Background(), dp, "test"); res.OK || res.Step != "parse" {
		t.Fatalf("unparseable answer must read as parse: %+v", res)
	}
}

func TestFiscalProviderStatus_OpsAreWhitelisted(t *testing.T) {
	dp := statusDeps(t)
	s := seedStatusSigner(t, dp, "com.test.signer", true, func() string { return `{"status":"ok"}` })
	if res := askFiscalProviderStatus(context.Background(), dp, "erase"); res.Available || s.requests.Load() != 0 {
		t.Fatalf("an unknown op was sent: %+v", res)
	}
	if res := askFiscalProviderStatus(context.Background(), dp, "recover"); !res.OK || s.requests.Load() != 1 {
		t.Fatalf("recover: %+v", res)
	}
	if got, _ := s.lastReq.Load().(string); got != `{"op":"recover"}` {
		t.Fatalf("request %q", got)
	}
}

func TestFiscalProviderStatus_HostNotGrantedIsDroppedAndNotProbed(t *testing.T) {
	dp := statusDeps(t)
	probed := false
	prev := fiscalStatusDiagnose
	fiscalStatusDiagnose = func(context.Context, string) netreach.DiagnoseResult { probed = true; return netreach.DiagnoseDNS }
	t.Cleanup(func() { fiscalStatusDiagnose = prev })
	seedStatusSigner(t, dp, "com.test.signer", true, func() string {
		return `{"status":"failed","step":"transport","host":"evil.example.org"}`
	})
	res := askFiscalProviderStatus(context.Background(), dp, "test")
	if probed {
		t.Fatal("a host that is not one of the signer's granted hosts was probed")
	}
	if res.OK || res.Step != "transport" || res.Host != "" {
		t.Fatalf("result %+v, want failed/transport with the host dropped", res)
	}
}

func TestFiscalProviderStatus_TransportStepIsDiagnosedOnAGrantedHost(t *testing.T) {
	for _, want := range []netreach.DiagnoseResult{netreach.DiagnoseDNS, netreach.DiagnoseConnect, netreach.DiagnoseTLS, netreach.DiagnoseTimeout} {
		dp := statusDeps(t)
		var asked string
		prev := fiscalStatusDiagnose
		fiscalStatusDiagnose = func(_ context.Context, host string) netreach.DiagnoseResult { asked = host; return want }
		t.Cleanup(func() { fiscalStatusDiagnose = prev })
		seedStatusSigner(t, dp, "com.test.signer", true, func() string {
			return `{"status":"failed","step":"transport","host":"` + statusHost + `"}`
		})
		res := askFiscalProviderStatus(context.Background(), dp, "test")
		if asked != statusHost || res.OK || res.Step != string(want) || res.Host != statusHost {
			t.Fatalf("want %s: asked %q result %+v", want, asked, res)
		}
	}
}

// Real step diagnosis against local servers (no stub of Diagnose itself).
func TestFiscalProviderStatus_RealDiagnosisAgainstLocalServers(t *testing.T) {
	loop := func(context.Context, string) ([]string, error) { return []string{"127.0.0.1"}, nil }
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	closed, _ := net.Listen("tcp", "127.0.0.1:0")
	closedPort := closed.Addr().(*net.TCPAddr).Port
	closed.Close()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	nxdomain := func(context.Context, string) ([]string, error) {
		return nil, &net.DNSError{Err: "no such host", Name: statusHost, IsNotFound: true}
	}

	cases := []struct {
		name string
		opts netreach.DiagnoseOptions
		want string
	}{
		{"bad certificate", netreach.DiagnoseOptions{Port: port, Lookup: loop, RootCAs: x509.NewCertPool()}, "tls"},
		{"closed port", netreach.DiagnoseOptions{Port: closedPort, Lookup: loop}, "connect"},
		{"unresolvable", netreach.DiagnoseOptions{Lookup: nxdomain}, "dns"},
		{"answer after tls, any status", netreach.DiagnoseOptions{Port: port, Lookup: loop, RootCAs: pool, ServerNameOverride: "example.com"}, "timeout"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dp := statusDeps(t)
			prev := fiscalStatusDiagnoseOpts
			fiscalStatusDiagnoseOpts = c.opts
			t.Cleanup(func() { fiscalStatusDiagnoseOpts = prev })
			seedStatusSigner(t, dp, "com.test.signer", true, func() string {
				return `{"status":"failed","step":"transport","host":"` + statusHost + `"}`
			})
			res := askFiscalProviderStatus(context.Background(), dp, "test")
			if res.OK || res.Step != c.want {
				t.Fatalf("%s: %+v, want step %s", c.name, res, c.want)
			}
		})
	}
}

func TestFiscalProviderStatus_LastResultIsStoredWithoutDetail(t *testing.T) {
	dp := statusDeps(t)
	seedStatusSigner(t, dp, "com.test.signer", true, func() string {
		return `{"status":"failed","step":"auth","access_token":"test-token-placeholder"}`
	})
	askFiscalProviderStatus(context.Background(), dp, "test")
	last, ok := fiscalStatusLast(context.Background(), dp)
	if !ok || last.Status != "failed" || last.Step != "auth" || last.At.IsZero() {
		t.Fatalf("last %+v ok=%v", last, ok)
	}
	raw, _, _ := dp.Settings.Get(context.Background(), fiscal.SigningProviderStatusKey("DE"))
	if strings.Contains(raw, "test-token-placeholder") {
		t.Fatalf("stored setting carries the token: %s", raw)
	}
}

// An answer over 4 KiB is not parsed: a runaway signer is a parse failure (L2).
func TestFiscalProviderStatus_OversizeAnswerIsAParseFailure(t *testing.T) {
	dp := statusDeps(t)
	seedStatusSigner(t, dp, "com.test.signer", true, func() string {
		return `{"status":"ok","host":"` + strings.Repeat("a", 5000) + `"}`
	})
	res := askFiscalProviderStatus(context.Background(), dp, "test")
	if res.OK || res.Step != "parse" {
		t.Fatalf("a 5000-byte answer gave %+v, want failed step parse", res)
	}
}

func TestFiscalProviderStatus_AnswerJustUnderTheCapIsParsed(t *testing.T) {
	dp := statusDeps(t)
	seedStatusSigner(t, dp, "com.test.signer", true, func() string {
		pad := strings.Repeat(" ", 4000)
		return `{"status":"ok"}` + pad
	})
	if res := askFiscalProviderStatus(context.Background(), dp, "test"); !res.OK {
		t.Fatalf("a 4015-byte answer gave %+v, want ok", res)
	}
}
