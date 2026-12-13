package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shopoverrides"
)

// Owner 2026-12-07: Settings > Menu tiles lists EVERY Menu tile with its state
// and a Hide / Show button, so a manager can hide and restore any tile.

// withSettingsAndInventoryTiles adds the two core tiles the shared fixture menu lacks.
func withSettingsAndInventoryTiles(dp *common.Deps) {
	dp.PluginMu.Lock()
	defer dp.PluginMu.Unlock()
	extra := []common.MenuItem{{Href: "/settings", Label: "nav.settings"}, {Href: "/inventory", Label: "nav.inventory"}}
	dp.BaseMenu = append(append([]common.MenuItem{}, dp.BaseMenu...), extra...) // survives ReloadPlugins
	dp.Menu = append(append([]common.MenuItem{}, dp.Menu...), extra...)
}

func tileRowByKey(t *testing.T, rows []menuTileRow, key string) menuTileRow {
	t.Helper()
	for _, r := range rows {
		if r.Key == key {
			return r
		}
	}
	t.Fatalf("no tile row for %q in %+v", key, rows)
	return menuTileRow{}
}

func TestAllMenuTileRows_States(t *testing.T) {
	mux, dp := newMenuLayoutSettingsDeps(t)
	t.Setenv("UT_AUTH", "off")
	withSettingsAndInventoryTiles(dp)
	installBuiltinLayout(t, dp) // hides /tables and /kitchen-stations
	req := httptest.NewRequest(http.MethodGet, "/settings/menu", nil)

	rows := allMenuTileRows(req, dp)
	if r := tileRowByKey(t, rows, "/settings"); !r.Shown || !r.Protected {
		t.Errorf("/settings must be shown and protected, got %+v", r)
	}
	if r := tileRowByKey(t, rows, "/tables"); r.Shown || r.Reason != "shop_type_or_plugin" || !r.PoolHidden {
		t.Errorf("/tables is hidden by the plugin, got %+v", r)
	}

	// The shop hides a tile itself.
	if rec := postMenuLayoutForm(t, mux, "/api/settings/menu/tile-hide", url.Values{"key": {"/settings"}}); rec.Header().Get("Location") != "/settings/menu?err=menulayout.error.unknown_key" {
		t.Fatalf("hiding Settings must be refused, got %d %q", rec.Code, rec.Header().Get("Location"))
	}
	var some string
	for _, r := range rows {
		if r.Shown && !r.Protected {
			some = r.Key
			break
		}
	}
	if some == "" {
		t.Fatal("expected at least one shown, hideable tile")
	}
	if rec := postMenuLayoutForm(t, mux, "/api/settings/menu/tile-hide", url.Values{"key": {some}}); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings/menu" {
		t.Fatalf("hide = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if r := tileRowByKey(t, allMenuTileRows(req, dp), some); r.Shown || r.Reason != "you" {
		t.Errorf("%s must read hidden by you, got %+v", some, r)
	}
	if got := common.UserHiddenMenuKeys(t.Context(), dp.Settings); !got[some] || len(got) != 1 {
		t.Errorf("stored hidden keys = %v, want only %s", got, some)
	}
}

func TestMenuTiles_HideThenShowCoreTile(t *testing.T) {
	mux, dp := newMenuLayoutSettingsDeps(t)
	t.Setenv("UT_AUTH", "off")
	rows := allMenuTileRows(httptest.NewRequest(http.MethodGet, "/settings/menu", nil), dp)
	var key, href string
	for _, r := range rows {
		if r.Shown && !r.Protected && r.Href != "/menu" {
			key, href = r.Key, r.Href
			break
		}
	}
	if !strings.Contains(getMenu(t, mux), `href="`+href+`"`) {
		t.Fatalf("precondition: %s on the Menu", href)
	}
	postMenuLayoutForm(t, mux, "/api/settings/menu/tile-hide", url.Values{"key": {key}})
	if strings.Contains(getMenu(t, mux), `<a class="menu-tile" href="`+href+`"`) {
		t.Fatalf("hidden tile %s must leave the Menu", href)
	}
	// Hidden tile stays reachable by URL (only the tile goes).
	if rec := getPage(t, mux, "/settings/menu"); !strings.Contains(rec.Body.String(), `action="/api/settings/menu/tile-show"`) {
		t.Fatalf("page must offer Show for the hidden tile")
	}
	postMenuLayoutForm(t, mux, "/api/settings/menu/tile-show", url.Values{"key": {key}})
	if !strings.Contains(getMenu(t, mux), `href="`+href+`"`) {
		t.Fatalf("shown tile %s must be back on the Menu", href)
	}
	if got := common.OverridesDoc(t.Context(), dp.Settings).Tiles(shopoverrides.TileHidden); len(got) != 0 {
		t.Errorf("hidden tile overrides after show = %v, want none", got)
	}
}

func TestMenuTiles_ShowAndHidePluginHiddenTile(t *testing.T) {
	mux, dp := newMenuLayoutSettingsDeps(t)
	t.Setenv("UT_AUTH", "off")
	installBuiltinLayout(t, dp)
	postMenuLayoutForm(t, mux, "/api/settings/menu/tile-show", url.Values{"key": {"/tables"}})
	if !strings.Contains(getMenu(t, mux), `href="/tables"`) {
		t.Fatal("Show on a plugin-hidden tile must restore it")
	}
	if r := tileRowByKey(t, allMenuTileRows(httptest.NewRequest(http.MethodGet, "/settings/menu", nil), dp), "/tables"); !r.Shown {
		t.Errorf("row must read shown, got %+v", r)
	}
	postMenuLayoutForm(t, mux, "/api/settings/menu/tile-hide", url.Values{"key": {"/tables"}})
	if strings.Contains(getMenu(t, mux), `href="/tables"`) {
		t.Fatal("Hide on a restored tile must hide it again")
	}
}

func TestMenuTiles_UnknownKeyRefusedAndManagerRequired(t *testing.T) {
	mux, _ := newMenuLayoutSettingsDeps(t)
	t.Setenv("UT_AUTH", "off")
	rec := postMenuLayoutForm(t, mux, "/api/settings/menu/tile-hide", url.Values{"key": {"/no-such-tile"}})
	if rec.Header().Get("Location") != "/settings/menu?err=menulayout.error.unknown_key" {
		t.Fatalf("unknown key = %d %q", rec.Code, rec.Header().Get("Location"))
	}

	mux2, _ := newMenuLayoutSettingsDeps(t)
	t.Setenv("UT_AUTH", "") // gate on
	for _, p := range []string{"/api/settings/menu/tile-hide", "/api/settings/menu/tile-show"} {
		if rec := postMenuLayoutForm(t, mux2, p, url.Values{"key": {"/inventory"}}); rec.Code != http.StatusForbidden {
			t.Fatalf("POST %s without a manager = %d, want 403", p, rec.Code)
		}
	}
}

func TestMenuTiles_PageListsAllTilesWithStateAndButtons(t *testing.T) {
	mux, dp := newMenuLayoutSettingsDeps(t)
	withSettingsAndInventoryTiles(dp)
	t.Setenv("UT_AUTH", "off")
	installBuiltinLayout(t, dp)
	body := getPage(t, mux, "/settings/menu").Body.String()
	for _, want := range []string{
		`data-testid="menu-all-tiles"`, `action="/api/settings/menu/tile-hide"`, `action="/api/settings/menu/tile-show"`,
		httpx.T("en", "menulayout.tiles.shown"), httpx.T("en", "menulayout.tiles.hidden_type"), httpx.T("en", "menulayout.tiles.always"),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
}

func TestMenu_CustomiseLinkAlwaysForManagerNeverForCashier(t *testing.T) {
	if body := getMenuAs(t, "manager"); !strings.Contains(body, `data-testid="menu-customise"`) || !strings.Contains(body, httpx.T("en", "menu.customise")) {
		t.Errorf("manager must see the Choose which tiles link")
	}
	if body := getMenuAs(t, "cashier"); strings.Contains(body, `data-testid="menu-customise"`) {
		t.Errorf("cashier must not see the link")
	}
}

func TestMenuTiles_AdditionalTillWritesThroughMain(t *testing.T) {
	main := newSettingsSyncMain(t)
	mux, dp := newMenuLayoutReplica(t, main.srv.URL)
	withSettingsAndInventoryTiles(dp)
	rec := postForm(mux, "/api/settings/menu/tile-hide", url.Values{"key": {"/inventory"}}, &mgrUser)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings/menu" {
		t.Fatalf("hide = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if got := common.UserHiddenMenuKeys(t.Context(), main.dp.Settings); !got["/inventory"] || len(got) != 1 {
		t.Fatalf("main till hidden tiles = %v, want the hide of /inventory to land there", got)
	}
	if got := common.UserHiddenMenuKeys(t.Context(), dp.Settings); !got["/inventory"] || len(got) != 1 {
		t.Fatalf("replica mirror hidden tiles = %v", got)
	}
}

func TestMenuTiles_AdditionalTillMainUnreachableWritesNothing(t *testing.T) {
	mux, dp := newMenuLayoutReplica(t, deadPrimaryURL())
	withSettingsAndInventoryTiles(dp)
	rec := postForm(mux, "/api/settings/menu/tile-hide", url.Values{"key": {"/inventory"}}, &mgrUser)
	want := "/settings/menu?err=settings.error.main_till_unreachable"
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != want {
		t.Fatalf("hide = %d %q, want redirect to %s", rec.Code, rec.Header().Get("Location"), want)
	}
	if got := mustSetting(t, dp, shopoverrides.Key); got != "" {
		t.Fatalf("refused hide wrote locally: %q", got)
	}
}

// ADR-0088 Decision E: the statutory and recovery tiles can never be hidden.
func TestMenuTiles_ProtectedKeysNeverHideable(t *testing.T) {
	for _, key := range []string{"/settings", "/admin", "/fiscal-register", "/fiscal-device", "/journal", "/plugins", "/help", "/report-issue"} {
		t.Run(key, func(t *testing.T) {
			if !menuTileProtected(key) {
				t.Fatalf("%s must be protected", key)
			}
			mux, dp := newMenuLayoutSettingsDeps(t)
			t.Setenv("UT_AUTH", "off")
			withSettingsAndInventoryTiles(dp)
			dp.PluginMu.Lock()
			dp.Menu = append(dp.Menu, common.MenuItem{Href: key, Label: "nav.settings"})
			dp.PluginMu.Unlock()
			rec := postMenuLayoutForm(t, mux, "/api/settings/menu/tile-hide", url.Values{"key": {key}})
			if rec.Header().Get("Location") != "/settings/menu?err=menulayout.error.unknown_key" {
				t.Errorf("hide %s = %d %q, want refusal", key, rec.Code, rec.Header().Get("Location"))
			}
			if got := common.UserHiddenMenuKeys(t.Context(), dp.Settings); got[key] {
				t.Errorf("%s was stored as hidden", key)
			}
		})
	}
	if menuTileProtected("/inventory") {
		t.Error("/inventory must stay hideable")
	}
}

// F3: the demo menu is shared; the page shows state but no Hide/Show buttons.
func TestMenuTiles_DemoShowsNoButtons(t *testing.T) {
	mux, dp := newMenuLayoutSettingsDeps(t)
	t.Setenv("UT_AUTH", "off")
	withSettingsAndInventoryTiles(dp)
	dp.Cfg.Demo = true
	body := getPage(t, mux, "/settings/menu").Body.String()
	if !strings.Contains(body, `data-testid="menu-all-tiles"`) {
		t.Fatal("the state list must still render in the demo")
	}
	for _, bad := range []string{`/api/settings/menu/tile-hide`, `/api/settings/menu/tile-show`} {
		if strings.Contains(body, bad) {
			t.Errorf("demo page must not offer %s", bad)
		}
	}
	dp.Cfg.Demo = false
	if body := getPage(t, mux, "/settings/menu").Body.String(); !strings.Contains(body, `/api/settings/menu/tile-hide`) {
		t.Error("outside the demo the Hide button must be there")
	}
}
