package pages

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
)

func TestStoreCategoriesCountsSortsAndSkipsEmpty(t *testing.T) {
	items := []storeItem{
		{Name: "A", Type: "payment"},
		{Name: "B", Type: "theme"},
		{Name: "C", Type: "payment"},
		{Name: "D", Type: ""}, // untyped listing must not create a category
	}
	cats := storeCategories(items)
	if len(cats) != 2 {
		t.Fatalf("want 2 categories (empty type skipped), got %d: %+v", len(cats), cats)
	}
	// sorted by type: payment before theme
	if cats[0].Type != "payment" || cats[0].Count != 2 {
		t.Fatalf("want payment×2 first, got %+v", cats[0])
	}
	if cats[1].Type != "theme" || cats[1].Count != 1 {
		t.Fatalf("want theme×1 second, got %+v", cats[1])
	}
}

// The store page must render a "browse by category" chip row with the
// human-readable, translated category label (not the raw type slug).
func TestPluginStoreRendersCategoryChips(t *testing.T) {
	chdirRoot(t)
	initPagesI18n(t)

	items := []storeItem{
		{ListingID: "l1", Name: "Card reader", Version: "1.0", Type: "payment"},
		{ListingID: "l2", Name: "Dark theme", Version: "1.0", Type: "theme"},
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/plugins/store", nil)
	httpx.Render("ui/pages/plugins_store.html", map[string]any{
		"title":      "Plugin Store",
		"menuItems":  nil,
		"Items":      items,
		"Categories": storeCategories(items),
	})(rec, req)

	body := rec.Body.String()
	for _, want := range []string{
		`class="store-cats"`,  // the chip row
		`data-cat="payment"`,  // a category chip
		`data-cat="theme"`,    // a category chip
		`data-type="payment"`, // tile carries its type for filtering
		"Payment",             // translated label, not "payment" slug alone
		"Theme",               // translated label
	} {
		if !strings.Contains(body, want) {
			t.Errorf("store page missing %q", want)
		}
	}
}

// TestPluginStoreJSErrorLookupCoversServerErrorKeys guards ut-docs#703: the
// store page's own inline script maps a server-returned i18n message KEY to
// translated text via a page-local `T` lookup object (CLAUDE.md's mandated
// pattern for inline <script> blocks — guard-i18n.sh can't see this gap,
// since the key IS routed through `{{ T "..." }}` server-side; the miss is
// the client-side lookup table not listing every key the handler can
// actually send). A key missing from T falls through to `T[j.error] ||
// j.error`, which shows the shop owner the raw locale-key string instead
// of a translated message — exactly what happened here for
// plugins.install.error.not_found before this fix. Every
// "plugins.install.error.*" code registerPluginStoreAPI's download/install
// handlers can emit (see plugins_store_page.go's `respond` calls) must
// have a matching entry in the rendered page's T object.
func TestPluginStoreJSErrorLookupCoversServerErrorKeys(t *testing.T) {
	chdirRoot(t)
	initPagesI18n(t)

	// ut-docs#4180: the actions (and so the lookup) live on a listing's page.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/plugins/store/l1", nil)
	httpx.Render("ui/pages/plugins_store_detail.html", map[string]any{
		"title":     "Plugin Store",
		"menuItems": nil,
		"Item":      storeItemForTest(storeItem{ListingID: "l1", Name: "Card reader", Version: "1.0", Type: "payment"}),
	})(rec, req)

	body := rec.Body.String()
	for _, key := range []string{
		"plugins.install.error.replica_use_primary",
		"plugins.install.error.not_entitled",
		"plugins.install.error.not_found",
		"plugins.install.error.registered_required",
		"plugins.install.error.pair_required",
		"plugins.install.error.pair_again",
		"plugins.install.error.till_removed",
		// ut-docs#5187
		"plugins.install.error.till_replaced",
		"plugins.install.error.till_moved",
		"plugins.install.error.register_new",
		"plugins.install.error.service_unavailable",
		// ut-docs#6548
		"plugins.install.error.unreachable",
		"plugins.install.error.download_failed",
		"plugins.install.error.retryable",
		"plugins.install.error.configuration",
		"plugins.install.error.incompatible",
		"plugins.install.error.cloud_only",
		"plugins.store.cloud_neutral",
		"plugins.install.error.invalid_package",
		"plugins.install.error.revoked",
		"plugins.install.error.permissions_consent", // ut-docs#8631
		"plugins.install.error.payment_conflict",
		"plugins.install.error.page_conflict",
		"plugins.install.error.page_route_conflict",
		"plugins.install.error.forbidden",
		"plugins.install.error.invalid_request",
	} {
		if !strings.Contains(body, "'"+key+"':") {
			t.Errorf("store page's inline-script T lookup is missing %q — a shop owner would see the raw key instead of a translated message", key)
		}
	}
}

// renderStoreDetail renders a listing's own page (ut-docs#4180) for item.
func renderStoreDetail(t *testing.T, item storeItem, lang string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/plugins/store/"+item.ListingID+"?lang="+lang, nil)
	httpx.Render("ui/pages/plugins_store_detail.html", map[string]any{
		"title": item.Name, "menuItems": nil, "Item": storeItemForTest(item),
	})(rec, req)
	return rec.Body.String()
}

// FR-006: a listing with manifest-declared permissions shows them as badges
// on its page; one with none renders no empty badge row. A not-yet-installed
// listing shows the manager-approval notice, since PR #46 blanket-gates every
// install/uninstall mutation; an installed one doesn't (nothing to approve).
func TestPluginStoreRendersPermissionAndManagerApprovalBadges(t *testing.T) {
	chdirRoot(t)
	initPagesI18n(t)

	body := renderStoreDetail(t, storeItem{ListingID: "l1", Name: "Stripe Terminal", Version: "1.0", Type: "payment", Permissions: []string{"net:api.stripe.com", "pos.tender"}}, "en")
	for _, want := range []string{
		"net:api.stripe.com", // permission badge text
		"pos.tender",         // permission badge text
	} {
		if !strings.Contains(body, want) {
			t.Errorf("listing page missing permission badge %q", want)
		}
	}
	if strings.Count(body, "perm-badge") != 2 {
		t.Errorf("want exactly 2 permission badges, got %d", strings.Count(body, "perm-badge"))
	}
	if got := strings.Count(body, "Installing requires manager approval"); got != 1 {
		t.Errorf("want the manager-approval notice once, got %d", got)
	}

	body = renderStoreDetail(t, storeItem{ListingID: "l2", Name: "Dark theme", Version: "1.0", Type: "theme"}, "en")
	if strings.Contains(body, "perm-badge") || strings.Contains(body, httpx.T("en", "plugins.store.permissions_label")) {
		t.Error("a listing with no permissions must not render a permission row")
	}
	body = renderStoreDetail(t, storeItem{ListingID: "l3", Name: "Already installed", Version: "1.0", Type: "theme", Installed: true}, "en")
	if strings.Contains(body, "Installing requires manager approval") {
		t.Error("an installed listing has nothing left to approve")
	}
	if strings.Contains(body, `data-store-action="`) || !strings.Contains(body, `href="/plugins"`) {
		t.Error("an installed listing offers only Manage, no store actions")
	}
}

// ut-docs#2899: a setting-bound permission is shown in words — "connects
// only to the address saved in: <keys>" — not as the raw manifest string.
func TestPluginStoreRendersSettingBoundPermissionInWords(t *testing.T) {
	chdirRoot(t)
	initPagesI18n(t)
	body := renderStoreDetail(t, storeItem{ListingID: "l1", Name: "Fiscal device", Version: "1.0", Type: "payment", Permissions: []string{"tcp:@setting:okc.host:okc.port", "storage"}}, "en")
	label := httpx.T("en", "plugins.permissions.setting_bound")
	if label == "plugins.permissions.setting_bound" || !strings.Contains(body, label) {
		t.Fatalf("listing page missing the setting-bound label %q", label)
	}
	if !strings.Contains(body, "okc.host, okc.port") {
		t.Errorf("listing page must name the settings the grant follows")
	}
	if strings.Count(body, "perm-badge") != 2 {
		t.Errorf("want 2 permission badges, got %d", strings.Count(body, "perm-badge"))
	}
}

// ut-docs#4431: the import page links "Get the importer for your system" to
// /plugins/store?type=import — the store opens on that category when the
// catalog has it, and on All otherwise (never on an empty grid).
func TestStoreActiveCategoryPreselectsKnownTypeOnly(t *testing.T) {
	cats := []storeCategory{{Type: "import", Count: 2}, {Type: "payment", Count: 1}}
	if got := storeActiveCategory("import", cats); got != "import" {
		t.Fatalf("storeActiveCategory(import) = %q", got)
	}
	if got := storeActiveCategory("theme", cats); got != "" {
		t.Fatalf("a type with no listings preselected %q, want All", got)
	}
	chdirRoot(t)
	initPagesI18n(t)
	items := []storeItem{{ListingID: "l1", Name: "Importer", Version: "1.0", Type: "import"}, {ListingID: "l2", Name: "Card reader", Version: "1.0", Type: "payment"}}
	rec := httptest.NewRecorder()
	httpx.Render("ui/pages/plugins_store.html", map[string]any{
		"title": "Plugin Store", "Items": items, "Categories": storeCategories(items), "ActiveCat": "import",
	})(rec, httptest.NewRequest("GET", "/plugins/store?type=import", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `class="cat-chip active" data-cat="import"`) {
		t.Errorf("import chip not preselected")
	}
	if strings.Contains(body, `class="cat-chip active" data-cat=""`) {
		t.Errorf("All chip still active alongside the preselected category")
	}
	if !strings.Contains(body, `data-active-cat="import"`) {
		t.Errorf("chip row does not carry the preselected category for the filter script")
	}
}

func TestStoreMarketMatches(t *testing.T) {
	cases := []struct {
		markets []string
		country string
		want    bool
	}{
		{nil, "GB", true},                  // every market
		{[]string{"DE"}, "GB", false},      // other country
		{[]string{"DE", "TR"}, "tr", true}, // case-insensitive
		{[]string{"DE"}, "", true},         // unknown country: show all
		{[]string{"GB"}, " gb ", true},     // trimmed
	}
	for _, c := range cases {
		if got := storeMarketMatches(c.markets, c.country); got != c.want {
			t.Errorf("storeMarketMatches(%v,%q)=%v want %v", c.markets, c.country, got, c.want)
		}
	}
}

func TestPluginStoreCountryFilter(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newStoreDetailMuxDeps(t,
		marketplace.PluginSummary{ID: "any-1", Name: "Everywhere plugin", Version: "1.0", CanonicalType: "theme"},
		marketplace.PluginSummary{ID: "gb-1", Name: "Britain plugin", Version: "1.0", CanonicalType: "tax", Markets: []string{"GB"}},
		marketplace.PluginSummary{ID: "de-1", Name: "Germany plugin", Version: "1.0", CanonicalType: "tax", Markets: []string{"DE", "TR"}},
	)
	get := func(path string) string {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 {
			t.Fatalf("GET %s = %d", path, rec.Code)
		}
		return rec.Body.String()
	}

	// Unknown country: nothing is filtered and there is no toggle.
	body := get("/plugins/store")
	for _, n := range []string{"Everywhere plugin", "Britain plugin", "Germany plugin"} {
		if !strings.Contains(body, n) {
			t.Errorf("unknown country: %q should show", n)
		}
	}
	if strings.Contains(body, `id="store-all-countries"`) {
		t.Error("no toggle expected when nothing is filtered")
	}

	if err := dp.Settings.Set(t.Context(), common.KeyCountry, "GB"); err != nil {
		t.Fatal(err)
	}
	body = get("/plugins/store")
	if !strings.Contains(body, "Everywhere plugin") || !strings.Contains(body, "Britain plugin") {
		t.Error("GB shop must see the everywhere and GB listings")
	}
	if strings.Contains(body, "Germany plugin") {
		t.Error("GB shop must not see the DE/TR listing by default")
	}
	if !strings.Contains(body, `id="store-all-countries"`) || strings.Contains(body, `id="store-all-countries" checked`) {
		t.Error("toggle must be offered and unchecked by default")
	}
	if !strings.Contains(body, `data-testid="store-markets"`) {
		t.Error("country-specific listing must carry its label")
	}

	body = get("/plugins/store?all_countries=1")
	if !strings.Contains(body, "Germany plugin") || !strings.Contains(body, "Only for DE, TR") {
		t.Error("toggle on: DE/TR listing and its label must show")
	}
	if !strings.Contains(body, `id="store-all-countries" checked`) {
		t.Error("toggle must render checked")
	}

	// Never a safeguard: the other country's listing page still opens.
	if body = get("/plugins/store/de-1"); !strings.Contains(body, "Germany plugin") {
		t.Error("detail page of an off-market listing must still open")
	}
}

// Review 1220 S7: the country filter hid a listing the shop had already
// installed, downloaded or was installing (the toggle off again after the
// detail page's back link), so its download/install state vanished from the
// grid. A listing the shop acted on always shows, and it does not count as a
// hidden one (the toggle would reveal nothing new for it).
func TestStoreFilterByCountry_KeepsWhatTheShopAlreadyActedOn(t *testing.T) {
	items := []storeItem{
		{ListingID: "de-plain", Markets: []string{"DE"}},
		{ListingID: "de-installed", Markets: []string{"DE"}, Installed: true},
		{ListingID: "de-downloading", Markets: []string{"DE"}, StatusState: "downloading"},
		{ListingID: "de-failed", Markets: []string{"DE"}, StatusState: "failed"},
		{ListingID: "de-downloaded", Markets: []string{"DE"}, Downloaded: true},
	}
	kept, off := storeFilterByCountry(items, "GB", false)
	var ids []string
	for _, it := range kept {
		ids = append(ids, it.ListingID)
	}
	if strings.Join(ids, ",") != "de-installed,de-downloading,de-failed,de-downloaded" || off != 1 {
		t.Fatalf("kept %v, off-market %d; want the four acted-on listings and 1 hidden", ids, off)
	}
}

// Review 1220 S7: the detail page's back link was a plain /plugins/store, so
// the "all countries" toggle was off again on the way back.
func TestPluginStoreAllCountriesSurvivesTheDetailRoundTrip(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newStoreDetailMuxDeps(t,
		marketplace.PluginSummary{ID: "de-1", Name: "Germany plugin", Version: "1.0", CanonicalType: "tax", Markets: []string{"DE"}},
	)
	if err := dp.Settings.Set(t.Context(), common.KeyCountry, "GB"); err != nil {
		t.Fatal(err)
	}
	get := func(path string) string {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 {
			t.Fatalf("GET %s = %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	if body := get("/plugins/store?all_countries=1"); !strings.Contains(body, `href="/plugins/store/de-1?all_countries=1"`) {
		t.Error("tile link must carry the toggle")
	}
	if body := get("/plugins/store/de-1?all_countries=1"); !strings.Contains(body, `href="/plugins/store?all_countries=1"`) {
		t.Error("detail back link must keep the toggle")
	}
	if body := get("/plugins/store/de-1"); !strings.Contains(body, `href="/plugins/store"`) || strings.Contains(body, `href="/plugins/store?all_countries=1"`) {
		t.Error("without the toggle the back link is the plain store")
	}
	if body := get("/plugins/store"); strings.Contains(body, "Germany plugin") {
		t.Error("toggle off: an off-market listing the shop never touched stays hidden")
	}
}
