package plugins

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
)

// seededCatalogRepo builds a CatalogRepository whose on-disk snapshot is
// pre-written — no marketplace client, no network.
func seededCatalogRepo(t *testing.T, plugins []marketplace.PluginSummary) *marketplace.CatalogRepository {
	t.Helper()
	cacheDir := t.TempDir()
	snapshot := marketplace.CatalogSnapshot{
		Plugins:         plugins,
		SnapshotVersion: 1,
		FetchedAt:       time.Now(),
		Locale:          "en",
		DeviceArch:      "any",
	}
	repo, err := marketplace.NewCatalogRepository(nil, cacheDir)
	if err != nil {
		t.Fatalf("NewCatalogRepository: %v", err)
	}
	// Written as the pre-ut-docs#2674 single file, which the repository
	// still serves for the (Locale, DeviceArch) key recorded in it.
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "catalog-snapshot.json"), raw, 0o644); err != nil {
		t.Fatalf("write snapshot: %v", err)
	}
	return repo
}

func TestCheckForUpdatesFindsNewerVersion(t *testing.T) {
	db := managerTestDB(t)
	ctx := context.Background()

	// Installed 1.0.0 by author dev-1; catalog offers 1.2.0 (plus an older
	// duplicate listing that must lose the highest-version dedupe).
	seedInstalledPlugin(t, db, "com.test.upd", "Updatable", "1.0.0", "none", true)
	if _, err := db.Exec(`UPDATE plugin_catalog SET author = 'dev-1' WHERE id = 'com.test.upd'`); err != nil {
		t.Fatalf("set author: %v", err)
	}
	if _, err := db.Exec(`UPDATE plugins SET author = 'dev-1' WHERE id = 'com.test.upd'`); err != nil {
		t.Fatalf("set author: %v", err)
	}

	repo := seededCatalogRepo(t, []marketplace.PluginSummary{
		{DeveloperID: "dev-1", Name: "Updatable", Version: "1.1.0", ArtifactHash: "sha256:aaa"},
		{DeveloperID: "dev-1", Name: "Updatable", Version: "1.2.0", ArtifactHash: "sha256:bbb", TrustTier: "verified"},
		{DeveloperID: "dev-2", Name: "Other", Version: "9.9.9"},
	})

	uc := NewUpdateChecker(db, repo, "en", "any")
	updates, err := uc.CheckForUpdates(ctx)
	if err != nil {
		t.Fatalf("CheckForUpdates: %v", err)
	}
	if len(updates) != 1 {
		t.Fatalf("updates = %+v", updates)
	}
	u := updates[0]
	if u.PluginID != "com.test.upd" || u.InstalledVersion != "1.0.0" || u.AvailableVersion != "1.2.0" {
		t.Fatalf("unexpected update: %+v", u)
	}
	if u.TrustTier != "verified" {
		t.Fatalf("TrustTier = %q, want the catalogue tier verified", u.TrustTier)
	}
	if u.ArtifactHash != "bbb" {
		t.Fatalf("sha256: prefix not stripped: %q", u.ArtifactHash)
	}
}

// TestCheckForUpdatesCarriesCanonicalType covers ut-docs#1953:
// StartPluginUpdateScheduler decides whether to auto-apply an update by the
// installed plugin's canonical type (language packs only), so UpdateInfo
// must actually carry it through from the catalog snapshot.
func TestCheckForUpdatesCarriesCanonicalType(t *testing.T) {
	db := managerTestDB(t)
	ctx := context.Background()

	seedInstalledPlugin(t, db, "com.test.lang", "German Pack", "1.0.0", "none", true)
	if _, err := db.Exec(`UPDATE plugin_catalog SET author = 'ut' WHERE id = 'com.test.lang'`); err != nil {
		t.Fatalf("set author: %v", err)
	}
	if _, err := db.Exec(`UPDATE plugins SET author = 'ut' WHERE id = 'com.test.lang'`); err != nil {
		t.Fatalf("set author: %v", err)
	}

	repo := seededCatalogRepo(t, []marketplace.PluginSummary{
		{DeveloperID: "ut", Name: "German Pack", Version: "1.1.0", CanonicalType: "language"},
	})

	uc := NewUpdateChecker(db, repo, "en", "any")
	updates, err := uc.CheckForUpdates(ctx)
	if err != nil {
		t.Fatalf("CheckForUpdates: %v", err)
	}
	if len(updates) != 1 {
		t.Fatalf("updates = %+v", updates)
	}
	if updates[0].CanonicalType != "language" {
		t.Fatalf("CanonicalType = %q, want %q", updates[0].CanonicalType, "language")
	}
}

// TestCheckForUpdatesMatchesByInstallStatusListing is the ut-docs#1953
// review's regression test. Matching an installed plugin to its catalog
// listing by manifest author+name is a heuristic nothing enforces: the
// installed Author/Name are the plugin's OWN manifest values (persisted
// verbatim by installer_marketplace.go), while the catalog side is the
// listing's developer_id (which falls back to the vendor display string)
// and the listing's name. A real marketplace-installed language pack whose
// manifest author is a company name and whose listing developer_id is a
// developer identifier matched nothing at all — so the new background
// scheduler discovered nothing, auto-applied nothing and showed no chip,
// i.e. the exact pilot-till symptom the card exists to fix. The
// install-status store's listing↔plugin record — written by the installer,
// and already what /plugins' badge and applyPluginUpdate resolve through —
// is the authoritative mapping and must win.
func TestCheckForUpdatesMatchesByInstallStatusListing(t *testing.T) {
	db := managerTestDB(t)
	ctx := context.Background()

	seedInstalledPlugin(t, db, "com.universaltill.language.de", "German Language Pack", "1.0.0", "none", true)
	if _, err := db.Exec(`UPDATE plugins SET author = 'Universal Till GmbH' WHERE id = 'com.universaltill.language.de'`); err != nil {
		t.Fatalf("set author: %v", err)
	}

	if err := NewInstallStatusStore(db).Save(ctx, InstallStatusRecord{
		ListingID:      "listing-de-123",
		PluginID:       "com.universaltill.language.de",
		PluginName:     "German Language Pack",
		CurrentVersion: "1.0.0",
		State:          InstallStateActive,
	}); err != nil {
		t.Fatalf("save install status: %v", err)
	}

	// Neither developer_id nor the listing name matches the installed
	// manifest's author/name — only the listing id ties them together.
	repo := seededCatalogRepo(t, []marketplace.PluginSummary{
		{
			ID: "listing-de-123", ListingID: "listing-de-123",
			DeveloperID: "dev-ut-42", Name: "Deutsch (Germany) Language Pack",
			Version: "1.4.0", CanonicalType: "language",
		},
	})

	updates, err := NewUpdateChecker(db, repo, "en", "any").CheckForUpdates(ctx)
	if err != nil {
		t.Fatalf("CheckForUpdates: %v", err)
	}
	if len(updates) != 1 {
		t.Fatalf("updates = %+v, want the listing-matched update", updates)
	}
	if updates[0].PluginID != "com.universaltill.language.de" || updates[0].AvailableVersion != "1.4.0" {
		t.Fatalf("unexpected update: %+v", updates[0])
	}
	if updates[0].CanonicalType != "language" {
		t.Fatalf("CanonicalType = %q, want language (the scheduler's auto-apply key)", updates[0].CanonicalType)
	}
}

func TestCheckForUpdatesNoInstalledOrCurrent(t *testing.T) {
	db := managerTestDB(t)
	ctx := context.Background()

	// No installed plugins → empty, and the catalog isn't even needed.
	uc := NewUpdateChecker(db, seededCatalogRepo(t, nil), "en", "any")
	updates, err := uc.CheckForUpdates(ctx)
	if err != nil || len(updates) != 0 {
		t.Fatalf("empty install: %+v, %v", updates, err)
	}

	// Installed and current → no update offered.
	seedInstalledPlugin(t, db, "com.test.current", "Current", "2.0.0", "none", true)
	if _, err := db.Exec(`UPDATE plugins SET author = 'dev-1' WHERE id = 'com.test.current'`); err != nil {
		t.Fatalf("set author: %v", err)
	}
	uc2 := NewUpdateChecker(db, seededCatalogRepo(t, []marketplace.PluginSummary{
		{DeveloperID: "dev-1", Name: "Current", Version: "2.0.0"},
	}), "en", "any")
	updates, err = uc2.CheckForUpdates(ctx)
	if err != nil || len(updates) != 0 {
		t.Fatalf("current version offered as update: %+v, %v", updates, err)
	}
}

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		v1, v2 string
		want   int
	}{
		{"1.0.0", "1.0.0", 0},
		{"v1.0.0", "1.0.0", 0},
		{"1.2.0", "1.10.0", -1}, // numeric, not lexicographic
		{"0.2.49", "0.2.5", 1},
		{"2.0", "2.0.0", 0}, // padded
		{"2.0.1", "2.0", 1},
		{"1.0.0", "2.0.0", -1},
	}
	for _, c := range cases {
		if got := compareVersions(c.v1, c.v2); got != c.want {
			t.Errorf("compareVersions(%q, %q) = %d, want %d", c.v1, c.v2, got, c.want)
		}
	}
}

// ut-docs#7056: GET /api/plugins/check-updates emits snake_case like the rest
// of the API; no PascalCase key.
func TestUpdateInfoJSONIsSnakeCase_7056(t *testing.T) {
	b, err := json.Marshal(UpdateInfo{PluginID: "a"})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"plugin_id", "installed_version", "available_version", "name", "description", "release_notes", "artifact_url", "artifact_hash", "device_arch", "trust_tier", "canonical_type"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing key %q in %s", k, b)
		}
	}
	if len(m) != 11 {
		t.Errorf("unexpected keys: %s", b)
	}
}

// --- ut-docs#7793: a cold catalog is fetched by the scheduler/API checker ---

// countingMarketplace serves one newer "Updatable" listing (or status when
// non-zero) and counts catalog requests.
func countingMarketplace(t *testing.T, status int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/catalog/plugins" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		if status != 0 {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"plugins":[{"id":"listing-1","name":"Updatable","developer_id":"dev-1","version":"2.0.0"}]}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func coldCheckerFixture(t *testing.T, srv *httptest.Server) (*UpdateChecker, string) {
	t.Helper()
	db := managerTestDB(t)
	seedInstalledPlugin(t, db, "com.test.upd", "Updatable", "1.0.0", "none", true)
	for _, q := range []string{
		`UPDATE plugin_catalog SET author = 'dev-1' WHERE id = 'com.test.upd'`,
		`UPDATE plugins SET author = 'dev-1' WHERE id = 'com.test.upd'`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("seed author: %v", err)
		}
	}
	cacheDir := t.TempDir()
	client := marketplace.NewClient(&config.MarketplaceConfig{EndpointURL: srv.URL})
	repo, err := marketplace.NewCatalogRepository(client, cacheDir)
	if err != nil {
		t.Fatalf("NewCatalogRepository: %v", err)
	}
	return NewUpdateChecker(db, repo, "en", "any"), cacheDir
}

func TestCheckForUpdates_FetchingWhenCold_ColdCacheFetchesOnceThenChecks(t *testing.T) {
	srv, hits := countingMarketplace(t, 0)
	uc, cacheDir := coldCheckerFixture(t, srv)

	updates, err := uc.FetchingWhenCold().CheckForUpdates(context.Background())
	if err != nil {
		t.Fatalf("CheckForUpdates: %v", err)
	}
	if len(updates) != 1 || updates[0].AvailableVersion != "2.0.0" {
		t.Fatalf("updates = %+v", updates)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("catalog requests = %d, want 1", n)
	}
	files, _ := filepath.Glob(filepath.Join(cacheDir, "catalog-snapshot.*.json"))
	if len(files) == 0 {
		t.Fatal("snapshot not written to the cache dir")
	}
}

func TestCheckForUpdates_FetchingWhenCold_StaleCacheOfflineServesStale(t *testing.T) {
	srv, hits := countingMarketplace(t, http.StatusServiceUnavailable)
	uc, cacheDir := coldCheckerFixture(t, srv)
	stale := marketplace.CatalogSnapshot{
		Plugins:         []marketplace.PluginSummary{{DeveloperID: "dev-1", Name: "Updatable", Version: "2.0.0"}},
		SnapshotVersion: 1,
		FetchedAt:       time.Now().Add(-time.Hour),
		Locale:          "en",
		DeviceArch:      "any",
	}
	raw, _ := json.Marshal(stale)
	if err := os.WriteFile(filepath.Join(cacheDir, "catalog-snapshot.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	updates, err := uc.FetchingWhenCold().CheckForUpdates(context.Background())
	if err != nil {
		t.Fatalf("CheckForUpdates: %v", err)
	}
	if len(updates) != 1 {
		t.Fatalf("updates = %+v", updates)
	}
	time.Sleep(300 * time.Millisecond)
	if n := hits.Load(); n > 1 {
		t.Fatalf("background refresh attempts = %d, want <= 1", n)
	}
}

func TestCheckForUpdates_FetchingWhenCold_NoCacheNoNetworkErrors(t *testing.T) {
	srv, hits := countingMarketplace(t, http.StatusServiceUnavailable)
	uc, _ := coldCheckerFixture(t, srv)
	fc := uc.FetchingWhenCold()

	for i := 1; i <= 2; i++ {
		if _, err := fc.CheckForUpdates(context.Background()); err == nil {
			t.Fatalf("call %d: want an error with no cache and no network", i)
		}
		if n := hits.Load(); int(n) != i {
			t.Fatalf("after call %d catalog requests = %d, want %d", i, n, i)
		}
	}
}

func TestCheckForUpdates_DefaultIsCacheOnly(t *testing.T) {
	srv, hits := countingMarketplace(t, 0)
	uc, _ := coldCheckerFixture(t, srv)

	_, err := uc.CheckForUpdates(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no catalog snapshot") {
		t.Fatalf("err = %v, want no catalog snapshot", err)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("catalog requests = %d, want 0", n)
	}
}
