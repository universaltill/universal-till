package data

import (
	"context"
	"database/sql"
	"reflect"
	"testing"

	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// ADR-0129 §5.4, slice 6a (ut-docs#3180): three first-party plugins shipped
// before the manifest had a `provides` field. Until each release declares it
// (ut-docs#3179) the reader treats an installed one that has NO persisted
// provides row as providing its legacy capability. A plugin that declares
// anything is never shimmed.

const (
	legacyTaxDE = "com.universaltill.tax-de"
	legacyTaxTR = "com.universaltill.tax-tr"
	legacyAI    = "com.universaltill.integration-ai"
)

func openProvidesDB(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(testsupport.MigratedDBFile(t, "provides-legacy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// seedProvider installs pluginID the way a verified install leaves it: a
// catalog row, a plugins row, and one row per declared capability / market.
func seedProvider(t *testing.T, d *db.DB, pluginID string, active bool, capabilities, markets []string) {
	t.Helper()
	mustExec(t, d, `INSERT INTO plugin_catalog (id, version, name, runtime, entrypoint, package_url, sha256, min_pos_version, api_version, published_at)
VALUES (?, '1.0.0', ?, 'none', '', 'u', 's', '0.1.0', '1', '2020-01-01')`, pluginID, "Plugin "+pluginID)
	mustExec(t, d, `INSERT INTO plugins (id, name, version, entrypoint, runtime, is_active) VALUES (?, ?, '1.0.0', '', 'none', ?)`,
		pluginID, "Plugin "+pluginID, active)
	for _, c := range capabilities {
		mustExec(t, d, `INSERT INTO plugin_provides (plugin_id, capability) VALUES (?, ?)`, pluginID, c)
	}
	for _, m := range markets {
		mustExec(t, d, `INSERT INTO plugin_markets (plugin_id, market) VALUES (?, ?)`, pluginID, m)
	}
}

func providing(t *testing.T, d *db.DB, capability string, activeOnly bool) []string {
	t.Helper()
	got, err := NewPluginRepo(d.DB).PluginsProviding(context.Background(), capability, activeOnly)
	if err != nil {
		t.Fatalf("PluginsProviding(%s, %v): %v", capability, activeOnly, err)
	}
	return got
}

func wantIDs(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
}

func TestEffectiveProvides_LegacyIDs(t *testing.T) {
	cases := []struct {
		id       string
		declared []string
		want     []string
	}{
		{legacyTaxDE, nil, []string{"fiscal.register"}},
		{legacyTaxTR, nil, []string{"fiscal.device"}},
		{legacyAI, nil, []string{"ai"}},
		{legacyAI, []string{}, []string{"ai"}},
		{"com.example.other", nil, nil},
		// A declared list is never shimmed, whatever it says.
		{legacyTaxDE, []string{"ai"}, []string{"ai"}},
	}
	for _, c := range cases {
		got := EffectiveProvides(c.id, c.declared)
		if len(got) == 0 && len(c.want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("EffectiveProvides(%s, %v) = %v, want %v", c.id, c.declared, got, c.want)
		}
	}
}

func TestPluginsProviding_ShimWhenNoProvidesRow(t *testing.T) {
	d := openProvidesDB(t)
	seedProvider(t, d, legacyTaxDE, true, nil, nil)
	wantIDs(t, "fiscal.register providers", providing(t, d, "fiscal.register", false), legacyTaxDE)
	wantIDs(t, "fiscal.device providers", providing(t, d, "fiscal.device", false))
	wantIDs(t, "ai providers", providing(t, d, "ai", false))
}

func TestPluginsProviding_PersistedRowDisablesShim(t *testing.T) {
	d := openProvidesDB(t)
	seedProvider(t, d, legacyTaxDE, true, []string{"ai"}, nil)
	wantIDs(t, "fiscal.register providers", providing(t, d, "fiscal.register", false))
	wantIDs(t, "ai providers", providing(t, d, "ai", false), legacyTaxDE)
}

func TestPluginsProviding_ShimHonoursActiveOnly(t *testing.T) {
	d := openProvidesDB(t)
	seedProvider(t, d, legacyAI, false, nil, nil)
	wantIDs(t, "active ai providers", providing(t, d, "ai", true))
	wantIDs(t, "installed ai providers", providing(t, d, "ai", false), legacyAI)
}

func TestPluginsProviding_ShimAndDeclaredSortedNoDuplicates(t *testing.T) {
	d := openProvidesDB(t)
	seedProvider(t, d, legacyAI, true, nil, nil)
	seedProvider(t, d, "com.example.ai", true, []string{"ai"}, nil)
	wantIDs(t, "ai providers", providing(t, d, "ai", true), "com.example.ai", legacyAI)
}

// A legacy plugin that now declares its own capability is listed once.
func TestPluginsProviding_DeclaredLegacyListedOnce(t *testing.T) {
	d := openProvidesDB(t)
	seedProvider(t, d, legacyTaxDE, true, []string{"fiscal.register"}, []string{"DE"})
	wantIDs(t, "fiscal.register providers", providing(t, d, "fiscal.register", true), legacyTaxDE)
}

// ADR-0190 retired the builtin layout: the reader answers nobody for
// layout.shop_type:*, even for a plugin whose install persisted the value.
func TestPluginsProviding_IgnoresLayoutShopType(t *testing.T) {
	d := openProvidesDB(t)
	seedProvider(t, d, "com.example.layout", true, []string{"layout.shop_type:cafe"}, nil)
	wantIDs(t, "layout.shop_type:cafe providers", providing(t, d, "layout.shop_type:cafe", false))
	got, err := NewPluginRepo(d.DB).ProvidersForMarket(context.Background(), "layout.shop_type:cafe", false, "DE")
	if err != nil || len(got) != 0 {
		t.Fatalf("ProvidersForMarket(layout.shop_type:cafe) = %v, %v; want none, no error", got, err)
	}
}

func TestCapabilityProviderOwner_SeesLegacyProvider(t *testing.T) {
	d := openProvidesDB(t)
	ctx := context.Background()
	repo := NewPluginRepo(d.DB)
	seedProvider(t, d, legacyTaxDE, false, nil, nil)

	check := func(t *testing.T, withTx bool) {
		t.Helper()
		var tx *sql.Tx
		if withTx {
			var err error
			tx, err = d.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
		}
		id, name, found, err := repo.CapabilityProviderOwner(ctx, tx, "fiscal.register", "com.example.x")
		if err != nil || !found || id != legacyTaxDE || name != "Plugin "+legacyTaxDE {
			t.Fatalf("owner excluding com.example.x = (%q, %q, %v, %v), want (%s, Plugin %s, true, nil)", id, name, found, err, legacyTaxDE, legacyTaxDE)
		}
		if id, _, found, err := repo.CapabilityProviderOwner(ctx, tx, "fiscal.register", legacyTaxDE); err != nil || found {
			t.Fatalf("owner excluding tax-de itself = (%q, %v, %v), want not found", id, found, err)
		}
		if id, _, found, err := repo.CapabilityProviderOwner(ctx, tx, "fiscal.device", "com.example.x"); err != nil || found {
			t.Fatalf("owner of fiscal.device = (%q, %v, %v), want not found (tax-de is not a device provider)", id, found, err)
		}
	}
	t.Run("in a transaction", func(t *testing.T) { check(t, true) })
	t.Run("without a transaction", func(t *testing.T) { check(t, false) })
}

// The lowest id wins when a declared and a legacy provider both exist, as
// before the shim (ORDER BY id LIMIT 1).
func TestCapabilityProviderOwner_DeclaredAndLegacyLowestID(t *testing.T) {
	d := openProvidesDB(t)
	repo := NewPluginRepo(d.DB)
	seedProvider(t, d, legacyTaxDE, true, nil, nil)
	seedProvider(t, d, "com.example.reg", true, []string{"fiscal.register"}, nil)
	id, _, found, err := repo.CapabilityProviderOwner(context.Background(), nil, "fiscal.register", "com.other")
	if err != nil || !found || id != "com.example.reg" {
		t.Fatalf("owner = (%q, %v, %v), want com.example.reg", id, found, err)
	}
}

func TestProvidersForMarket(t *testing.T) {
	cases := []struct {
		name       string
		id         string
		active     bool
		provides   []string
		markets    []string
		activeOnly bool
		market     string
		want       []string
	}{
		{"legacy tax-de, DE", legacyTaxDE, true, nil, nil, true, "DE", []string{legacyTaxDE}},
		{"legacy tax-de, AT", legacyTaxDE, true, nil, nil, true, "AT", nil},
		{"legacy tax-de, lower-case de is not DE", legacyTaxDE, true, nil, nil, true, "de", nil},
		{"legacy tax-de disabled, active only", legacyTaxDE, false, nil, nil, true, "DE", nil},
		{"legacy tax-de disabled, installed", legacyTaxDE, false, nil, nil, false, "DE", []string{legacyTaxDE}},
		{"declared markets DE+AT, AT", "com.example.reg", true, []string{"fiscal.register"}, []string{"DE", "AT"}, true, "AT", []string{"com.example.reg"}},
		{"declared markets DE+AT, FR", "com.example.reg", true, []string{"fiscal.register"}, []string{"DE", "AT"}, true, "FR", nil},
		{"declared, no markets means every market", "com.example.reg", true, []string{"fiscal.register"}, nil, true, "FR", []string{"com.example.reg"}},
		{"declared, disabled, active only", "com.example.reg", false, []string{"fiscal.register"}, []string{"DE"}, true, "DE", nil},
		{"declared tax-de with markets, DE", legacyTaxDE, true, []string{"fiscal.register"}, []string{"DE"}, true, "DE", []string{legacyTaxDE}},
		{"another capability", "com.example.ai", true, []string{"ai"}, nil, true, "DE", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := openProvidesDB(t)
			seedProvider(t, d, c.id, c.active, c.provides, c.markets)
			got, err := NewPluginRepo(d.DB).ProvidersForMarket(context.Background(), "fiscal.register", c.activeOnly, c.market)
			if err != nil {
				t.Fatal(err)
			}
			wantIDs(t, "ProvidersForMarket(fiscal.register, "+c.market+")", got, c.want...)
		})
	}
}

// The legacy ai entry has no market: it is for every market.
func TestProvidersForMarket_LegacyAIEveryMarket(t *testing.T) {
	d := openProvidesDB(t)
	seedProvider(t, d, legacyAI, true, nil, nil)
	got, err := NewPluginRepo(d.DB).ProvidersForMarket(context.Background(), "ai", true, "GB")
	if err != nil {
		t.Fatal(err)
	}
	wantIDs(t, "ProvidersForMarket(ai, GB)", got, legacyAI)
}

// Fail closed: the caller gets the error, never an empty "nobody provides it".
func TestPluginsProviding_DBErrorIsReturned(t *testing.T) {
	d := openProvidesDB(t)
	mustExec(t, d, `DROP TABLE plugin_provides`)
	repo := NewPluginRepo(d.DB)
	if _, err := repo.PluginsProviding(context.Background(), "fiscal.register", false); err == nil {
		t.Error("PluginsProviding with plugin_provides gone returned no error")
	}
	if _, _, _, err := repo.CapabilityProviderOwner(context.Background(), nil, "fiscal.register", "x"); err == nil {
		t.Error("CapabilityProviderOwner with plugin_provides gone returned no error")
	}
	if _, err := repo.ProvidersForMarket(context.Background(), "fiscal.register", false, "DE"); err == nil {
		t.Error("ProvidersForMarket with plugin_provides gone returned no error")
	}
}
