package pages

// /admin tree page (ut-docs#2008): the Menu launcher's single gated
// "Administration" tile opens this page, replacing ut-docs#1959's group
// heading on the flat /menu grid with a dedicated page grouping the same
// six destinations into three domain clusters. These tests cover the
// handler's own 403 gate (independent of whether the tile that leads here
// is itself hidden), the grouped-and-filtered render for partial and full
// access, and visibleAdminEntries/the "administration" predicate directly.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/settings"
	"github.com/universaltill/universal-till/internal/uislot"
)

// installLayoutAmendments installs a throwaway `layout` plugin carrying the
// given Menu-slot amendments and reloads dp's plugin manager so
// d.MenuAmendmentsSnapshot() (and so uislot.Resolve, and so
// visibleAdminEntries/registerMenu) actually picks them up — same
// mechanism as menu_layout_settings_test.go's installBuiltinLayout, just
// generic over the amendments rather than one hardcoded pair.
func installLayoutAmendments(t *testing.T, dp *common.Deps, amendments ...map[string]any) {
	t.Helper()
	amendmentsAny := make([]any, len(amendments))
	for i, a := range amendments {
		amendmentsAny[i] = a
	}
	m := &plugins.Manifest{
		ID: "com.example.test-layout-2008", Name: "Test layout", Version: "1.0.0", Runtime: "none", CanonicalType: "layout",
		Entries: []plugins.ManifestEntry{{Type: "layout", Key: "menu", Label: "Test", Config: map[string]any{
			"slot": "menu", "amendments": amendmentsAny,
		}}},
	}
	if err := plugins.PersistManifest(t.Context(), dp.Db, m, plugins.InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := dp.ReloadPlugins(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// newAdminPageTestDeps mirrors newMenuPageTestDeps (menu_page_test.go) but
// also sets AuthSvc (real role_permissions lookups via canPerform, not just
// the UT_AUTH=off escape hatch) and registers registerAdmin alongside
// registerMenu — several tests here check the two surfaces stay in step.
func newAdminPageTestDeps(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	chdirRoot(t)
	i18n, err := config.NewI18n(filepath.Join("web", "locales"), "en")
	if err != nil {
		t.Fatalf("load i18n: %v", err)
	}
	httpx.InitI18n(i18n, "en")

	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })

	cfg := &config.Config{Theme: "default", Locales: config.Locales{Currency: "GBP", TaxRateBP: 2000}}
	pm, err := plugins.Init(t.Context(), cfg, db)
	if err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	state := common.LoadState(t.Context(), settings.NewStore(db), cfg)
	dp := &common.Deps{
		Cfg:      cfg,
		Db:       db,
		State:    state,
		Pm:       pm,
		Settings: settings.NewStore(db),
		AuthSvc:  auth.NewService(db),
	}
	mux := http.NewServeMux()
	registerMenu(mux, dp)
	registerAdmin(mux, dp)
	return mux, dp
}

func getAdmin(t *testing.T, mux *http.ServeMux, u *auth.User) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	if u != nil {
		req = auth.WithUser(req, *u)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// newAdminPageTestDepsWithLocations is newAdminPageTestDeps plus
// registerLocations on the SAME mux — needed for the deep-link/arrival test
// below, which asserts the panel actually embeds a real destination's own
// content (not just admin_page.go's own fallback error card for an
// unregistered route).
func newAdminPageTestDepsWithLocations(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	mux, dp := newAdminPageTestDeps(t)
	registerLocations(mux, dp)
	return mux, dp
}

// adminGroupHeading and adminPageTitle wrap the tag around the translated
// text, not just the bare translated string: a bare
// strings.Contains(body, httpx.T("en", key)) is a tautology whenever a
// SIBLING element's own text happens to contain the same word (found in
// review, ut-docs#2008) -- "admin.group.fiscal"="Fiscal" also matches
// fiscalregister.title's row text "Fiscal register (Germany)", and
// "admin.group.locations"="Locations" is IDENTICAL to locations.title's own
// row text. Both would leave a deleted <h2> heading undetected. Requiring
// the exact tag wrapper only matches the actual heading element.
func adminGroupHeading(key string) string {
	return "<h2>" + httpx.T("en", key) + "</h2>"
}

func adminPageTitle() string {
	return "<h1>" + httpx.T("en", "menu.group.administration")
}

// A direct hit on /admin with no session at all must 403 -- this is the
// "reaching /admin directly by URL" case the AC calls out explicitly, not
// just "the tile is hidden".
func TestAdminPage_ForbiddenWithNoSession(t *testing.T) {
	mux, _ := newAdminPageTestDeps(t)
	rec := getAdmin(t, mux, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("GET /admin with no session = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	// ut-docs#1458's fix (country_settings_page_test.go's own precedent):
	// the 403 must still render the full layout, not a bare rail-less body.
	if !strings.Contains(rec.Body.String(), `class="nav"`) {
		t.Fatalf("403 on GET /admin has no nav rail:\n%s", rec.Body.String())
	}
}

// A cashier role (a real session, none of the six actions granted) must
// also 403 -- not just "no session at all".
func TestAdminPage_ForbiddenForCashierRole(t *testing.T) {
	mux, _ := newAdminPageTestDeps(t)
	cashier := auth.User{ID: "c1", Role: "cashier", DisplayName: "Cash"}
	rec := getAdmin(t, mux, &cashier)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cashier GET /admin = %d, want 403: %s", rec.Code, rec.Body.String())
	}
}

// A cashier on a FULLY configured DE till with the German tax plugin
// active must still 403 on /admin directly -- the exact "a §146a surface
// must not become reachable to an unprivileged operator" shape
// menu_page_test.go's TestMenuPage_FiscalRegisterTileStaysManagerGatedFor-
// Cashier already pins at the tile-visibility layer; this pins it at the
// route itself, which is the layer that actually matters for a direct hit.
func TestAdminPage_ForbiddenForCashierEvenOnFullyConfiguredDETill(t *testing.T) {
	mux, dp := newAdminPageTestDeps(t)
	dp.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	seedActiveTaxDePlugin(t, dp.Db)
	cashier := auth.User{ID: "c1", Role: "cashier", DisplayName: "Cash"}
	rec := getAdmin(t, mux, &cashier)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cashier GET /admin on a fully-configured DE till = %d, want 403: %s", rec.Code, rec.Body.String())
	}
}

// Same UT_AUTH=off escape hatch every other admin page gets (canPerform's
// auth.Disabled branch) -- dev/CI tooling must reach /admin with no session.
func TestAdminPage_ReachableUnderAuthOff(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newAdminPageTestDeps(t)
	rec := getAdmin(t, mux, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin under UT_AUTH=off = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

// A viewer with a REAL partial grant (manager role, "settings" granted but
// "stock_location_management" revoked, no country configured) sees only
// the Localization cluster -- Locations is skipped (nothing visible in it),
// Fiscal is skipped (nothing visible in it either, no country set). Proves
// adminGroupsFor's "skip an empty cluster" rule and visibleAdminEntries'
// per-entry gating with a REAL role_permissions row, not the UT_AUTH=off
// escape hatch every other test here otherwise leans on.
func TestAdminPage_PartialPermissionsRendersOnlyTheVisibleCluster(t *testing.T) {
	mux, dp := newAdminPageTestDeps(t)
	if err := data.NewAuthRepo(dp.Db).SetRolePermission(t.Context(), nil, "manager", "stock_location_management", false); err != nil {
		t.Fatalf("revoke stock_location_management: %v", err)
	}
	mgr := auth.User{ID: "m1", Role: "manager", DisplayName: "Mgr"}

	rec := getAdmin(t, mux, &mgr)
	if rec.Code != http.StatusOK {
		t.Fatalf("manager GET /admin = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `href="/translations"`) || !strings.Contains(body, `href="/country-settings"`) {
		t.Fatalf("expected the Localization cluster's two entries, got: %s", body)
	}
	if strings.Contains(body, `href="/locations"`) || strings.Contains(body, `href="/registers"`) {
		t.Fatalf("expected the Locations cluster entries hidden (stock_location_management revoked), got: %s", body)
	}
	if strings.Contains(body, `href="/fiscal-register"`) || strings.Contains(body, `href="/fiscal-device"`) {
		t.Fatalf("expected the Fiscal cluster hidden (no country configured), got: %s", body)
	}
	if !strings.Contains(body, adminGroupHeading("admin.group.localization")) {
		t.Errorf("expected the Localization heading rendered through T, got: %s", body)
	}
	if strings.Contains(body, adminGroupHeading("admin.group.locations")) {
		t.Errorf("expected no Locations heading when that cluster is empty, got: %s", body)
	}
	if strings.Contains(body, adminGroupHeading("admin.group.fiscal")) {
		t.Errorf("expected no Fiscal heading when that cluster is empty, got: %s", body)
	}
}

// ut-docs#1084's plugin-not-just-country requirement, now proven at the
// surface that actually renders this destination.
func TestAdminPage_FiscalClusterRequiresPluginNotJustCountry(t *testing.T) {
	mux, dp := newAdminPageTestDeps(t)
	t.Setenv("UT_AUTH", "off")
	dp.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })

	body := getAdmin(t, mux, nil).Body.String()
	if strings.Contains(body, `href="/fiscal-register"`) {
		t.Fatalf("expected no fiscal-register entry for DE with no plugin installed, got: %s", body)
	}
	if strings.Contains(body, adminGroupHeading("admin.group.fiscal")) {
		t.Fatalf("expected no Fiscal heading for DE with no plugin installed, got: %s", body)
	}

	seedActiveTaxDePlugin(t, dp.Db)
	body = getAdmin(t, mux, nil).Body.String()
	if !strings.Contains(body, adminGroupHeading("admin.group.fiscal")) {
		t.Fatalf("expected the Fiscal heading once DE + plugin active, got: %s", body)
	}
	if !strings.Contains(body, `href="/fiscal-register"`) {
		t.Fatalf("expected the fiscal-register entry once DE + plugin active, got: %s", body)
	}
	if strings.Contains(body, `href="/fiscal-device"`) {
		t.Fatalf("expected no fiscal-device entry on a DE-only till, got: %s", body)
	}
}

// The gate checks is_active, not merely row existence (ut-docs#531).
func TestAdminPage_FiscalClusterHiddenWhenPluginDisabled(t *testing.T) {
	mux, dp := newAdminPageTestDeps(t)
	t.Setenv("UT_AUTH", "off")
	dp.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	seedDisabledTaxDePlugin(t, dp.Db)

	body := getAdmin(t, mux, nil).Body.String()
	if strings.Contains(body, `href="/fiscal-register"`) {
		t.Fatalf("expected no fiscal-register entry for DE with the plugin installed but disabled, got: %s", body)
	}
}

// A non-DE shop must never see the entry even with the plugin installed.
func TestAdminPage_FiscalClusterHiddenOutsideGermanyEvenWithPlugin(t *testing.T) {
	mux, dp := newAdminPageTestDeps(t)
	t.Setenv("UT_AUTH", "off")
	seedActiveTaxDePlugin(t, dp.Db)

	body := getAdmin(t, mux, nil).Body.String()
	if strings.Contains(body, `href="/fiscal-register"`) {
		t.Fatalf("expected no fiscal-register entry outside Germany even with the plugin active, got: %s", body)
	}
	// The other two clusters are still visible under UT_AUTH=off with no
	// country set -- confirms the page rendered for real, not a false pass
	// from an unrelated 403/empty page.
	if !strings.Contains(body, `href="/translations"`) {
		t.Fatalf("expected a real rendered page (Localization cluster present), got: %s", body)
	}
}

// ut-docs#1208 widened fiscal.RequiresHardGate to also cover Turkey -- this
// entry's gate must stay an explicit country=="DE" check, or a TR shop
// would wrongly see Germany's fiscal-register entry just because it has
// the (unrelated) German tax plugin active.
func TestAdminPage_FiscalClusterHiddenForTurkeyEvenWithGermanPluginActive(t *testing.T) {
	mux, dp := newAdminPageTestDeps(t)
	t.Setenv("UT_AUTH", "off")
	seedActiveTaxDePlugin(t, dp.Db)
	if err := settings.NewStore(dp.Db).Set(t.Context(), "store.country", "TR"); err != nil {
		t.Fatalf("set store.country: %v", err)
	}
	dp.State = common.LoadState(t.Context(), settings.NewStore(dp.Db), dp.Cfg)

	body := getAdmin(t, mux, nil).Body.String()
	if strings.Contains(body, `href="/fiscal-register"`) {
		t.Fatalf("expected no fiscal-register entry for TR even with the German plugin active, got: %s", body)
	}
	if strings.Contains(body, `href="/fiscal-device"`) {
		t.Fatalf("expected no fiscal-device entry either (the Turkish plugin was never installed), got: %s", body)
	}
}

// The Turkish fiscal-device entry follows the German one's rule: country
// AND plugin installed+active, never country alone -- moved here from
// fiscal_device_page_test.go's own TestMenuPage_FiscalDeviceTileRequires-
// TurkeyAndPlugin (ut-docs#2008: this is the surface that governs it now).
func TestAdminPage_FiscalClusterRequiresTurkeyAndPlugin(t *testing.T) {
	mux, dp := newAdminPageTestDeps(t)
	t.Setenv("UT_AUTH", "off")
	dp.UpdateState(func(s *common.RuntimeState) { s.Country = "TR" })

	body := getAdmin(t, mux, nil).Body.String()
	if strings.Contains(body, `href="/fiscal-device"`) {
		t.Fatalf("expected no fiscal-device entry for TR with no plugin, got: %s", body)
	}

	seedActiveTaxTrPlugin(t, dp.Db, true)
	body = getAdmin(t, mux, nil).Body.String()
	if !strings.Contains(body, `href="/fiscal-device"`) {
		t.Fatalf("expected the fiscal-device entry once TR + plugin active, got: %s", body)
	}
	if strings.Contains(body, `href="/fiscal-register"`) {
		t.Fatalf("expected no fiscal-register entry on a TR-only till, got: %s", body)
	}

	dp.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	body = getAdmin(t, mux, nil).Body.String()
	if strings.Contains(body, `href="/fiscal-device"`) {
		t.Fatal("fiscal-device entry must be Turkey-only")
	}
}

// Full access (manager, DE + active German plugin, TR settings ALSO
// simulated is impossible on one shop -- so this proves the TR half
// separately from the DE half above) renders the Locations and
// Localization clusters plus Fiscal with exactly the one entry the
// configured country/plugin pair unlocks -- i.e. all three clusters that
// end up non-empty for this exact configuration, none skipped.
func TestAdminPage_AllNonEmptyClustersRenderForFullAccessDETill(t *testing.T) {
	mux, dp := newAdminPageTestDeps(t)
	t.Setenv("UT_AUTH", "off")
	dp.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	seedActiveTaxDePlugin(t, dp.Db)

	body := getAdmin(t, mux, nil).Body.String()
	for _, want := range []string{"admin.group.fiscal", "admin.group.locations", "admin.group.localization"} {
		if !strings.Contains(body, adminGroupHeading(want)) {
			t.Errorf("expected the %s heading rendered, got: %s", want, body)
		}
	}
	for _, href := range []string{"/fiscal-register", "/locations", "/registers", "/translations", "/country-settings"} {
		if !strings.Contains(body, `href="`+href+`"`) {
			t.Errorf("expected an entry for %s, got: %s", href, body)
		}
	}
	if strings.Contains(body, `href="/fiscal-device"`) {
		t.Errorf("expected no fiscal-device entry on a DE-only till, got: %s", body)
	}
	// Page title through T -- not a hardcoded literal. Tag-wrapped
	// (adminPageTitle), not a bare substring: admin_page.go also passes
	// "title": "Administration" as a hardcoded literal consumed by
	// <title> in the base layout, so a bare Contains(body, "Administration")
	// passes even with the <h1> deleted.
	if !strings.Contains(body, adminPageTitle()) {
		t.Errorf("expected the page title rendered through T, got: %s", body)
	}
	// ut-docs#2166: the in-content back-to-menu button ut-docs#2116 added
	// is gone (product owner: redundant with the nav rail). The "can
	// still get back" guarantee now rests on the rail's own Menu entry
	// (nav.html, rendered on every page via base.html) -- assert its
	// stable data-testid specifically, not a bare href="/menu" substring,
	// since that would also match a since-removed in-content button and
	// silently stop testing what it claims to.
	if !strings.Contains(body, `data-testid="nav-menu"`) {
		t.Errorf("expected the nav rail's Menu entry (data-testid=\"nav-menu\"), got: %s", body)
	}
}

// ut-docs#2008's explicit tile<->page parity requirement: the Menu
// launcher's own "administration" predicate and this handler's 403 gate
// must agree -- if one says visible the other must say reachable. Two
// separate tests, not one with t.Setenv("UT_AUTH", "off") toggled
// mid-test: UT_AUTH is read once by canPerform's os.Getenv call per
// request and t.Setenv cannot be "unset" partway through a single test, so
// the manager-parity and cashier-parity halves need their own deps/test
// functions to each get a clean environment.
func TestAdminPage_TileVisibilityMatchesPageReachabilityUnderAuthOff(t *testing.T) {
	mux, _ := newAdminPageTestDeps(t)
	t.Setenv("UT_AUTH", "off")

	menuBody := getMenu(t, mux)
	adminCode := getAdmin(t, mux, nil).Code
	if strings.Contains(menuBody, `href="/admin"`) != (adminCode == http.StatusOK) {
		t.Fatalf("tile-visible=%v but /admin status=%d — must agree", strings.Contains(menuBody, `href="/admin"`), adminCode)
	}
}

func TestAdminPage_TileVisibilityMatchesPageReachabilityForCashier(t *testing.T) {
	mux, _ := newAdminPageTestDeps(t)
	// Deliberately NO t.Setenv("UT_AUTH", "off") -- canPerform's
	// auth.Disabled branch would short-circuit every check to true
	// regardless of the session below, defeating the point of this test.
	cashier := auth.User{ID: "c1", Role: "cashier"}
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/menu", nil), cashier)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	menuBody := rec.Body.String()
	adminCode := getAdmin(t, mux, &cashier).Code
	if strings.Contains(menuBody, `href="/admin"`) {
		t.Fatalf("expected the /admin tile hidden for a cashier, got: %s", menuBody)
	}
	if adminCode != http.StatusForbidden {
		t.Fatalf("expected /admin to 403 for the same cashier, got %d", adminCode)
	}
}

// Unit-level coverage for visibleAdminEntries and the "administration"
// predicate directly, independent of HTTP rendering.
func TestVisibleAdminEntries_NoPermissions(t *testing.T) {
	_, dp := newAdminPageTestDeps(t)
	req := httptest.NewRequest(http.MethodGet, "/admin", nil) // no session, UT_AUTH unset
	got := visibleAdminEntries(dp, req)
	if len(got) != 0 {
		t.Fatalf("expected zero visible admin entries for an unauthenticated request, got %v", got)
	}
	vis := &menuVisibility{d: dp, r: req}
	if vis.visible("administration") {
		t.Fatalf("expected the administration predicate false when nothing is visible")
	}
}

func TestVisibleAdminEntries_PartialPermissionsSubset(t *testing.T) {
	_, dp := newAdminPageTestDeps(t)
	if err := data.NewAuthRepo(dp.Db).SetRolePermission(t.Context(), nil, "manager", "stock_location_management", false); err != nil {
		t.Fatalf("revoke stock_location_management: %v", err)
	}
	mgr := auth.User{ID: "m1", Role: "manager"}
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/admin", nil), mgr)

	got := visibleAdminEntries(dp, req)
	gotKeys := make(map[string]bool, len(got))
	for _, e := range got {
		gotKeys[e.Key] = true
	}
	wantVisible := []string{"/translations", "/country-settings"}
	wantHidden := []string{"/locations", "/registers", "/fiscal-register", "/fiscal-device"}
	for _, k := range wantVisible {
		if !gotKeys[k] {
			t.Errorf("expected %s visible for a manager with settings granted, got %v", k, gotKeys)
		}
	}
	for _, k := range wantHidden {
		if gotKeys[k] {
			t.Errorf("expected %s hidden (stock_location_management revoked / no fiscal country configured), got %v", k, gotKeys)
		}
	}
	if len(got) != len(wantVisible) {
		t.Errorf("expected exactly %d visible entries, got %d: %v", len(wantVisible), len(got), got)
	}
	vis := &menuVisibility{d: dp, r: req}
	if !vis.visible("administration") {
		t.Fatalf("expected the administration predicate true when a subset is visible")
	}
}

// Static-coverage counterpart to adminGroupsFor's own catch-all: today's
// six core entries should each land in exactly one of the three NAMED
// clusters, not the "Other" fallback — this test would catch a typo'd key
// in adminGroupOrder (e.g. a copy-paste leaving "/locaions") that would
// otherwise silently dump an entry into "Other" instead of its intended
// cluster, with every other test in this file still green (they check
// href presence, not which cluster a row landed under).
func TestAdminGroupsFor_EveryCoreAdministrationEntryClaimedByExactlyOneNamedCluster(t *testing.T) {
	claimed := make(map[string]int)
	for _, g := range adminGroupOrder {
		for _, k := range g.keys {
			claimed[k]++
		}
	}
	for _, e := range uislot.CoreMenu {
		if e.Group != "menu.group.administration" {
			continue
		}
		if claimed[e.Key] != 1 {
			t.Errorf("CoreMenu entry %s carries Group %q but adminGroupOrder's named clusters claim it %d times (want exactly 1)", e.Key, e.Group, claimed[e.Key])
		}
	}
}

// ut-docs#2008, found in review: visibleAdminEntries used to read raw
// uislot.CoreMenu instead of the plugin-amended uislot.Resolve output
// registerMenu itself builds, so a `layout` plugin's hide amendment on one
// of the six became a no-op on /admin (it still listed the entry) even
// though it correctly disappeared from /menu.
func TestAdminPage_HideAmendmentRemovesEntryFromAdminTreeToo(t *testing.T) {
	mux, dp := newAdminPageTestDeps(t)
	t.Setenv("UT_AUTH", "off")
	installLayoutAmendments(t, dp, map[string]any{"key": "/locations", "hide": true})

	body := getAdmin(t, mux, nil).Body.String()
	if strings.Contains(body, `href="/locations"`) {
		t.Fatalf("expected /locations hidden by the layout plugin to also be absent from /admin, got: %s", body)
	}
	if !strings.Contains(body, `href="/registers"`) {
		t.Fatalf("expected the sibling /registers entry still visible (only /locations was hidden), got: %s", body)
	}
}

// ut-docs#2008, found in review: regrouping some OTHER core entry INTO
// "menu.group.administration" (a supported, validated amendment — ADR-0088
// Decision F) used to vanish from BOTH surfaces — menu_page.go's /menu
// skip filter keys on the RESOLVED Group so it correctly left the flat
// grid, but the raw-CoreMenu read in visibleAdminEntries never saw the
// amended Group so it never entered the tree either. Also exercises
// adminGroupsFor's "Other" catch-all: /users is not one of the three named
// clusters' keys.
func TestAdminPage_RegroupIntoAdministrationMovesEntryFromMenuToAdminTree(t *testing.T) {
	mux, dp := newAdminPageTestDeps(t)
	t.Setenv("UT_AUTH", "off")
	installLayoutAmendments(t, dp, map[string]any{"key": "/users", "group": "menu.group.administration"})

	menuBody := getMenu(t, mux)
	if strings.Contains(menuBody, `href="/users"`) {
		t.Fatalf("expected /users regrouped into Administration to leave the flat /menu grid, got: %s", menuBody)
	}
	adminBody := getAdmin(t, mux, nil).Body.String()
	if !strings.Contains(adminBody, `href="/users"`) {
		t.Fatalf("expected /users regrouped into Administration to appear inside /admin (via the 'Other' catch-all), got: %s", adminBody)
	}
	if !strings.Contains(adminBody, adminGroupHeading("admin.group.other")) {
		t.Fatalf("expected the 'Other' cluster heading for an entry no named cluster claims, got: %s", adminBody)
	}
}

// ut-docs#2139, found in review: a row a `layout` plugin regroups INTO
// Administration (landing in adminGroupsFor's "Other" catch-all, exercised
// above) must NOT get the hx-get/hx-target/hx-push-url wiring the six real
// destinations get — that entry's own route has no writeAdminTreeOOB-wired
// handler, so an hx-get to it returns a whole standalone HTML document,
// which htmx would swap wholesale into #admin-panel. Only a
// FragmentCapable row may carry hx-get; the "Other" row must stay a plain
// <a href> real navigation, exactly as it behaved before ut-docs#2116.
func TestAdminPage_OtherClusterRowIsPlainNavigationNotFragmentSwap(t *testing.T) {
	mux, dp := newAdminPageTestDeps(t)
	t.Setenv("UT_AUTH", "off")
	installLayoutAmendments(t, dp, map[string]any{"key": "/users", "group": "menu.group.administration"})

	body := getAdmin(t, mux, nil).Body.String()
	idx := strings.Index(body, `href="/users"`)
	if idx < 0 {
		t.Fatalf("expected the regrouped /users row present, got: %s", body)
	}
	tagStart := strings.LastIndex(body[:idx], "<a ")
	tagEnd := strings.Index(body[tagStart:], ">") + tagStart
	row := body[tagStart:tagEnd]
	if strings.Contains(row, "hx-get") || strings.Contains(row, "hx-target") || strings.Contains(row, "hx-push-url") {
		t.Errorf("expected the Other-cluster /users row to stay a plain <a href> with no htmx wiring, got: %s", row)
	}
}

// ut-docs#2008, found in review: regrouping one of the six OUT of
// "menu.group.administration" used to duplicate it — back on the flat grid
// (resolved Group no longer matched registerMenu's skip) AND still inside
// /admin (the raw-CoreMenu read's original Group still matched there).
func TestAdminPage_RegroupOutOfAdministrationMovesEntryToMenuGridNotBoth(t *testing.T) {
	mux, dp := newAdminPageTestDeps(t)
	t.Setenv("UT_AUTH", "off")
	// ParseMenuAmendments refuses an empty-string Group ("field group must
	// be a non-empty string" -- there is no amendment-level "clear the
	// group" value), so "regroup OUT of Administration" means "regroup
	// into some OTHER real group", not "back to no group" -- any
	// non-empty, non-"menu.group.administration" value exercises the same
	// code path.
	installLayoutAmendments(t, dp, map[string]any{"key": "/translations", "group": "menu.group.custom-test-group"})

	menuBody := getMenu(t, mux)
	if !strings.Contains(menuBody, `href="/translations"`) {
		t.Fatalf("expected /translations regrouped OUT of Administration to appear on the flat /menu grid, got: %s", menuBody)
	}
	adminBody := getAdmin(t, mux, nil).Body.String()
	if strings.Contains(adminBody, `href="/translations"`) {
		t.Fatalf("expected /translations regrouped OUT of Administration to no longer also appear inside /admin, got: %s", adminBody)
	}
	// /country-settings (untouched) must still be there -- proves the page
	// rendered for real, not a false pass from an empty/403 page.
	if !strings.Contains(adminBody, `href="/country-settings"`) {
		t.Fatalf("expected the untouched Localization sibling still visible, got: %s", adminBody)
	}
}

// ut-docs#2008, found in review: /admin is uislot.ProtectedMenuKeys, and
// protected keys stay re-groupable by design (only hide/relabel/re-icon
// are refused for them) -- so a plugin amending {"key":"/admin",
// "group":"menu.group.administration"} is otherwise valid. Without the
// explicit Key=="/admin" guard in visibleAdminEntries, that amendment would
// make /admin a member of the very set the "administration" VisibleIf
// predicate computes from calling visibleAdminEntries again -- unbounded
// recursion, a stack-overflow crash on every /menu and /admin request, not
// a mere display glitch. This test would crash the test binary (not just
// fail cleanly) if that guard were ever removed.
func TestVisibleAdminEntries_ExcludesAdminItselfEvenIfRegroupedIntoItsOwnGroup(t *testing.T) {
	_, dp := newAdminPageTestDeps(t)
	t.Setenv("UT_AUTH", "off")
	installLayoutAmendments(t, dp, map[string]any{"key": "/admin", "group": "menu.group.administration"})

	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	got := visibleAdminEntries(dp, req)
	for _, e := range got {
		if e.Key == "/admin" {
			t.Fatalf("visibleAdminEntries must never include /admin itself, even when regrouped into its own group; got %v", got)
		}
	}
	if len(got) == 0 {
		t.Fatalf("expected the normal admin entries still visible under UT_AUTH=off, got none")
	}
}

// ut-docs#2116: /admin's tree became the same two-pane master-detail shell
// /items already uses (ut-docs#1950) — a bare (non-htmx) GET /admin must
// embed the first visible group's first entry's own content into the
// panel, with the tree showing that SAME entry is-current on the very
// first load. This is the "deep link/arrival" half of the AC (mirrors
// items_page.go's own "the right panel is never empty on arrival"
// guarantee) — the click-driven OOB-swap half is covered by each of the
// six destination pages' own TestXxxPage_HXRequestReturnsContentFragment-
// WithOOBAdminTree test.
//
// No country configured, so the Fiscal cluster is empty and Locations is
// the first non-empty cluster (adminGroupOrder) — /locations is registered
// on this test's own mux (newAdminPageTestDepsWithLocations) specifically
// so the embed sub-request resolves to real content instead of
// embedAdminSection's fallback error card.
func TestAdminPage_BareGetEmbedsFirstVisibleEntryAndMarksItCurrent(t *testing.T) {
	mux, _ := newAdminPageTestDepsWithLocations(t)
	t.Setenv("UT_AUTH", "off")

	rec := getAdmin(t, mux, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	panelStart := strings.Index(body, `id="admin-panel"`)
	if panelStart < 0 {
		t.Fatalf("expected the #admin-panel wrapper, got: %s", body)
	}
	panel := body[panelStart:]
	// The embedded /locations page's own content actually landed in the
	// panel — its own page title, translated through T — not a fallback
	// error card (embedAdminSection's non-200 fallback).
	wantTitle := "<h1>" + httpx.T("en", "locations.title")
	if !strings.Contains(panel, wantTitle) {
		t.Fatalf("expected /locations' own content embedded in the panel, got: %s", panel)
	}
	// The tree itself marks /locations is-current on arrival, not just
	// after a click — checked on the tree markup that precedes the panel
	// in document order.
	treeStart := strings.Index(body, `class="admin-tree"`)
	if treeStart < 0 || treeStart > panelStart {
		t.Fatalf("expected the admin tree to render before the panel: %s", body)
	}
	tree := body[treeStart:panelStart]
	idx := strings.Index(tree, `href="/locations"`)
	if idx < 0 {
		t.Fatalf("tree missing the /locations row: %s", tree)
	}
	tagStart := strings.LastIndex(tree[:idx], "<a ")
	tagEnd := strings.Index(tree[tagStart:], ">") + tagStart
	if !strings.Contains(tree[tagStart:tagEnd], "is-current") {
		t.Errorf("the /locations row is not marked is-current on arrival: %s", tree[tagStart:tagEnd])
	}
}

// Independent review of ut-docs#2116: pins the exact regression the
// ut-docs#1950 review already found once on /items — the embedded
// destination's OWN out-of-band tree copy landing inside the panel, so a
// bare GET /admin emits a duplicate id="admin-tree" and paints the whole
// tree a second time inside the right pane. admin_page.go's
// adminEmbedHeader/isAdminEmbed check in writeAdminTreeOOB is what
// prevents it; nothing pinned that it stays prevented, and the embed
// header is exactly the kind of plumbing a later refactor drops silently.
func TestAdminPage_BareGetRendersTheTreeExactlyOnce(t *testing.T) {
	mux, _ := newAdminPageTestDepsWithLocations(t)
	t.Setenv("UT_AUTH", "off")

	rec := getAdmin(t, mux, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if n := strings.Count(body, `id="admin-tree"`); n != 1 {
		t.Errorf(`bare GET /admin rendered id="admin-tree" %d time(s), want exactly 1 — the embedded destination must not append its own OOB tree copy`, n)
	}
	// The same thing said the other way round: a full page load has no
	// element to swap out of band, so it must carry no OOB marker at all.
	if strings.Contains(body, `hx-swap-oob=`) {
		t.Errorf("bare GET /admin must not contain an out-of-band swap marker: %s", body)
	}
}

// Found in review, ut-docs#2139 follow-up: pure unit coverage for
// firstFragmentCapableHref alongside the HTTP-level regression test below.
func TestFirstFragmentCapableHref(t *testing.T) {
	capable := adminTreeEntry{Entry: uislot.Entry{Key: "/locations", Href: "/locations"}, FragmentCapable: true}
	notCapable := adminTreeEntry{Entry: uislot.Entry{Key: "/users", Href: "/users"}, FragmentCapable: false}

	if got := firstFragmentCapableHref(nil); got != "" {
		t.Errorf("no groups: got %q, want \"\"", got)
	}
	if got := firstFragmentCapableHref([]adminGroup{{Entries: []adminTreeEntry{notCapable}}}); got != "" {
		t.Errorf("only a non-fragment-capable entry: got %q, want \"\"", got)
	}
	if got := firstFragmentCapableHref([]adminGroup{{Entries: []adminTreeEntry{notCapable, capable}}}); got != "/locations" {
		t.Errorf("capable entry after a non-capable one in the SAME group: got %q, want /locations", got)
	}
	if got := firstFragmentCapableHref([]adminGroup{{Entries: []adminTreeEntry{notCapable}}, {Entries: []adminTreeEntry{capable}}}); got != "/locations" {
		t.Errorf("capable entry in a LATER group: got %q, want /locations", got)
	}
}

// Found in review, ut-docs#2139 follow-up: an always-visible core entry
// (VisibleIf=="", e.g. /open-orders — visible to every role, cashier
// included) a `layout` plugin regroups into Administration can become the
// ONLY entry a low-privilege viewer sees here, landing in adminGroupsFor's
// "Other" catch-all. Before firstFragmentCapableHref, registerAdmin's
// default panel embed used groups[0].Entries[0].Href unconditionally — for
// such a viewer that's the non-fragment-capable /open-orders entry, and
// embedAdminSection would nest its entire standalone HTML document inside
// #admin-panel (reproduced in review: a cashier got a literal
// "<!DOCTYPE html><html>...<nav class=\"nav\">" inside the panel). The
// panel must stay empty instead when nothing visible is fragment-capable.
func TestAdminPage_BareGetDoesNotEmbedNonFragmentCapableEntry(t *testing.T) {
	mux, dp := newAdminPageTestDeps(t)
	registerOpenOrders(mux, dp)
	installLayoutAmendments(t, dp, map[string]any{"key": "/open-orders", "group": "menu.group.administration"})

	// A cashier: none of the six real destinations are visible (no
	// permissions granted), so /open-orders — always visible, VisibleIf=="" —
	// is the only entry, landing in the "Other" catch-all as groups[0].
	cashier := auth.User{ID: "c1", Role: "cashier", DisplayName: "Cash"}
	rec := getAdmin(t, mux, &cashier)
	if rec.Code != http.StatusOK {
		t.Fatalf("cashier GET /admin (with /open-orders regrouped in) = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	panelStart := strings.Index(body, `id="admin-panel"`)
	if panelStart < 0 {
		t.Fatalf("expected the #admin-panel wrapper, got: %s", body)
	}
	panel := body[panelStart:]
	if strings.Contains(panel, "<!DOCTYPE") || strings.Contains(panel, "<html") {
		t.Fatalf("expected an empty panel, not a nested standalone document, got: %s", panel)
	}
	// The tree itself must not mark the non-fragment-capable /open-orders
	// row is-current either -- nothing was actually embedded for it.
	treeStart := strings.Index(body, `class="admin-tree"`)
	tree := body[treeStart:panelStart]
	idx := strings.Index(tree, `href="/open-orders"`)
	if idx < 0 {
		t.Fatalf("expected the regrouped /open-orders row present, got: %s", tree)
	}
	tagStart := strings.LastIndex(tree[:idx], "<a ")
	tagEnd := strings.Index(tree[tagStart:], ">") + tagStart
	if strings.Contains(tree[tagStart:tagEnd], "is-current") {
		t.Errorf("expected /open-orders NOT marked is-current (nothing was embedded), got: %s", tree[tagStart:tagEnd])
	}
}

// The Fiscal / TSE provider tile (the Connect screen's way in) shows only where
// the page itself works: flag on AND a market that lets the shop choose. It
// must never lead to the page's 404.
func TestAdminPage_FiscalProviderTileFollowsFlagMarketAndSigner(t *testing.T) {
	mux, dp := newAdminPageTestDeps(t)
	t.Setenv("UT_AUTH", "off")
	const href = `href="/ui/settings/fiscal-provider"`
	has := func() bool { return strings.Contains(getAdmin(t, mux, nil).Body.String(), href) }

	// DE shop, flag on, but no signing plugin installed: no tile.
	dp.Cfg.DETSEProviderChoice = true
	dp.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	if has() {
		t.Fatal("DE shop without a signing plugin must not show the tile")
	}
	// Plugin installed but disabled: no tile.
	seedFiscalSignPluginRows(t, dp, "com.test.signer", false)
	if has() {
		t.Fatal("a disabled signing plugin must not show the tile")
	}
	// ...unless the shop already chose a provider: the owner must be able to
	// get back to the page to switch to none (ADR-0226 Decision 6).
	if err := dp.Settings.SetMany(context.Background(), map[string]string{fiscal.SigningProviderKey("DE"): fiscal.ProviderFiskaltrust}); err != nil {
		t.Fatal(err)
	}
	if !has() {
		t.Fatal("a shop with a chosen provider keeps the tile while its signer is off")
	}
	if err := dp.Settings.SetMany(context.Background(), map[string]string{fiscal.SigningProviderKey("DE"): fiscal.ProviderNone}); err != nil {
		t.Fatal(err)
	}
	// Enabled: tile.
	if _, err := dp.Db.Exec(`UPDATE plugins SET is_active = 1 WHERE id = 'com.test.signer'`); err != nil {
		t.Fatal(err)
	}
	if !has() {
		t.Fatal("DE shop with an enabled signing plugin must show the tile")
	}
	// Flag off: no tile.
	dp.Cfg.DETSEProviderChoice = false
	if has() {
		t.Fatal("tile must be hidden while the provider-choice flag is off")
	}
	dp.Cfg.DETSEProviderChoice = true
	// A market without provider choice, plugin present: no tile.
	dp.UpdateState(func(s *common.RuntimeState) { s.Country = "GB" })
	if has() {
		t.Fatal("tile must be hidden in a market without provider choice")
	}
}

// ut-docs#8212: the fiscal-register reminder also shows on /admin for a
// manager on a till with the provider plugin and an unregistered register.
func TestAdminPage_FiscalRegisterReminder(t *testing.T) {
	mux, dp := newAdminPageTestDeps(t)
	dp.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	seedActiveTaxDePlugin(t, dp.Db)
	if _, err := dp.Db.Exec(`INSERT INTO registers (id, name, is_active) VALUES ('reg-rem', 'Reminder Till', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO users(id,username,display_name,pin_hash,role) VALUES('m1','m1','Mgr','','manager')`); err != nil {
		t.Fatal(err)
	}
	mgr := auth.User{ID: "m1", Role: "manager", DisplayName: "Mgr"}
	body := getAdmin(t, mux, &mgr).Body.String()
	if !strings.Contains(body, `data-testid="fiscal-register-reminder"`) || !strings.Contains(body, "Reminder Till") {
		t.Fatalf("manager must see the reminder: %s", body)
	}
	if !strings.Contains(body, `data-testid="fiscal-register-reminder-link"`) {
		t.Fatalf("reminder must carry its own link to the register page")
	}
	// A role that reaches /admin (stock locations) but lacks "settings".
	if err := data.NewAuthRepo(dp.Db).SetRolePermission(t.Context(), nil, "manager", "settings", false); err != nil {
		t.Fatal(err)
	}
	rec := getAdmin(t, mux, &mgr)
	if rec.Code != http.StatusOK {
		t.Fatalf("manager without settings must still reach /admin, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "fiscal-register-reminder") {
		t.Fatalf("no settings permission: reminder must be absent")
	}
	cashier := auth.User{ID: "c1", Role: "cashier", DisplayName: "Cash"}
	if rec := getAdmin(t, mux, &cashier); strings.Contains(rec.Body.String(), "fiscal-register-reminder") {
		t.Fatalf("non-manager must not see the reminder")
	}
}
