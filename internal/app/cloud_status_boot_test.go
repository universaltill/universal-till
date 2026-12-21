package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// ut-docs#7769: at boot the till drops stale failed install rows of
// cloud-hosted listings, from the cached catalogue only; with no cached
// catalogue it does nothing.
func TestClearCloudHostedStatusAtBoot(t *testing.T) {
	d, err := db.Open(testsupport.MigratedDBFile(t, "unitill-pos.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	ctx := context.Background()
	store := plugins.NewInstallStatusStore(d.DB)
	for _, id := range []string{"cloud-1", "till-1"} {
		if err := store.Save(ctx, plugins.InstallStatusRecord{ListingID: id, State: plugins.InstallStateFailed, MessageKey: "plugins.install.error.incompatible"}); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{DefaultLocale: "en-US"}
	cacheDir := t.TempDir()
	repo, err := marketplace.NewCatalogRepository(nil, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	log := &recordingLog{}

	// No cached catalogue yet: nothing is cleared.
	clearCloudHostedStatusAtBoot(ctx, d.DB, repo, cfg, log)
	if rows, _ := store.List(ctx); len(rows) != 2 {
		t.Fatalf("rows after boot without a snapshot = %v, want both kept", rows)
	}

	locale, arch := marketplace.TillCatalogKey(cfg.DefaultLocale)
	snap := marketplace.CatalogSnapshot{
		Locale: locale, DeviceArch: arch, FetchedAt: time.Now(),
		Plugins: []marketplace.PluginSummary{
			{ID: "cloud-1", Hosts: []string{"cloud"}, CanonicalType: "channel"},
			{ID: "till-1", CanonicalType: "theme"},
		},
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	// The legacy single-file name; loadSnapshot still reads it for its own key.
	if err := os.WriteFile(filepath.Join(cacheDir, "catalog-snapshot.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	clearCloudHostedStatusAtBoot(ctx, d.DB, repo, cfg, log)
	rows, _ := store.List(ctx)
	if _, ok := rows["cloud-1"]; ok || len(rows) != 1 {
		t.Fatalf("rows after boot = %v, want only till-1", rows)
	}
	if len(log.errors) != 0 || len(log.infos) != 1 {
		t.Fatalf("log infos %v errors %v, want one info line", log.infos, log.errors)
	}
}
