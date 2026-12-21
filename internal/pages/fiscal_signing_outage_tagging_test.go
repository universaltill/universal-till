package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Tester candidate (ut-docs#8211): the dispatch path tags each skip with its
// own cause, end to end through a real tender.
func TestOutageCause_SwitchOffSkipRecordsSwitch(t *testing.T) {
	mux, dp := breakerTestSetup(t, func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		return json.RawMessage(`{"status":"approved"}`), nil
	})
	_ = dp.Settings.Set(context.Background(), fiscalSigningSwitchKey, fiscalSigningSwitchOff) // settings-write:allow test
	tenderOne(t, mux, dp)
	o, _ := data.NewPOSRepo(dp.Db).ListSigningOutages(context.Background(), 5)
	if len(o) != 1 || o[0].Reason != "switch" {
		t.Fatalf("outages = %+v, want one with reason switch", o)
	}
}

func TestOutageCause_KnownOfflineSkipRecordsOffline(t *testing.T) {
	mux, dp := breakerTestSetup(t, func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		return json.RawMessage(`{"status":"approved"}`), nil
	})
	grantSignerPerm(t, dp, "com.test.fiscal-sign-breaker", "net:*")
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	if rec := fiscalSignTender(t, mux, true); rec.Code != http.StatusOK {
		t.Fatalf("code=%d", rec.Code)
	}
	o, _ := data.NewPOSRepo(dp.Db).ListSigningOutages(context.Background(), 5)
	if len(o) != 1 || o[0].Reason != "offline" {
		t.Fatalf("outages = %+v, want one with reason offline", o)
	}
}
