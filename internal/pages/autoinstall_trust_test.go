package pages

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
	"github.com/universaltill/universal-till/internal/settings"
)

// A plugin the till installs by itself at setup (the ADR-0172 tax plugin, the
// country base plugins) must carry the same trust label as the same listing
// installed by hand from the store. At setup the till has no cached catalogue
// snapshot yet, so reading the tier from that cache recorded "untrusted" and
// Settings > Plugins showed a first-party plugin as "Unverified" (2026-12-20
// Pi 5 run, com.universaltill.tax-uk 1.4.0). The tier comes from the listing
// the caller just fetched instead.

// TestSetupGBJoin_AutoInstalledTaxPluginIsVerified: the automatic tax install
// of an `official` listing records the marketplace "trusted" level.
func TestSetupGBJoin_AutoInstalledTaxPluginIsVerified(t *testing.T) {
	resetTaxCatalogForTest(t)
	mux, d, stub, nonce := cloudWizard(t)
	stub.set(200, gbCloudStoreAnswer)
	mkt := newFakeMarketplace(t, map[string]string{})
	publishGBTaxWarm(t, mkt, d.Db)
	plugins.SharedBus(d.Db).ResetSubscribers()
	initTestPaths(t)

	doCloudPair(mux, nonce, nil)
	d.Cfg.Marketplace = mkt.config()
	rec := finalCloudPost(mux, nonce, func(v url.Values) {})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("join setup: code=%d body=%.300s", rec.Code, rec.Body.String())
	}
	if active, err := data.NewPluginRepo(d.Db).PluginActive(t.Context(), gbTaxPluginID); err != nil || !active {
		t.Fatalf("tax plugin not installed: active=%v err=%v", active, err)
	}
	trust, found, err := data.NewPluginRepo(d.Db).PluginTrustLevel(t.Context(), gbTaxPluginID)
	if err != nil || !found {
		t.Fatalf("PluginTrustLevel: found=%v err=%v", found, err)
	}
	if trust != "trusted" {
		t.Fatalf("auto-installed official tax plugin trust_level = %q, want %q (store install of the same listing records trusted)", trust, "trusted")
	}
}

// TestResolveAndInstallBasePlugin_OfficialListingIsVerified: the setup
// base-plugin path (and its retry queue) records the listing's tier too.
func TestResolveAndInstallBasePlugin_OfficialListingIsVerified(t *testing.T) {
	dp := newBasePluginTestDeps(t)
	mkt := newFakeMarketplace(t, map[string]string{"listing-lang-de": "com.universaltill.language-de"})
	entry := deLanguageCatalogEntry("listing-lang-de", "com.universaltill.language-de", "1.0.0")
	entry.TrustTier = "official"
	mkt.setCatalog(entry)
	dp.Cfg.Marketplace = mkt.config()

	if err := resolveAndInstallBasePlugin(t.Context(), dp, basePluginSpec{CanonicalType: "language", Locale: "de"}); err != nil {
		t.Fatalf("resolveAndInstallBasePlugin: %v", err)
	}
	trust, _, err := data.NewPluginRepo(dp.Db).PluginTrustLevel(t.Context(), "com.universaltill.language-de")
	if err != nil {
		t.Fatal(err)
	}
	if trust != "trusted" {
		t.Fatalf("base plugin from an official listing: trust_level = %q, want trusted", trust)
	}
}

// TestResolveAndInstallBasePlugin_UntieredListingStaysUnverified: no tier in
// the listing never upgrades the label (fails closed, ut-docs#6549).
func TestResolveAndInstallBasePlugin_UntieredListingStaysUnverified(t *testing.T) {
	dp := newBasePluginTestDeps(t)
	mkt := newFakeMarketplace(t, map[string]string{"listing-lang-de": "com.universaltill.language-de"})
	mkt.setCatalog(deLanguageCatalogEntry("listing-lang-de", "com.universaltill.language-de", "1.0.0"))
	dp.Cfg.Marketplace = mkt.config()

	if err := resolveAndInstallBasePlugin(t.Context(), dp, basePluginSpec{CanonicalType: "language", Locale: "de"}); err != nil {
		t.Fatalf("resolveAndInstallBasePlugin: %v", err)
	}
	trust, _, err := data.NewPluginRepo(dp.Db).PluginTrustLevel(t.Context(), "com.universaltill.language-de")
	if err != nil {
		t.Fatal(err)
	}
	if trust != "untrusted" {
		t.Fatalf("listing with no tier: trust_level = %q, want untrusted", trust)
	}
}

// TestPluginsPage_AutoInstalledTaxPluginOnExistingTillShowsVerified: a till
// that already auto-installed the tax plugin before the fix holds
// "untrusted" in the row. The auto path only ever installs an `official`
// listing whose Ed25519-verified manifest id is first-party (ADR-0172 §2.2,
// §2.4), so the card shows Verified — unless a manager set the level by hand.
func TestPluginsPage_AutoInstalledTaxPluginOnExistingTillShowsVerified(t *testing.T) {
	d := pluginsManagerTestDeps(t)
	d.Settings = settings.NewStore(d.Db)
	const autoID, otherID = "com.universaltill.tax-gb", "com.universaltill.other"
	for _, id := range []string{autoID, otherID} {
		seedTestPlugin(t, d.Db, id, id, "1.4.0")
		if _, err := d.Db.Exec(`UPDATE plugins SET trust_level = 'untrusted' WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
	}
	saveTaxAutoInstallStatus(t.Context(), d, &taxAutoInstallStatus{Market: "GB", State: taxStateInstalled, PluginID: autoID, PluginName: "UK VAT"})

	mux := http.NewServeMux()
	registerPluginsPage(mux, d)
	items := pluginsManagerJSON(t, mux)
	verified, unverified := httpx.T("en", "plugins.trust.verified"), httpx.T("en", "plugins.trust.unverified")
	if got := items[autoID].TrustLabel; got != verified {
		t.Errorf("auto-installed tax plugin: label %q, want %q", got, verified)
	}
	if got := items[otherID].TrustLabel; got != unverified {
		t.Errorf("a plugin the till did not auto-install keeps its stored label: got %q, want %q", got, unverified)
	}
}

// TestPluginsPage_ManagerSetTrustOnAutoInstalledTaxPluginWins: a level a
// manager set by hand (audited plugin_trust_change) is never overridden.
func TestPluginsPage_ManagerSetTrustOnAutoInstalledTaxPluginWins(t *testing.T) {
	d := pluginsManagerTestDeps(t)
	d.Settings = settings.NewStore(d.Db)
	const autoID = "com.universaltill.tax-gb"
	seedTestPlugin(t, d.Db, autoID, autoID, "1.4.0")
	if err := plugins.UpdatePluginTrustLevel(t.Context(), d.Db, autoID, "untrusted"); err != nil {
		t.Fatal(err)
	}
	saveTaxAutoInstallStatus(t.Context(), d, &taxAutoInstallStatus{Market: "GB", State: taxStateInstalled, PluginID: autoID})

	mux := http.NewServeMux()
	registerPluginsPage(mux, d)
	items := pluginsManagerJSON(t, mux)
	if got, want := items[autoID].TrustLabel, httpx.T("en", "plugins.trust.unverified"); got != want {
		t.Errorf("manager-set untrusted: label %q, want %q", got, want)
	}
}

// Fable review (PR #3083): the read-time Verified above is inferred from the
// install history, not from current trust. Where the till holds a catalogue
// snapshot, the card follows the snapshot's tier for the listing the plugin
// was installed from (the installer's own tier → trust mapping); the
// inference is only the fallback for a till with no snapshot at all.

// seedMarketplaceInstalled seeds a plugin as the marketplace installer leaves
// it: a row with the bundle's checksum and URL, the stored trust level, and
// the install-status record naming the listing it came from.
func seedMarketplaceInstalled(t *testing.T, d *common.Deps, id, listingID, trust string) {
	t.Helper()
	seedTestPlugin(t, d.Db, id, id, "1.4.0")
	if _, err := d.Db.Exec(`UPDATE plugins SET trust_level = ?, installed_sha256 = 'abc123', installed_from_url = 'https://marketplace.example/bundle' WHERE id = ?`, trust, id); err != nil {
		t.Fatal(err)
	}
	if err := plugins.NewInstallStatusStore(d.Db).Save(t.Context(), plugins.InstallStatusRecord{
		ListingID: listingID, PluginID: id, CurrentVersion: "1.4.0", State: plugins.InstallStateActive,
	}); err != nil {
		t.Fatal(err)
	}
}

// withTrustSnapshot gives the page a cached catalogue snapshot.
func withTrustSnapshot(d *common.Deps, t *testing.T, summaries ...marketplace.PluginSummary) {
	t.Helper()
	d.Cfg = &config.Config{DefaultLocale: schedulerTestCfg.DefaultLocale}
	d.CatalogRepo = seededSchedulerCatalogRepo(t, summaries)
}

// TestPluginsPage_DemotedListingShowsUnverifiedDespiteTaxAutoInstall: the tax
// status record still names the plugin, but the current catalogue no longer
// rates its listing official, so the card must not say Verified.
func TestPluginsPage_DemotedListingShowsUnverifiedDespiteTaxAutoInstall(t *testing.T) {
	d := pluginsManagerTestDeps(t)
	d.Settings = settings.NewStore(d.Db)
	const autoID = "com.universaltill.tax-gb"
	seedMarketplaceInstalled(t, d, autoID, "listing-tax-gb", "untrusted")
	saveTaxAutoInstallStatus(t.Context(), d, &taxAutoInstallStatus{Market: "GB", State: taxStateInstalled, PluginID: autoID, PluginName: "UK VAT"})
	withTrustSnapshot(d, t, marketplace.PluginSummary{ID: "listing-tax-gb", ListingID: "listing-tax-gb", Name: "UK VAT", Version: "1.4.0", TrustTier: "community"})

	mux := http.NewServeMux()
	registerPluginsPage(mux, d)
	items := pluginsManagerJSON(t, mux)
	if got, want := items[autoID].TrustLabel, httpx.T("en", "plugins.trust.unverified"); got != want {
		t.Errorf("demoted listing: label %q, want %q", got, want)
	}
}

// TestPluginsPage_SnapshotWithoutListingNeverInfersVerified: with a snapshot
// present the install-history inference is not used; a listing the snapshot
// does not carry keeps the stored level.
func TestPluginsPage_SnapshotWithoutListingNeverInfersVerified(t *testing.T) {
	d := pluginsManagerTestDeps(t)
	d.Settings = settings.NewStore(d.Db)
	const autoID = "com.universaltill.tax-gb"
	seedMarketplaceInstalled(t, d, autoID, "listing-tax-gb", "untrusted")
	saveTaxAutoInstallStatus(t.Context(), d, &taxAutoInstallStatus{Market: "GB", State: taxStateInstalled, PluginID: autoID})
	withTrustSnapshot(d, t, marketplace.PluginSummary{ID: "listing-other", ListingID: "listing-other", Name: "Other", Version: "1.0.0", TrustTier: "official"})

	mux := http.NewServeMux()
	registerPluginsPage(mux, d)
	items := pluginsManagerJSON(t, mux)
	if got, want := items[autoID].TrustLabel, httpx.T("en", "plugins.trust.unverified"); got != want {
		t.Errorf("listing absent from snapshot: label %q, want %q", got, want)
	}
}

// TestPluginsPage_DemotedStoreInstallShowsUnverified: a store install stored
// "trusted" whose listing the current catalogue no longer rates
// official/trusted shows Unverified, as the next update would store.
func TestPluginsPage_DemotedStoreInstallShowsUnverified(t *testing.T) {
	d := pluginsManagerTestDeps(t)
	const id = "com.example.loyalty"
	seedMarketplaceInstalled(t, d, id, "listing-loyalty", "trusted")
	withTrustSnapshot(d, t, marketplace.PluginSummary{ID: "listing-loyalty", ListingID: "listing-loyalty", Name: id, Version: "1.4.0", TrustTier: "community"})

	mux := http.NewServeMux()
	registerPluginsPage(mux, d)
	items := pluginsManagerJSON(t, mux)
	if got, want := items[id].TrustLabel, httpx.T("en", "plugins.trust.unverified"); got != want {
		t.Errorf("demoted store install: label %q, want %q", got, want)
	}
}

// TestPluginsPage_BasePluginFromOfficialListingShowsVerified: a base plugin
// auto-installed before the fix (stored "untrusted") whose listing the
// snapshot rates official shows Verified, as a store install of it records.
func TestPluginsPage_BasePluginFromOfficialListingShowsVerified(t *testing.T) {
	d := pluginsManagerTestDeps(t)
	const id = "com.universaltill.language-de"
	seedMarketplaceInstalled(t, d, id, "listing-lang-de", "untrusted")
	withTrustSnapshot(d, t, marketplace.PluginSummary{ID: "listing-lang-de", ListingID: "listing-lang-de", Name: id, Version: "1.4.0", TrustTier: "official"})

	mux := http.NewServeMux()
	registerPluginsPage(mux, d)
	items := pluginsManagerJSON(t, mux)
	if got, want := items[id].TrustLabel, httpx.T("en", "plugins.trust.verified"); got != want {
		t.Errorf("base plugin, official listing: label %q, want %q", got, want)
	}
}

// TestPluginsPage_SnapshotTierNeverOverridesManagerOrFileImport: a level a
// manager set by hand wins over the snapshot, and a file-imported bundle
// (no marketplace checksum) is never labelled from a listing.
func TestPluginsPage_SnapshotTierNeverOverridesManagerOrFileImport(t *testing.T) {
	d := pluginsManagerTestDeps(t)
	const byHand, imported = "com.universaltill.by-hand", "com.universaltill.imported"
	seedMarketplaceInstalled(t, d, byHand, "listing-by-hand", "untrusted")
	if err := plugins.UpdatePluginTrustLevel(t.Context(), d.Db, byHand, "untrusted"); err != nil {
		t.Fatal(err)
	}
	seedMarketplaceInstalled(t, d, imported, "listing-imported", "untrusted")
	if _, err := d.Db.Exec(`UPDATE plugins SET installed_sha256 = '', installed_from_url = 'file:///tmp/x.utp' WHERE id = ?`, imported); err != nil {
		t.Fatal(err)
	}
	withTrustSnapshot(d, t,
		marketplace.PluginSummary{ID: "listing-by-hand", ListingID: "listing-by-hand", Name: byHand, Version: "1.4.0", TrustTier: "official"},
		marketplace.PluginSummary{ID: "listing-imported", ListingID: "listing-imported", Name: imported, Version: "1.4.0", TrustTier: "official"},
	)

	mux := http.NewServeMux()
	registerPluginsPage(mux, d)
	items := pluginsManagerJSON(t, mux)
	unverified := httpx.T("en", "plugins.trust.unverified")
	if got := items[byHand].TrustLabel; got != unverified {
		t.Errorf("manager-set untrusted: label %q, want %q", got, unverified)
	}
	if got := items[imported].TrustLabel; got != unverified {
		t.Errorf("file import: label %q, want %q", got, unverified)
	}
}
