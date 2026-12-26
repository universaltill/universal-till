package cloudsync

import (
	"context"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// Review M-D (ut-docs#8365): the main till's check-in carries catalog_in_sync
// as it stands; a replica never sends it, and no plugin field replaces it.
func TestCheckinCarriesCatalogInSync(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	settings := data.NewSettingsRepo(db)
	hooks := Hooks{DeviceExtra: func(context.Context) map[string]any {
		return map[string]any{"catalog_in_sync": true}
	}}
	for _, in := range []bool{false, true, false} {
		setCatalogInSync(in)
		dev := buildSyncRequest(ctx, testCfg(""), settings, hooks).devices[0]
		if got, ok := dev["catalog_in_sync"].(bool); !ok || got != in {
			t.Fatalf("main till: catalog_in_sync = %v (%T), want %v", dev["catalog_in_sync"], dev["catalog_in_sync"], in)
		}
	}
	if err := settings.Set(ctx, "sync.primary_url", "http://main.local:8080"); err != nil {
		t.Fatal(err)
	}
	setCatalogInSync(true)
	dev := buildSyncRequest(ctx, testCfg(""), settings, Hooks{}).devices[0]
	if _, ok := dev["catalog_in_sync"]; ok {
		t.Fatalf("a replica sent catalog_in_sync = %v", dev["catalog_in_sync"])
	}
}

// A catalogue the cloud stops accepting is reported in the same tick on the
// main till, so guests do not read its old allergens until the next one.
func TestCatalogOutOfSyncIsReportedInTheSameTick(t *testing.T) {
	cases := []struct {
		name                                       string
		applied, main, wasIn, inNow, refused, want bool
	}{
		{"main till falls out of sync", false, true, true, false, false, true},
		{"stays in sync", false, true, true, true, false, false},
		{"was out already", false, true, false, false, false, false},
		{"back in sync waits for the next tick", false, true, false, true, false, false},
		{"replica", false, false, true, false, false, false},
		{"refused mid tick", false, true, true, false, true, false},
		{"directive changed the report", true, false, false, false, false, true},
	}
	for _, c := range cases {
		if got := reportAfterDirectives(c.applied, c.main, c.wasIn, c.inNow, c.refused); got != c.want {
			t.Errorf("%s: report now = %v, want %v", c.name, got, c.want)
		}
	}
}
