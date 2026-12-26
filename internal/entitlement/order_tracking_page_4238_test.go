package entitlement

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// ut-docs#4238 (ADR-0070 amendment 2026-12-24): a tracking QR is shown only
// while the cloud says it serves the customer page. Always written, so an
// older or rolled-back cloud switches the QR off.
func TestBlockValuesOrderTrackingPage(t *testing.T) {
	for raw, want := range map[string]string{
		`"order_tracking_page":true,`:   "true",
		`"order_tracking_page":false,`:  "false",
		`"order_tracking_page":"true",`: "false",
		`"order_tracking_page":null,`:   "false",
		``:                              "false",
	} {
		var b Block
		if err := json.Unmarshal([]byte(`{`+raw+`"plan":"shop","subscription_status":"active"}`), &b); err != nil {
			t.Fatalf("%s: a bad value must never reject the block: %v", raw, err)
		}
		m, err := b.Values(time.Now())
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		if m[KeyOrderTrackingPage] != want {
			t.Errorf("%q: %s = %q, want %q", raw, KeyOrderTrackingPage, m[KeyOrderTrackingPage], want)
		}
	}
}

// The main till vouches for its replicas: only a main till that knows the
// page (and so carries a replica's token onward) relays the field at all.
func TestCachedRelaysOrderTrackingPage(t *testing.T) {
	base := mapReader{KeyPlan: "shop", KeySubscriptionStatus: "active", KeyLastConfirmedAt: time.Now().UTC().Format(time.RFC3339)}
	c, ok := ReadCached(context.Background(), base)
	if !ok || c.OrderTrackingPage {
		t.Fatalf("no row must relay as false: %+v", c)
	}
	base[KeyOrderTrackingPage] = "true"
	if c, _ = ReadCached(context.Background(), base); !c.OrderTrackingPage {
		t.Fatalf("the main till's true was not relayed: %+v", c)
	}
	var old Cached
	if err := json.Unmarshal([]byte(`{"plan":"shop"}`), &old); err != nil || old.OrderTrackingPage {
		t.Fatalf("an older main till's relay must read as false: %+v %v", old, err)
	}
}
