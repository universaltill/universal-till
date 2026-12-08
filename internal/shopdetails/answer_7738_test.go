package shopdetails

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestDigestStableAcrossKeyOrderAndSensitiveToValues(t *testing.T) {
	a := map[string]any{"sharing": "on", "notice_version": "v1", "values": map[string]string{"street": "A", "phone": "1"}}
	b := map[string]any{"values": map[string]string{"phone": "1", "street": "A"}, "notice_version": "v1", "sharing": "on"}
	if Digest(a) == "" || Digest(a) != Digest(b) {
		t.Fatalf("digest not stable: %q vs %q", Digest(a), Digest(b))
	}
	c := map[string]any{"sharing": "on", "notice_version": "v1", "values": map[string]string{"street": "B", "phone": "1"}}
	if Digest(a) == Digest(c) {
		t.Fatal("digest ignores values")
	}
	if Digest(nil) != "" {
		t.Fatal("nil block must digest to empty")
	}
}

func TestClassifyAnswer(t *testing.T) {
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC) // fixed-date:ok far future
	nowS := now.Format(time.RFC3339)
	since := "2029-12-01T10:00:00Z" // fixed-date:ok
	j := func(s string) json.RawMessage { return json.RawMessage(s) }
	cases := []struct {
		name, sharing string
		raw           json.RawMessage
		state, at     string
	}{
		{"absent", "on", nil, CloudUnconfirmed, nowS},
		{"null", "on", j("null"), CloudUnconfirmed, nowS},
		{"string", "on", j(`"x"`), CloudUnconfirmed, nowS},
		{"malformed", "on", j(`{`), CloudUnconfirmed, nowS},
		{"unknown held", "on", j(`{"held":"maybe","report":"stored","collecting":true}`), CloudUnconfirmed, nowS},
		{"stored", "on", j(`{"held":"shared","shared_since":"` + since + `","report":"stored","collecting":true}`), CloudStored, since},
		{"stored no since", "on", j(`{"held":"shared","report":"stored","collecting":true}`), CloudUnconfirmed, nowS},
		{"stored bad since", "on", j(`{"held":"shared","shared_since":"yesterday","report":"stored","collecting":true}`), CloudUnconfirmed, nowS},
		{"stored but held none", "on", j(`{"held":"none","report":"stored","collecting":true}`), CloudUnconfirmed, nowS},
		{"held older", "on", j(`{"held":"shared","shared_since":"` + since + `","report":"not_stored","collecting":false}`), CloudHeldOlder, since},
		{"held older no since", "on", j(`{"held":"shared","report":"not_stored","collecting":false}`), CloudUnconfirmed, nowS},
		{"not collected", "on", j(`{"held":"none","report":"not_stored","collecting":false}`), CloudNotCollected, ""},
		{"not collected withdrawn", "on", j(`{"held":"withdrawn","report":"not_stored","collecting":false}`), CloudNotCollected, ""},
		{"waiting", "on", j(`{"held":"none","report":"not_stored","collecting":true}`), CloudWaiting, ""},
		{"waiting held shared", "on", j(`{"held":"shared","shared_since":"` + since + `","report":"not_stored","collecting":true}`), CloudWaiting, ""},
		{"not stored, collecting absent", "on", j(`{"held":"shared","shared_since":"` + since + `","report":"not_stored"}`), CloudUnconfirmed, nowS},
		{"unknown report", "on", j(`{"held":"none","report":"??","collecting":true}`), CloudUnconfirmed, nowS},
		{"off withdrawn", "off", j(`{"held":"withdrawn","report":"stored","collecting":false}`), CloudWithdrawn, ""},
		{"off none", "off", j(`{"held":"none","report":"stored","collecting":true}`), CloudWithdrawn, ""},
		{"off shared", "off", j(`{"held":"shared","report":"not_stored","collecting":true}`), CloudUnconfirmed, nowS},
		{"off absent", "off", nil, CloudUnconfirmed, nowS},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st, at := ClassifyAnswer(c.raw, c.sharing, now)
			if st != c.state || at != c.at {
				t.Fatalf("got (%q,%q) want (%q,%q)", st, at, c.state, c.at)
			}
		})
	}
}

func TestCardAndCheckinComputeTheSameDigest(t *testing.T) {
	vals := map[string]string{
		SettingKey("street"): "  Main St  ", SettingKey("phone"): " +44 20 7946 0958 ", KeySharing: "on",
	}
	raw := func(k string) string { return vals[k] }
	trimmed := func(k string) string { return strings.TrimSpace(vals[k]) }
	b1, _ := Report(raw)
	b2, _ := Report(trimmed)
	if b1 == nil || Digest(b1) != Digest(b2) {
		t.Fatalf("digests differ: %q %q", Digest(b1), Digest(b2))
	}
}
