package pages

import (
	"context"
	"sync"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/settings"
)

// ut-docs#7601: Init installs the dark-flag reader for the sliding lockout
// window. Exactly "true" (after TrimSpace) is on; everything else is off, and
// the setting is read live (no restart).
func TestInit_SlidingLockoutReadsSetting(t *testing.T) {
	chdirRoot(t)
	paths.Init(t.TempDir())
	d := &db.DB{DB: openPagesTestDB(t)}
	defer d.Close()
	cfg := &config.Config{Theme: "default", Locales: config.Locales{Currency: "GBP", TaxRateBP: 2000}}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	pm, err := plugins.Init(ctx, cfg, d.DB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pm.Close(context.Background()) })
	var wg sync.WaitGroup
	_, dp := Init(ctx, ctx, cfg, pm, d.DB, nil, &wg)
	t.Cleanup(func() { httpx.InitRailVisibility(nil) })

	store := settings.NewStore(d.DB)
	if dp.AuthSvc.SlidingLockoutEnabled() {
		t.Fatal("absent setting must be off")
	}
	for val, want := range map[string]bool{" true ": true, "true": true, "TRUE": false, "1": false, "": false, "on": false} {
		if err := store.Set(ctx, "auth.lockout_sliding_window", val); err != nil {
			t.Fatal(err)
		}
		if got := dp.AuthSvc.SlidingLockoutEnabled(); got != want {
			t.Errorf("setting %q: enabled = %v, want %v", val, got, want)
		}
	}
}
