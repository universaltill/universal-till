package plugins

import (
	"encoding/json"
	"strings"
	"testing"
)

// ADR-0288 (ut-docs#6988): the webhook fields of a direct delivery channel.
// The till never hosts such a plugin, but the signature covers its canonical
// manifest: a field this till dropped would make a good release look forged.

const webhooks0288 = `{"header": "X-Sig", "alg": "hmac-sha256", "encoding": "hex",
                            "canonical": "{sequence_header} + \" \" + body", "sequence_header": "X-Seq"}`

func with0288(t *testing.T, route, verify string) string {
	t.Helper()
	s := strings.Replace(deliveryChannelManifest, `"webhooks": {"route": "app",`, `"webhooks": {"route": "app", `+route, 1)
	s = strings.Replace(s, webhooks0288, verify, 1)
	if s == deliveryChannelManifest || !strings.Contains(s, verify) {
		t.Fatal("the fixture changed: nothing was replaced")
	}
	return s
}

func TestDeliveryWebhookFieldsOf0288SurviveInOrder(t *testing.T) {
	raw := with0288(t, `"answer": "ack_empty", "store_ref_pointer": "/meta/user_id", "order_ref_pointer": "/meta/resource_id", `,
		`{"header": "X-Sig", "alg": "hmac-sha256", "encoding": "hex", "canonical": "{timestamp_header} + separator + body",
		 "secret_source": "key_vault", "separator": ".", "timestamp_header": "X-Time", "timestamp_unit": "ms", "max_age_s": 300}`)
	m, err := ParseManifest(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var want, got any
	_ = json.Unmarshal([]byte(raw), &want)
	_ = json.Unmarshal(b, &got)
	if p := jsonSubset(want, got, "$"); p != "" {
		t.Fatalf("dropped or changed %s: %s", p, b)
	}
	// The order of ut-cloud's CanonicalChannelWebhook and ...Verify.
	last := -1
	for _, f := range []string{`"route":"app"`, `"topics":`, `"verify":`, `"canonical":`, `"secret_source":`, `"separator":"."`, `"timestamp_header":"X-Time"`,
		`"timestamp_unit":"ms"`, `"max_age_s":300`, `"answer":"ack_empty"`, `"store_ref_pointer":`, `"order_ref_pointer":`} {
		i := strings.Index(string(b), f)
		if i <= last {
			t.Fatalf("%s is missing or out of order: %s", f, b)
		}
		last = i
	}
}

// A static token is a delivery signature rule; it may use Authorization.
func TestDeliveryStaticTokenRule(t *testing.T) {
	ok := `{"header": "Authorization", "alg": "static_token", "encoding": "", "token_scheme": "Bearer"}`
	m, err := ParseManifest(strings.NewReader(with0288(t, "", ok)))
	if err != nil {
		t.Fatalf("static_token: %v", err)
	}
	if b, _ := json.Marshal(m); !strings.Contains(string(b), `"token_scheme":"Bearer"`) {
		t.Fatalf("token_scheme was dropped: %s", b)
	}
	for name, v := range map[string]string{
		"with an encoding":  `{"header": "X-Token", "alg": "static_token", "encoding": "hex"}`,
		"unknown algorithm": `{"header": "X-Token", "alg": "none", "encoding": ""}`,
		"cookie header":     `{"header": "Cookie", "alg": "static_token", "encoding": ""}`,
		"timestamp header":  `{"header": "X-Sig", "alg": "hmac-sha256", "encoding": "hex", "timestamp_header": "Cookie"}`,
	} {
		if _, err := ParseManifest(strings.NewReader(with0288(t, "", v))); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	shop := strings.Replace(with0288(t, "", ok), `"kind": "delivery"`, `"kind": "ecommerce"`, 1)
	if _, err := ParseManifest(strings.NewReader(shop)); err == nil {
		t.Error("a static token outside a delivery channel was accepted")
	}
}
