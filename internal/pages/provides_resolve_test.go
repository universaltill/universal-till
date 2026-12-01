package pages

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#3180 part 6a (ADR-0129 §2, §5.4): the core pages resolve the AI
// provider and the register tile by manifest `provides`/`markets` (with the
// legacy shim for the three pre-field plugin ids), not by plugin-id literal.

const (
	testTaxDEID = "com.universaltill.tax-de"
	testAIID    = "com.universaltill.integration-ai"
)

func seedPluginRow(t *testing.T, db *sql.DB, id string, active bool) {
	t.Helper()
	a := 0
	if active {
		a = 1
	}
	if _, err := db.Exec(`INSERT OR IGNORE INTO plugin_catalog(id,version,name,description,runtime,entrypoint,package_url,sha256,author,website,tags_json,is_deprecated,min_pos_version,api_version,published_at) VALUES(?,'1.0.0','n','d','none','','u','s','a','w','[]',0,'1.0.0','1',datetime('now'))`, id); err != nil {
		t.Fatalf("seed catalog %s: %v", id, err)
	}
	if _, err := db.Exec(`INSERT INTO plugins (id, name, version, entrypoint, runtime, is_active) VALUES (?, ?, '1.0.0', 'entry', 'none', ?)`, id, id, a); err != nil {
		t.Fatalf("seed plugin %s: %v", id, err)
	}
}

func seedProvides(t *testing.T, db *sql.DB, id, capability string, markets ...string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO plugin_provides (plugin_id, capability) VALUES (?, ?)`, id, capability); err != nil {
		t.Fatalf("seed provides: %v", err)
	}
	for _, m := range markets {
		if _, err := db.Exec(`INSERT INTO plugin_markets (plugin_id, market) VALUES (?, ?)`, id, m); err != nil {
			t.Fatalf("seed market: %v", err)
		}
	}
}

func seedOtherPluginSetting(t *testing.T, dp *common.Deps, pluginID, key, value string) {
	t.Helper()
	if err := data.NewPluginRepo(dp.Db).UpsertPluginSettingScoped(t.Context(), pluginID, key, `"`+value+`"`, "global", false); err != nil {
		t.Fatalf("set %s: %v", key, err)
	}
}

func TestSettingNoticeKey_AIProviderOnly(t *testing.T) {
	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })
	seedPluginRow(t, db, testAIID, true)
	seedPluginRow(t, db, "p1", true)
	setAIProviderDB(db)
	t.Cleanup(func() { setAIProviderDB(nil) })

	if got := settingNoticeKey(testAIID, "api_key", ""); got != "plugins.settings.ai.hosted_provider_notice" {
		t.Fatalf("ai provider api_key notice = %q", got)
	}
	if got := settingNoticeKey("p1", "api_key", ""); got != "" {
		t.Fatalf("non-provider notice = %q, want empty", got)
	}
}

// Today's behaviour, kept on purpose: a data-protection notice must not
// vanish because the plugin is switched off while its key is still editable.
func TestSettingNoticeKey_DisabledAIPluginKeepsNotice(t *testing.T) {
	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })
	seedPluginRow(t, db, testAIID, false)
	setAIProviderDB(db)
	t.Cleanup(func() { setAIProviderDB(nil) })
	if got := settingNoticeKey(testAIID, "api_key", ""); got != "plugins.settings.ai.hosted_provider_notice" {
		t.Fatalf("disabled ai plugin notice = %q", got)
	}
}

func TestSettingNoticeKey_NoSourceFailsClosed(t *testing.T) {
	setAIProviderDB(nil)
	for _, id := range []string{testAIID, "p1", ""} {
		if got := settingNoticeKey(id, "api_key", ""); got != "" {
			t.Fatalf("no DB source: notice for %q = %q, want empty", id, got)
		}
	}
}

func TestAIResolve_DeclaredProviderResolvesSame(t *testing.T) {
	dp := newAIResolveDeps(t, true)
	setAISetting(t, dp, "image_endpoint", "http://rembg.local:7000", false)
	shimmed := resolveImageConfig(t.Context(), dp)
	seedProvides(t, dp.Db, AIPluginID, "ai")
	declared := resolveImageConfig(t.Context(), dp)
	if shimmed != declared || declared.Endpoint != "http://rembg.local:7000" {
		t.Fatalf("shimmed %+v vs declared %+v", shimmed, declared)
	}
}

func TestAIResolve_TwoActiveProvidersLowestIDWins(t *testing.T) {
	dp := newAIResolveDeps(t, true)
	setAISetting(t, dp, "image_endpoint", "http://b.local:7000", false)
	seedPluginRow(t, dp.Db, "com.example.ai", true)
	seedProvides(t, dp.Db, "com.example.ai", "ai")
	seedOtherPluginSetting(t, dp, "com.example.ai", "image_endpoint", "http://a.local:7000")
	buf := captureLog(t)
	cfg := resolveImageConfig(t.Context(), dp)
	if cfg.Endpoint != "http://a.local:7000" {
		t.Fatalf("endpoint = %q, want http://a.local:7000", cfg.Endpoint)
	}
	if !strings.Contains(buf.String(), "several active ai providers") {
		t.Fatalf("log = %q", buf.String())
	}
}

func TestAIResolve_NonProviderSettingsIgnored(t *testing.T) {
	dp := newAIResolveDeps(t, false) // legacy AI plugin installed but disabled
	seedPluginRow(t, dp.Db, "p1", true)
	seedOtherPluginSetting(t, dp, "p1", "image_endpoint", "http://x.local:7000")
	if cfg := resolveImageConfig(t.Context(), dp); cfg.Endpoint != "" {
		t.Fatalf("non-provider settings leaked: %+v", cfg)
	}
}

func TestFiscalRegisterTile_VisibilityTable(t *testing.T) {
	cases := []struct {
		name    string
		country string
		seed    func(t *testing.T, db *sql.DB)
		want    bool
	}{
		{"DE legacy active", "DE", func(t *testing.T, db *sql.DB) { seedPluginRow(t, db, testTaxDEID, true) }, true},
		{"DE legacy disabled", "DE", func(t *testing.T, db *sql.DB) { seedPluginRow(t, db, testTaxDEID, false) }, false},
		{"DE not installed", "DE", func(t *testing.T, db *sql.DB) {}, false},
		{"AT legacy active", "AT", func(t *testing.T, db *sql.DB) { seedPluginRow(t, db, testTaxDEID, true) }, false},
		// Exact match, as the DE tile compared before: "de" stays hidden.
		{"lower-case de", "de", func(t *testing.T, db *sql.DB) { seedPluginRow(t, db, testTaxDEID, true) }, false},
		{"empty country, market-less provider", "", func(t *testing.T, db *sql.DB) {
			seedPluginRow(t, db, "com.example.reg", true)
			seedProvides(t, db, "com.example.reg", "fiscal.register")
		}, false},
		{"DE declared", "DE", func(t *testing.T, db *sql.DB) {
			seedPluginRow(t, db, testTaxDEID, true)
			seedProvides(t, db, testTaxDEID, "fiscal.register", "DE")
		}, true},
		{"AT declared DE+AT", "AT", func(t *testing.T, db *sql.DB) {
			seedPluginRow(t, db, "com.example.reg", true)
			seedProvides(t, db, "com.example.reg", "fiscal.register", "DE", "AT")
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := openPagesTestDB(t)
			t.Cleanup(func() { db.Close() })
			tc.seed(t, db)
			if got := fiscalRegisterTileVisible(t.Context(), &common.Deps{Db: db}, tc.country); got != tc.want {
				t.Fatalf("visible = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFiscalRegisterTile_TwoProvidersResolveNone(t *testing.T) {
	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })
	for _, id := range []string{"com.example.a", "com.example.b"} {
		seedPluginRow(t, db, id, true)
		seedProvides(t, db, id, "fiscal.register", "DE")
	}
	buf := captureLog(t)
	if fiscalRegisterTileVisible(t.Context(), &common.Deps{Db: db}, "DE") {
		t.Fatal("two providers must resolve none")
	}
	if !strings.Contains(buf.String(), "several fiscal.register providers") {
		t.Fatalf("log = %q", buf.String())
	}
}

func TestFiscalRegisterTile_DBErrorFailsClosed(t *testing.T) {
	db := openPagesTestDB(t)
	seedPluginRow(t, db, testTaxDEID, true)
	db.Close()
	if fiscalRegisterTileVisible(t.Context(), &common.Deps{Db: db}, "DE") {
		t.Fatal("closed DB must fail closed")
	}
}

var provTestHrefRE = regexp.MustCompile(`href="([^"]+)"`)

func provTestMenuHrefs(t *testing.T, mux *http.ServeMux) []string {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/menu", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("menu: %d", rec.Code)
	}
	var out []string
	for _, m := range provTestHrefRE.FindAllStringSubmatch(rec.Body.String(), -1) {
		out = append(out, m[1])
	}
	sort.Strings(out)
	return out
}

func TestMenuPage_LayoutShopTypeProviderChangesNothing(t *testing.T) {
	mux, dp := newMenuPageTestDeps(t, nil)
	before := provTestMenuHrefs(t, mux)
	seedPluginRow(t, dp.Db, "com.example.layout", true)
	seedProvides(t, dp.Db, "com.example.layout", "layout.shop_type:cafe")
	after := provTestMenuHrefs(t, mux)
	if strings.Join(before, "|") != strings.Join(after, "|") {
		t.Fatalf("menu changed:\n%v\n%v", before, after)
	}
}
