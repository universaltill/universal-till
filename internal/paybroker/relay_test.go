package paybroker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/logging"
)

// Card 8548: a relay provider's payment ops go to the cloud relay route with
// the till's device Bearer; core adds the binding, the plugin never does.

func relayProvider(t *testing.T, refundOp, refundRef string) {
	t.Helper()
	SetCustodySource(func(p string) string {
		if p == "demo" {
			return "relay"
		}
		return ""
	})
	SetRelayRefundSource(func(p string) (string, string) {
		if p == "demo" {
			return refundOp, refundRef
		}
		return "", ""
	})
	t.Cleanup(func() { SetCustodySource(nil); SetRelayRefundSource(nil) })
}

func TestRelay_PostsTheEnvelopeToTheRelayRouteWithTheAuthorizeBinding(t *testing.T) {
	relayProvider(t, "refund", "/transaction_id")
	recs := tillCloud(t, 200, `{"status":201,"body":{"payment_request_id":"pr_1","status":"NEW"}}`)
	ctx := WithBinding(context.Background(), Binding{Kind: BindAuthorize, Provider: "demo", AmountMinor: 100, Currency: "GBP", AttemptKey: "k1"})
	out, err := Call(ctx, CallerHostFn, "demo", "payment_start",
		[]byte(`{"body":{"terminal_id":"t1","requested_amount":{"amount":100,"currency":"GBP"}},"idempotency_key":"ut-abc"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(*recs) != 1 {
		t.Fatalf("%d requests, want 1", len(*recs))
	}
	r := (*recs)[0]
	if r.method != "POST" || r.path != "/api/v1/integrations/demo/relay/payment_start" || r.auth != "Bearer dev-cred-1" {
		t.Fatalf("request = %s %s auth=%q", r.method, r.path, r.auth)
	}
	var sent struct {
		Body           json.RawMessage   `json:"body"`
		IdempotencyKey string            `json:"idempotency_key"`
		Binding        map[string]any    `json:"binding"`
		Params         map[string]string `json:"params"`
	}
	if err := json.Unmarshal([]byte(r.body), &sent); err != nil {
		t.Fatal(err)
	}
	if sent.IdempotencyKey != "ut-abc" || !strings.Contains(string(sent.Body), `"terminal_id":"t1"`) {
		t.Fatalf("envelope not forwarded: %s", r.body)
	}
	if sent.Binding["amount_minor"] != float64(100) || sent.Binding["currency"] != "GBP" || sent.Binding["max_refund_minor"] != nil {
		t.Fatalf("binding = %v, want amount 100 GBP from core", sent.Binding)
	}
	// The answer reaches the plugin unfiltered: the provider's own fields.
	if !strings.Contains(string(out), `"payment_request_id":"pr_1"`) || !strings.Contains(string(out), `"status":201`) {
		t.Fatalf("answer = %s", out)
	}
}

func TestRelay_APluginNeverSetsTheBinding(t *testing.T) {
	relayProvider(t, "refund", "/transaction_id")
	recs := tillCloud(t, 200, `{"status":200,"body":{}}`)
	ctx := WithBinding(context.Background(), Binding{Kind: BindAuthorize, Provider: "demo", AmountMinor: 100, Currency: "GBP"})
	_, err := Call(ctx, CallerHostFn, "demo", "payment_start", []byte(`{"body":{},"binding":{"amount_minor":999999,"currency":"GBP"}}`))
	if !errors.Is(err, ErrBadBody) {
		t.Fatalf("err = %v, want ErrBadBody", err)
	}
	if len(*recs) != 0 {
		t.Fatal("a refused envelope reached the cloud")
	}
}

func TestRelay_UnboundCallCarriesNoBinding(t *testing.T) {
	relayProvider(t, "refund", "/transaction_id")
	recs := tillCloud(t, 200, `{"status":200,"body":{"terminals":[]}}`)
	if _, err := Call(context.Background(), CallerHostFn, "demo", "terminals_list", nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains((*recs)[0].body, "binding") {
		t.Fatalf("an unbound call sent a binding: %s", (*recs)[0].body)
	}
}

func TestRelay_RefundIsBoundToTheTendersOwnPayment(t *testing.T) {
	relayProvider(t, "refund", "/transaction_id")
	recs := tillCloud(t, 200, `{"status":201,"body":{"status":"SUCCESS"}}`)
	ctx := WithBinding(context.Background(), Binding{Kind: BindRefund, Provider: "demo", PI: "gw_1", MaxRefundMinor: 100, Currency: "GBP", RefundKey: "r1"})
	// Another payment's reference is refused before any request.
	_, err := Call(ctx, CallerHostFn, "demo", "refund", []byte(`{"body":{"transaction_id":"gw_OTHER","amount":100},"idempotency_key":"k"}`))
	if !errors.Is(err, ErrForeignPI) {
		t.Fatalf("foreign ref: err = %v, want ErrForeignPI", err)
	}
	// No reference at all is refused too.
	if _, err := Call(ctx, CallerHostFn, "demo", "refund", []byte(`{"body":{"amount":100},"idempotency_key":"k"}`)); !errors.Is(err, ErrForeignPI) {
		t.Fatalf("missing ref: err = %v, want ErrForeignPI", err)
	}
	if len(*recs) != 0 {
		t.Fatal("a refused refund reached the cloud")
	}
	if _, err := Call(ctx, CallerHostFn, "demo", "refund", []byte(`{"body":{"transaction_id":"gw_1","amount":100},"idempotency_key":"k"}`)); err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Binding map[string]any `json:"binding"`
	}
	_ = json.Unmarshal([]byte((*recs)[0].body), &sent)
	if sent.Binding["max_refund_minor"] != float64(100) || sent.Binding["amount_minor"] != nil {
		t.Fatalf("refund binding = %v", sent.Binding)
	}
}

func TestRelay_TheRefundOpNeedsARefundDispatch(t *testing.T) {
	relayProvider(t, "refund", "/transaction_id")
	recs := tillCloud(t, 200, `{"status":201,"body":{}}`)
	body := []byte(`{"body":{"transaction_id":"gw_1","amount":100},"idempotency_key":"k"}`)
	for name, ctx := range map[string]context.Context{
		"no dispatch":    context.Background(),
		"authorize":      WithBinding(context.Background(), Binding{Kind: BindAuthorize, Provider: "demo", AmountMinor: 100, Currency: "GBP"}),
		"other provider": WithBinding(context.Background(), Binding{Kind: BindRefund, Provider: "stripe", PI: "gw_1", MaxRefundMinor: 100}),
	} {
		if _, err := Call(ctx, CallerHostFn, "demo", "refund", body); !errors.Is(err, ErrNoDispatch) {
			t.Errorf("%s: err = %v, want ErrNoDispatch", name, err)
		}
	}
	if len(*recs) != 0 {
		t.Fatal("a refund outside a refund dispatch reached the cloud")
	}
}

func TestRelay_RefusesBadShapesWithNoRequest(t *testing.T) {
	relayProvider(t, "refund", "/transaction_id")
	recs := tillCloud(t, 200, `{}`)
	for name, c := range map[string]struct{ op, body string }{
		"bad op":        {"Payment/../x", `{}`},
		"not json":      {"payment_status", `nope`},
		"array":         {"payment_status", `[]`},
		"unknown field": {"payment_status", `{"url":"https://evil.example"}`},
		"body not obj":  {"payment_status", `{"body":"x"}`},
	} {
		if _, err := Call(context.Background(), CallerHostFn, "demo", c.op, []byte(c.body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(*recs) != 0 {
		t.Fatalf("%d refused calls reached the cloud", len(*recs))
	}
}

func TestRelay_ACloudRefusalIsAnErrorWithItsCode(t *testing.T) {
	relayProvider(t, "refund", "/transaction_id")
	tillCloud(t, 502, `{"error":{"code":"provider_unavailable","message":"x"}}`)
	_, err := Call(context.Background(), CallerHostFn, "demo", "payment_status", []byte(`{"params":{"id":"pr_1"}}`))
	if ErrorCode(err) != "provider_unavailable" {
		t.Fatalf("code = %q (%v)", ErrorCode(err), err)
	}
}

// A provider that is not relay keeps the Stripe op matrix: no relay route.
func TestRelay_NotForATokenProvider(t *testing.T) {
	relayProvider(t, "refund", "/transaction_id")
	recs := tillCloud(t, 200, `{}`)
	if _, err := Call(context.Background(), CallerHostFn, "stripe", "payment_start", []byte(`{}`)); !errors.Is(err, ErrNotAllowed) {
		t.Fatalf("err = %v, want ErrNotAllowed", err)
	}
	if len(*recs) != 0 {
		t.Fatal("reached the cloud")
	}
}

// Review T3 (2026-12-17): a relay call (polled about once a second during a
// payment) is not logged at INFO.
func TestRelay_IsNotLoggedAtInfoPerCall(t *testing.T) {
	relayProvider(t, "refund", "/transaction_id")
	tillCloud(t, 200, `{"status":200,"body":{"status":"NEW"}}`)
	var buf bytes.Buffer
	restore := logging.CaptureForTest(&buf)
	defer restore()
	for i := 0; i < 3; i++ {
		if _, err := Call(context.Background(), CallerHostFn, "demo", "payment_status", []byte(`{"params":{"id":"p1"}}`)); err != nil {
			t.Fatal(err)
		}
	}
	for _, l := range strings.Split(buf.String(), "\n") {
		if strings.HasPrefix(l, "[INFO]") && strings.Contains(l, "relay demo/") {
			t.Errorf("a relay call must not log at INFO: %s", l)
		}
	}
}

// ut-docs#8587: a provider whose refund names the payment in the URL path
// declares ref "/params/<name>": core reads the call's path parameter, not the
// body, and still refuses any other payment before anything is sent.
func TestRelay_RefundReferenceInThePathParameter(t *testing.T) {
	relayProvider(t, "refund", "/params/id")
	recs := tillCloud(t, 200, `{"status":201,"body":{"status":"Refunded"}}`)
	ctx := WithBinding(context.Background(), Binding{Kind: BindRefund, Provider: "demo", PI: "gw_1", MaxRefundMinor: 100, Currency: "GBP", RefundKey: "r1"})
	for name, body := range map[string]string{
		"another payment":           `{"params":{"id":"gw_OTHER"},"body":{"amount":100}}`,
		"no reference":              `{"body":{"amount":100}}`,
		"another parameter":         `{"params":{"other":"gw_1"},"body":{"amount":100}}`,
		"reference only in body":    `{"body":{"id":"gw_1","params":{"id":"gw_1"},"amount":100}}`,
		"body right, path is wrong": `{"params":{"id":"gw_OTHER"},"body":{"params":{"id":"gw_1"},"amount":100}}`,
	} {
		if _, err := Call(ctx, CallerHostFn, "demo", "refund", []byte(body)); !errors.Is(err, ErrForeignPI) {
			t.Errorf("%s: err = %v, want ErrForeignPI", name, err)
		}
	}
	if len(*recs) != 0 {
		t.Fatal("a refused refund reached the cloud")
	}
	if _, err := Call(ctx, CallerHostFn, "demo", "refund", []byte(`{"params":{"id":"gw_1"},"body":{"amount":100},"idempotency_key":"k"}`)); err != nil {
		t.Fatalf("the tender's own payment: %v", err)
	}
	if len(*recs) != 1 || !strings.Contains((*recs)[0].body, `"params":{"id":"gw_1"}`) || !strings.Contains((*recs)[0].body, `"max_refund_minor":100`) {
		t.Fatalf("refund not forwarded bound: %+v", *recs)
	}
}

// Only the exact two-part form names a path parameter: anything longer stays a
// pointer into the body, as before.
func TestRelay_RefundReferenceLongerParamsPointerIsABodyPointer(t *testing.T) {
	relayProvider(t, "refund", "/params/id/value")
	tillCloud(t, 200, `{"status":201,"body":{}}`)
	ctx := WithBinding(context.Background(), Binding{Kind: BindRefund, Provider: "demo", PI: "gw_1", MaxRefundMinor: 100, Currency: "GBP", RefundKey: "r1"})
	if _, err := Call(ctx, CallerHostFn, "demo", "refund", []byte(`{"body":{"params":{"id":{"value":"gw_1"}},"amount":100}}`)); err != nil {
		t.Fatalf("body pointer: %v", err)
	}
}
