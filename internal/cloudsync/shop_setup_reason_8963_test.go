package cloudsync

import (
	"context"
	"net/http/httptest"
	"testing"
)

// A refused shop setup change reports the key of its reason, so my. can say it
// in the reader's language (ut-docs#8963, ut-docs#8918).
func TestShopSetupRefusalReportsItsKey8963(t *testing.T) {
	hooks := Hooks{ShopSetup: map[string]ShopSetupHook{
		"set_payment_settings": func(context.Context, ShopSetupPayload) (string, error) {
			return "", &ReasonError{Key: "payment_settings.error.fee_range", Message: "a fee is out of range"}
		},
	}}
	cloud := &guestCloud{batches: [][]map[string]any{{{"id": "d1", "type": "set_payment_settings", "payload": map[string]any{"default_method": "cash"}}}}}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	if err := Tick(context.Background(), testCfg(srv.URL), openMigratedDB(t, "reason.db").DB, hooks); err != nil {
		t.Fatal(err)
	}
	res := cloud.snapshot()
	if len(res) != 1 || res[0]["status"] != "failed" {
		t.Fatalf("results %v", res)
	}
	if d, _ := res[0]["data"].(map[string]any); d["message_key"] != "payment_settings.error.fee_range" {
		t.Fatalf("key = %v", d["message_key"])
	}
}
