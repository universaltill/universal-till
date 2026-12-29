package cloudsync

import (
	"context"
	"net/http/httptest"
	"testing"
)

// A shop setup refusal's key reaches the cloud, so my. can say the reason in
// the owner's language.
func TestTick_ShopSetupRefusalReportsMessageKey(t *testing.T) {
	cloud := &guestCloud{batches: [][]map[string]any{{{"id": "d1", "type": TypeSaveTable, "payload": map[string]any{"label": "T1"}}}}}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	db := openMigratedDB(t, "shopsetup_reason.db").DB
	hooks := Hooks{ShopSetup: map[string]ShopSetupHook{TypeSaveTable: func(context.Context, ShopSetupPayload) (string, error) {
		return "", &ReasonError{Key: "tables.error.taken", Message: "This table exists."}
	}}}
	if err := Tick(context.Background(), testCfg(srv.URL), db, hooks); err != nil {
		t.Fatal(err)
	}
	res := cloud.snapshot()
	if len(res) != 1 || res[0]["status"] != "failed" || res[0]["message"] != "This table exists." {
		t.Fatalf("results = %v", res)
	}
	if d, _ := res[0]["data"].(map[string]any); d["message_key"] != "tables.error.taken" {
		t.Fatalf("data = %v", res[0]["data"])
	}
}
