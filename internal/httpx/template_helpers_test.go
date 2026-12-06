package httpx

import (
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	config "github.com/universaltill/universal-till/internal/config"
	moneypkg "github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/notify"
	"github.com/universaltill/universal-till/internal/plugins"
)

func realI18n(t *testing.T) *config.I18n {
	t.Helper()
	i18n, err := config.NewI18n(filepath.Join("..", "..", "web", "locales"), "en")
	if err != nil {
		t.Fatalf("NewI18n: %v", err)
	}
	return i18n
}

// TestTFallsBackToKeyWithoutTranslator guards the typed-nil trap: InitI18n(nil,
// ...) stores a typed nil *config.I18n in the atomic, which still compares
// non-nil as an interface — T must fall back to the key, not call a method on
// a nil receiver and panic.
func TestTFallsBackToKeyWithoutTranslator(t *testing.T) {
	InitI18n(nil, "en")
	if got := T("en", "some.key"); got != "some.key" {
		t.Fatalf("T without translator = %q; want the key itself", got)
	}
}

func TestTTranslatesWithRealTranslator(t *testing.T) {
	InitI18n(realI18n(t), "en")
	got := T("en", "nav.settings")
	if got == "" || got == "nav.settings" {
		t.Fatalf("T with real translator returned %q; want a translation", got)
	}
	// Unknown keys fall back to the key.
	if got := T("en", "definitely.not.a.key"); got != "definitely.not.a.key" {
		t.Fatalf("T unknown key = %q; want key fallback", got)
	}
}

// TestFuncsForTAndLocalesWithoutTranslator covers the same typed-nil trap for
// the closures FuncsFor hands to templates.
func TestFuncsForTAndLocalesWithoutTranslator(t *testing.T) {
	InitI18n(nil, "en")
	funcs := FuncsFor("en")
	tFn := funcs["T"].(func(string) string)
	if got := tFn("some.key"); got != "some.key" {
		t.Fatalf("template T without translator = %q; want the key", got)
	}
	localesFn := funcs["locales"].(func() []string)
	if got := localesFn(); len(got) != 1 || got[0] != "en" {
		t.Fatalf("locales without translator = %v; want [en]", got)
	}
}

// ut-docs#1125: the setup wizard's / settings' / staff menu page's (/menu)
// language pickers must show a native name ("العربية", "فارسی", "Türkçe"), never a
// bare locale code — a non-technical shop owner doesn't know "fa" is Persian.
func TestNativeLanguageNameRendersCoreLocales(t *testing.T) {
	cases := map[string]string{
		"ar": "العربية",
		"en": "English",
		"fa": "فارسی",
		"tr": "Türkçe",
	}
	for code, want := range cases {
		if got := NativeLanguageName(code); got != want {
			t.Errorf("NativeLanguageName(%q) = %q, want %q", code, got, want)
		}
	}
}

// An unparseable code (never expected from AvailableLocales in practice, but
// the func must not panic on untrusted input) falls back to the raw string
// rather than an empty label.
func TestNativeLanguageNameFallsBackOnUnknownCode(t *testing.T) {
	if got := NativeLanguageName("not-a-real-locale-code!!"); got != "not-a-real-locale-code!!" {
		t.Errorf("NativeLanguageName(garbage) = %q, want the input echoed back", got)
	}
}

func TestFuncsForRegistersNativeLocaleName(t *testing.T) {
	funcs := FuncsFor("en")
	fn, ok := funcs["nativelocalename"].(func(string) string)
	if !ok {
		t.Fatalf("funcs[\"nativelocalename\"] missing or wrong type: %v", funcs["nativelocalename"])
	}
	if got := fn("de"); got != "Deutsch" {
		t.Errorf(`nativelocalename("de") = %q, want "Deutsch"`, got)
	}
}

func TestDefaultLocale(t *testing.T) {
	InitI18n(nil, "de")
	if got := DefaultLocale(); got != "de" {
		t.Fatalf("DefaultLocale = %q; want de", got)
	}
	InitI18n(nil, "")
	if got := DefaultLocale(); got != "en" {
		t.Fatalf("DefaultLocale with empty fallback = %q; want en", got)
	}
	InitI18n(nil, "en") // restore the value other tests assume
}

// TestDefaultLocaleTemplateFuncNormalizesToLanguagePrefix (ut-docs#861, found
// by the Tester step's own driven-run visual check, not written test-first):
// a fresh till nobody has ever touched Settings' Language card on carries
// the full BCP-47 UT_DEFAULT_LOCALE tag ("en-US") as its default, but the
// picker's own options (AvailableLocales()) are always bare shipped-locale
// codes ("en", "ar", ...). An unnormalized "defaultlocale" template func
// would compare "en-US" against "en" and never match, so a real screenshot
// of a never-configured till's Settings page showed NO option selected in
// the new Language picker (looks broken, not just cosmetically off) — this
// guards the fix (prefix-matching, same rule IsRTL already applies).
func TestDefaultLocaleTemplateFuncNormalizesToLanguagePrefix(t *testing.T) {
	InitI18n(nil, "en-US")
	funcs := FuncsFor("en")
	fn, ok := funcs["defaultlocale"].(func() string)
	if !ok {
		t.Fatal("FuncsFor is missing a defaultlocale template func of type func() string")
	}
	if got := fn(); got != "en" {
		t.Fatalf(`defaultlocale() with DefaultLocale="en-US" = %q, want "en" (bare prefix, matches AvailableLocales())`, got)
	}
	InitI18n(nil, "en") // restore the value other tests assume
}

// TestSetDefaultLocale (ut-docs#861): a shop's default locale must be
// changeable live, without a redeploy or another InitI18n call swapping the
// translator itself — SetDefaultLocale only needs to move the atomic
// fallback DefaultLocale()/ResolveLocale() read, since config.I18n already
// loads every shipped locale's strings at boot.
func TestSetDefaultLocale(t *testing.T) {
	InitI18n(nil, "en")
	if got := DefaultLocale(); got != "en" {
		t.Fatalf("DefaultLocale before SetDefaultLocale = %q; want en", got)
	}
	SetDefaultLocale("de")
	if got := DefaultLocale(); got != "de" {
		t.Fatalf("DefaultLocale after SetDefaultLocale(de) = %q; want de", got)
	}
	// Empty value is a no-op-shaped guard, not a reset to "en" — callers
	// (settings_page.go) are expected to skip the call entirely on an
	// empty/invalid submission, but SetDefaultLocale itself must not let an
	// accidental empty string silently blank the till's configured default.
	SetDefaultLocale("")
	if got := DefaultLocale(); got != "de" {
		t.Fatalf("DefaultLocale after SetDefaultLocale(\"\") = %q; want unchanged de", got)
	}
	InitI18n(nil, "en") // restore the value other tests assume
}

func TestResolveLocaleFallsBackToEnWithEmptyDefault(t *testing.T) {
	InitI18n(nil, "")
	defer InitI18n(nil, "en")
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/", nil)
	if got := ResolveLocale(w, r); got != "en" {
		t.Fatalf("ResolveLocale with empty default = %q; want en", got)
	}
}

func TestStripWebPrefixes(t *testing.T) {
	got := stripWebPrefixes([]string{
		filepath.Join("web", "ui", "pages", "x.html"),
		"ui/partials/nav.html", // already stripped stays as-is
	})
	want := []string{"ui/pages/x.html", "ui/partials/nav.html"}
	if len(got) != len(want) {
		t.Fatalf("stripWebPrefixes returned %d entries; want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("stripWebPrefixes[%d] = %q; want %q", i, got[i], want[i])
		}
	}
}

func TestNewRendererRendersEmbeddedPage(t *testing.T) {
	InitI18n(realI18n(t), "en")
	r, err := NewRenderer(
		filepath.Join("web", "ui", "layouts", "base.html"),
		filepath.Join("web", "ui", "pages", "pin.html"),
		FuncsFor("en"),
	)
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}
	w := httptest.NewRecorder()
	data := map[string]any{"title": "Change PIN", "theme": "", "menuItems": nil, "errKey": ""}
	if err := r.Render(w, "base", data); err != nil {
		t.Fatalf("Render: %v", err)
	}
	if !strings.Contains(w.Body.String(), "<html") {
		t.Fatalf("rendered page missing <html>: %.200s", w.Body.String())
	}
}

func TestNewRendererFailsOnMissingPage(t *testing.T) {
	_, err := NewRenderer(
		filepath.Join("web", "ui", "layouts", "base.html"),
		filepath.Join("web", "ui", "pages", "no-such-page.html"),
		template.FuncMap{},
	)
	if err == nil {
		t.Fatal("NewRenderer with a missing page: want error, got nil")
	}
}

func TestRenderWithRendersAndReports500OnBadFile(t *testing.T) {
	InitI18n(realI18n(t), "en")
	files := []string{
		filepath.Join("web", "ui", "layouts", "base.html"),
		filepath.Join("web", "ui", "pages", "pin.html"),
		filepath.Join("web", "ui", "partials", "nav.html"),
		filepath.Join("web", "ui", "partials", "bugreport_panel.html"),
		// ut-docs#2183: base.html unconditionally references
		// {{ template "pos_alert" . }} now — required here or executing
		// "base" below fails, same reasoning as bugreport_panel.html above.
		filepath.Join("web", "ui", "partials", "pos_alert.html"),
	}
	h := RenderWith(files, FuncsFor("en"))("base", map[string]any{
		"title": "Change PIN", "theme": "", "menuItems": nil, "errKey": "",
	})
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest("GET", "/pin", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("RenderWith = %d: %s", w.Code, w.Body.String())
	}

	bad := RenderWith([]string{"web/ui/pages/no-such.html"}, template.FuncMap{})("base", nil)
	w = httptest.NewRecorder()
	bad(w, httptest.NewRequest("GET", "/", nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("RenderWith missing file = %d; want 500", w.Code)
	}
}

// The status-bar update chip is the thing a user actually clicks (ut-docs#152
// field report: a Windows user clicked it expecting an in-place update, like
// the self-update button below it, and got a browser download page instead).
// Both branches render as the same "sb-item sb-update" pill with the same up
// arrow, distinguished only by their text -- so when self-update isn't
// supported, that text must say plainly that clicking downloads something,
// not just "available".
func TestBaseLayoutUpdateChipSaysDownloadWhenSelfUpdateUnsupported(t *testing.T) {
	InitI18n(realI18n(t), "en")
	funcs := FuncsFor("en")
	funcs["updateavailable"] = func() bool { return true }
	funcs["canselfupdate"] = func() bool { return false }
	// windows/darwin case: a website link is actionable there (a windowed
	// desktop OS with a browser), unlike the unix-kiosk case below.
	funcs["updatedownloadlink"] = func() bool { return true }
	funcs["latestversion"] = func() string { return "9.9.9" }
	r, err := NewRenderer(
		filepath.Join("web", "ui", "layouts", "base.html"),
		filepath.Join("web", "ui", "pages", "pin.html"),
		funcs,
	)
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}
	w := httptest.NewRecorder()
	data := map[string]any{"title": "Change PIN", "theme": "", "menuItems": nil, "errKey": ""}
	if err := r.Render(w, "base", data); err != nil {
		t.Fatalf("Render: %v", err)
	}
	body := w.Body.String()
	idx := strings.Index(body, `class="sb-item sb-update"`)
	if idx == -1 {
		t.Fatalf("expected the status-bar update chip to render, got %.500s", body)
	}
	// The chip itself, not the rest of the page -- base.html's own inline
	// script text ("Downloading update…", for the self-apply button's
	// in-progress state) also contains the substring "Download", so
	// asserting against the whole body would false-pass even without the
	// chip's own text saying so.
	end := strings.Index(body[idx:], "</a>")
	if end == -1 {
		t.Fatalf("expected the update-unavailable chip to be a link (<a>...</a>), got %.500s", body[idx:])
	}
	chip := body[idx : idx+end]
	if !strings.Contains(chip, `href="https://www.universaltill.com/download"`) {
		t.Fatalf("expected the status-bar update chip to link to the download page, got %q", chip)
	}
	if !strings.Contains(chip, "Download") {
		t.Fatalf("status-bar update chip must say Download when self-update isn't supported, not just \"available\" (ut-docs#152), got %q", chip)
	}
	if !strings.Contains(chip, `target="_blank"`) {
		t.Fatalf("expected the kept download link to open in a new context (target=_blank) — a plain same-window navigation is a dead end in the WebView2 desktop shell, which has no NewWindowRequested/back affordance, got %q", chip)
	}
	if strings.Contains(body, `id="sb-update-btn"`) {
		t.Fatalf("expected no in-app self-apply button when canselfupdate is false, got %.500s", body)
	}
}

// A unix kiosk (updatedownloadlink false — GOOS not windows/darwin) is
// fullscreen with no browser chrome: the same website link that's actionable
// on Windows/macOS is a dead end there (ut-docs#147 field report reproduced
// again outside Settings, ut-docs#159). The chip must fall back to plain
// text — no <a>, no href — mirroring what internal/pages/update_api.go's
// updateUnavailableHTML already does for the Settings page.
func TestBaseLayoutUpdateChipHasNoLinkWhenDownloadLinkNotActionable(t *testing.T) {
	InitI18n(realI18n(t), "en")
	funcs := FuncsFor("en")
	funcs["updateavailable"] = func() bool { return true }
	funcs["canselfupdate"] = func() bool { return false }
	funcs["updatedownloadlink"] = func() bool { return false }
	funcs["latestversion"] = func() string { return "9.9.9" }
	r, err := NewRenderer(
		filepath.Join("web", "ui", "layouts", "base.html"),
		filepath.Join("web", "ui", "pages", "pin.html"),
		funcs,
	)
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}
	w := httptest.NewRecorder()
	data := map[string]any{"title": "Change PIN", "theme": "", "menuItems": nil, "errKey": ""}
	if err := r.Render(w, "base", data); err != nil {
		t.Fatalf("Render: %v", err)
	}
	body := w.Body.String()
	idx := strings.Index(body, `class="sb-item sb-update"`)
	if idx == -1 {
		t.Fatalf("expected the status-bar update chip to still render (as plain text), got %.500s", body)
	}
	// ut-docs#1859: the chip's ⬆ emoji became an aria-hidden icon <span>
	// nested INSIDE the outer .sb-update <span>, so the first "</span>"
	// after idx now closes the inner icon, not the chip itself — skip past
	// it to find the chip's own closing tag.
	afterIcon := idx + strings.Index(body[idx:], "</span>") + len("</span>")
	end := strings.Index(body[afterIcon:], "</span>")
	if end == -1 {
		t.Fatalf("expected the kiosk-dead-end chip to be a plain <span>, not a link, got %.500s", body[idx:])
	}
	chip := body[idx : afterIcon+end]
	if strings.Contains(chip, "<a ") || strings.Contains(chip, "href=") {
		t.Fatalf("expected no clickable link in the status bar when a download link isn't actionable on this platform (ut-docs#159 kiosk dead-end), got %q", chip)
	}
	// Parity with internal/pages/update_api.go's updateUnavailableHTML,
	// which already tells the Settings page *why* nothing is clickable —
	// an inert chip with no explanation looks identical to the actionable
	// ones and offers no next step.
	if !strings.Contains(chip, "available for this install") { // apostrophe is HTML-escaped
		t.Fatalf("expected the no-link chip to explain why (settings.update.unavailable_here), got %q", chip)
	}
	if strings.Contains(body, `id="sb-update-btn"`) {
		t.Fatalf("expected no in-app self-apply button either when canselfupdate is false, got %.500s", body)
	}
}

// ut-docs#2733: a linux till with auto-update on, an update waiting and an
// install tree it can't write used to show the same "isn't available for this
// install" chip as a till that never auto-updates — while Settings still said
// "Update automatically". In that combination the chip must say the till
// can't install updates by itself and lead to what to do: a real link to the
// Software updates help topic (no hover on a touchscreen, same as the PSU
// chip), same-origin so it is no kiosk dead end.
func TestBaseLayoutUpdateChipSaysWhenAutoUpdateIsStuck(t *testing.T) {
	for _, stuck := range []bool{true, false} {
		t.Run(fmt.Sprintf("stuck=%v", stuck), func(t *testing.T) {
			InitI18n(realI18n(t), "en")
			funcs := FuncsFor("en")
			funcs["updateavailable"] = func() bool { return true }
			funcs["canselfupdate"] = func() bool { return false }
			funcs["updatedownloadlink"] = func() bool { return false }
			funcs["updateinstallbridge"] = func() bool { return false }
			funcs["autoupdatestuck"] = func() bool { return stuck }
			funcs["latestversion"] = func() string { return "9.9.9" }
			r, err := NewRenderer(
				filepath.Join("web", "ui", "layouts", "base.html"),
				filepath.Join("web", "ui", "pages", "pin.html"),
				funcs,
			)
			if err != nil {
				t.Fatalf("NewRenderer: %v", err)
			}
			w := httptest.NewRecorder()
			data := map[string]any{"title": "Change PIN", "theme": "", "menuItems": nil, "errKey": ""}
			if err := r.Render(w, "base", data); err != nil {
				t.Fatalf("Render: %v", err)
			}
			body := w.Body.String()
			stuckText := T("en", "status.update_auto_blocked")
			if stuckText == "status.update_auto_blocked" {
				t.Fatal("status.update_auto_blocked missing from en.json")
			}
			if got := strings.Contains(body, html.EscapeString(stuckText)); got != stuck {
				t.Fatalf("stuck chip text shown = %v, want %v", got, stuck)
			}
			if got := strings.Contains(body, `class="sb-item sb-update is-stuck"`); got != stuck {
				t.Fatalf("is-stuck marker (keeps the phone sale screen's status row visible) = %v, want %v", got, stuck)
			}
			if got := strings.Contains(body, `data-testid="sb-update-stuck" href="/help/updates"`); got != stuck {
				t.Fatalf("link to the updates help topic = %v, want %v", got, stuck)
			}
			if !stuck && !strings.Contains(body, "available for this install") {
				t.Fatalf("expected the unchanged unavailable_here chip when not stuck")
			}
		})
	}
}

// ut-docs#1232: the status bar's underpowered-PSU chip must render, be
// persistent (never dismissible, never a toast/modal, per the offline-first
// status-chip rule), carry the translated label, and — since the
// remediation text lives in title="" with no hover on a touchscreen till —
// be a real link to the matching help topic rather than an inert span
// (independent review finding).
func TestBaseLayoutPSUChipRendersWhenUnderpowered(t *testing.T) {
	InitI18n(realI18n(t), "en")
	funcs := FuncsFor("en")
	funcs["psuunderpowered"] = func() bool { return true }
	r, err := NewRenderer(
		filepath.Join("web", "ui", "layouts", "base.html"),
		filepath.Join("web", "ui", "pages", "pin.html"),
		funcs,
	)
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}
	w := httptest.NewRecorder()
	data := map[string]any{"title": "Change PIN", "theme": "", "menuItems": nil, "errKey": ""}
	if err := r.Render(w, "base", data); err != nil {
		t.Fatalf("Render: %v", err)
	}
	body := w.Body.String()
	idx := strings.Index(body, `class="sb-item sb-power"`)
	if idx == -1 {
		t.Fatalf("expected the status-bar PSU chip to render, got %.500s", body)
	}
	end := strings.Index(body[idx:], "</a>")
	if end == -1 {
		t.Fatalf("expected the PSU chip to be a link (<a>...</a>) to its help topic, got %.500s", body[idx:])
	}
	chip := body[idx : idx+end]
	if !strings.Contains(chip, `href="/help/power-supply"`) {
		t.Fatalf("expected the PSU chip to link to its help topic, got %q", chip)
	}
	if !strings.Contains(chip, "Power supply too weak") {
		t.Fatalf("expected the translated status.psu_underpowered label, got %q", chip)
	}
}

// The negative control: the chip must not render at all when the till
// isn't a Raspberry Pi, or is one with a healthy supply — pihealth.Current()
// defaults to zero (Underpowered=false) in both cases.
func TestBaseLayoutPSUChipAbsentWhenHealthy(t *testing.T) {
	InitI18n(realI18n(t), "en")
	funcs := FuncsFor("en")
	funcs["psuunderpowered"] = func() bool { return false }
	r, err := NewRenderer(
		filepath.Join("web", "ui", "layouts", "base.html"),
		filepath.Join("web", "ui", "pages", "pin.html"),
		funcs,
	)
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}
	w := httptest.NewRecorder()
	data := map[string]any{"title": "Change PIN", "theme": "", "menuItems": nil, "errKey": ""}
	if err := r.Render(w, "base", data); err != nil {
		t.Fatalf("Render: %v", err)
	}
	if body := w.Body.String(); strings.Contains(body, "sb-power") {
		t.Fatalf("expected no PSU chip when psuunderpowered is false, got %.500s", body)
	}
}

// The installed-plugin update chip (ut-docs#1953) gets the same treatment
// every sibling status chip has: prove it renders as a real <a> to /plugins
// carrying the translated label and the count, and prove it stays away
// entirely at zero. Rendering through the REAL plugins.CurrentPendingUpdates
// state rather than a stubbed func is the point — it is the wiring from the
// background scheduler's published count to the pixel a merchant sees, and
// nothing else covers it.
func TestBaseLayoutPluginUpdateChipRendersWhenPending(t *testing.T) {
	before := plugins.CurrentPendingUpdates()
	t.Cleanup(func() { plugins.PublishPendingUpdates(before) })
	plugins.PublishPendingUpdates(plugins.PendingUpdateStatus{Count: 3, LanguagePending: false})

	InitI18n(realI18n(t), "en")
	r, err := NewRenderer(
		filepath.Join("web", "ui", "layouts", "base.html"),
		filepath.Join("web", "ui", "pages", "pin.html"),
		FuncsFor("en"),
	)
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}
	w := httptest.NewRecorder()
	data := map[string]any{"title": "Change PIN", "theme": "", "menuItems": nil, "errKey": ""}
	if err := r.Render(w, "base", data); err != nil {
		t.Fatalf("Render: %v", err)
	}
	body := w.Body.String()
	idx := strings.Index(body, `class="sb-item sb-plugin-update"`)
	if idx == -1 {
		t.Fatalf("expected the status-bar plugin-update chip to render, got %.800s", body)
	}
	end := strings.Index(body[idx:], "</a>")
	if end == -1 {
		t.Fatalf("expected the plugin-update chip to be a link (<a>...</a>), got %.500s", body[idx:])
	}
	chip := body[idx : idx+end]
	if !strings.Contains(chip, `href="/plugins"`) {
		t.Fatalf("expected the plugin-update chip to link to /plugins, got %q", chip)
	}
	if !strings.Contains(chip, "Plugin updates available") {
		t.Fatalf("expected the translated status.plugin_updates_available label, got %q", chip)
	}
	if !strings.Contains(chip, "(3)") {
		t.Fatalf("expected the pending count in the chip, got %q", chip)
	}
	if strings.Contains(body, "sb-language-pack-update") {
		t.Fatalf("expected no language-pack chip when LanguagePending is false, got %.800s", body)
	}
}

// ut-docs#2783: a joined till never installs a plugin update itself — it
// follows the main till's versions (ut-docs#460) — so "Plugin updates
// available (N)" there was a chip the owner could not act on. On a joined
// till it says updates are installed from the main till, and links to the
// main till's own Plugins page where a cross-device link is actionable, or
// to this till's Tills page (which names the main till) on a kiosk where it
// is not.
func TestBaseLayoutPluginUpdateChipOnAJoinedTillPointsAtTheMainTill(t *testing.T) {
	before := plugins.CurrentPendingUpdates()
	t.Cleanup(func() { plugins.PublishPendingUpdates(before) })
	plugins.PublishPendingUpdates(plugins.PendingUpdateStatus{Count: 2, MainTillURL: "http://192.168.1.136:8080"})
	origLink := CrossDeviceLinkActionable
	t.Cleanup(func() { CrossDeviceLinkActionable = origLink })
	InitI18n(realI18n(t), "en")

	chipOf := func(t *testing.T) string {
		t.Helper()
		r, err := NewRenderer(
			filepath.Join("web", "ui", "layouts", "base.html"),
			filepath.Join("web", "ui", "pages", "pin.html"),
			FuncsFor("en"),
		)
		if err != nil {
			t.Fatalf("NewRenderer: %v", err)
		}
		w := httptest.NewRecorder()
		if err := r.Render(w, "base", map[string]any{"title": "Change PIN", "theme": "", "menuItems": nil, "errKey": ""}); err != nil {
			t.Fatalf("Render: %v", err)
		}
		body := w.Body.String()
		idx := strings.Index(body, `data-testid="sb-plugin-update"`)
		if idx == -1 {
			t.Fatalf("expected the plugin-update chip on a joined till, got %.800s", body)
		}
		open := strings.LastIndex(body[:idx], "<a ")
		end := strings.Index(body[idx:], "</a>")
		chip := body[open : idx+end]
		if strings.Contains(chip, "Plugin updates available") {
			t.Fatalf("a joined till must not offer updates it cannot install: %q", chip)
		}
		if !strings.Contains(chip, "Updates are installed from the main till") || !strings.Contains(chip, "(2)") {
			t.Fatalf("expected the main-till wording with the count, got %q", chip)
		}
		return chip
	}

	CrossDeviceLinkActionable = func() bool { return true }
	if chip := chipOf(t); !strings.Contains(chip, `href="http://192.168.1.136:8080/plugins"`) || !strings.Contains(chip, `hx-boost="false"`) {
		t.Fatalf("expected a link to the main till's Plugins page, got %q", chip)
	}
	CrossDeviceLinkActionable = func() bool { return false }
	if chip := chipOf(t); !strings.Contains(chip, `href="/settings#settings-tills-others"`) {
		t.Fatalf("on a kiosk (no way back from another device's UI) expected the local Tills page, got %q", chip)
	}
}

// The language-pack-specific chip (ut-docs#2299) is a SEPARATE element from
// the generic plugin-update chip above — both can render together (a
// joined till's pending language pack plus some other pending plugin type),
// so this proves the language-pack chip's own presence/wording/link rather
// than assuming it piggybacks on the generic chip's assertions.
func TestBaseLayoutLanguagePackUpdateChipRendersWhenLanguagePending(t *testing.T) {
	before := plugins.CurrentPendingUpdates()
	t.Cleanup(func() { plugins.PublishPendingUpdates(before) })
	plugins.PublishPendingUpdates(plugins.PendingUpdateStatus{Count: 1, LanguagePending: true})

	InitI18n(realI18n(t), "en")
	r, err := NewRenderer(
		filepath.Join("web", "ui", "layouts", "base.html"),
		filepath.Join("web", "ui", "pages", "pin.html"),
		FuncsFor("en"),
	)
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}
	w := httptest.NewRecorder()
	data := map[string]any{"title": "Change PIN", "theme": "", "menuItems": nil, "errKey": ""}
	if err := r.Render(w, "base", data); err != nil {
		t.Fatalf("Render: %v", err)
	}
	body := w.Body.String()
	idx := strings.Index(body, `class="sb-item sb-language-pack-update"`)
	if idx == -1 {
		t.Fatalf("expected the status-bar language-pack-update chip to render, got %.800s", body)
	}
	end := strings.Index(body[idx:], "</a>")
	if end == -1 {
		t.Fatalf("expected the language-pack chip to be a link (<a>...</a>), got %.500s", body[idx:])
	}
	chip := body[idx : idx+end]
	if !strings.Contains(chip, `href="/plugins"`) {
		t.Fatalf("expected the language-pack chip to link to /plugins, got %q", chip)
	}
	if !strings.Contains(chip, "Language pack update available") {
		t.Fatalf("expected the translated status.language_pack_update_available label, got %q", chip)
	}
}

// Negative control: LanguagePending false must never render the chip, even
// with other updates pending (Count > 0) — the two states are independent.
func TestBaseLayoutLanguagePackUpdateChipAbsentWhenNotLanguagePending(t *testing.T) {
	before := plugins.CurrentPendingUpdates()
	t.Cleanup(func() { plugins.PublishPendingUpdates(before) })
	plugins.PublishPendingUpdates(plugins.PendingUpdateStatus{Count: 2, LanguagePending: false})

	InitI18n(realI18n(t), "en")
	r, err := NewRenderer(
		filepath.Join("web", "ui", "layouts", "base.html"),
		filepath.Join("web", "ui", "pages", "pin.html"),
		FuncsFor("en"),
	)
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}
	w := httptest.NewRecorder()
	data := map[string]any{"title": "Change PIN", "theme": "", "menuItems": nil, "errKey": ""}
	if err := r.Render(w, "base", data); err != nil {
		t.Fatalf("Render: %v", err)
	}
	if body := w.Body.String(); strings.Contains(body, "sb-language-pack-update") {
		t.Fatalf("expected no language-pack chip when LanguagePending is false, got %.800s", body)
	}
}

// The negative control: no chip at all at zero — including on a freshly
// booted till whose scheduler has not ticked yet, which reads the same
// zero value.
func TestBaseLayoutPluginUpdateChipAbsentWhenNonePending(t *testing.T) {
	before := plugins.CurrentPendingUpdates()
	t.Cleanup(func() { plugins.PublishPendingUpdates(before) })
	plugins.PublishPendingUpdates(plugins.PendingUpdateStatus{Count: 0, LanguagePending: false})

	InitI18n(realI18n(t), "en")
	r, err := NewRenderer(
		filepath.Join("web", "ui", "layouts", "base.html"),
		filepath.Join("web", "ui", "pages", "pin.html"),
		FuncsFor("en"),
	)
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}
	w := httptest.NewRecorder()
	data := map[string]any{"title": "Change PIN", "theme": "", "menuItems": nil, "errKey": ""}
	if err := r.Render(w, "base", data); err != nil {
		t.Fatalf("Render: %v", err)
	}
	if body := w.Body.String(); strings.Contains(body, "sb-plugin-update") {
		t.Fatalf("expected no plugin-update chip when nothing is pending, got %.800s", body)
	}
}

func TestToJSON(t *testing.T) {
	got := toJSON(map[string]int{"a": 1})
	if string(got) != `{"a":1}` {
		t.Fatalf("toJSON = %s", got)
	}
}

// jsonVals is the shared, escape-safe helper for building an hx-vals JSON
// literal from a template (ut-docs#19): several partials (catalog_variants,
// suggestions, self_order_grid, basket) interpolated raw field values
// directly into a hand-written hx-vals='{"k":"{{ .V }}"}' literal, the same
// pattern that produced invalid JSON for any quoted name in buttons_admin.html
// (fixed there by internal/ui.SearchResult.AddVals, marshaling server-side).
// Unlike toJSON (template.JS, deliberately unescaped for <script> contexts),
// jsonVals returns a plain string so html/template still HTML-escapes it for
// the attribute-value context it's meant for — required because a literal
// apostrophe in the marshaled JSON would otherwise break out of hx-vals='...'
// (single-quoted), not just double-quote-breaking a hardcoded literal.
func TestJSONVals_QuotesBackslashesAndApostrophesSurvive(t *testing.T) {
	out, err := jsonVals("barcode", `weird"name\here'quote`, "qty", 3)
	if err != nil {
		t.Fatalf("jsonVals: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("jsonVals output is not valid JSON: %v (%s)", err, out)
	}
	if got["barcode"] != `weird"name\here'quote` {
		t.Errorf("barcode round-trip = %v", got["barcode"])
	}
	if got["qty"] != float64(3) {
		t.Errorf("qty round-trip = %v", got["qty"])
	}
}

func TestJSONVals_OddArgCountErrors(t *testing.T) {
	if _, err := jsonVals("barcode", "123", "orphan"); err == nil {
		t.Error("expected an error for an odd number of arguments")
	}
}

func TestJSONVals_NonStringKeyErrors(t *testing.T) {
	if _, err := jsonVals(1, "123"); err == nil {
		t.Error("expected an error for a non-string key")
	}
}

func TestMinorUnits(t *testing.T) {
	cases := []struct {
		in   any
		want int64
		ok   bool
	}{
		{moneypkg.FromMinor(1234), 1234, true},
		{int64(99), 99, true},
		{int(7), 7, true},
		{int32(8), 8, true},
		{"nope", 0, false},
		{1.5, 0, false},
	}
	for _, c := range cases {
		got, ok := minorUnits(c.in)
		if got != c.want || ok != c.ok {
			t.Fatalf("minorUnits(%v) = %d,%v; want %d,%v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestInitUIScaleClampsAndScalesRootPx(t *testing.T) {
	defer InitUIScale(1.0)
	InitUIScale(1.3)
	if got := uiScalePx(); got != "20.8" {
		t.Fatalf("uiScalePx(1.3) = %q; want 20.8", got)
	}
	InitUIScale(3.0) // out of range resets to 1.0
	if got := uiScalePx(); got != "16" {
		t.Fatalf("uiScalePx(out-of-range) = %q; want 16", got)
	}
	InitUIScale(0.4) // below range resets to 1.0
	if got := uiScalePx(); got != "16" {
		t.Fatalf("uiScalePx(below-range) = %q; want 16", got)
	}
}

// uiScaleCSS exposes the raw clamped multiplier (not pre-multiplied by 16px)
// so the sale screen's fluid, viewport-responsive root size (ut-docs#161,
// app.css's --fluid-fs) can be scaled further by the operator's manual
// Settings > UI scale choice via `calc(var(--ui-scale) * var(--fluid-fs))`,
// instead of the fixed 16px baseline uiScalePx bakes in.
func TestUIScaleCSSClampsToRawMultiplier(t *testing.T) {
	defer InitUIScale(1.0)
	InitUIScale(1.3)
	if got := uiScaleCSS(); got != "1.3" {
		t.Fatalf("uiScaleCSS(1.3) = %q; want 1.3", got)
	}
	InitUIScale(3.0) // out of range resets to 1.0
	if got := uiScaleCSS(); got != "1" {
		t.Fatalf("uiScaleCSS(out-of-range) = %q; want 1", got)
	}
	InitUIScale(0.4) // below range resets to 1.0
	if got := uiScaleCSS(); got != "1" {
		t.Fatalf("uiScaleCSS(below-range) = %q; want 1", got)
	}
}

func TestInitOSKModeValidatesInput(t *testing.T) {
	defer InitOSKMode("auto")
	InitOSKMode("on")
	if got := oskModeVal(); got != "on" {
		t.Fatalf("oskModeVal = %q; want on", got)
	}
	InitOSKMode("bogus")
	if got := oskModeVal(); got != "auto" {
		t.Fatalf("oskModeVal after invalid mode = %q; want auto", got)
	}
}

// ut-docs#2282: the sale-screen prompt-placement setting is published to
// templates (data-order-type-prompt-mode on <body>) the same fail-safe way
// InitOSKMode publishes data-osk -- an unrecognized/unset value must never
// surface as-is (a typo'd or pre-this-card empty settings row would
// otherwise render an attribute the sale screen's JS doesn't know how to
// read), it must fall back to "top", the documented default.
func TestInitOrderTypePromptModeValidatesInput(t *testing.T) {
	defer InitOrderTypePromptMode("top")
	InitOrderTypePromptMode("before_item")
	if got := orderTypePromptModeVal(); got != "before_item" {
		t.Fatalf("orderTypePromptModeVal = %q; want before_item", got)
	}
	InitOrderTypePromptMode("at_pay")
	if got := orderTypePromptModeVal(); got != "at_pay" {
		t.Fatalf("orderTypePromptModeVal = %q; want at_pay", got)
	}
	InitOrderTypePromptMode("bogus")
	if got := orderTypePromptModeVal(); got != "top" {
		t.Fatalf("orderTypePromptModeVal after invalid mode = %q; want top", got)
	}
}

// ut-docs#3632: "off" is a fourth real mode (a shop with no eat-in), not
// an unknown value -- it must survive InitOrderTypePromptMode rather than
// being clamped back to "top", and OrderTypeOff reports it.
func TestInitOrderTypePromptModeAcceptsOff(t *testing.T) {
	defer InitOrderTypePromptMode("top")
	InitOrderTypePromptMode("off")
	if got := orderTypePromptModeVal(); got != "off" {
		t.Fatalf("orderTypePromptModeVal = %q; want off", got)
	}
	if !OrderTypeOff() {
		t.Fatal("OrderTypeOff() = false with mode off")
	}
	for _, m := range []string{"top", "before_item", "at_pay", "", "bogus"} {
		InitOrderTypePromptMode(m)
		if OrderTypeOff() {
			t.Fatalf("OrderTypeOff() = true with mode %q", m)
		}
	}
}

func TestOrderTypePromptModeExposedToTemplates(t *testing.T) {
	defer InitOrderTypePromptMode("top")
	InitOrderTypePromptMode("at_pay")
	fn := FuncsFor("en")["ordertypepromptmode"].(func() string)
	if got := fn(); got != "at_pay" {
		t.Fatalf("ordertypepromptmode template func = %q; want at_pay", got)
	}
}

func TestInitIdleLockConvertsMinutesAndClampsNegative(t *testing.T) {
	defer InitIdleLock(0)
	InitIdleLock(5)
	if got := idleLockSecs.Load(); got != 300 {
		t.Fatalf("idleLockSecs = %d; want 300", got)
	}
	InitIdleLock(-3)
	if got := idleLockSecs.Load(); got != 0 {
		t.Fatalf("idleLockSecs negative = %d; want 0", got)
	}
}

func TestInitKioskExposedToTemplates(t *testing.T) {
	InitKiosk(true)
	defer InitKiosk(false)
	kioskFn := FuncsFor("en")["kiosk"].(func() bool)
	if !kioskFn() {
		t.Fatal("kiosk template func = false after InitKiosk(true)")
	}
	InitKiosk(false)
	if kioskFn() {
		t.Fatal("kiosk template func = true after InitKiosk(false)")
	}
}

// ut-docs#4324, #4396: no "selforder" template func — a till-wide mode flag
// can't tell a customer from a signed-in manager.
func TestNoSelfOrderTemplateFunc(t *testing.T) {
	if _, ok := FuncsFor("en")["selforder"]; ok {
		t.Fatal(`"selforder" template func is back: a till-wide mode flag can't tell a customer from a signed-in manager (ut-docs#4324)`)
	}
}

func TestCurrenciesRegistryIsUsable(t *testing.T) {
	all := Currencies()
	if len(all) == 0 {
		t.Fatal("Currencies() is empty")
	}
	seenGBP := false
	for _, c := range all {
		if c.Code == "" || c.Display == "" || c.Name == "" {
			t.Fatalf("currency with empty field: %+v", c)
		}
		if c.Code == "GBP" {
			seenGBP = true
		}
	}
	if !seenGBP {
		t.Fatal("GBP missing from the currency registry")
	}
}

func TestImgVersionOnlyStampsPublicURLs(t *testing.T) {
	if got := imgVersion("/public/items/a.png"); !strings.HasPrefix(got, "/public/items/a.png?v=") {
		t.Fatalf("imgVersion(public) = %q; want ?v= suffix", got)
	}
	if got := imgVersion("/ui/logo.png"); got != "/ui/logo.png" {
		t.Fatalf("imgVersion(non-public) = %q; want unchanged", got)
	}
	if got := imgVersion("public/items/a.png"); got != "public/items/a.png" {
		t.Fatalf("imgVersion(no leading slash) = %q; want unchanged", got)
	}
}

func TestIsRTL(t *testing.T) {
	cases := map[string]bool{
		"fa": true, "fa-IR": true, "ar_SA": true, "he": true, "ur": true,
		"en": false, "en-GB": false, "tr": false, "": false,
	}
	for locale, want := range cases {
		if got := IsRTL(locale); got != want {
			t.Fatalf("IsRTL(%q) = %v; want %v", locale, got, want)
		}
	}
}

// ut-docs#4375 (ADR-0160 §8): he and ur join ar/fa as right-to-left. IsRTL
// alone is not the acceptance -- <html dir> comes from the template's `dir`
// func, so pin that wiring for every RTL locale a bundle can bring.
func TestDirFuncRTLLocales(t *testing.T) {
	cases := map[string]string{
		"ar": "rtl", "fa": "rtl", "he": "rtl", "he-IL": "rtl", "ur": "rtl", "ur_PK": "rtl",
		"en": "ltr", "de": "ltr", "tr": "ltr",
	}
	for locale, want := range cases {
		dir, ok := FuncsFor(locale)["dir"].(func() string)
		if !ok {
			t.Fatalf("FuncsFor(%q)[\"dir\"] is not a func() string", locale)
		}
		if got := dir(); got != want {
			t.Errorf("dir() for %q = %q; want %q", locale, got, want)
		}
	}
}

// ut-docs#1537: on Android the chip must be an ACTIONABLE BUTTON that installs,
// not a link that navigates to Settings. The owner's report was blunt — "it
// should update the app even when I click on the bottom of the screen on the
// update green button" — and ut-docs#1534 had only made the destination
// reachable, not the chip itself useful.
//
// This also pins that the chip carries its own translated strings as data-*
// attributes: the handler lives in base.html's inline JS, which cannot call
// T() at click time, and the previous desktop handler's answer to that was
// hardcoded English marked `i18n:ignore` (ut-docs#205). A German till must not
// flash English at the operator mid-update.
func TestBaseLayoutAndroidUpdateChipIsAnInstallButton(t *testing.T) {
	InitI18n(realI18n(t), "en")
	funcs := FuncsFor("en")
	funcs["updateavailable"] = func() bool { return true }
	funcs["canselfupdate"] = func() bool { return false }
	funcs["updatedownloadlink"] = func() bool { return false }
	funcs["updateinstallbridge"] = func() bool { return true }
	funcs["latestversion"] = func() string { return "9.9.9" }
	r, err := NewRenderer(
		filepath.Join("web", "ui", "layouts", "base.html"),
		filepath.Join("web", "ui", "pages", "pin.html"),
		funcs,
	)
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}
	w := httptest.NewRecorder()
	data := map[string]any{"title": "Change PIN", "theme": "", "menuItems": nil, "errKey": ""}
	if err := r.Render(w, "base", data); err != nil {
		t.Fatalf("Render: %v", err)
	}
	body := w.Body.String()

	idx := strings.Index(body, `id="sb-android-update-btn"`)
	if idx == -1 {
		t.Fatalf("expected an Android install button in the status bar, got %.800s", body)
	}
	end := strings.Index(body[idx:], "</button>")
	if end == -1 {
		t.Fatalf("expected the Android update chip to be a <button>, not a link — a link only navigates, which is the bug (ut-docs#1537), got %.500s", body[idx:])
	}
	chip := body[idx : idx+end]
	if strings.Contains(chip, "href=") {
		t.Errorf("the Android update chip must not be a navigation link, got %q", chip)
	}
	if !strings.Contains(chip, "9.9.9") {
		t.Errorf("the chip should name the available version, got %q", chip)
	}
	// Every state the click handler can reach must have a translated string
	// available to it, or that state renders as nothing at all.
	for _, attr := range []string{"data-confirm", "data-downloading", "data-failed", "data-locked", "data-nobridge"} {
		if !strings.Contains(chip, attr+`="`) {
			t.Errorf("chip is missing %s, so that state would render empty in a non-English locale: %q", attr, chip)
		}
	}
	if strings.Contains(chip, `data-confirm=""`) || strings.Contains(chip, `data-downloading=""`) {
		t.Errorf("a chip state resolved to an empty string — the key is missing from the locale: %q", chip)
	}
}

// ut-docs#3079 (cashier is sale-only): the status bar's "Register this till"
// link (/settings#registration) and the plugin / language-pack update links
// (/plugins) lead to settings- and plugin_management-gated pages, so they
// render only for a viewer who passes those predicates — evaluated per
// request through the checker pages.Init installs (InitRailVisibility).
func TestBaseLayoutStatusBarAdminLinksFollowViewer(t *testing.T) {
	before := plugins.CurrentPendingUpdates()
	t.Cleanup(func() { plugins.PublishPendingUpdates(before) })
	plugins.PublishPendingUpdates(plugins.PendingUpdateStatus{Count: 2, LanguagePending: true})
	InitRailVisibility(func(r *http.Request, predicate string) bool {
		return r.Header.Get("X-Test-Role") == "manager"
	})
	t.Cleanup(func() { InitRailVisibility(nil) })
	InitI18n(realI18n(t), "en")

	render := func(role string) string {
		req := httptest.NewRequest(http.MethodGet, "/pin", nil)
		req.Header.Set("X-Test-Role", role)
		funcs := withHelpHref(FuncsFor("en"), req)
		funcs["enrolled"] = func() bool { return false }
		funcs["enrolledviamain"] = func() bool { return false }
		files := append([]string{renderFiles[0], "ui/pages/pin.html"}, renderFiles[1:]...)
		tpl, err := ClonedTemplate("statusbar-3079:"+role, "base.html", funcs, files...)
		if err != nil {
			t.Fatalf("ClonedTemplate: %v", err)
		}
		w := httptest.NewRecorder()
		data := map[string]any{"title": "Change PIN", "theme": "", "menuItems": nil, "errKey": ""}
		if err := tpl.ExecuteTemplate(w, "base", data); err != nil {
			t.Fatalf("execute base: %v", err)
		}
		return w.Body.String()
	}
	links := []string{`href="/settings#registration"`, `class="sb-item sb-plugin-update"`, `class="sb-item sb-language-pack-update"`}
	cashier := render("cashier")
	for _, l := range links {
		if strings.Contains(cashier, l) {
			t.Errorf("cashier status bar still renders %s", l)
		}
	}
	manager := render("manager")
	for _, l := range links {
		if !strings.Contains(manager, l) {
			t.Errorf("manager status bar lost %s", l)
		}
	}
}

// ut-docs#3079: on an Android till the "Update available — Download" chip
// answers a cashier's 403 by sending them to /settings#android-update,
// which a cashier can no longer open. So the install button renders only
// for a viewer allowed "settings"; a cashier gets the plain status line.
func TestBaseLayoutAndroidUpdateChipFollowsViewer(t *testing.T) {
	origAvail, origBridge := UpdateAvailable, UpdateInstallBridge
	UpdateAvailable = func() bool { return true }
	UpdateInstallBridge = func() bool { return true }
	t.Cleanup(func() { UpdateAvailable, UpdateInstallBridge = origAvail, origBridge })
	InitRailVisibility(func(r *http.Request, predicate string) bool {
		return r.Header.Get("X-Test-Role") == "manager"
	})
	t.Cleanup(func() { InitRailVisibility(nil) })
	InitI18n(realI18n(t), "en")
	render := func(role string) string {
		req := httptest.NewRequest(http.MethodGet, "/pin", nil)
		req.Header.Set("X-Test-Role", role)
		funcs := withHelpHref(FuncsFor("en"), req)
		funcs["canselfupdate"] = func() bool { return false }
		funcs["updatedownloadlink"] = func() bool { return false }
		files := append([]string{renderFiles[0], "ui/pages/pin.html"}, renderFiles[1:]...)
		tpl, err := ClonedTemplate("android-chip-3079:"+role, "base.html", funcs, files...)
		if err != nil {
			t.Fatalf("ClonedTemplate: %v", err)
		}
		w := httptest.NewRecorder()
		if err := tpl.ExecuteTemplate(w, "base", map[string]any{"title": "Change PIN", "theme": "", "menuItems": nil, "errKey": ""}); err != nil {
			t.Fatalf("execute base: %v", err)
		}
		return w.Body.String()
	}
	if body := render("cashier"); strings.Contains(body, `id="sb-android-update-btn"`) || !strings.Contains(body, `class="sb-item sb-update is-info"`) {
		// ut-docs#6551: the plain line became the non-interactive "ask a manager" pill.
		t.Errorf("cashier: want the ask-a-manager pill, not the install button")
	}
	if body := render("manager"); !strings.Contains(body, `id="sb-android-update-btn"`) {
		t.Errorf("manager lost the Android install chip")
	}
}

// ut-docs#7793: after a failed apply the status-bar button must not read
// "Update failed — see logs". Its script carries the retry label; the banner
// holds the reason.
func TestBaseLayout_UpdateButtonNotFinishedLabel_7793(t *testing.T) {
	InitI18n(realI18n(t), "en")
	funcs := FuncsFor("en")
	funcs["updateavailable"] = func() bool { return true }
	funcs["canselfupdate"] = func() bool { return true }
	funcs["updatedownloadlink"] = func() bool { return false }
	funcs["latestversion"] = func() string { return "9.9.9" }
	r, err := NewRenderer(
		filepath.Join("web", "ui", "layouts", "base.html"),
		filepath.Join("web", "ui", "pages", "pin.html"),
		funcs,
	)
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}
	w := httptest.NewRecorder()
	data := map[string]any{"title": "Change PIN", "theme": "", "menuItems": nil, "errKey": ""}
	if err := r.Render(w, "base", data); err != nil {
		t.Fatalf("Render: %v", err)
	}
	body := w.Body.String()
	if !strings.Contains(body, `id="sb-update-btn"`) {
		t.Fatalf("expected the self-apply button, got %.300s", body)
	}
	if !strings.Contains(body, T("en", "status.update_not_finished")) {
		t.Errorf("update button script lacks the %q label", T("en", "status.update_not_finished"))
	}
	if strings.Contains(body, "Update failed — see logs") {
		t.Error("the bare \"Update failed — see logs\" label is back")
	}
}

// ut-docs#7793: the update-apply failure banner reuses the shared #pos-alert,
// which app.js's htmx:afterRequest handler hides after any successful request
// (the status bar polls every 5 s) unless data-sticky="1". The failed branch
// must therefore set sticky right after un-hiding the banner.
func TestBaseLayout_UpdateFailureBannerIsSticky_7793(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "web", "ui", "layouts", "base.html"))
	if err != nil {
		t.Fatalf("read base.html: %v", err)
	}
	src := string(raw)
	// Since ut-docs#7799 every update failure (the POST refusal and the
	// polled status error) goes through one showAlert helper.
	start := strings.Index(src, "function showAlert(text) {")
	if start < 0 {
		t.Fatal("update-apply showAlert helper not found in base.html")
	}
	end := strings.Index(src[start:], "\n        }\n")
	if end < 0 {
		t.Fatal("end of the update-apply showAlert helper not found in base.html")
	}
	branch := src[start : start+end]
	if !strings.Contains(src, "showAlert(st.error)") || !strings.Contains(src, "showAlert(res.error)") {
		t.Error("update failures (status error, POST refusal) no longer go through showAlert")
	}
	if !strings.Contains(branch, "pa.hidden = false;") {
		t.Fatal("failed branch no longer shows the #pos-alert banner")
	}
	if !strings.Contains(branch, "pa.dataset.sticky = '1';") {
		t.Error("update failure banner is not sticky: the 5 s status poll hides #pos-alert (app.js htmx:afterRequest)")
	}
}

// ut-docs#7578: the chip is hidden while the notification centre is on (the
// update.plugins row replaces it) and unchanged while it is off.
func pluginChipBody(t *testing.T, st plugins.PendingUpdateStatus, centre, actionable bool) string {
	t.Helper()
	before := plugins.CurrentPendingUpdates()
	t.Cleanup(func() { plugins.PublishPendingUpdates(before) })
	plugins.PublishPendingUpdates(st)
	origLink := CrossDeviceLinkActionable
	t.Cleanup(func() { CrossDeviceLinkActionable = origLink })
	CrossDeviceLinkActionable = func() bool { return actionable }
	notify.SetCenterOn(centre)
	t.Cleanup(func() { notify.SetCenterOn(false) })
	InitI18n(realI18n(t), "en")
	r, err := NewRenderer(
		filepath.Join("web", "ui", "layouts", "base.html"),
		filepath.Join("web", "ui", "pages", "pin.html"),
		FuncsFor("en"),
	)
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}
	w := httptest.NewRecorder()
	if err := r.Render(w, "base", map[string]any{"title": "Change PIN", "theme": "", "menuItems": nil, "errKey": ""}); err != nil {
		t.Fatalf("Render: %v", err)
	}
	return w.Body.String()
}

func TestPluginUpdateChip_HiddenWhileCentreOn(t *testing.T) {
	for name, c := range map[string]struct {
		st         plugins.PendingUpdateStatus
		actionable bool
	}{
		"main":               {plugins.PendingUpdateStatus{Count: 3}, true},
		"joined actionable":  {plugins.PendingUpdateStatus{Count: 3, MainTillURL: "http://192.168.1.136:8080"}, true},
		"joined not actable": {plugins.PendingUpdateStatus{Count: 3, MainTillURL: "http://192.168.1.136:8080"}, false},
	} {
		if body := pluginChipBody(t, c.st, true, c.actionable); strings.Contains(body, "sb-plugin-update") {
			t.Errorf("%s: chip must be absent while the centre is on", name)
		}
	}
}

func TestPluginUpdateChip_UnchangedWhileCentreOff(t *testing.T) {
	cases := []struct {
		name       string
		st         plugins.PendingUpdateStatus
		actionable bool
		href       string
	}{
		{"main", plugins.PendingUpdateStatus{Count: 3}, true, `href="/plugins"`},
		{"joined actionable", plugins.PendingUpdateStatus{Count: 3, MainTillURL: "http://192.168.1.136:8080"}, true, `href="http://192.168.1.136:8080/plugins" target="_blank" rel="noopener" hx-boost="false"`},
		{"joined not actionable", plugins.PendingUpdateStatus{Count: 3, MainTillURL: "http://192.168.1.136:8080"}, false, `href="/settings#settings-tills-others"`},
	}
	for _, c := range cases {
		body := pluginChipBody(t, c.st, false, c.actionable)
		want := `<a class="sb-item sb-plugin-update" ` + c.href + ` data-testid="sb-plugin-update">`
		if !strings.Contains(body, want) {
			t.Errorf("%s: centre-off chip changed, want %q", c.name, want)
		}
	}
}
