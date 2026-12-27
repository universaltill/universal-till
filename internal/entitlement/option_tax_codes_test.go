package entitlement

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// Only the JSON boolean true switches the option tax code field on; a cloud
// that stops sending it switches it off.
func TestOptionTaxCodesSwitch(t *testing.T) {
	for raw, want := range map[string]string{`true`: "true", `false`: "false", `"true"`: "false", `null`: "false", ``: "false"} {
		got, err := Block{Plan: "shop", SubscriptionStatus: StatusActive, OptionTaxCodes: json.RawMessage(raw)}.Values(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if got[KeyOptionTaxCodes] != want {
			t.Errorf("%q: %q, want %q", raw, got[KeyOptionTaxCodes], want)
		}
	}
	if OptionTaxCodes(context.Background(), mapReader{}) || !OptionTaxCodes(context.Background(), mapReader{KeyOptionTaxCodes: "true"}) {
		t.Error("must be off by default and on for \"true\"")
	}
}
