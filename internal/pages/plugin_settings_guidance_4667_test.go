package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/kiosk"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ADR-0121 amendment "plugin settings form v2" S6 (ut-docs#4667): guide
// popover, guide_url QR + core-computed host, paste button, declared notice.

const guidanceManifest = `{"id":"p1","name":"Plugin","version":"%s","runtime":"none",
	"settings":[
	  {"key":"api_key","type":"secret","label":"plugins.settings.save","guide":"plugins.settings.permissions.granted","guide_url":"https://console.example.com/keys?x=1","paste":true,"notice":"plugins.settings.permissions.not_granted"},
	  {"key":"account","type":"text","paste":true},
	  {"key":"plain","type":"text"},
	  {"key":"limit","type":"number","guide":"plugins.settings.permissions.granted"},
	  {"key":"region","type":"choice","guide":"plugins.settings.permissions.granted","options":[{"value":"a","label":"plugins.settings.save"},{"value":"b","label":"plugins.settings.none"}]}
	]}`

// guidanceEnv is how the till under test runs: UT_KIOSK, the Android pin,
// display.mode, and shop string overrides (en) applied over the base locale.
type guidanceEnv struct {
	kiosk       bool
	pinned      bool
	displayMode string
	overrides   map[string]string
	registerKey bool // also store api_key at register scope
}

func guidanceGET(t *testing.T, kiosk bool) string {
	t.Helper()
	return guidanceGETEnv(t, guidanceEnv{kiosk: kiosk})
}

func guidanceGETEnv(t *testing.T, env guidanceEnv) string {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	httpx.InitKiosk(env.kiosk)
	t.Cleanup(func() { httpx.InitKiosk(false) })
	kiosk.SetKioskPinned(env.pinned)
	t.Cleanup(func() { kiosk.SetKioskPinned(false) })
	if env.displayMode != "" {
		if err := dp.Settings.Set(t.Context(), "display.mode", env.displayMode); err != nil {
			t.Fatal(err)
		}
	}
	if env.overrides != nil {
		i18n, err := config.NewI18n(filepath.Join("web", "locales"), "en")
		if err != nil {
			t.Fatal(err)
		}
		i18n.SetShopOverrides(map[string]map[string]string{"en": env.overrides})
		httpx.InitI18n(i18n, "en")
	}
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })
	version, ok, err := data.NewPluginRepo(dp.Db).GetActivePluginVersion(context.Background(), "p1")
	if err != nil || !ok {
		t.Fatalf("p1 active version: %q %v %v", version, ok, err)
	}
	dir := paths.Plugins("p1", version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mf := strings.Replace(guidanceManifest, "%s", version, 1)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(mf), 0o644); err != nil {
		t.Fatal(err)
	}
	seedPluginSetting(t, dp, "p1", "account", "acct-1", "global")
	seedPluginSetting(t, dp, "p1", "plain", "v", "global")
	seedPluginSetting(t, dp, "p1", "limit", "5", "global")
	seedPluginSetting(t, dp, "p1", "region", "a", "global")
	if env.registerKey {
		if err := data.NewPluginRepo(dp.Db).UpsertPluginSettingScoped(context.Background(), "p1", "api_key", `"sk-till-value"`, "register", true); err != nil {
			t.Fatal(err)
		}
	}
	if err := data.NewPluginRepo(dp.Db).UpsertPluginSettingScoped(context.Background(), "p1", "api_key", `"sk-secret-value"`, "global", true); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/plugins/p1/settings", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET: %d %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func TestGuidance_GuidePopoverAndQR(t *testing.T) {
	body := guidanceGET(t, false)
	if !strings.Contains(body, `popovertarget="ps-guide-api_key-global"`) || !strings.Contains(body, `id="ps-guide-api_key-global"`) {
		t.Fatalf("api_key needs a ? button + popover:\n%s", body)
	}
	if !strings.Contains(body, `popover="auto"`) {
		t.Fatal("popover must be the auto (Esc / outside tap) popover")
	}
	if !strings.Contains(body, "data:image/png;base64,") {
		t.Fatal("guide_url must render as a QR image")
	}
	if !strings.Contains(body, "console.example.com") {
		t.Fatal("core-computed host name missing")
	}
	if !strings.Contains(body, `popovertarget="ps-guide-limit-global"`) {
		t.Fatal("guide also works on non-text kinds")
	}
	if !strings.Contains(body, `popovertarget="ps-guide-region-global"`) || !strings.Contains(body, `id="ps-guide-region-global"`) {
		t.Fatal("guide also works on a choice field")
	}
	if strings.Contains(body, `popovertarget="ps-guide-plain`) || strings.Contains(body, `popovertarget="ps-guide-account`) {
		t.Fatal("no guide declared, no ? button")
	}
}

func TestGuidance_NewTabLinkOnlyOutsideKiosk(t *testing.T) {
	re := regexp.MustCompile(`<a [^>]*href="https://console\.example\.com/keys\?x=1"[^>]*>`)
	body := guidanceGET(t, false)
	m := re.FindString(body)
	if m == "" || !strings.Contains(m, `target="_blank"`) || !strings.Contains(m, `rel="noopener noreferrer"`) {
		t.Fatalf("non-kiosk: want new-tab link with rel noopener noreferrer, got %q", m)
	}
	kbody := guidanceGET(t, true)
	if re.MatchString(kbody) {
		t.Fatal("kiosk: the guide URL must not be a link")
	}
	if !strings.Contains(kbody, "data:image/png;base64,") || !strings.Contains(kbody, "console.example.com") {
		t.Fatal("kiosk still shows QR + host")
	}
	if strings.Contains(kbody, `target="_blank"`) {
		t.Fatal("kiosk: no new-tab link at all")
	}
}

func TestGuidance_PasteButtonOnlyWhereDeclared(t *testing.T) {
	body := guidanceGET(t, false)
	for _, k := range []string{"api_key", "account"} {
		if !strings.Contains(body, `data-ps-paste="`+k+`"`) {
			t.Fatalf("paste button for %s missing", k)
		}
	}
	if strings.Contains(body, `data-ps-paste="plain"`) {
		t.Fatal("paste button without paste:true")
	}
	if !regexp.MustCompile(`<button[^>]*data-ps-paste="account"[^>]*hidden`).MatchString(body) {
		t.Fatal("paste button must start hidden (revealed by script when the Clipboard API exists)")
	}
}

func TestGuidance_DeclaredNoticeAboveFieldAndSecretNeverEchoed(t *testing.T) {
	body := guidanceGET(t, false)
	notice := httpx.T("en", "plugins.settings.permissions.not_granted")
	at := strings.Index(body, `<p class="muted">`+notice)
	in := strings.Index(body, `name="setting_api_key"`)
	if at < 0 || in < 0 || at > in {
		t.Fatalf("declared notice must render above the input (notice %d, input %d)", at, in)
	}
	if strings.Contains(body, "sk-secret-value") {
		t.Fatal("secret echoed")
	}
}

func TestResolveSettingNotice_DeclaredWinsOverHardCode(t *testing.T) {
	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })
	seedPluginRow(t, db, testAIID, true)
	setAIProviderDB(db)
	t.Cleanup(func() { setAIProviderDB(nil) })

	if got := resolveSettingNotice(&plugins.ManifestSetting{Notice: "x.declared"}, testAIID, "api_key", ""); got != "x.declared" {
		t.Fatalf("declared notice must win, got %q", got)
	}
	if got := resolveSettingNotice(&plugins.ManifestSetting{}, testAIID, "api_key", ""); got != "plugins.settings.ai.hosted_provider_notice" {
		t.Fatalf("no declared notice keeps settingNoticeKey, got %q", got)
	}
	if got := resolveSettingNotice(nil, "p1", "api_key", ""); got != "" {
		t.Fatalf("got %q", got)
	}
}

// The guide link opens a new tab only where there is a tab bar to come back
// from: never under UT_KIOSK, on a pinned Android kiosk, or on a till in
// self-order mode (none of the last two sets UT_KIOSK). QR + host stay.
func TestGuidance_NoNewTabLinkOnPinnedOrSelfOrderTill(t *testing.T) {
	for name, env := range map[string]guidanceEnv{
		"pinned":     {pinned: true},
		"self_order": {displayMode: "self_order"},
	} {
		t.Run(name, func(t *testing.T) {
			body := guidanceGETEnv(t, env)
			if strings.Contains(body, `target="_blank"`) || regexp.MustCompile(`<a [^>]*href="https://console\.example\.com`).MatchString(body) {
				t.Fatalf("%s: the guide URL must not be a link", name)
			}
			if !strings.Contains(body, "data:image/png;base64,") || !strings.Contains(body, "<strong>console.example.com</strong>") {
				t.Fatalf("%s: QR + host must still show", name)
			}
		})
	}
}

// A plugin's locale value is untrusted text: markup and quotes in the guide
// render escaped, never as elements or attribute breaks.
func TestGuidance_HostileGuideTextRendersEscaped(t *testing.T) {
	// The override swaps the package i18n; restore it for later tests.
	t.Cleanup(func() { initPagesI18n(t) })
	body := guidanceGETEnv(t, guidanceEnv{overrides: map[string]string{
		"plugins.settings.permissions.granted": `<script>alert("x")</script>" onmouseover="y`,
	}})
	if strings.Contains(body, `<script>alert(`) || strings.Contains(body, `" onmouseover="y`) {
		t.Fatal("guide text rendered unescaped")
	}
	if !strings.Contains(body, `&lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt;&#34; onmouseover=&#34;y`) {
		t.Fatal("escaped guide text missing")
	}
}

// Both scopes of one key get their own popover: ids never collide.
func TestGuidance_PopoverIDCarriesScope(t *testing.T) {
	body := guidanceGETEnv(t, guidanceEnv{registerKey: true})
	for _, id := range []string{"ps-guide-api_key-global", "ps-guide-api_key-register"} {
		if strings.Count(body, `id="`+id+`"`) != 1 {
			t.Fatalf("want exactly one %s", id)
		}
	}
}

// applyGuidance re-checks the URL at render (defence in depth behind manifest
// validation): only https with a host becomes a QR / link.
func TestApplyGuidance_DropsNonHTTPSURLs(t *testing.T) {
	initPagesI18n(t)
	for _, u := range []string{"http://console.example.com/keys", "javascript:alert(1)", "JAVASCRIPT:alert(1)", "data:text/html,x", "https:///nohost", "//console.example.com"} {
		var f settingForm
		applyGuidance(&f, &plugins.ManifestSetting{Key: "k", GuideURL: u}, "en")
		if f.GuideURL != "" || f.GuideQR != "" || f.GuideHost != "" || f.HasGuide {
			t.Fatalf("%q must be dropped, got %+v", u, f)
		}
	}
}

// paste:true on a non-text type draws no button, even if the manifest got past
// validation.
func TestApplyGuidance_PasteOnlyOnTextOrSecret(t *testing.T) {
	initPagesI18n(t)
	for typ, want := range map[string]bool{
		"": true, plugins.SettingTypeText: true, plugins.SettingTypeSecret: true,
		plugins.SettingTypeNumber: false, plugins.SettingTypeBool: false, plugins.SettingTypeChoice: false,
		plugins.SettingTypeMoney: false, plugins.SettingTypePercent: false,
	} {
		var f settingForm
		applyGuidance(&f, &plugins.ManifestSetting{Key: "k", Type: typ, Paste: true}, "en")
		if f.Paste != want {
			t.Fatalf("type %q: paste %v, want %v", typ, f.Paste, want)
		}
	}
}

// The visible host is the ASCII (punycode) form, so a look-alike Unicode
// domain cannot pass for a familiar one.
func TestApplyGuidance_HostIsASCII(t *testing.T) {
	initPagesI18n(t)
	var f settingForm
	applyGuidance(&f, &plugins.ManifestSetting{Key: "k", GuideURL: "https://b\u00fccher.example/keys"}, "en")
	if f.GuideHost != "xn--bcher-kva.example" {
		t.Fatalf("host %q, want punycode", f.GuideHost)
	}
}
