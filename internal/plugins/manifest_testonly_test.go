package plugins

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// ADR-0215 amendment 2026-11-30 item 10 (ut-docs#6988, T0): `test_only` is a
// signed top-level boolean. It must parse, survive a re-marshal (the
// signature covers the bytes) and stay absent from the canonical bytes when
// false, so every manifest signed before it keeps verifying.

func TestManifest_TestOnlyParsesAndRoundTrips(t *testing.T) {
	m := channelFixture(t)
	m["test_only"] = true
	got, err := parseChannel(t, m)
	if err != nil {
		t.Fatal(err)
	}
	if !got.TestOnly {
		t.Fatal("test_only: true must parse into Manifest.TestOnly")
	}
	a, _ := json.Marshal(got)
	if !bytes.Contains(a, []byte(`"test_only":true`)) {
		t.Fatalf("test_only must be kept when re-marshalled, got %s", a)
	}
	var back Manifest
	if err := json.Unmarshal(a, &back); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(&back)
	if !bytes.Equal(a, b) {
		t.Fatalf("bytes not stable across a round trip:\n%s\n%s", a, b)
	}
}

func TestManifest_TestOnlyAbsentLeavesCanonicalBytesUnchanged(t *testing.T) {
	plain, err := parseChannel(t, channelFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if plain.TestOnly {
		t.Fatal("test_only must default to false")
	}
	a, _ := json.Marshal(plain)
	if strings.Contains(string(a), "test_only") {
		t.Fatalf("an absent test_only must not appear in the signed bytes (old signatures would break): %s", a)
	}
	m := channelFixture(t)
	m["test_only"] = false
	explicit, err := parseChannel(t, m)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(explicit)
	if !bytes.Equal(a, b) {
		t.Fatalf("test_only:false must marshal like an absent key:\n%s\n%s", a, b)
	}
}

func TestDeliveryManifest_AcceptsOrderRejectAndAutoAcceptCapabilities(t *testing.T) {
	for name, caps := range map[string]string{
		"order_reject":           `"push"`,
		"aggregator_auto_accept": `"readable"`,
	} {
		t.Run(name, func(t *testing.T) {
			var m map[string]any
			if err := json.Unmarshal([]byte(deliveryChannelManifest), &m); err != nil {
				t.Fatal(err)
			}
			m["test_only"] = true
			setPath(t, m, "channel.capabilities."+name, json.RawMessage(caps))
			mf, err := parseChannel(t, m)
			if err != nil {
				t.Fatalf("delivery capability %q must be accepted: %v", name, err)
			}
			if got := string(mf.Channel.Capabilities[name]); got != caps {
				t.Fatalf("capability %q = %s, want %s", name, got, caps)
			}
		})
	}
}
