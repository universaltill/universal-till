package pages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
)

// pluginsManagerTestDeps reuses pluginPageTestDeps' schema/deps. The real
// plugins table (from openPagesTestDB's real migrations, ut-docs#1657/#1677)
// already has the manager-page columns ListManagedPlugins reads
// (trust_level, install_state) -- this used to ALTER TABLE them in by hand.
func pluginsManagerTestDeps(t *testing.T) *common.Deps {
	t.Helper()
	t.Setenv("UT_AUTH", "off") // ut-docs#3079: the route is now permission-gated; this test is about rendering/behaviour past the gate (gate: cashier_sale_only_test.go).
	d, _ := pluginPageTestDeps(t)
	return d
}

// pluginsManagerJSON GETs /plugins and decodes the pluginsJSON payload the
// page embeds for Alpine (the <script id="plugins-data"> block) — the same
// data the per-plugin action buttons, including Docs, are driven by.
func pluginsManagerJSON(t *testing.T, mux *http.ServeMux) map[string]pluginsManagerItem {
	t.Helper()
	return pluginsManagerJSONAs(t, mux, nil)
}

// pluginsManagerJSONAs is pluginsManagerJSON for a signed-in user (UT_AUTH=on).
func pluginsManagerJSONAs(t *testing.T, mux *http.ServeMux, u *auth.User) map[string]pluginsManagerItem {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/plugins", nil)
	if u != nil {
		req = auth.WithUser(req, *u)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /plugins = %d (%s)", rec.Code, body[:min(300, len(body))])
	}

	const open = `<script id="plugins-data" type="application/json">`
	start := strings.Index(body, open)
	if start < 0 {
		t.Fatalf("plugins page missing embedded plugins-data JSON, body=%s", body[:min(600, len(body))])
	}
	rest := body[start+len(open):]
	end := strings.Index(rest, "</script>")
	if end < 0 {
		t.Fatal("plugins-data script tag not closed")
	}

	var payload struct {
		Items []pluginsManagerItem `json:"items"`
	}
	if err := json.Unmarshal([]byte(rest[:end]), &payload); err != nil {
		t.Fatalf("decode plugins-data JSON: %v (raw=%s)", err, rest[:end])
	}
	byID := make(map[string]pluginsManagerItem, len(payload.Items))
	for _, it := range payload.Items {
		byID[it.ID] = it
	}
	return byID
}

type pluginsManagerItem struct {
	ID             string `json:"id"`
	Enabled        bool   `json:"enabled"`
	DocsRoute      string `json:"docsRoute"`
	Latest         string `json:"latest"`
	HasUpdate      bool   `json:"hasUpdate"`
	VersionUnknown bool   `json:"versionUnknown"`
	Bundled        bool   `json:"bundled"`
	TrustLabel     string `json:"trustLabel"`
	TrustHint      string `json:"trustHint"`
	HasData        bool   `json:"hasData"`
	HasExports     bool   `json:"hasExports"`
	Retained       bool   `json:"retained"`
	RetainedReason string `json:"retainedReason"`
}

// getPluginsPageBody returns the rendered /plugins HTML.
func getPluginsPageBody(t *testing.T, mux *http.ServeMux) string {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/plugins", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /plugins = %d", rec.Code)
	}
	return rec.Body.String()
}

// An installed, enabled plugin with an active page entry using the reserved
// "docs" key (ADR-0037) exposes that entry's route as docsRoute, so the
// manager can show a Docs button pointing at the plugin's own in-till page.
func TestPluginsPage_DocsEntryExposesDocsRoute(t *testing.T) {
	d := pluginsManagerTestDeps(t)

	seedTestPlugin(t, d.Db, "com.x.tax", "UK VAT", "1.0.0")
	// A non-docs page entry must NOT be mistaken for documentation…
	if _, err := d.Db.Exec(`INSERT INTO plugin_entries(id,plugin_id,type,key,route,label) VALUES('e1','com.x.tax','page','dashboard','/plugin/tax-uk/dashboard','Dashboard')`); err != nil {
		t.Fatal(err)
	}
	// …only the reserved "docs" key is.
	if _, err := d.Db.Exec(`INSERT INTO plugin_entries(id,plugin_id,type,key,route,label) VALUES('e2','com.x.tax','page','docs','/plugin/tax-uk/docs','How this works')`); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	registerPluginsPage(mux, d)

	items := pluginsManagerJSON(t, mux)
	got, ok := items["com.x.tax"]
	if !ok {
		t.Fatalf("plugin com.x.tax missing from manager payload: %+v", items)
	}
	if got.DocsRoute != "/plugin/tax-uk/docs" {
		t.Errorf("docsRoute = %q, want %q", got.DocsRoute, "/plugin/tax-uk/docs")
	}
}

// A "docs" entry under a core-reserved route (ut-docs#3786) gets no Docs
// button: findPageEntry never dispatches it, so the button would open a 404.
// Covers a plugin installed before install time refused such a route
// (ut-docs#3817).
func TestPluginsPage_ReservedDocsRouteHidesDocsRoute(t *testing.T) {
	d := pluginsManagerTestDeps(t)

	seedTestPlugin(t, d.Db, "com.x.legacy", "Legacy Docs", "1.0.0")
	if _, err := d.Db.Exec(`INSERT INTO plugin_entries(id,plugin_id,type,key,route,label) VALUES('e1','com.x.legacy','page','docs','/help/vendor/guide','How this works')`); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	registerPluginsPage(mux, d)

	items := pluginsManagerJSON(t, mux)
	got, ok := items["com.x.legacy"]
	if !ok {
		t.Fatalf("plugin com.x.legacy missing from manager payload: %+v", items)
	}
	if got.DocsRoute != "" {
		t.Errorf("docsRoute = %q, want empty for a docs entry under a reserved route", got.DocsRoute)
	}
}

// A plugin with no "docs" page entry (even if it has other page entries)
// gets an empty docsRoute — the template hides the Docs button, so there is
// never a button that opens an empty page.
func TestPluginsPage_NoDocsEntryMeansEmptyDocsRoute(t *testing.T) {
	d := pluginsManagerTestDeps(t)

	seedTestPlugin(t, d.Db, "com.x.other", "Other Plugin", "2.0.0")
	if _, err := d.Db.Exec(`INSERT INTO plugin_entries(id,plugin_id,type,key,route,label) VALUES('e1','com.x.other','page','settings-page','/plugin/other/settings','Settings')`); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	registerPluginsPage(mux, d)

	items := pluginsManagerJSON(t, mux)
	got, ok := items["com.x.other"]
	if !ok {
		t.Fatalf("plugin com.x.other missing from manager payload: %+v", items)
	}
	if got.DocsRoute != "" {
		t.Errorf("docsRoute = %q, want empty for a plugin with no docs entry", got.DocsRoute)
	}
}

// An INACTIVE "docs" entry must not surface a route: ListPageEntries filters
// inactive entries server-side (plugin_entries.is_active = 1), and this
// asserts the manager page actually inherits that filtering.
func TestPluginsPage_InactiveDocsEntryHidesDocsRoute(t *testing.T) {
	d := pluginsManagerTestDeps(t)

	seedTestPlugin(t, d.Db, "com.x.tax", "UK VAT", "1.0.0")
	if _, err := d.Db.Exec(`INSERT INTO plugin_entries(id,plugin_id,type,key,route,label,is_active) VALUES('e1','com.x.tax','page','docs','/plugin/tax-uk/docs','How this works',0)`); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	registerPluginsPage(mux, d)

	items := pluginsManagerJSON(t, mux)
	got, ok := items["com.x.tax"]
	if !ok {
		t.Fatalf("plugin com.x.tax missing from manager payload: %+v", items)
	}
	if got.DocsRoute != "" {
		t.Errorf("docsRoute = %q, want empty for an inactive docs entry", got.DocsRoute)
	}
}

// A DISABLED plugin's docs entry is likewise filtered out (plugins.is_active
// = 1 in ListPageEntries): the plugin still appears in the manager (so it
// can be re-enabled) but with no docs route, since its /plugin/... route
// would 404 while disabled.
func TestPluginsPage_DisabledPluginHidesDocsRoute(t *testing.T) {
	d := pluginsManagerTestDeps(t)

	seedTestPlugin(t, d.Db, "com.x.tax", "UK VAT", "1.0.0")
	if _, err := d.Db.Exec(`UPDATE plugins SET is_active = 0 WHERE id = 'com.x.tax'`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Db.Exec(`INSERT INTO plugin_entries(id,plugin_id,type,key,route,label) VALUES('e1','com.x.tax','page','docs','/plugin/tax-uk/docs','How this works')`); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	registerPluginsPage(mux, d)

	items := pluginsManagerJSON(t, mux)
	got, ok := items["com.x.tax"]
	if !ok {
		t.Fatalf("disabled plugin com.x.tax should still be listed by the manager: %+v", items)
	}
	if got.Enabled {
		t.Fatal("fixture plugin should be disabled")
	}
	if got.DocsRoute != "" {
		t.Errorf("docsRoute = %q, want empty for a disabled plugin", got.DocsRoute)
	}
}

// withCatalog points d.CatalogRepo at a fake marketplace server returning the
// given catalog body, mirroring plugins_store_render_test.go's own wiring.
func withCatalog(t *testing.T, d *common.Deps, catalogBody string) {
	t.Helper()
	mp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(catalogBody))
	}))
	t.Cleanup(mp.Close)
	cfg := &config.MarketplaceConfig{EndpointURL: mp.URL}
	client := marketplace.NewClient(cfg)
	repo, err := marketplace.NewCatalogRepository(client, t.TempDir())
	if err != nil {
		t.Fatalf("catalog repo: %v", err)
	}
	d.CatalogRepo = repo
}

// ut-docs#2131 AC: a plugin installed via "Import from file" writes no
// plugin_install_status row (internal/data/sync_plugins_repo.go), so it can
// never resolve a catalog match through the listing mapping alone -- the
// management page used to leave latest empty forever for exactly this case,
// indistinguishable from "up to date". It must resolve via the same
// author+name fallback UpdateChecker already used.
func TestPluginsPage_FileImportedPluginResolvesUpdateViaAuthorName(t *testing.T) {
	d := pluginsManagerTestDeps(t)
	seedTestPlugin(t, d.Db, "com.x.faq", "FAQ Plugin", "1.0.0")
	if _, err := d.Db.Exec(`UPDATE plugins SET author = 'Acme Inc' WHERE id = 'com.x.faq'`); err != nil {
		t.Fatal(err)
	}
	// Deliberately no plugin_install_status row -- this is the file-import case.
	withCatalog(t, d, `{"plugins":[{"id":"listing-xyz","name":"FAQ Plugin","developer_id":"Acme Inc","version":"1.2.0"}]}`)

	mux := http.NewServeMux()
	registerPluginsPage(mux, d)

	items := pluginsManagerJSON(t, mux)
	got, ok := items["com.x.faq"]
	if !ok {
		t.Fatalf("plugin com.x.faq missing from manager payload: %+v", items)
	}
	if !got.HasUpdate {
		t.Errorf("hasUpdate = false, want true (catalog has 1.2.0 > installed 1.0.0)")
	}
	if got.Latest != "1.2.0" {
		t.Errorf("latest = %q, want %q", got.Latest, "1.2.0")
	}
	if got.VersionUnknown {
		t.Error("versionUnknown = true, want false: the author+name fallback found a real match")
	}
}

// ut-docs#2131 AC: a plugin absent from the resolved catalog data entirely
// must render as "unknown", never silently as "current" -- before this fix
// it was indistinguishable from up to date (empty latest, hasUpdate false,
// no UI signal either way).
func TestPluginsPage_UnresolvedPluginReportsVersionUnknownNotCurrent(t *testing.T) {
	d := pluginsManagerTestDeps(t)
	seedTestPlugin(t, d.Db, "com.x.ghost", "Ghost Plugin", "1.0.0")
	if _, err := d.Db.Exec(`UPDATE plugins SET author = 'Nobody' WHERE id = 'com.x.ghost'`); err != nil {
		t.Fatal(err)
	}
	// Catalog is reachable but has nothing matching this plugin by listing or
	// by author+name -- e.g. it was never published, or the snapshot's locale
	// filter excludes it.
	withCatalog(t, d, `{"plugins":[{"id":"listing-other","name":"Unrelated Plugin","developer_id":"Someone Else","version":"3.0.0"}]}`)

	mux := http.NewServeMux()
	registerPluginsPage(mux, d)

	items := pluginsManagerJSON(t, mux)
	got, ok := items["com.x.ghost"]
	if !ok {
		t.Fatalf("plugin com.x.ghost missing from manager payload: %+v", items)
	}
	if got.HasUpdate {
		t.Error("hasUpdate = true, want false: nothing in the catalog matched")
	}
	if got.Latest != "" {
		t.Errorf("latest = %q, want empty: no catalog match", got.Latest)
	}
	if !got.VersionUnknown {
		t.Error("versionUnknown = false, want true: an unresolved plugin must not look like it's current")
	}
}

// ut-docs#2131 review (Finding 2): a catalog match was found, but its
// Version is empty -- e.g. a listing the marketplace hasn't populated a
// version for yet. This must still render as "unknown", not "current":
// before this fix, hasUpdate stayed false (VersionNewer rejects an empty
// candidate) AND versionUnknown stayed false (a match was found), which is
// exactly the "latest:” presented as current" bug the issue is named
// after, reached by a second route than the one AC2's own regression test
// (above) covers.
func TestPluginsPage_MatchWithEmptyVersionReportsVersionUnknownNotCurrent(t *testing.T) {
	d := pluginsManagerTestDeps(t)
	seedTestPlugin(t, d.Db, "com.x.faq", "FAQ Plugin", "1.0.0")
	if _, err := d.Db.Exec(`UPDATE plugins SET author = 'Acme Inc' WHERE id = 'com.x.faq'`); err != nil {
		t.Fatal(err)
	}
	withCatalog(t, d, `{"plugins":[{"id":"listing-xyz","name":"FAQ Plugin","developer_id":"Acme Inc","version":""}]}`)

	mux := http.NewServeMux()
	registerPluginsPage(mux, d)

	items := pluginsManagerJSON(t, mux)
	got, ok := items["com.x.faq"]
	if !ok {
		t.Fatalf("plugin com.x.faq missing from manager payload: %+v", items)
	}
	if got.HasUpdate {
		t.Error("hasUpdate = true, want false: an empty catalog version is never a real update")
	}
	if !got.VersionUnknown {
		t.Error("versionUnknown = false, want true: a match with an empty version must not look current")
	}
}

// ut-docs#2674: /plugins reads the till's own catalog key — the one the
// store, the update checker and the scheduler share — not the UI locale.
// A ?lang= must neither fetch nor cache a locale-filtered catalog of its own.
func TestPluginsPage_ReadsTillCatalogKeyNotUILocale(t *testing.T) {
	d := pluginsManagerTestDeps(t)
	seedTestPlugin(t, d.Db, "com.x.faq", "FAQ Plugin", "1.0.0")
	var mu sync.Mutex
	var seen []string
	mp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Query().Get("locale")+"|"+r.URL.Query().Get("device_arch"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"plugins":[]}`))
	}))
	t.Cleanup(mp.Close)
	cfg := &config.MarketplaceConfig{EndpointURL: mp.URL}
	repo, err := marketplace.NewCatalogRepository(marketplace.NewClient(cfg), t.TempDir())
	if err != nil {
		t.Fatalf("catalog repo: %v", err)
	}
	d.CatalogRepo = repo

	mux := http.NewServeMux()
	registerPluginsPage(mux, d)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/plugins?lang=fa", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /plugins?lang=fa = %d", rec.Code)
	}

	locale, arch := marketplace.TillCatalogKey("") // these deps carry no Cfg
	mu.Lock()
	defer mu.Unlock()
	if len(seen) == 0 {
		t.Fatal("/plugins made no catalog request")
	}
	for _, s := range seen {
		if s != locale+"|"+arch {
			t.Errorf("/plugins requested catalog %q, want the till key %q", s, locale+"|"+arch)
		}
	}
	if _, _, err := repo.Get(locale, arch); err != nil {
		t.Errorf("till key not cached after /plugins: %v", err)
	}
	if snap, _, err := repo.Get("fa", ""); err == nil {
		t.Errorf("/plugins cached a UI-locale catalog: %+v", snap)
	}
}

// seedDocsEntryWithSlot registers a docs page entry whose content_slot is slot.
func seedDocsEntryWithSlot(t *testing.T, d *common.Deps, pluginID, slot string) {
	t.Helper()
	seedTestPlugin(t, d.Db, pluginID, "Slot Docs", "1.0.0")
	cfg := `{"content_slot":"` + slot + `"}`
	if _, err := d.Db.Exec(`INSERT INTO plugin_entries(id,plugin_id,type,key,route,label,config_json) VALUES('e1',?,'page','docs','/plugin/slotdocs/docs','How this works',?)`, pluginID, cfg); err != nil {
		t.Fatal(err)
	}
}

// A docs entry in setup.wizard.steps (no gate: its route is 403 for everyone)
// or in an unknown slot gets no Docs button: the button follows the route's
// gate so it is never shown then refused (ut-docs#3994).
func TestPluginsPage_UngatedSlotDocsEntryHidesDocsRoute_3994(t *testing.T) {
	for _, slot := range []string{"setup.wizard.steps", "nope.slot"} {
		t.Run(slot, func(t *testing.T) {
			d := pluginsManagerTestDeps(t)
			seedDocsEntryWithSlot(t, d, "com.x.slotdocs", slot)
			mux := http.NewServeMux()
			registerPluginsPage(mux, d)
			got, ok := pluginsManagerJSON(t, mux)["com.x.slotdocs"]
			if !ok {
				t.Fatal("plugin com.x.slotdocs missing from manager payload")
			}
			if got.DocsRoute != "" {
				t.Errorf("docsRoute = %q, want empty for a docs entry in slot %q", got.DocsRoute, slot)
			}
		})
	}
}

// A docs entry in a gated slot shows its button only to a viewer the slot's
// host-page gate lets through (ut-docs#3994).
func TestPluginsPage_GatedSlotDocsEntryFollowsRoleGate_3994(t *testing.T) {
	d := pluginsManagerTestDeps(t)
	t.Setenv("UT_AUTH", "on")
	d.AuthSvc = auth.NewService(d.Db)
	seedDocsEntryWithSlot(t, d, "com.x.slotdocs", "reports.panels")
	const mgmtOnly, both = "c_01j9z3k4m5n6p7q8r9s0t1v2w6", "c_01j9z3k4m5n6p7q8r9s0t1v2w7"
	for role, actions := range map[string][]string{mgmtOnly: {"plugin_management"}, both: {"plugin_management", "reports"}} {
		if _, err := d.Db.Exec(`INSERT INTO roles (role, label, origin) VALUES (?, ?, 'cloud')`, role, role); err != nil {
			t.Fatal(err)
		}
		for _, a := range actions {
			if _, err := d.Db.Exec(`INSERT INTO role_permissions (role, action, granted) VALUES (?, ?, 1)`, role, a); err != nil {
				t.Fatal(err)
			}
		}
	}
	mux := http.NewServeMux()
	registerPluginsPage(mux, d)
	for _, tc := range []struct {
		name string
		u    auth.User
		want string
	}{
		{"plugin_management without reports", auth.User{ID: "u1", Role: mgmtOnly}, ""},
		{"plugin_management and reports", auth.User{ID: "u2", Role: both}, "/plugin/slotdocs/docs"},
		{"admin", auth.User{ID: "a1", Role: "admin"}, "/plugin/slotdocs/docs"},
	} {
		u := tc.u
		got, ok := pluginsManagerJSONAs(t, mux, &u)["com.x.slotdocs"]
		if !ok {
			t.Fatalf("%s: plugin missing from manager payload", tc.name)
		}
		if got.DocsRoute != tc.want {
			t.Errorf("%s: docsRoute = %q, want %q", tc.name, got.DocsRoute, tc.want)
		}
	}
}

// ut-docs#6554: the card tag is a translated label, never the raw DB word.
func TestPluginsPage_TrustTagIsTranslatedLabel_6554(t *testing.T) {
	d := pluginsManagerTestDeps(t)
	cases := []struct{ id, level, key string }{
		{"com.x.untrusted", "untrusted", "unverified"},
		{"com.x.trusted", "trusted", "verified"},
		{"com.x.verified", "verified", "local"},
		{"com.x.system", "system", "official"},
		{"com.x.revoked", "revoked", "revoked"},
		{"com.x.weird", "weird", "unverified"},
	}
	for _, c := range cases {
		seedTestPlugin(t, d.Db, c.id, c.id, "1.0.0")
		if _, err := d.Db.Exec(`UPDATE plugins SET trust_level = ? WHERE id = ?`, c.level, c.id); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	registerPluginsPage(mux, d)
	items := pluginsManagerJSON(t, mux)
	for _, c := range cases {
		got, ok := items[c.id]
		if !ok {
			t.Fatalf("%s missing from payload", c.id)
		}
		wantLabel := httpx.T("en", "plugins.trust."+c.key)
		wantHint := httpx.T("en", "plugins.trust."+c.key+"_hint")
		if got.TrustLabel != wantLabel || got.TrustHint != wantHint || wantLabel == "" || strings.HasPrefix(wantLabel, "plugins.") {
			t.Errorf("%s (%s): label=%q hint=%q, want %q / %q", c.id, c.level, got.TrustLabel, got.TrustHint, wantLabel, wantHint)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/plugins", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, `x-text="p.trustLabel"`) || strings.Contains(body, `x-text="p.trust"`) {
		t.Error("card tag must render p.trustLabel, not the raw p.trust")
	}
}

func TestInstalledTrustKeys(t *testing.T) {
	cases := map[string]string{
		"system": "plugins.trust.official", " System ": "plugins.trust.unverified",
		"trusted": "plugins.trust.verified", "verified": "plugins.trust.local",
		"revoked": "plugins.trust.revoked", "untrusted": "plugins.trust.unverified",
		"": "plugins.trust.unverified", "official": "plugins.trust.unverified",
	}
	for in, want := range cases {
		label, hint := installedTrustKeys(in)
		if label != want || hint != want+"_hint" {
			t.Errorf("installedTrustKeys(%q) = %q,%q want %q", in, label, hint, want)
		}
	}
}
