package paybroker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/logging"
)

// ADR-0260 amendment 2b: the till's client for the cloud's Stripe App
// till-state routes (start, status, confirm, DELETE).

type tillRec struct{ method, path, query, auth, body string }

func tillCloud(t *testing.T, status int, answer string) *[]tillRec {
	t.Helper()
	var recs []tillRec
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b bytes.Buffer
		_, _ = b.ReadFrom(r.Body)
		recs = append(recs, tillRec{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), b.String()})
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, answer)
	}))
	t.Cleanup(srv.Close)
	target(t, srv.URL+"/api")
	return &recs
}

func TestTillStart_PostsToTheTillRouteWithTheDeviceBearer(t *testing.T) {
	recs := tillCloud(t, 200, `{"flow_id":"flow_1","install_url":"https://marketplace.stripe.com/oauth/v2/authorize?state=abc","expires_in":600}`)
	a, err := TillStart(context.Background(), "stripe")
	if err != nil {
		t.Fatal(err)
	}
	if a.FlowID != "flow_1" || a.InstallURL != "https://marketplace.stripe.com/oauth/v2/authorize?state=abc" || a.ExpiresIn != 600 {
		t.Errorf("answer %+v", a)
	}
	r := (*recs)[0]
	if r.method != "POST" || r.path != "/api/v1/integrations/stripe/app/till/start" || r.auth != "Bearer dev-cred-1" {
		t.Errorf("request %+v", r)
	}
}

func TestTillStart_RefusesANonHTTPSInstallURL(t *testing.T) {
	tillCloud(t, 200, `{"flow_id":"flow_1","install_url":"javascript:alert(1)","expires_in":600}`)
	if _, err := TillStart(context.Background(), "stripe"); err == nil {
		t.Fatal("an install URL that is not https must be refused")
	}
}

func TestTillStatus_ReadsStateAndAccount(t *testing.T) {
	recs := tillCloud(t, 200, `{"state":"pending_confirm","account_label":"Cafe Ltd","account_suffix":"ab12","mode":"test","expires_at":"2026-12-15T10:15:00Z","install":{"state":"not_connected"}}`)
	s, err := TillStatus(context.Background(), "stripe", "flow_1")
	if err != nil {
		t.Fatal(err)
	}
	if s.State != "pending_confirm" || s.AccountLabel != "Cafe Ltd" || s.AccountSuffix != "ab12" || s.Mode != "test" || s.ExpiresAt.IsZero() {
		t.Errorf("status %+v", s)
	}
	if s.InstallState != "not_connected" {
		t.Errorf("install state %q", s.InstallState)
	}
	if r := (*recs)[0]; r.method != "GET" || r.path != "/api/v1/integrations/stripe/app/till/status" || r.query != "flow_id=flow_1" {
		t.Errorf("request %+v", r)
	}
}

func TestTillConfirm_PostsAndReadsTheAccount(t *testing.T) {
	recs := tillCloud(t, 200, `{"account_label":"Cafe Ltd","account_suffix":"ab12","mode":"live","livemode":true}`)
	c, err := TillConfirm(context.Background(), "stripe", "flow_1", "")
	if err != nil || c.AccountLabel != "Cafe Ltd" || c.AccountSuffix != "ab12" || c.Mode != "live" || !c.Livemode {
		t.Fatalf("got %+v err=%v", c, err)
	}
	if r := (*recs)[0]; r.method != "POST" || r.path != "/api/v1/integrations/stripe/app/till/confirm" || !strings.Contains(r.body, `"flow_id":"flow_1"`) {
		t.Errorf("request %+v", r)
	}
}

func TestTillDisconnectAndCancel_UseDeleteWithAndWithoutPending(t *testing.T) {
	recs := tillCloud(t, 200, `{"ok":true}`)
	if err := TillDisconnect(context.Background(), "stripe"); err != nil {
		t.Fatal(err)
	}
	if err := TillCancel(context.Background(), "stripe", "flow_1"); err != nil {
		t.Fatal(err)
	}
	d, c := (*recs)[0], (*recs)[1]
	if d.method != "DELETE" || d.path != "/api/v1/integrations/stripe/app/till" || d.query != "mode=disconnect" {
		t.Errorf("disconnect %+v", d)
	}
	if c.method != "DELETE" || c.query != "mode=pending&flow_id=flow_1" {
		t.Errorf("cancel %+v", c)
	}
}

func TestTill_ErrorsKeepTheCloudCode(t *testing.T) {
	tillCloud(t, 403, `{"data":null,"error":{"code":"device_role_forbidden","message":"x"}}`)
	_, err := TillStatus(context.Background(), "stripe", "flow_1")
	var he *HTTPError
	if !errors.As(err, &he) || he.Status != 403 || he.Code != "device_role_forbidden" {
		t.Fatalf("got %v", err)
	}
}

func TestTill_NotEnrolledAndInsecure(t *testing.T) {
	SetTargetResolver(nil)
	if _, err := TillStatus(context.Background(), "stripe", "flow_1"); !errors.Is(err, ErrNotEnrolled) {
		t.Errorf("got %v", err)
	}
	target(t, "http://cloud.example.com/api")
	if _, err := TillStatus(context.Background(), "stripe", "flow_1"); !errors.Is(err, ErrInsecureEndpoint) {
		t.Errorf("got %v", err)
	}
}

func TestTill_NoSecretInLogs(t *testing.T) {
	tillCloud(t, 200, `{"flow_id":"flow_1","install_url":"https://marketplace.stripe.com/oauth/v2/authorize?state=SECRETSTATE","expires_in":600}`)
	var buf bytes.Buffer
	restore := logging.CaptureForTest(&buf)
	defer restore()
	if _, err := TillStart(context.Background(), "stripe"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "SECRETSTATE") || strings.Contains(buf.String(), "dev-cred-1") {
		t.Errorf("log leaks: %s", buf.String())
	}
}

func TestTillStart_RefusesAnswerWithoutFlowID(t *testing.T) {
	tillCloud(t, 200, `{"install_url":"https://marketplace.stripe.com/x","expires_in":600}`)
	if _, err := TillStart(context.Background(), "stripe"); err == nil {
		t.Fatal("a start without a flow_id cannot be followed up and must be refused")
	}
}

func TestTillStatus_ExchangingIsPassedThrough(t *testing.T) {
	tillCloud(t, 200, `{"state":"exchanging","install":{"state":"not_connected"}}`)
	s, err := TillStatus(context.Background(), "stripe", "flow_1")
	if err != nil || s.State != "exchanging" {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestTillStart_RefusesPlainHTTPInstallURL(t *testing.T) {
	tillCloud(t, 200, `{"flow_id":"flow_1","install_url":"http://marketplace.stripe.com/oauth/v2/authorize?state=abc","expires_in":600}`)
	if _, err := TillStart(context.Background(), "stripe"); err == nil {
		t.Fatal("an http:// install URL must be refused")
	}
}

func TestTillStatus_IsNotLoggedAtInfoPerPoll(t *testing.T) {
	tillCloud(t, 200, `{"state":"waiting"}`)
	var buf bytes.Buffer
	restore := logging.CaptureForTest(&buf)
	defer restore()
	for i := 0; i < 3; i++ {
		if _, err := TillStatus(context.Background(), "stripe", "flow_1"); err != nil {
			t.Fatal(err)
		}
	}
	for _, l := range strings.Split(buf.String(), "\n") {
		if strings.HasPrefix(l, "[INFO]") && strings.Contains(l, "app_till_status") {
			t.Errorf("a poll must not log at INFO: %s", l)
		}
	}
}

func TestTill_AnInvalidProviderIdIsRefusedWithNoRequest(t *testing.T) {
	recs := tillCloud(t, 200, `{"state":"waiting"}`)
	for _, p := range []string{"", "x/../y", "UPPER", "a b", "-lead", strings.Repeat("a", 40)} {
		if _, err := TillStatus(context.Background(), p, "flow_1"); !errors.Is(err, ErrNotAllowed) {
			t.Errorf("provider %q: got %v, want ErrNotAllowed", p, err)
		}
		if _, err := TillStart(context.Background(), p); !errors.Is(err, ErrNotAllowed) {
			t.Errorf("start %q: got %v", p, err)
		}
		if err := TillDisconnect(context.Background(), p); !errors.Is(err, ErrNotAllowed) {
			t.Errorf("disconnect %q: got %v", p, err)
		}
	}
	if len(*recs) != 0 {
		t.Errorf("a refused provider must send nothing, sent %d", len(*recs))
	}
}

func TestTill_AnyProviderIdUsesTheGenericRouteAndAnUnknownOneIsNotSupported(t *testing.T) {
	recs := tillCloud(t, 200, `{"state":"waiting"}`)
	if _, err := TillStatus(context.Background(), "demo-2", "f1"); err != nil {
		t.Fatal(err)
	}
	if r := (*recs)[0]; r.path != "/api/v1/integrations/demo-2/app/till/status" {
		t.Errorf("path %s", r.path)
	}
	tillCloud(t, 404, `{"error":{"code":"not_found"}}`)
	if _, err := TillStart(context.Background(), "nope"); !errors.Is(err, ErrNotSupported) {
		t.Errorf("a 404 on start = %v, want ErrNotSupported", err)
	}
	if ErrorCode(ErrNotSupported) != "not_supported" {
		t.Errorf("code %q", ErrorCode(ErrNotSupported))
	}
}

// ADR-0266 E266-4 (Fable review 2026-12-16): the confirm carries the local id
// of the manager whose PIN approved it, and a status that reports the flow
// connected carries it back, so a recovered ("adopted") connection is audited
// with the original approver, not only "system". An id of the wrong shape is
// dropped, never logged or audited.
func TestTillConfirm_SendsTheApproverAndStatusReadsItBack(t *testing.T) {
	recs := tillCloud(t, 200, `{"account_label":"Cafe Ltd","account_suffix":"ab12","mode":"test","livemode":false}`)
	if _, err := TillConfirm(context.Background(), "demo", "flow_1", "user-42"); err != nil {
		t.Fatal(err)
	}
	if r := (*recs)[0]; !strings.Contains(r.body, `"approved_by":"user-42"`) {
		t.Errorf("confirm body %q lacks the approver", r.body)
	}
	tillCloud(t, 200, `{"state":"connected","account_suffix":"ab12","mode":"test","confirmed_by":"user-42"}`)
	s, err := TillStatus(context.Background(), "demo", "flow_1")
	if err != nil || s.ConfirmedBy != "user-42" {
		t.Fatalf("status %+v err=%v", s, err)
	}
	tillCloud(t, 200, `{"state":"connected","confirmed_by":"<script>x</script>"}`)
	if s, _ := TillStatus(context.Background(), "demo", "flow_1"); s.ConfirmedBy != "" {
		t.Fatalf("a malformed approver id was kept: %q", s.ConfirmedBy)
	}
}

// Card 8432: a pairing_code flow answers a short code, no install link.
func TestTillStart_PairingCodeFlowForwardsUserCodeAndExpiry(t *testing.T) {
	tillCloud(t, 200, `{"flow_id":"flow_9","user_code":"482916","expires_in":600,"expires_at":"2030-01-01T00:00:00Z"}`)
	a, err := TillStart(context.Background(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	if a.FlowID != "flow_9" || a.UserCode != "482916" || a.InstallURL != "" || a.ExpiresIn != 600 || a.ExpiresAt.Year() != 2030 {
		t.Errorf("answer %+v", a)
	}
}

func TestTillStart_NeitherLinkNorCodeIsRefused(t *testing.T) {
	tillCloud(t, 200, `{"flow_id":"flow_9","expires_in":600}`)
	if _, err := TillStart(context.Background(), "demo"); err == nil {
		t.Fatal("an answer with no install link and no code must be refused")
	}
}

func TestTillStart_ABadLinkIsStillRefusedEvenWithACode(t *testing.T) {
	tillCloud(t, 200, `{"flow_id":"f","install_url":"http://x.example/a","user_code":"482916"}`)
	if _, err := TillStart(context.Background(), "demo"); err == nil {
		t.Fatal("a non-https link must be refused")
	}
}

// Card 8433: custody relay.
func TestRelayProvider_HealthFollowsThePairingNotATokenPull(t *testing.T) {
	SetCustodySource(func(p string) string {
		if p == "demo" {
			return "relay"
		}
		return ""
	})
	t.Cleanup(func() { SetCustodySource(nil); relayState = map[string]string{} })
	if h := CredentialHealth("demo"); h.Held || h.Failure != "" {
		t.Fatalf("nothing seen yet: %+v", h)
	}
	tillCloud(t, 200, `{"state":"connected","install":{"state":"connected"}}`)
	if _, err := TillStatus(context.Background(), "demo", "f1"); err != nil {
		t.Fatal(err)
	}
	if h := CredentialHealth("demo"); !h.Held || h.Failure != "" {
		t.Fatalf("connected pairing: %+v", h)
	}
	tillCloud(t, 200, `{"state":"connected","install":{"state":"needs_reconnect"}}`)
	_, _ = TillStatus(context.Background(), "demo", "f1")
	if h := CredentialHealth("demo"); h.Held || h.Failure != FailureRefused {
		t.Fatalf("revoked pairing must read lost: %+v", h)
	}
}
