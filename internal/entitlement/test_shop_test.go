package entitlement

import (
	"encoding/json"
	"testing"
	"time"
)

// ADR-0204: only a JSON boolean writes the cached test flag; anything else
// keeps the last value (a failed cloud read never flips a test shop to live).
func TestBlockValues_TestShopOnlyFromJSONBoolean(t *testing.T) {
	base := `{"plan":"local","subscription_status":"none","expires_at":null,"refreshed_at":"2026-12-09T10:00:00Z"`
	cases := []struct {
		name, extra, want string
		written           bool
	}{
		{"true", `,"test":true`, "true", true},
		{"false clears", `,"test":false`, "false", true},
		{"absent keeps", ``, "", false},
		{"null keeps", `,"test":null`, "", false},
		{"string keeps", `,"test":"true"`, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var b Block
			if err := json.Unmarshal([]byte(base+c.extra+`}`), &b); err != nil {
				t.Fatal(err)
			}
			kv, err := b.Values(time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
			if err != nil {
				t.Fatal(err)
			}
			got, ok := kv[KeyTestShop]
			if ok != c.written || got != c.want {
				t.Fatalf("got (%q,%v) want (%q,%v)", got, ok, c.want, c.written)
			}
		})
	}
}
