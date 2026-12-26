package entitlement

import (
	"encoding/json"
	"testing"
	"time"
)

// Only a JSON true turns website orders on; an older or rolled-back cloud
// turns them off.
func TestBlockValuesOnlineOrders(t *testing.T) {
	for raw, want := range map[string]string{`"online_orders":true,`: "true", `"online_orders":false,`: "false", `"online_orders":"true",`: "false", ``: "false"} {
		var b Block
		if err := json.Unmarshal([]byte(`{`+raw+`"plan":"shop","subscription_status":"active"}`), &b); err != nil {
			t.Fatal(err)
		}
		if m, err := b.Values(time.Now()); err != nil || m[KeyOnlineOrders] != want {
			t.Errorf("%q: %q %v, want %q", raw, m[KeyOnlineOrders], err, want)
		}
	}
}
