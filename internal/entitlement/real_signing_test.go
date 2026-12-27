package entitlement

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/fiscal"
)

// The sale path reads these keys without importing this package (ADR-0060).
func TestFiscalReadsTheSameKeys(t *testing.T) {
	if fiscal.KeyCloudRealSigning != KeyDEFiscalProduction || fiscal.KeyCloudTestShop != KeyTestShop {
		t.Error("internal/fiscal reads another key than the one stored here")
	}
}

// A block without the field keeps the last value: a failed read in the cloud
// never switches a trading shop off.
func TestBlockValues_DEFiscalProduction(t *testing.T) {
	for raw, want := range map[string]string{
		`,"de_fiscal_production":true`: "true", `,"de_fiscal_production":false`: "false",
		``: "", `,"de_fiscal_production":null`: "", `,"de_fiscal_production":"true"`: "",
	} {
		var b Block
		if err := json.Unmarshal([]byte(`{"plan":"local","subscription_status":"none"`+raw+`}`), &b); err != nil {
			t.Fatal(err)
		}
		m, err := b.Values(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := m[KeyDEFiscalProduction]; got != want || ok != (want != "") {
			t.Errorf("%q: got %q (written %v), want %q", raw, got, ok, want)
		}
	}
}

// An additional till gets both values from its main till, and an older main
// till (which sends neither) changes nothing there.
func TestRelay_RealSigning(t *testing.T) {
	in := mapReader{KeyPlan: "local", KeySubscriptionStatus: "none", KeyLastConfirmedAt: "2025-01-01T08:00:00Z", KeyDEFiscalProduction: "true", KeyTestShop: "false"}
	c, ok := ReadCached(context.Background(), in)
	if !ok {
		t.Fatal("not relayed")
	}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var back Cached
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	m, err := back.RelayValues()
	if err != nil || m[KeyDEFiscalProduction] != "true" || m[KeyTestShop] != "false" {
		t.Fatalf("relayed %v, %v", m, err)
	}
	delete(in, KeyDEFiscalProduction)
	delete(in, KeyTestShop)
	c, _ = ReadCached(context.Background(), in)
	m, _ = c.RelayValues()
	if _, has := m[KeyDEFiscalProduction]; has {
		t.Error("an unknown switch was relayed as a value")
	}
	if _, has := m[KeyTestShop]; has {
		t.Error("an unknown test-shop value was relayed as a value")
	}
}
