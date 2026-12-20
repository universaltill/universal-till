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

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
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
	  {"key":"limit","type":"number","guide":"plugins.settings.permissions.granted"}
	]}`

func guidanceGET(t *testing.T, kiosk bool) string {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	httpx.InitKiosk(kiosk)
	t.Cleanup(func() { httpx.InitKiosk(false) })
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
	if !strings.Contains(body, `popovertarget="ps-guide-api_key"`) || !strings.Contains(body, `id="ps-guide-api_key"`) {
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
	if !strings.Contains(body, `popovertarget="ps-guide-limit"`) {
		t.Fatal("guide also works on non-text kinds")
	}
	if strings.Contains(body, `popovertarget="ps-guide-plain"`) || strings.Contains(body, `popovertarget="ps-guide-account"`) {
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
	if strings.Contains(kbody, `console.example.com/keys`) && re.MatchString(kbody) {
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
	at := strings.Index(body, `<p class="muted ps-notice">`+notice)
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
