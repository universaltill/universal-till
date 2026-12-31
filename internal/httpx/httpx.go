package httpx

import (
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/countries"
	"github.com/universaltill/universal-till/internal/localetag"
	"github.com/universaltill/universal-till/internal/refdata"

	"golang.org/x/text/language"
	"golang.org/x/text/language/display"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/fxlevel"
	"github.com/universaltill/universal-till/internal/manual"
	moneypkg "github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/msgfmt"
	"github.com/universaltill/universal-till/internal/noticeread"
	"github.com/universaltill/universal-till/internal/notify"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/pihealth"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/releasenotes"
	"github.com/universaltill/universal-till/internal/selfupdate"
	"github.com/universaltill/universal-till/internal/uislot"
	"github.com/universaltill/universal-till/internal/updates"
	uiassets "github.com/universaltill/universal-till/web"
)

// CrossDeviceLinkActionable is the platform seam behind the
// crossdevicelinkactionable template func (ut-docs#390/#1057): defaults to
// the real selfupdate.DownloadLinkActionableNow() predicate (windows/darwin
// = true, unix kiosk = false), but is a var — not a direct call — so a test
// in another package that renders one of these templates can stub it to
// exercise BOTH the actionable and inactionable render paths regardless of
// the OS the test suite happens to run on, rather than only ever asserting
// whichever answer the test runner's own GOOS gives. Restore the original
// value (e.g. via t.Cleanup) after overriding it.
var CrossDeviceLinkActionable = selfupdate.DownloadLinkActionableNow

// UpdateInstallBridge is the platform seam behind the updateinstallbridge
// template func (ut-docs#1246): true only where the native shell can drive
// the OS package installer, which today means Android. A var — not a direct
// call — for the same reason as CrossDeviceLinkActionable above:
// a test rendering settings.html can then exercise BOTH branches instead of
// only the one its own GOOS gives, and the Android update UI is otherwise
// untestable on every machine that builds it (ut-docs#1534). Restore the
// original value (e.g. via t.Cleanup) after overriding it.
var UpdateInstallBridge = selfupdate.InstallBridgeAvailableNow

// UpdateAvailable is the seam behind the updateavailable template func
// (ut-docs#1545). Same reason as UpdateInstallBridge above: the update UI is
// now gated on BOTH platform and freshness, and without a seam a test cannot
// render the "an update exists" branch at all — it would depend on whatever
// the real GitHub API happened to say when the suite ran. Restore the original
// value (e.g. via t.Cleanup) after overriding it.
var UpdateAvailable = func() bool { return updates.Current().Available }

// PlanPurchaseAllowed is the seam behind the planpurchaseallowed template func
// (ut-docs#5868). On iOS the closed #subscription-panel dialog must not be in
// the DOM at all (App Store 3.1, ut-docs#3434). httpx cannot import
// internal/pages, so pages sets this to its planPurchaseAllowed predicate at
// init; the default (true) leaves any binary or test that never imports pages
// unchanged.
var PlanPurchaseAllowed = func() bool { return true }

// AccountLinkOutAllowed is the seam behind the accountlinkoutallowed template
// func (ut-docs#6401). One definition of the rule (platform AND channel, incl.
// the iOS rule) lives in internal/pages and is set at init, like
// PlanPurchaseAllowed above.
var AccountLinkOutAllowed = func() bool { return true }

var baseFuncs = template.FuncMap{
	// maxStoreNameRunes is the shop-name input cap (ut-docs#5774).
	"maxStoreNameRunes": func() int { return config.MaxStoreNameRunes },
	// planpurchaseallowed is false on iOS (ut-docs#5868); see PlanPurchaseAllowed.
	"planpurchaseallowed": func() bool { return PlanPurchaseAllowed() },
	// ut-docs#4370: request-bound by withTranslateMode; false everywhere else.
	"translatemode": func() bool { return false },
	// ut-docs#3735: request-bound by withHelpHref; false everywhere else.
	"windowtoggle": func() bool { return false },
	// ut-docs#6154: request-bound by withHelpHref / WithBrowserPrint; false elsewhere.
	"browserprintoff": func() bool { return false },
	// ut-docs#7831: request-bound by withHelpHref; the signed-out marker elsewhere.
	"operatormarker": func() string { return operatorAnon },
	// ut-docs#7449: the extended zoom switch; process-wide, see InitZoomExtended.
	"zoomext": func() bool { return zoomExtended.Load() },
	// runelen: a field's `size` attribute must track how many CHARACTERS
	// will actually show, not how many bytes the string takes (ut-docs#3319
	// review finding) — Go's builtin `len` on a string is byte length, which
	// for an fa/ar value makes the field render up to ~2x too wide on an
	// engine that still honours `size` as a fallback to `field-sizing`.
	"runelen":         func(s string) int { return utf8.RuneCountInString(s) },
	"div100":          func(cents int64) float64 { return float64(cents) / 100.0 },
	"bpPercent":       func(bp int64) string { return fmt.Sprintf("%.2f%%", float64(bp)/100.0) },
	"appversion":      func() string { return buildinfo.Version },
	"updateavailable": func() bool { return UpdateAvailable() },
	// updatestate: what this till can do about a waiting update (ADR-0193,
	// ut-docs#6387): the status-bar chip branches on it and the notification
	// centre's update row stores it as its variant, so they cannot disagree.
	"updatestate": func() string { st, _ := CurrentUpdateState(); return string(st) },
	// inappupdateallowed is false on the Google Play and App Store channels
	// (ADR-0194 §2.3, ut-docs#6388): the store updates the app, so no update
	// card, check button or install control is rendered.
	"inappupdateallowed": func() bool { return buildinfo.CurrentChannel().InAppUpdateAllowed() },
	// accountlinkoutallowed is false on those channels too: the claim code is
	// text only, never a link or QR (ut-docs#6401).
	"accountlinkoutallowed": func() bool { return AccountLinkOutAllowed() },
	// bdihost escapes an already-translated sentence and wraps each literal
	// host name in <bdi>, so it keeps its direction inside an RTL sentence
	// (ut-docs#7304 L7).
	"bdihost": func(sentence, host string) template.HTML {
		if host == "" {
			return template.HTML(template.HTMLEscapeString(sentence))
		}
		return template.HTML(strings.ReplaceAll(template.HTMLEscapeString(sentence), template.HTMLEscapeString(host), "<bdi>"+template.HTMLEscapeString(host)+"</bdi>"))
	},
	// storechannel is the install channel name (build constant, ADR-0194).
	"storechannel":  func() string { return string(buildinfo.CurrentChannel()) },
	"latestversion": func() string { return updates.Current().Latest },
	"canselfupdate": func() bool { return UpdateCanSelf() },
	// autoupdatestuck: auto-update is on and an update is waiting, but this
	// linux install can't apply it itself (ut-docs#2733) — the chip then says
	// so and links to what to do instead of the generic unavailable_here.
	// Published by internal/pages' auto-update scheduler every tick.
	"autoupdatestuck": func() bool { return UpdateAutoStuck() },
	// updatestagedversion / updateinstallsat: a downloaded update is waiting
	// for the update window (ut-docs#8493). Published by the scheduler.
	"updatestagedversion":   func() string { return UpdateStagedChip().Version },
	"updateinstallsat":      func() string { return UpdateStagedChip().At },
	"updateinstalltomorrow": func() bool { return UpdateStagedChip().Tomorrow },
	// releasenoticeversion: the version the after-update "what's new" chip
	// announces ("v0.30.6"), or "" (ut-docs#3091). Not gated on self-order
	// mode (ut-docs#4394): the customer-facing kiosk pages never include
	// base.html, and base.html gates the chip on `allowed "settings"` so a
	// cashier never sees it — a manager on a self-order till does.
	"releasenoticeversion": releasenotes.NoticeVersion,
	// notificationcenter: the notification centre is on (ADR-0193, setting
	// notifications.enabled, default off). In-memory flag: no query per render.
	"notificationcenter": notify.CenterOn,
	// registrationnoticepending: a set-up till has not shown the "what this
	// till tells us" notice yet (ADR-0200, ut-docs#6559): the status bar
	// offers a link to Settings > Privacy, where it is shown. Cleared the
	// moment the notice is shown.
	"registrationnoticepending": enroll.NoticePending,
	// noticereadpending: a set-up till's shop has no "I have read this"
	// receipt for the current notice (ut-docs#7716); the quiet status-bar item.
	"noticereadpending": noticeread.Pending,
	// updatedownloadlink: whether the status-bar chip's fallback (when
	// canselfupdate is false) may show an actionable website link — false on
	// a unix kiosk, where that link is a dead end (ut-docs#147/#159). Mirrors
	// internal/pages/update_api.go's updateUnavailableHTML via the shared
	// selfupdate.DownloadLinkActionable predicate.
	"updatedownloadlink": func() bool { return UpdateDownloadLink() },
	// updateinstallbridge: Android only. The Go core can never self-swap
	// there (it ships as a native library inside the APK — only the package
	// installer may replace an app's own code), so canselfupdate is false by
	// design, but the native shell CAN drive that installer. Without this the
	// chip fell through to the unix-kiosk dead-end text and the operator was
	// told to reinstall by hand for every build (ut-docs#1246). Keep in step
	// with internal/pages/update_api.go's updateUnavailableHTML, which makes
	// the same distinction for the Settings page. Indirected through the
	// UpdateInstallBridge var above so a test can stub the platform seam.
	"updateinstallbridge": func() bool { return UpdateInstallBridge() },
	// crossdevicelinkactionable: whether a link to ANOTHER device (a replica
	// linking to its primary till's own UI, ut-docs#390) is safe to make
	// clickable — false on a unix kiosk (fullscreen, no chrome, no way back
	// once followed) or a desktop shell with no window-escape handling. Same
	// underlying platform signal as updatedownloadlink above (deliberately
	// not the same template-func name — that one reads as update-specific at
	// a call site that has nothing to do with updates); both wrap the one
	// shared selfupdate.DownloadLinkActionable predicate so there is still
	// only one place that decides "does this install have real, recoverable
	// browser chrome." Indirected through the CrossDeviceLinkActionable var
	// below rather than calling selfupdate.DownloadLinkActionableNow()
	// directly, so callers rendering this template from another package can
	// stub the platform seam instead of asserting whatever runtime.GOOS the
	// test happens to run on (ut-docs#1057).
	"crossdevicelinkactionable": func() bool { return CrossDeviceLinkActionable() },
	"anyfileaccept":             anyFileAccept,
	"enrolled":                  func() bool { return enroll.CurrentStatus().Registered },
	"enrolledviamain":           func() bool { return enroll.CurrentStatus().ViaMainTill }, // ut-docs#2753
	"enrolstore":                func() string { return enroll.CurrentStatus().StoreID },
	"enroldevice":               func() string { return enroll.CurrentStatus().DeviceID },
	// psuunderpowered: ut-docs#1232 — a Raspberry Pi whose power supply
	// can't negotiate 5V/5A restricts USB peripheral current (this till's
	// own touchscreen is USB) with no on-screen warning today; the status
	// bar's persistent chip surfaces internal/pihealth's local, offline
	// check. Always false on non-Pi platforms.
	"psuunderpowered": func() bool { return pihealth.Current().Underpowered },
	// pluginupdatesavailable/pluginupdatescount: StartPluginUpdateScheduler
	// (ut-docs#1953) publishes the count of installed-plugin updates still
	// waiting on a merchant decision — everything it didn't auto-apply
	// itself (a language pack auto-applies silently; anything else needs a
	// human). Same always-cheap, no-DB-query, offline-safe status-bar chip
	// pattern as updateavailable/latestversion above, just for plugins
	// instead of the core app.
	"pluginupdatesavailable": func() bool { return plugins.CurrentPendingUpdates().Count > 0 },
	// urgentpluginwaiting: an urgent payment plugin fix needs a manager (ADR-0287).
	"urgentpluginwaiting": plugins.UrgentWaiting,
	"pluginupdatescount":  func() int { return plugins.CurrentPendingUpdates().Count },
	// languagepackupdateavailable: a language pack normally auto-applies
	// silently (see pluginupdatesavailable above), so this is only true in
	// the two cases that leave one pending anyway — a joined till, which
	// never applies locally (ut-docs#460), or a failed auto-apply — and
	// distinguishes that specifically from the generic "N plugin updates"
	// count above (ut-docs#2299).
	"languagepackupdateavailable": func() bool { return plugins.CurrentPendingUpdates().LanguagePending },
	// pluginupdatesfrommain/maintillurl (ut-docs#2783): on a joined till the
	// plugin-update chip says updates are installed from the main till and
	// points there — a joined till follows the main till's plugin versions
	// (ut-docs#460) and can't install one itself.
	"pluginupdatesfrommain": func() bool { return plugins.CurrentPendingUpdates().MainTillURL != "" },
	"maintillurl":           func() string { return plugins.CurrentPendingUpdates().MainTillURL },
	"jsonVals":              jsonVals,
	// Default target for the nav's contextual "?" — the manual's index.
	// Render() overrides this per request with the topic documenting the page
	// actually being rendered; fragment renderers that also parse nav.html
	// (internal/ui, RenderWith) keep this fallback rather than failing to
	// parse, which is why it lives in the base map at all.
	"helpHref": func() string { return "/help" },
	// The nav's Back link target (ADR-0137, ut-docs#3352): the page's
	// declared parent, "" = no Back. Request-less fallback "" for the same
	// reason as helpHref above; withHelpHref binds it to the request path.
	"backHref": func() string { return "" },
	// Explicit contextual "?" for a SECTION of a page whose route is already
	// claimed by another topic (the settings cards). Locale-less fallback for
	// the same reason as helpHref above; FuncsFor overrides it locale-bound.
	"helpLink": func(id string) template.HTML { return helpLinkHTML(id, DefaultLocale()) },
	"hint":     func(text string) template.HTML { return hintHTML(text, DefaultLocale()) },
	"helpHint": func(id, text string) template.HTML { return helpHintHTML(id, text, DefaultLocale()) },
	// {{ range railEntries }} — the nav rail's primary links, resolved from
	// uislot.CoreRail + the active `layout` plugins' rail-slot amendments
	// (ADR-0088, ut-docs#1912; rail.go). Locale-less fallback for the same
	// reason as helpHref/helpLink above (fragment renderers parse nav.html
	// with baseFuncs only); FuncsFor overrides it locale-bound.
	"railEntries": func() []RailEntry { return railEntriesFor(DefaultLocale(), requestVisibility(nil)) },
	// {{ with officenav }} — the back office tree (office.go); nil without a
	// request to build it for.
	"officenav":   func() *OfficeNav { return nil },
	"displaymode": DisplayMode,
	// {{ if allowed "settings" }} — does THIS request pass a core VisibleIf
	// predicate (ut-docs#3079: base.html's status-bar links to /settings and
	// /plugins). Request-less fallback: fails closed once pages.Init has
	// installed a checker (requestVisibility); withHelpHref binds it per
	// request on every whole-page render path.
	"allowed": func(predicate string) bool { return allowedFunc(requestVisibility(nil))(predicate) },
	// {{ icon "lock" }} — inline SVG rail icons (icons.go, ut-docs#1423).
	"icon": iconHTML,
	// {{ dict "k" v ... }} — per-call parameters for a shared partial
	// (list_header.html / record_dialog.html, ut-docs#2010), so a page
	// adopts the list/edit standard with a template-only change.
	"dict": dict,
	// {{ $_ := req . "id" "formID" }} — the FIRST line of a shared partial:
	// an execute-time error naming the key when a required dict key is
	// absent or empty. Without it a misspelled key renders as "" at HTTP
	// 200 (Save bound to form="", a New button targeting no dialog) — see
	// req below.
	"req": req,
}

// dict builds a map for {{ template "x" (dict "k" v ...) }}. An odd-length
// argument list or a non-string key is an execute-time error rather than a
// half-built map. That is the ONLY loud failure dict gives: a key that is
// merely missing at the call site is NOT an error — html/template renders
// a missing map key as the empty string — which is why every partial that
// takes a dict guards its required keys with req on its first line
// (ut-docs#2010 review, B2).
func dict(kv ...any) (map[string]any, error) {
	if len(kv)%2 != 0 {
		return nil, fmt.Errorf("dict: want key/value pairs, got %d arguments", len(kv))
	}
	out := make(map[string]any, len(kv)/2)
	for i := 0; i < len(kv); i += 2 {
		k, ok := kv[i].(string)
		if !ok {
			return nil, fmt.Errorf("dict: key %d is %T, want string", i/2, kv[i])
		}
		out[k] = kv[i+1]
	}
	return out, nil
}

// req is the required-key guard a dict-taking partial runs first:
// {{ $_ := req . "id" "formID" }}. It returns an error naming the first
// required key that is absent, nil, or an empty string, so a misspelled
// or forgotten key at a call site fails the render instead of shipping a
// partial that looks fine and does nothing (ut-docs#2010 review, B2: a
// missing formID rendered Save with form="" → getElementById("") → null →
// Save did nothing and the discard guard silently disabled, at HTTP 200).
// A nil dict (the partial called with no argument) fails on the first key.
// The empty string it returns is so a bare {{ req . "k" }} prints nothing.
func req(m map[string]any, keys ...string) (string, error) {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			return "", fmt.Errorf("req: required key %q is missing from the dict", k)
		}
		if s, isStr := v.(string); isStr && s == "" {
			return "", fmt.Errorf("req: required key %q is empty", k)
		}
	}
	return "", nil
}

// helpLinkHTML renders the same .help-hint markup nav.html's automatic "?"
// carries (visual + a11y parity: translated title/aria-label via help.open,
// the shared data-testid), pointing at an explicitly named manual topic —
// {{ helpLink "backups" }} next to the backups card inside /settings, which
// display.md owns. This is deliberately NOT a competing routes: claim (the
// manual's duplicate-route guard forbids two topics on one route). An unknown
// id degrades to the manual's index rather than rendering a dead link, the
// same rule manual.HelpHref applies.
func helpLinkHTML(id, locale string) template.HTML {
	href := "/help"
	if lib := manual.Builtin(); lib != nil {
		if _, ok := lib.Topic(manual.FallbackLocale, id); ok {
			href = "/help/" + id
		}
	}
	label := template.HTMLEscapeString(T(locale, "help.open"))
	return template.HTML(fmt.Sprintf( //nolint:gosec // id is a repo topic slug (validated against the embedded manual above), label is escaped
		`<a class="help-hint" href="%s" title="%s" aria-label="%s" data-testid="help-hint">?</a>`,
		href, label, label))
}

// hintHTML is the small "?" that keeps explanations off the page (owner,
// 2026-12-29: short pages; whoever wants the explanation opens it). The text
// stays in the page, hidden, right after its button; app.js toggles it.
// Never put an error, a refusal or a warning about money or lost data in it.
func hintHTML(text, locale string) template.HTML { return hintWithHTML(text, "", locale) }

// HintHTML is hintHTML for the few fragments that are written in Go.
func HintHTML(text, locale string) string { return string(hintHTML(text, locale)) }

// helpHintHTML is one "?" for a heading that has both an explanation and a
// help page: the opened text ends with the link to the help page.
func helpHintHTML(id, text, locale string) template.HTML {
	if strings.TrimSpace(text) == "" {
		return helpLinkHTML(id, locale)
	}
	link := strings.Replace(strings.Replace(string(helpLinkHTML(id, locale)), `class="help-hint"`, `class="hint-more"`, 1),
		">?</a>", ">"+template.HTMLEscapeString(T(locale, "help.open"))+"</a>", 1)
	return hintWithHTML(text, " "+link, locale)
}

// hintWithHTML: more is trusted markup made by this file.
func hintWithHTML(text, more, locale string) template.HTML {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	return template.HTML(fmt.Sprintf( //nolint:gosec // both values are escaped
		`<button type="button" class="hint-btn" data-hint aria-expanded="false" aria-label="%s">?</button><span class="hint-text" role="note" hidden>%s%s</span>`,
		template.HTMLEscapeString(T(locale, "hint.show")), template.HTMLEscapeString(text), more))
}

// NewRenderer renders a layout + page (and optional partial) with funcs.
type Renderer struct {
	t *template.Template
}

// stripWebPrefix converts a caller-supplied disk-style path
// (filepath.Join("web", "ui", "pages", "x.html")) into the path used inside
// the embedded web.FS ("ui/pages/x.html", no "web/" prefix — the FS root
// already is web/). Callers throughout internal/pages still build paths the
// old way; this keeps that call-site code unchanged.
func stripWebPrefix(path string) string {
	path = filepath.ToSlash(path)
	return strings.TrimPrefix(path, "web/")
}

func stripWebPrefixes(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = stripWebPrefix(p)
	}
	return out
}

// NewRenderer has zero production call sites today (confirmed via
// `grep -rn "httpx.NewRenderer("` across the repo, ut-docs#1320 review) —
// dead code, not wired into anything. Deliberately NOT converted to the
// ClonedTemplate cache alongside every actually-invoked render path in this
// file: caching something nothing calls has no effect, and "fixing" dead
// code invites someone reading it to assume it's a live, exercised pattern.
// If this is ever wired up for real, route it through ClonedTemplate like
// Render/RenderPartial/RenderWith do, keyed on the (layout, page, partials)
// tuple the way ui.NewRenderer (internal/ui/buttons.go) already does.
func NewRenderer(layout string, page string, funcs template.FuncMap, partials ...string) (*Renderer, error) {
	// nav.html, bugreport_panel.html and (ut-docs#2183) pos_alert.html ride
	// along automatically: base.html references all three on every page.
	files := []string{layout, page,
		filepath.Join("web", "ui", "partials", "nav.html"),
		filepath.Join("web", "ui", "partials", "bugreport_panel.html"),
		filepath.Join("web", "ui", "partials", "pos_alert.html")}
	files = append(files, partials...)
	t, err := template.New("base.html").Funcs(funcs).ParseFS(uiassets.FS, stripWebPrefixes(files)...)
	if err != nil {
		return nil, err
	}
	return &Renderer{t: t}, nil
}

func (r *Renderer) Render(w http.ResponseWriter, name string, data any) error {
	return r.t.ExecuteTemplate(w, name, data)
}

// withHelpHref binds the nav's contextual "?" to the page being rendered.
//
// It has to be applied at every whole-page render path, not just Render() —
// most pages go through RenderWith with funcs built by FuncsFor, and binding
// it in only one of the two is how the "?" on /catalog silently degraded to
// the manual's index while the one on / worked. Copies the map rather than
// mutating the caller's, which may be shared across requests.
//
// ut-docs#3079: it is also where the request's VIEWER is bound — the rail
// (railEntries drops entries whose VisibleIf this request fails, e.g. Stock
// for a cashier) and the `allowed` predicate func base.html's status bar
// uses. Every whole-page render path (Render, RenderWith, RenderError)
// passes through here, so a cashier's 403 page still gets a correct rail.
// The locale comes from the funcs' own locale-bound "locale" (FuncsFor);
// DefaultLocale() when the caller built funcs without it.
// readerHelpHref: on the on-reader app (ADR-0235, review R13) the reader's
// card settings page lives at the Tap to Pay route, whose topic is "Tap to
// Pay on iPhone"; the reader opens the generic card readers topic instead.
// Every other build and every other href is unchanged.
func readerHelpHref(href string) string {
	if href == "/help/tap-to-pay" && buildinfo.OnReaderApp() {
		return "/help/card-readers"
	}
	return href
}

func withHelpHref(funcs template.FuncMap, r *http.Request) template.FuncMap {
	out := make(template.FuncMap, len(funcs)+4)
	maps.Copy(out, funcs)
	out["helpHref"] = func() string { return readerHelpHref(manual.HelpHref(r.URL.Path)) }
	out["backHref"] = func() string { return uislot.ParentOf(r.URL.Path) }
	locale := DefaultLocale()
	if f, ok := funcs["locale"].(func() string); ok {
		locale = f()
	}
	visible := requestVisibility(r)
	out["railEntries"] = func() []RailEntry { return railEntriesFor(locale, visible) }
	out["allowed"] = allowedFunc(visible)
	out["officenav"] = officeNavFor(r)
	// ut-docs#3735: base.html's <body data-window-toggle> (F11 live window
	// toggle), decided per request by pages.windowToggleOffered.
	windowToggle := WindowToggleOn(r)
	out["windowtoggle"] = func() bool { return windowToggle }
	// ut-docs#6154: base.html's <html data-browser-print="off"> and the
	// receipt's no-printer affordance.
	browserPrintOff := BrowserPrintOff(r)
	out["browserprintoff"] = func() bool { return browserPrintOff }
	// ut-docs#7831: base.html's <body data-ut-operator>.
	operator := OperatorMarker(r)
	out["operatormarker"] = func() string { return operator }
	return withTranslateMode(out, r)
}

// RenderWith builds a one-off renderer from explicit files and funcs.
func RenderWith(files []string, funcs template.FuncMap) func(name string, data any) http.HandlerFunc {
	stripped := stripWebPrefixes(files)
	// Cache key is the file set itself (ut-docs#1320): callers rebuild the
	// same literal file slice on every call (some per-request, e.g.
	// catalog/handlers.go's row_oob.go fragment renderers), so keying on
	// the joined paths — rather than trusting call sites to share one
	// cached RenderWith(...) result — is what makes every one of them hit
	// cache regardless of how the call site is structured. "\x00" can't
	// appear in a path, so this can't collide two different file sets.
	key := "httpx.RenderWith:" + strings.Join(stripped, "\x00")
	return func(name string, data any) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			// ut-docs#2162: "content" is this codebase's own established
			// name for "the page's content block, without base.html's
			// chrome" (see RenderContentFragment, whose entire job is the
			// same distinction) — i.e. a fragment-swap response, not a
			// full page. /catalog (catalog/handlers.go) and
			// /catalog/tax-codes (tax_codes_page.go) build their own file
			// sets and call RenderWith directly instead of
			// RenderContentFragment for exactly that reason (extra
			// partials RenderContentFragment's fixed set doesn't include),
			// so they need the same header-write RenderContentFragment
			// already does. "base" (a full standalone page) already gets
			// its <title> from base.html itself; skip it there.
			if name == "content" {
				writePageTitleHeader(w, data)
			}
			t, err := ClonedTemplate(key, "base.html", withHelpHref(funcs, r), stripped...)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if err := t.ExecuteTemplate(w, name, data); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
		}
	}
}

// Process-wide published state: every value here and every other
// Init*-set var in this package must also be captured by SnapshotStateForTests
// (state_snapshot.go), or tests leak it again (ut-docs#3822).
var (
	i18nRef atomic.Value // *wiredTranslator
	// i18nEpoch counts InitI18n calls (ut-docs#2501): the monotonic half of
	// TranslationsVersion, so it never depends on a translator's address.
	i18nEpoch     atomic.Uint64
	defaultLocale atomic.Value // string
	currencyCode  atomic.Value // string
	// currencyDisplay is store.currency_display (auto|symbol|code, ut-docs#5410).
	currencyDisplay atomic.Value // string
)

func InitCurrency(code string) { currencyCode.Store(code) }

// InitCurrencyDisplay publishes the shop's currency display mode. An
// unknown value is stored as auto, never as a surprise third behaviour.
func InitCurrencyDisplay(mode string) {
	if !IsCurrencyDisplayMode(mode) {
		mode = CurrencyDisplayAuto
	}
	currencyDisplay.Store(mode)
}

// CurrencyDisplayMode returns the published display mode (auto when unset).
func CurrencyDisplayMode() string {
	if v, ok := currencyDisplay.Load().(string); ok && v != "" {
		return v
	}
	return CurrencyDisplayAuto
}

// minorUnits extracts an amount as integer minor units. Templates pass either
// the typed money.Money basket amounts or int64 display DTOs.
func minorUnits(amount any) (int64, bool) {
	switch v := amount.(type) {
	case moneypkg.Money:
		return v.Minor(), true
	case int64:
		return v, true
	case int:
		return int64(v), true
	case int32:
		return int64(v), true
	}
	return 0, false
}

// qtyFloat coerces a template value to float64 for the qty func — the
// numeric-ish shapes a quantity actually arrives as (a plain float64 from
// pos.SaleLine-family structs, or an int/int32/int64 from a narrower
// integer-only field), same spirit as minorUnits above.
func qtyFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	}
	return 0, false
}

func toJSON(v any) template.JS {
	b, _ := json.Marshal(v)
	return template.JS(string(b))
}

// jsonVals builds a JSON object literal from alternating key/value pairs, for
// an hx-vals attribute (htmx JSON.parses it). Deliberately returns a plain
// string, matching internal/ui.SearchResult.AddVals (the same fix, for the
// buttons_admin.html case) — this is the general-purpose version for
// templates that don't have a rich view-model struct to hang a bespoke
// Vals() method off of (ut-docs#19: buttons/catalog_variants/suggestions/
// self_order_grid/self_order_cart/basket previously interpolated raw fields
// into a hand-written JSON literal, invalid JSON for any quoted value, same
// class of bug AddVals fixed). NOTE: html/template's contextual escaper
// applies the same attribute-value escaping to a plain string here as it
// would to toJSON's template.JS in this specific attribute context — the
// two aren't observably different for hx-vals='...' today. A plain string is
// still the right choice: it doesn't rely on the escaper correctly
// classifying the surrounding markup as non-script (template.JS's
// "pre-approved" content is only actually safe inside an execution context
// like <script> or an inline event handler), so this can't silently become
// unsafe if a future edit moves a call site there.
func jsonVals(pairs ...any) (string, error) {
	if len(pairs)%2 != 0 {
		return "", fmt.Errorf("jsonVals: odd number of arguments (%d)", len(pairs))
	}
	m := make(map[string]any, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		key, ok := pairs[i].(string)
		if !ok {
			return "", fmt.Errorf("jsonVals: argument %d is a %T, not a string key", i, pairs[i])
		}
		m[key] = pairs[i+1]
	}
	b, err := json.Marshal(m)
	return string(b), err
}

// InitI18n wires a translator and default locale into the template layer.
func InitI18n(t *config.I18n, fallback string) {
	// The translator and its epoch are published together, so a reader can
	// never pair one wiring's translator with another wiring's epoch.
	i18nRef.Store(&wiredTranslator{t: t, epoch: i18nEpoch.Add(1)})
	defaultLocale.Store(fallback)
}

// SetDefaultLocale updates the till's configured default locale live (e.g.
// a manager changing it in Settings, ut-docs#861) — unlike InitI18n, this
// does NOT touch the wired translator: config.I18n already loads every
// shipped locale's strings at boot, so switching the default is just moving
// which one ResolveLocale()/DefaultLocale() fall back to when no
// request-scoped ?lang=/ut_lang preference is set. Empty locale is a no-op:
// callers are expected to validate against AvailableLocales() first (an
// unconditional store would let an empty/invalid submission silently blank
// the till's configured default for every background job — notification
// email, in particular — that has no request to resolve a locale from).
func SetDefaultLocale(locale string) {
	if locale == "" {
		return
	}
	defaultLocale.Store(locale)
}

var uiScale atomic.Value // float64

// InitUIScale sets the interface scale factor for the POS screen
// (UT_UI_SCALE, e.g. 0.8 for small 1024px tills, 1.3 for large displays).
// Everything is rem-based, so scaling the root font-size scales the whole UI.
func InitUIScale(scale float64) {
	if scale < 0.5 || scale > 2.0 {
		scale = 1.0
	}
	uiScale.Store(scale)
}

var oskMode atomic.Value // string: auto|on|off

// InitOSKMode publishes the on-screen keyboard mode to templates (data-osk
// on <body>). auto = keyboard only on touch screens (pointer: coarse).
func InitOSKMode(mode string) {
	switch mode {
	case "on", "off", "auto":
	default:
		mode = "auto"
	}
	oskMode.Store(mode)
}

func oskModeVal() string {
	// ADR-0235: the reader may have no OS keyboard at all, so our own is always
	// on there and a manager cannot turn it off (else nothing could be typed).
	if buildinfo.OnReaderApp() {
		return "on"
	}
	if v, ok := oskMode.Load().(string); ok && v != "" {
		return v
	}
	return "auto"
}

var effectsLevel atomic.Value // string: full|balanced|light

// InitEffectsLevel publishes this till's RESOLVED visual effects level
// (ADR-0119 §2, ut-docs#2859) to templates: base.html renders it as the one
// fx-<level> class on <html> and as window.UT.fxLevel. "auto" is resolved
// by the caller (internal/pages, from the host detection) before it gets
// here; anything that is not a resolved level falls back to "full", today's
// look — same fail-safe shape as InitOSKMode.
func InitEffectsLevel(level string) {
	if !fxlevel.ValidResolved(level) {
		level = fxlevel.Full
	}
	effectsLevel.Store(level)
}

func effectsLevelVal() string {
	if v, ok := effectsLevel.Load().(string); ok && v != "" {
		return v
	}
	return fxlevel.Full
}

var zoomExtended atomic.Bool

// InitZoomExtended publishes this till's display.effects_zoom_extended
// switch (ut-docs#7449, ADR-0122 §4/§5) to templates: base.html renders
// data-zoom-ext="on" on <html> only while it is on, and the shell signature
// gains a suffix only then, so the rendered shell is byte-identical while it
// is off (the default).
func InitZoomExtended(on bool) { zoomExtended.Store(on) }

var orderTypePromptMode atomic.Value // string: top|before_item|at_pay|off

// InitOrderTypePromptMode publishes the dine-in/takeaway prompt placement
// (ut-docs#2282, data.OrderTypePromptMode* constants) to templates
// (data-order-type-prompt-mode on <body>) -- read by the sale screen's own
// JS to decide whether an item-add/Pay action still owes the cashier an
// intercept modal before proceeding. An unknown value (never persisted, or
// a pre-ut-docs#2282 database that has never set this key) falls back to
// "top", the documented default -- same fail-safe shape as InitOSKMode.
func InitOrderTypePromptMode(mode string) {
	switch mode {
	case "before_item", "at_pay", "off": // "off": ut-docs#3632, a shop with no eat-in
	default:
		mode = "top"
	}
	orderTypePromptMode.Store(mode)
}

func orderTypePromptModeVal() string {
	if v, ok := orderTypePromptMode.Load().(string); ok && v != "" {
		return v
	}
	return "top"
}

// OrderTypeOff reports whether the shop runs with the dine-in/takeaway
// choice switched off entirely (sale.order_type_prompt = "off",
// ut-docs#3632): no toggle, no intercept modal, takeaway refused, and the
// tax.rate.ask payload says "none" instead of "" for a line's order type.
func OrderTypeOff() bool { return orderTypePromptModeVal() == "off" }

// idleLockSecs drives the cosmetic client-side idle timer (data-idle-lock on
// <body>); 0/unset renders no attribute. The server-side check in auth.Service
// is authoritative — pages.Init keeps both in sync.
var idleLockSecs atomic.Int64

// InitIdleLock publishes the idle auto-lock window to templates (minutes;
// 0 disables). Called at startup and when the setting changes.
func InitIdleLock(minutes int) {
	if minutes < 0 {
		minutes = 0
	}
	idleLockSecs.Store(int64(minutes) * 60)
}

func currentUIScale() float64 {
	scale := 1.0
	if v := uiScale.Load(); v != nil {
		if f, ok := v.(float64); ok {
			scale = f
		}
	}
	return scale
}

func uiScalePx() string {
	return strconv.FormatFloat(16*currentUIScale(), 'f', -1, 64)
}

// uiScaleCSS exposes the raw clamped multiplier (not pre-multiplied by a
// fixed 16px) for pages whose root font-size is a CSS-driven fluid/viewport
// value rather than a server-computed px (ut-docs#161's sale screen) — the
// stylesheet combines it with the fluid baseline via
// calc(var(--ui-scale) * var(--fluid-fs)).
// UIScaleCSS is uiScaleCSS for Go callers that build a standalone document
// outside base.html (the sandboxed plugin page frame, ut-docs#2892).
func UIScaleCSS() string { return uiScaleCSS() }

func uiScaleCSS() string {
	return strconv.FormatFloat(currentUIScale(), 'f', -1, 64)
}

// IsRTL reports whether a locale reads right-to-left (language prefix match,
// so "fa", "fa-IR", "ar-SA" all qualify).
func IsRTL(locale string) bool {
	lang := strings.ToLower(locale)
	if i := strings.IndexAny(lang, "-_"); i > 0 {
		lang = lang[:i]
	}
	switch lang {
	case "ar", "fa", "he", "ur", "ps", "ckb", "dv", "yi":
		return true
	}
	return false
}

// textDir is the dir attribute of a locale.
func textDir(locale string) string {
	if IsRTL(locale) {
		return "rtl"
	}
	return "ltr"
}

// NativeLanguageName renders a locale code in its own language ("de" →
// "Deutsch", "fa" → "فارسی") via x/text's CLDR self-names — fully offline, no
// lookup service. Falls back to the raw code when the tag is unknown. When
// the tag names a region or script that the self-name drops, it is added in
// the same language ("ar-qa" → "العربية (قطر)", ut-docs#8880), so two
// installed variants never read the same.
// ut-docs#1125: the one native-name source for this codebase, shared by the
// core-locale picker (setup/settings/menu, this file's "nativelocalename"
// template func) and the plugin-catalog install tiles
// (pages.setupLanguageCatalogEntries) — deliberately not duplicated, so the
// two pickers can never drift on what a code renders as.
func NativeLanguageName(code string) string {
	tag, err := language.Parse(code)
	if err != nil {
		return code
	}
	name := display.Self.Name(tag)
	if name == "" {
		return code
	}
	base, script, region := tag.Raw()
	plain, err := language.Compose(base)
	if err != nil || name != display.Self.Name(plain) {
		return name // no region or script, or the name already says it
	}
	var extra []string
	if script.String() != "Zzzz" {
		if n := display.Scripts(tag); n != nil && n.Name(script) != "" {
			extra = append(extra, n.Name(script))
		}
	}
	if region.String() != "ZZ" {
		if n := display.Regions(tag); n != nil && n.Name(region) != "" {
			extra = append(extra, n.Name(region))
		}
	}
	if len(extra) == 0 {
		return name
	}
	return name + " (" + strings.Join(extra, ", ") + ")"
}

// translator returns the wired i18n, or nil. The typed assertion matters:
// InitI18n(nil, ...) stores a typed nil *config.I18n, which an interface
// nil-check alone would treat as present and then panic on method call.
func translator() *config.I18n {
	w, _ := i18nRef.Load().(*wiredTranslator)
	if w == nil {
		return nil
	}
	return w.t
}

// wiredTranslator is one InitI18n wiring: the translator (possibly nil) and
// that call's sequence number.
type wiredTranslator struct {
	t     *config.I18n
	epoch uint64
}

// TranslationsVersion identifies the translated text templates currently
// render (ut-docs#2501): which InitI18n wiring is current (a process-wide
// counter bumped on every call — never the translator's address, which a
// later translator can reuse) and how many times its language-pack overlays
// / shop overrides have been replaced since. A cache of rendered HTML keys on it so a language-pack
// install or a translation edit is never served in the old wording.
func TranslationsVersion() string {
	w, _ := i18nRef.Load().(*wiredTranslator)
	if w == nil {
		return "none"
	}
	if w.t == nil {
		return strconv.FormatUint(w.epoch, 10) + ".none"
	}
	return strconv.FormatUint(w.epoch, 10) + "." + strconv.FormatUint(w.t.Generation(), 10)
}

// noticeGroups maps each notice line to its group: T asks it on every call.
var noticeGroups = func() map[string][]string {
	m := map[string][]string{}
	for _, group := range [][]string{noticeread.NoticeTextKeys, noticeread.ShareNoticeTextKeys} {
		for _, k := range group {
			m[k] = group
		}
	}
	return m
}()

// whollyLocale is locale when it has a text for every one of keys, else "en".
func whollyLocale(locale string, keys []string) string {
	for _, k := range keys {
		if v, ok := TExact(locale, k); !ok || strings.TrimSpace(v) == "" {
			return "en"
		}
	}
	return locale
}

// NoticeLocale is the language a privacy or registration notice is shown in
// when the reader's language is locale: locale when it has every line of the
// notices (noticeread.NoticeTextKeys), else "en" — never a mix (ut-docs#9045).
// The read record stores what was shown.
func NoticeLocale(locale string) string { return whollyLocale(locale, noticeread.NoticeTextKeys) }

// ShareNoticeLocale is NoticeLocale for the notice beside the shop's contact
// details (noticeread.ShareNoticeTextKeys), decided on its own.
func ShareNoticeLocale(locale string) string {
	return whollyLocale(locale, noticeread.ShareNoticeTextKeys)
}

// textLocale is the language one key renders in: locale when it has the text,
// else "en" (the fallback), for lang/dir beside a notice.
func textLocale(locale, key string) string { return whollyLocale(locale, []string{key}) }

// T translates a key for a locale outside templates (handlers building toasts
// or fragments). Falls back to the key itself, mirroring the template func.
// A notice line resolves in the language its whole group shows in.
func T(locale, key string) string {
	if group, ok := noticeGroups[key]; ok {
		locale = whollyLocale(locale, group)
	}
	if t := translator(); t != nil {
		return t.T(locale, key)
	}
	return key
}

// PluginTypeLabel is the display label of a plugin type: the
// plugins.type.<type> string when the locale files carry it, otherwise
// plugins.type.other ("Other"). A type the locale files do not know yet (a
// newer catalogue than this till) must never show its raw key or its raw
// identifier (ut-docs#7769); a guard test pins that every CanonicalType has a
// key, so the fallback is only a safety net. "" stays "" (no label at all).
func PluginTypeLabel(locale, pluginType string) string {
	if pluginType == "" {
		return ""
	}
	key := "plugins.type." + pluginType
	if v := T(locale, key); v != "" && v != key {
		return v
	}
	const otherKey = "plugins.type.other"
	if v := T(locale, otherKey); v != "" && v != otherKey {
		return v
	}
	return "Other"
}

// TExact is T without fallbacks: the value in exactly locale (or its base
// language), ok false when that language lacks the key or no translator is
// wired (ut-docs#2654).
func TExact(locale, key string) (string, bool) {
	if t := translator(); t != nil {
		return t.Lookup(locale, key)
	}
	return "", false
}

// TM translates and formats a MessageFormat key (ADR-0160 §8,
// ut-docs#4373) outside templates. Numbers render with the locale's
// grouping and digit shape, like {{ qty }}. A translation that doesn't
// format falls back to English (config.I18n.TM).
func TM(locale, key string, args map[string]any) string {
	t := translator()
	if t == nil {
		return key
	}
	return t.TM(locale, key, args, msgfmt.Options{Number: func(plain string) string {
		return LocalizeDigits(formatGrouped(plain, locale), locale)
	}})
}

// argPairs turns a template's "name", value, "name", value… into an
// argument map. A non-string name or a trailing name with no value is
// skipped; the message then lacks that argument and TM falls back.
func argPairs(pairs []any) map[string]any {
	args := make(map[string]any, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		if name, ok := pairs[i].(string); ok {
			args[name] = pairs[i+1]
		}
	}
	return args
}

// genericErrKey is the fallback QueryErrKey renders in place of unrecognised
// `?err=` text. Reuses the existing shared `common.error.server` key rather
// than minting a new one — same reasoning as ut-docs#1663/#1620's own
// error-message migrations: it avoids new-key churn across all four locales
// plus the language bundles (com.universaltill.language-<code>, ADR-0160), and no touched page's
// own namespace has a better-fitting existing "something went wrong" key.
const genericErrKey = "common.error.server"

// QueryErrKey reads a page's conventional `?err=` query parameter and
// returns it only if it resolves to a real i18n key; otherwise it returns
// genericErrKey. Several pages pass r.URL.Query().Get("err") straight
// through to `{{ T .errKey }}` for their error banner, and T's own
// fallback-to-key behaviour then renders WHATEVER text follows `?err=`
// verbatim — not exploitable as XSS (html/template still escapes the text
// node) but a spoofing/social-engineering vector: a crafted link can make
// the till's own UI display an attacker-chosen "official-looking" message
// (ut-docs#2148). Centralizing the check here, rather than validating in
// each of the ~10 handlers that read this parameter, is deliberate: it's
// the one choke point every one of them already funnels through.
// No translator wired (a test that never called InitI18n) can't verify a
// key either way, so this preserves T's own existing nil-safety and passes
// the raw value through unchanged rather than failing closed on every such
// test.
func QueryErrKey(r *http.Request) string {
	return queryBannerKey(r, "err")
}

// QueryMsgKey is QueryErrKey's success-banner counterpart (ut-docs#2148
// review finding): fiscal_device_page.go's `?msg=` feeds a "login-ok"
// success banner through the identical `{{ T .msgKey }}` fallback-to-key
// hazard — same fix, different query parameter and banner styling.
func QueryMsgKey(r *http.Request) string {
	return queryBannerKey(r, "msg")
}

// QueryWarnKey is QueryMsgKey's error-level counterpart (`?warn=`): same
// known-key-only validation, rendered as a persistent alert (ut-docs#6602).
func QueryWarnKey(r *http.Request) string {
	return queryBannerKey(r, "warn")
}

// queryBannerKey backs both QueryErrKey and QueryMsgKey: reads the named
// query parameter and returns it only if it resolves to a real i18n key.
func queryBannerKey(r *http.Request, param string) string {
	key := r.URL.Query().Get(param)
	if key == "" {
		return ""
	}
	if t := translator(); t != nil && !t.Has(key) {
		return genericErrKey
	}
	return key
}

// AvailableLocales returns the locales the base translation files define
// (config.I18n.Available() — the same set the UI's own language switcher is
// built from), or nil if no translator is wired (e.g. a test that never
// called InitI18n). For validating a locale value before trusting it for
// something beyond template rendering — e.g. ut-docs#397's issue-report
// capture, which forwards it to a downstream transcription service, so an
// untrusted `?lang=`/cookie value shouldn't reach it unchecked.
func AvailableLocales() []string {
	if t := translator(); t != nil {
		return t.Available()
	}
	return nil
}

// localeCookie is the per-browser language override a ?lang= link leaves
// behind. Its value is "<locale>|<shop default at the time>|<locale
// generation at the time>" — see LocaleOverride for why the two trailing
// fields exist.
const localeCookie = "ut_lang"

// localeGeneration counts the times the shop has EXPLICITLY set its
// language (Settings' Language card, a store.locale write from the
// all-settings table, finishing the setup wizard). It is persisted in
// store.locale_generation and reloaded at boot, so it survives restarts —
// a counter that reset to zero would silently re-validate every override
// it had retired.
var localeGeneration atomic.Int64

// SetLocaleGeneration publishes the shop's current locale generation
// (ut-docs#2135). Called at boot from the persisted value, and again each
// time the shop's language is explicitly set.
func SetLocaleGeneration(n int64) { localeGeneration.Store(n) }

// LocaleGeneration returns the shop's current locale generation.
func LocaleGeneration() int64 { return localeGeneration.Load() }

// ResolveLocale determines the locale from query, cookie, then default.
func ResolveLocale(w http.ResponseWriter, r *http.Request) string {
	// query param takes precedence and sets cookie
	if lang := r.URL.Query().Get("lang"); lang != "" {
		http.SetCookie(w, &http.Cookie{
			Name: localeCookie,
			// Record what this choice was made against, so a later
			// shop-level change can tell a live preference from a stale
			// one (ut-docs#2135).
			Value:    LocaleOverrideValue(lang),
			Path:     "/",
			MaxAge:   31536000, // 1 year
			HttpOnly: false,
		})
		return lang
	}
	return RequestLocale(r)
}

// LocaleOverrideValue builds the ut_lang cookie value for a chosen locale:
// the locale itself, plus the two things it is only valid relative to. The
// single definition of the cookie's format — construct it nowhere else.
func LocaleOverrideValue(lang string) string {
	return lang + "|" + DefaultLocale() + "|" + strconv.FormatInt(LocaleGeneration(), 10)
}

// LocaleOverride returns this request's per-browser language override and
// whether it is still valid.
//
// An override is a preference *relative to* what the shop was showing when it
// was made, so it is honoured only while both of those things still hold
// (ut-docs#2135):
//
//   - the shop default it was recorded against is still the shop default, and
//   - the shop has not explicitly set its language since (the generation).
//
// The generation is what makes Settings → Language authoritative for the
// WHOLE shop rather than only for the browser the save happened to be made
// from. Re-applying the language the shop is already set to leaves the
// default unmoved, so the first check alone would let the override stand —
// and that is exactly the state a confused operator is in: the screen shows
// the wrong language, Settings already shows the right one, and re-applying
// it was their only move. It also means a manager can fix a till from their
// own phone, which a Set-Cookie on the responding request cannot do.
//
// A cookie with fewer than three fields is a pre-#2135 one. It carries no
// evidence of what it was chosen against, so it cannot be trusted over an
// explicit shop setting and is ignored: affected tills heal themselves on
// upgrade instead of waiting for an operator to find a control that, before
// this change, could not clear it anyway. The cost is that a deliberate
// pre-upgrade per-browser choice is forgotten once, and has to be re-picked.
func LocaleOverride(r *http.Request) (string, bool) {
	c, err := r.Cookie(localeCookie)
	if err != nil || c.Value == "" {
		return "", false
	}
	// Cut at the FIRST separator, so a ?lang= value containing one of its
	// own cannot forge the trailing fields: "en|de|9" arrives as
	// "en|de|9|<real base>|<real gen>" and fails the field count below.
	lang, rest, ok := strings.Cut(c.Value, "|")
	if !ok || lang == "" {
		return "", false // legacy, pre-#2135
	}
	base, genStr, ok := strings.Cut(rest, "|")
	if !ok || base == "" || genStr == "" {
		return "", false
	}
	gen, err := strconv.ParseInt(genStr, 10, 64)
	if err != nil {
		return "", false
	}
	if base != DefaultLocale() || gen != LocaleGeneration() {
		return "", false // the shop has moved on since
	}
	return lang, true
}

// RequestLocale is ResolveLocale without the side effect: the same
// query-param → cookie → default resolution, but it never writes the
// ut_lang cookie. For a handler that needs the locale BEFORE it calls
// Render (which resolves again, and would otherwise emit a second
// Set-Cookie for the same ?lang= — menu_page.go's label fallback,
// ADR-0088 Decision G).
func RequestLocale(r *http.Request) string {
	if lang := r.URL.Query().Get("lang"); lang != "" {
		return lang
	}
	// a self-order kiosk customer's pick, on the self-order routes only
	// (ut-docs#4200)
	if lang, ok := SelfOrderLocale(r); ok {
		return lang
	}
	// cookie — only while it is still a live preference, not a stale one
	// (ut-docs#2135)
	if lang, ok := LocaleOverride(r); ok {
		return lang
	}
	// default
	if v := defaultLocale.Load(); v != nil {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return "en"
}

// DefaultLocale returns the till's configured locale — for output that has
// no request to resolve from (background prints, scheduled jobs).
func DefaultLocale() string {
	if v := defaultLocale.Load(); v != nil {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return "en"
}

var kioskMode atomic.Value // bool

// InitKiosk marks the process as running on a dedicated till (larger touch
// targets, no text selection). Driven by UT_KIOSK=1.
func InitKiosk(on bool) { kioskMode.Store(on) }

// KioskMode reports what InitKiosk last set (the "kiosk" template func).
func KioskMode() bool {
	b, _ := kioskMode.Load().(bool)
	return b
}

// displayMode backs the "backtosaleurl" template func. It carries the raw
// display.mode value ("", "backoffice", "self_order"), since RenderError
// (ut-docs#2154) needs to choose between three destinations. It is a
// till-wide value, so it can't tell a customer at the kiosk from a manager
// signed in on it; operator surfaces (record_dialog.html, the release-notes
// chip) never gate on it (ut-docs#4324, #4394).
// RenderError has no *common.Deps in scope — it's called from ~80 sites
// across many packages — so it can't read display.mode fresh per request
// the way index_page.go/open_orders_page.go do; this cached value is how
// error_page.html's "Back to sale" link gets the same mode-aware
// destination those two pages already have (saleScreenReturnURL,
// internal/pages/index_page.go) without threading Deps through every one
// of those 80 call sites.
var displayMode atomic.Value // string

// InitDisplayMode publishes the current display.mode value for the
// "backtosaleurl" template func below. Published at boot (pages.Init) and
// live-updated when display.mode changes (the settings display-mode handlers
// and newRederiveSettings).
func InitDisplayMode(mode string) { displayMode.Store(mode) }

// currentTheme backs RenderError's ".theme" template data (ut-docs#2362) —
// same reasoning as displayMode above: RenderError has no *common.Deps in
// scope, so it can't read d.CurrentState().Theme fresh the way every other
// page render does, and without a theme at all the error page renders no
// theme stylesheet AND (via the shellsig template func) a different
// ADR-0098 shell signature than the rest of the shop's themed pages —
// which makes a boosted navigation onto an error page (correctly) fall
// back to a full, unthemed document load instead of swapping in place.
var currentTheme atomic.Value // string

// InitTheme publishes the shop's current theme for RenderError. Published
// at boot (pages.Init) and live-updated at every site that changes
// store.theme (the dedicated Settings theme card, the generic settings
// key/value table, and the shared settings re-derive both a cloud
// set_setting directive and the replica-drift loop run through) — same set
// of call sites InitCurrency already covers for store.currency.
func InitTheme(theme string) { currentTheme.Store(theme) }

// currentThemeVal reads the value InitTheme publishes, defaulting to "" (no
// theme configured yet, e.g. a test that never called InitTheme) the same
// way every atomic.Value-backed getter in this file does.
func currentThemeVal() string {
	v, _ := currentTheme.Load().(string)
	return v
}

// saleScreenReturnURLFor mirrors internal/pages/index_page.go's
// saleScreenReturnURL exactly (same two ADR-driven exceptions: ADR-0018
// backoffice is a landing preference an explicit action opts out of,
// ADR-0020 self-order containment is not) — duplicated rather than
// imported because internal/pages already imports internal/httpx, so the
// reverse import would cycle. Keep both in step if the destinations ever
// change.
func saleScreenReturnURLFor(mode string) string {
	switch mode {
	case "self_order":
		return "/self-order"
	case "backoffice":
		return "/?stay=1"
	default:
		return "/"
	}
}

// assetVersion returns a cache-busting version for a web asset: the file's
// mtime, so browsers pick up redesigns without a manual hard refresh.
// imgVersion appends a cache-busting mtime to a /public/... URL so replacing
// a file (e.g. an item image upload) shows immediately despite browser cache.
// ImgVersion is the `imgv` template func for Go callers that hand an
// image URL to client-side JS instead of a template (ut-docs#3133: the
// catalog Item image tab's current-picture preview).
func ImgVersion(url string) string { return imgVersion(url) }

func imgVersion(url string) string {
	if rel, ok := strings.CutPrefix(url, "/"); ok && strings.HasPrefix(rel, "public/") {
		return url + "?v=" + uploadVersion(rel)
	}
	return url
}

// uploadVersion versions a file the shop can replace at runtime (item and
// variant photos, the receipt logo): nanosecond mtime plus size, because a
// versioned /public/ URL is cached as immutable for a year (ADR-0098) and a
// bulk import can replace a photo within the same second as the previous
// upload — a whole-second mtime would leave the old image on screen.
func uploadVersion(rel string) string {
	if info, ok := statAsset(rel); ok {
		return strconv.FormatInt(info.ModTime().UnixNano(), 36) + "-" + strconv.FormatInt(info.Size(), 36)
	}
	return strconv.FormatInt(bootTime, 10)
}

// AssetVersion is the template's assetv for Go callers that build a
// standalone document outside base.html (ut-docs#2892).
func AssetVersion(rel string) string { return assetVersion(rel) }

func assetVersion(rel string) string {
	if info, ok := statAsset(rel); ok {
		return strconv.FormatInt(info.ModTime().Unix(), 10)
	}
	return strconv.FormatInt(bootTime, 10)
}

// statAsset looks up a web asset by its path relative to web/ or the public
// data dir. Uploaded assets (item/variant photos, receipt logo) live in the
// stable per-user data dir (see internal/paths), not the cwd-relative release
// tree — check there first so a re-uploaded file wins over a stale built-in
// one. Falls back to the cwd-relative path for built-in assets shipped in web/.
func statAsset(rel string) (os.FileInfo, bool) {
	if info, err := os.Stat(paths.Data(rel)); err == nil {
		return info, true
	}
	if info, err := os.Stat(filepath.Join("web", rel)); err == nil {
		return info, true
	}
	return nil, false
}

var bootTime = time.Now().Unix()

// imgExists reports whether a /public/... URL (the same form imgv takes)
// resolves to a real file the /public/ static handler would actually serve.
// Used to skip rendering an <img> at all for assets that may not exist
// (e.g. an item's thumb.png before any photo is added) — an unconditional
// <img src> makes the browser issue a real, logged, always-doomed request
// for every such item (ut-docs#319).
//
// Deliberately NOT just statAsset: that only checks the stable data dir and
// the CWD-relative release tree, which is exactly right for cache-busting
// (an embedded default's version can't change until the next build/boot
// anyway) but wrong for existence — it would report false for a bundled
// default asset (e.g. a seeded demo item's thumb.png) whenever the process
// isn't running from the repo/install root, which real packaged installs
// routinely aren't (internal/pages/static_page.go's fallbackFS is why /public/
// itself still finds these). So this checks all three tiers /public/ does:
// stable data dir, on-disk release tree, then the binary's embedded default.
func imgExists(url string) bool {
	rel, ok := strings.CutPrefix(url, "/")
	if !ok {
		return false
	}
	if _, ok := statAsset(rel); ok {
		return true
	}
	if _, err := fs.Stat(uiassets.FS, rel); err == nil {
		return true
	}
	return false
}

// AssetExists is imgExists for Go callers: whether a /public/... URL
// resolves to a file the /public/ static handler would serve. The sell
// screen's category image resolver (internal/ui, ut-docs#2500) uses it to
// drop an uploaded photo whose file never reached this till (a satellite:
// the path syncs, the file does not).
func AssetExists(url string) bool { return imgExists(url) }

// FuncsFor builds template funcs for a specific request/locale.
func FuncsFor(locale string) template.FuncMap {
	funcs := template.FuncMap{}
	for k, v := range baseFuncs {
		funcs[k] = v
	}
	// locale-bound: money digits and separators follow the request locale
	// (fa/ar render ۱۲٬۳۴۵), the symbol/word and decimals follow the
	// configured currency (see currency.go).
	funcs["money"] = func(amount any) string {
		cents, ok := minorUnits(amount)
		if !ok {
			return ""
		}
		return FormatMoneyDisplay(cents, locale)
	}
	// {{ printfBDI (T "key") (money .Total) }}: like printf for ONE %s, with
	// both parts HTML-escaped and the argument isolated in <bdi>, so an amount
	// cannot reorder inside RTL text (ut-docs#6755).
	funcs["printfBDI"] = func(format, arg string) template.HTML {
		return template.HTML(fmt.Sprintf(template.HTMLEscapeString(format), "<bdi>"+template.HTMLEscapeString(arg)+"</bdi>"))
	}
	// {{ moneyIn .Total .Currency }}: an amount that carries its own ISO 4217
	// code (a channel order placed in another currency than the till's),
	// formatted by that code's minor unit and symbol (ut-docs#4768).
	funcs["moneyIn"] = func(amount any, code string) string {
		minor, ok := minorUnits(amount)
		if !ok {
			return ""
		}
		return FormatMoneyInDisplay(minor, code, locale)
	}
	// {{ bpPercent .Raw }}: a percent discount's rate in the request
	// locale's decimal separator, next to the locale-bound money above
	// (ut-docs#4176). The base func stays for non-request callers.
	funcs["bpPercent"] = func(bp int64) string { return FormatPercentBPDisplay(bp, locale) }
	// {{ qty .Qty }}: locale digit-shape/grouping for an on-screen sale-line
	// quantity, the quantity-side twin of money above (ut-docs#2221) — an
	// on-screen amount already gets digit-shape substitution via money;
	// on-screen quantity didn't, though every real caller of FormatQty's
	// Latin sibling was a print path where that's correct. Never wire this
	// into an editable quantity input: basket.html's qty-input value is
	// read back and validated server-side against a plain-ASCII-digit
	// pattern, so it deliberately keeps using FormatQtyLatin instead.
	funcs["qty"] = func(v any) string {
		q, ok := qtyFloat(v)
		if !ok {
			return ""
		}
		return FormatQty(q, locale)
	}
	// {{ date .IssuedAt }}: date-ordering convention follows DateLocale of the request
	// locale (de-DE renders 06.09.2026, en-US renders 09/06/2026), digit
	// shape follows locale too, same as money above (ut-docs#1130). Accepts
	// either a time.Time or a stored-time string: RFC3339 (the storage format
	// for stamped-at-write timestamps like invoices.IssuedAt) or SQLite's
	// datetime('now') layout, which is UTC (a column DEFAULT; ut-docs#7946), both rendered in
	// LOCAL time — right for a wall-clock event like "when this was issued
	// at the till". An unparseable string is returned unchanged (not "") so
	// a caller accidentally handed a non-RFC3339 string (e.g. an already
	// "2006-01-02"-shaped date) degrades to its raw form, still visible,
	// rather than a silently blank cell.
	// {{ countryName .Country }}: the country's name in the viewer's language
	// (never the ISO code); an unknown code is returned as typed.
	funcs["countryName"] = func(code string) string {
		code = strings.ToUpper(strings.TrimSpace(code))
		if n := refdata.CountryName(locale, code); n != "" {
			return n
		}
		if k := countries.NameKey(code); k != "" {
			return T(locale, k)
		}
		return code
	}
	// {{ range countryList }}: every country {Code, Name}, named in the
	// viewer's language and sorted by it. The names come from the base
	// reference data pack the till downloads from the cloud (never from the
	// binary); until it has arrived the list is empty and the address form
	// shows a plain country box.
	funcs["countryList"] = func() []map[string]string {
		list := refdata.CountryList(locale)
		out := make([]map[string]string, 0, len(list))
		for _, c := range list {
			out = append(out, map[string]string{"Code": c.Code, "Name": c.Name})
		}
		if len(out) == 0 {
			// The base pack has not arrived (a till that has not reached the
			// cloud yet): the built-in list, named in the viewer's language,
			// so the country is still a searchable choice, never a bare code.
			codes := append([]string(nil), countries.Codes...)
			name := func(code string) string { return T(locale, countries.NameKey(code)) }
			countries.SortByName(codes, locale, name)
			for _, code := range codes {
				out = append(out, map[string]string{"Code": code, "Name": name(code)})
			}
		}
		return out
	}
	funcs["date"] = func(v any) string {
		switch t := v.(type) {
		case time.Time:
			return FormatDate(t.Local(), locale)
		case string:
			parsed, ok := ParseStoredTime(t)
			if !ok {
				return t
			}
			return FormatDate(parsed.Local(), locale)
		default:
			return ""
		}
	}
	// {{ dateUTC .IssuedAt }}: FormatDate's date-ordering/digit-shape
	// convention, WITHOUT the Local() conversion `date` above applies — for
	// a value whose UTC calendar date is what matters. The invoice register
	// used it while its from/to filter compared local dates against raw UTC
	// strings; since ut-docs#3300 that filter works in local days, so the
	// register shows `date` and this helper has no template user left.
	funcs["dateUTC"] = func(v string) string {
		parsed, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return v
		}
		return FormatDate(parsed, locale)
	}
	// {{ datetime .CreatedAt }}: FormatDateTime — `date`'s date-ordering/
	// digit-shape convention plus a 24-hour clock, in LOCAL time, for a
	// per-event timestamp where the time of day matters (a journal row, an
	// audit entry) — as opposed to `date`'s date-only rendering (ut-docs#1632).
	// Same accepted-value contract and same-string-back-on-parse-failure
	// behavior as `date` above — except a bare "YYYY-MM-DD" string (a legacy
	// report period) renders as FormatDate: date only, no clock, and no
	// Local() conversion since a calendar date has no instant (ut-docs#4691).
	funcs["datetime"] = func(v any) string {
		switch t := v.(type) {
		case time.Time:
			return FormatDateTime(t.Local(), locale)
		case string:
			parsed, ok := ParseStoredTime(t)
			if !ok {
				if d, isDate := ParseStoredDate(t); isDate {
					return FormatDate(d, locale)
				}
				return t
			}
			return FormatDateTime(parsed.Local(), locale)
		default:
			return ""
		}
	}
	// {{ shortdatetime .Since }}: FormatShortDateTime in LOCAL time — a
	// bare clock for today, the full date otherwise (ut-docs#2742's
	// status-bar chip). Same accepted values as `datetime`.
	funcs["shortdatetime"] = func(v any) string {
		var t time.Time
		switch x := v.(type) {
		case time.Time:
			t = x
		case string:
			parsed, ok := ParseStoredTime(x)
			if !ok {
				return x
			}
			t = parsed
		default:
			return ""
		}
		return FormatShortDateTime(t.Local(), time.Now(), locale)
	}
	// {{ datetimeUTC .CreatedAt }}: `datetime`'s convention WITHOUT the
	// Local() conversion — same reasoning as `dateUTC` above.
	funcs["datetimeUTC"] = func(v string) string {
		parsed, ok := ParseStoredTime(v)
		if !ok {
			return v
		}
		return FormatDateTime(parsed, locale)
	}
	// {{ thousandssep }} / {{ decimalsep }}: the same grouping/decimal
	// convention `money` above follows server-side, exposed for
	// window.utCurrency's client-side money formatting (web/public/app.js)
	// so a de-DE till doesn't show "€1.234,56" server-rendered next to
	// "€1,234.56" client-rendered on the same screen (ut-docs#1130).
	funcs["thousandssep"] = func() string {
		t, _ := numberSeparators(locale)
		return string(t)
	}
	funcs["decimalsep"] = func() string {
		_, d := numberSeparators(locale)
		return string(d)
	}
	// {{ digitset }}: the locale's ten numerals ("۰۱۲۳۴۵۶۷۸۹" fa/ur/ps,
	// "٠١٢٣٤٥٦٧٨٩" ar) or "" for Latin locales -- the same set LocalizeDigits
	// applies server-side, so window.utCurrency (web/public/app.js) shapes
	// client-rendered money identically (ut-docs#2679).
	funcs["digitset"] = func() string {
		set := localeDigits(locale)
		if set == nil {
			return ""
		}
		return string(set[:])
	}
	// {{ numbergrouping }}: "indian" for the locales whose server-side
	// grouping is Indian-style (en-IN, ur-PK: "10,00,000"), else "" -- the
	// same indianGrouping switch formatGrouped uses, exposed so
	// window.utCurrency (web/public/app.js) groups client-rendered money
	// like the basket instead of always in threes (ut-docs#4071).
	funcs["numbergrouping"] = func() string {
		if indianGrouping(locale) {
			return "indian"
		}
		return ""
	}
	// {{ currencyafter }} / {{ currencygap }}: where this page's language
	// writes the currency sign and the space it leaves (moneyPlacement), so
	// window.utCurrency (web/public/app.js) needs no rule of its own
	// (ut-docs#8976).
	funcs["currencyafter"] = func() bool {
		after, _ := moneyPlacement(ActiveCurrency(), locale)
		return after
	}
	funcs["currencygap"] = func() string {
		_, gap := moneyPlacement(ActiveCurrency(), locale)
		return gap
	}
	funcs["currency"] = ActiveCurrency // {{ currency.Code }} etc.
	funcs["currencies"] = Currencies   // every offered currency
	// The currency picker's two groups (web/ui/partials/currency_picker.html).
	funcs["currenciesCommon"] = CurrenciesCommon
	funcs["currenciesOther"] = CurrenciesOther
	// {{ moneypattern currency.Decimals false }} / {{ moneyplaceholder currency.Decimals 50 }}
	// -- shared decimals-generic pattern/placeholder ATTRIBUTES (the whole
	// `pattern="…"`/`placeholder="…"`, not just the value -- see
	// MoneyPatternAttr's doc comment for why) for a decimal-mode money
	// <input>, so a future 3-decimal currency (KWD/BHD/OMR) doesn't need
	// every call site's own hardcoded {1,2} updated (ut-docs#1274).
	funcs["moneypattern"] = MoneyPatternAttr
	// ut-docs#2954: same comma-or-dot grammar for percent fields read by ParsePercentBP.
	funcs["percentpatternlocal"] = PercentPatternLocalAttr
	// ut-docs#2818: prefill/placeholder of a moneypatternlocal field in the
	// shop language's decimal separator ({{ majorlocal .FixedMaj }},
	// {{ moneyplaceholderlocal currency.Decimals 0 }}).
	funcs["majorlocal"] = func(plain string) string { return LocalizeMajor(plain, locale) }
	// ut-docs#2815/#2819: comma-or-dot variant for fields read by
	// utCurrency.toMinor or ParseMoneyMajorIn. Bound to the request locale:
	// on a three-decimal currency the pattern accepts three digits only
	// after the locale's own decimal separator.
	funcs["moneypatternlocal"] = func(decimals int, signed bool) template.HTMLAttr {
		return MoneyPatternLocalAttrIn(decimals, signed, locale)
	}
	funcs["moneyplaceholderlocal"] = func(decimals int, example int64) template.HTMLAttr {
		return MoneyPlaceholderLocalAttr(decimals, example, locale)
	}
	funcs["moneyplaceholder"] = MoneyPlaceholderAttr
	funcs["toJson"] = toJSON
	funcs["assetv"] = assetVersion
	funcs["imgv"] = imgVersion
	// ut-docs#3059: app-icon initials on a picture-less phone tile.
	funcs["initials"] = TileInitials
	funcs["imgExists"] = imgExists
	// ADR-0235: the on-reader app's layout switch. Decided by the install
	// channel on the server, never by User-Agent or viewport; false on every
	// other build, so a flag-off page renders exactly as before.
	funcs["onreader"] = buildinfo.OnReaderApp
	funcs["kiosk"] = KioskMode
	// ut-docs#2154: error_page.html's "Back to sale" link — RenderError has
	// no *common.Deps in scope to read display.mode fresh, so it reads the
	// same cached value InitDisplayMode publishes (see its own doc comment).
	funcs["backtosaleurl"] = func() string {
		mode, _ := displayMode.Load().(string)
		return saleScreenReturnURLFor(mode)
	}
	funcs["uiscalepx"] = uiScalePx
	funcs["uiscale"] = uiScaleCSS
	funcs["oskmode"] = oskModeVal
	// ADR-0119: the resolved effects level (base.html's <html class="fx-…">).
	funcs["fxlevel"] = effectsLevelVal
	funcs["idlelocksecs"] = func() int64 { return idleLockSecs.Load() }
	funcs["ordertypepromptmode"] = orderTypePromptModeVal
	funcs["barcodesvg"] = BarcodeSVG    // scannable CODE39 for receipt numbers
	funcs["barcode128svg"] = Code128SVG // CODE128 (sets B/C) for voucher codes (ut-docs#4248)
	funcs["locale"] = func() string { return locale }
	// defaultlocale is the shop's configured DEFAULT locale (Settings'
	// Language card, ut-docs#861) — distinct from "locale" above, which is
	// this specific request's resolved locale (?lang=/ut_lang cookie). A
	// manager's own browser can be on a different language than the shop's
	// configured default without the picker showing the wrong selection.
	// Mapped onto the picker's own options (AvailableLocales()): the
	// installed regional pack ("ar-QA" → "ar-qa", ut-docs#8880), else the
	// base language (an untouched till carries "en-US"), so an option is
	// always selected. httpx.DefaultLocale() itself is left raw for callers
	// that need the real tag (e.g. alerts.go's notification push).
	funcs["defaultlocale"] = func() string {
		tag := DefaultLocale()
		if m := MatchLocale(tag, AvailableLocales()); m != "" {
			return m
		}
		lang, _, _ := strings.Cut(localetag.Normalize(tag), "-")
		return lang
	}
	// pickedlocale is "locale" as one of the picker's options, for marking
	// the current one (the setup wizard, the staff menu); unchanged when
	// that language is not installed.
	funcs["pickedlocale"] = func() string {
		if m := MatchLocale(locale, AvailableLocales()); m != "" {
			return m
		}
		return locale
	}
	// shellsig gates boosted navigation (ADR-0098) — see ShellSignature.
	// `any`, not string: RenderError and other minimal renders pass no
	// .theme at all, and a nil would abort the template mid-<head>.
	funcs["shellsig"] = func(theme any) string {
		t, _ := theme.(string)
		return ShellSignature(locale, t)
	}
	// dir drives <html dir=…> so RTL locales lay out right-to-left.
	funcs["dir"] = func() string { return textDir(locale) }
	funcs["locales"] = func() []string {
		if t := translator(); t != nil {
			return t.Available()
		}
		return []string{"en"}
	}
	// ut-docs#1125: renders a core locale code (e.g. "ar") as its native name
	// ("العربية") for the setup wizard / settings / staff menu page (/menu)
	// language pickers — deliberately no flag (a language isn't a country; see the
	// ticket's recorded research). Left as bare "locales" for callers that
	// need the raw code (comparisons, the ?lang= href).
	funcs["nativelocalename"] = NativeLanguageName
	funcs["T"] = func(key string) string { return T(locale, key) }
	// {{ noticelang }} / {{ noticedir }}: lang and dir of a notice container,
	// so an English notice on a right-to-left page reads left-to-right.
	funcs["noticelang"] = func() string { return NoticeLocale(locale) }
	funcs["noticedir"] = func() string { return textDir(NoticeLocale(locale)) }
	// The same for the sharing notice, and for one text beside a notice.
	funcs["sharelang"] = func() string { return ShareNoticeLocale(locale) }
	funcs["sharedir"] = func() string { return textDir(ShareNoticeLocale(locale)) }
	funcs["keylang"] = func(key string) string { return textLocale(locale, key) }
	funcs["keydir"] = func(key string) string { return textDir(textLocale(locale, key)) }
	// {{ sharehint (T "…") }}: hint for a sharing-notice line, its opened text
	// carrying that notice's lang/dir (the "?" button keeps the page's).
	funcs["sharehint"] = func(text string) template.HTML {
		l := ShareNoticeLocale(locale)
		return template.HTML(strings.Replace(string(hintHTML(text, locale)), `class="hint-text"`, //nolint:gosec // l is escaped
			fmt.Sprintf(`class="hint-text" lang="%s" dir="%s"`, template.HTMLEscapeString(l), textDir(l)), 1))
	}
	// {{ with partnernotice }}: the support partner notice of the report panel,
	// nil unless this build and this language carry it (ut-docs#8757).
	funcs["partnernotice"] = func() *PartnerNotice { return PartnerNoticeFor(locale) }
	// {{ pluginTypeLabel .Type }}: the plugin type's label, never a raw key
	// (ut-docs#7769).
	funcs["pluginTypeLabel"] = func(t string) string { return PluginTypeLabel(locale, t) }
	// {{ TM "cart.items" "count" .N }}: a MessageFormat key (plural/select,
	// ADR-0160 §8, ut-docs#4373) with name/value argument pairs.
	funcs["TM"] = func(key string, pairs ...any) string { return TM(locale, key, argPairs(pairs)) }
	// Locale-bound override of the baseFuncs fallback: the section "?" label
	// translates with the page it sits on.
	funcs["helpLink"] = func(id string) template.HTML { return helpLinkHTML(id, locale) }
	funcs["hint"] = func(text string) template.HTML { return hintHTML(text, locale) }
	funcs["helpHint"] = func(id, text string) template.HTML { return helpHintHTML(id, text, locale) }
	// Locale-bound override of the baseFuncs fallback: a `layout` plugin's
	// re-label falls back to the core label per THIS request's locale
	// (ADR-0088 Decision G). The rail is the one per-request value
	// nav.html needs besides helpHref — bound here rather than beside
	// helpHref in withHelpHref because, unlike the "?" (which needs
	// r.URL.Path), it depends only on the locale FuncsFor already binds
	// and on process-wide plugin state (railAmendmentsSource): every
	// whole-page render path (Render, RenderContentFragment, RenderWith,
	// RenderError) builds its funcs through FuncsFor, so every page that
	// renders nav gets it.
	// ut-docs#3079: request-less here (fails closed once a checker is
	// installed); withHelpHref re-binds it with the request's visibility.
	funcs["railEntries"] = func() []RailEntry { return railEntriesFor(locale, requestVisibility(nil)) }
	// tenderLabel translates the sentinel values pos.deriveTenderType can
	// itself produce ("unknown" — no payments at all, e.g. a zero-marginal-
	// net partial refund, ut-docs#1579; "split" — more than one distinct
	// payment method on the sale) and the built-in payment-method ids
	// (PaymentMethodKey, ut-docs#4626) through the locale table. Any other
	// value is a payment plugin's own MethodID (its entry key) — an open-ended
	// set this till doesn't own the vocabulary for — and is rendered as-is.
	tenderLabel := tenderLabelFor(locale)
	funcs["tenderLabel"] = tenderLabel
	// {{ methodLabel $.MethodLabels .Method }}: a payment method's on-screen
	// name, the one the tender screen shows. labels is the page's id -> name
	// map (pages.paymentMethodLabels: payment_methods names through T, so a
	// plugin method shows its own label); an id it lacks falls back to
	// tenderLabel (built-in locale text, sentinels, else the id).
	funcs["methodLabel"] = func(labels map[string]string, id string) string { return MethodLabel(locale, labels, id) }
	return funcs
}

// MethodLabel is a payment method's on-screen name, the one the tender screen
// shows: labels[id] when set (pages.paymentMethodLabels: the plugin method's
// registered name through T), else tenderLabel's text (built-in ids and the
// "unknown"/"split" sentinels in the locale, any other id as-is). Templates
// call it as `methodLabel`; Go callers call it directly, so both agree.
func MethodLabel(locale string, labels map[string]string, id string) string {
	if l := labels[id]; l != "" {
		return l
	}
	return tenderLabelFor(locale)(id)
}

func tenderLabelFor(locale string) func(string) string {
	return func(tenderType string) string {
		var key string
		switch tenderType {
		case "unknown":
			key = "journal.tender.unknown"
		case "split":
			key = "journal.tender.split"
		default:
			k, ok := PaymentMethodKey(tenderType)
			if !ok {
				return tenderType
			}
			key = k
		}
		if t := translator(); t != nil {
			return t.T(locale, key)
		}
		return tenderType
	}
}

// PaymentMethodKey maps a built-in payment-method id to its locale key
// (ut-docs#4626). ok is false for any other id (a plugin's own method),
// which callers show as-is. Case-insensitive on the trimmed id.
func PaymentMethodKey(id string) (key string, ok bool) {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "cash":
		return "tender.cash", true
	case "card":
		return "tender.card", true
	case "card_external": // ut-docs#6755: the shop's own terminal
		return "tender.card_external", true
	case "voucher":
		return "tender.voucher", true
	case "gift":
		return "tender.gift_card", true
	}
	return "", false
}

// renderFiles is the fixed file set every Render() call shares — only the
// page itself varies per call site, so the cache key only needs to vary on
// page (ut-docs#1320).
var renderFiles = []string{
	"ui/layouts/base.html",
	"ui/partials/nav.html",
	"ui/partials/buttons.html",
	"ui/partials/buttons_admin.html",
	"ui/partials/basket.html",
	"ui/partials/plugin_manual_import.html",
	"ui/partials/help_topic.html",
	"ui/partials/help_nav.html",
	"ui/partials/address_form.html",
	"ui/partials/customer_address_fields.html",
	"ui/partials/bugreport_panel.html",
	// ut-docs#1174: the Settings TSE provisioning block lives in a partial
	// so POST /api/settings/retry-tse-provisioning can re-render exactly the
	// same markup standalone (RenderPartial) for its htmx swap; riding along
	// here is what lets settings.html include it by file name.
	"ui/partials/tse_provisioning_block.html",
	// ADR-0092 §7 / ut-docs#2169: same reasoning — the diagnostic-mode
	// card body is re-rendered standalone by the activate/stop handlers.
	"ui/partials/diagnostics_block.html",
	// ut-docs#2569: settings.html includes the Subscription card body and
	// the shared paused banner (also used on #registration and beside the
	// TSE block) by file name.
	"ui/partials/subscription_block.html",
	"ui/partials/subscription_paused_banner.html",
	// ut-docs#4720: the cloud-terms accept step (the registered card's
	// Accept terms, and the plugin store's Download).
	"ui/partials/enrol_terms.html",
	// ADR-0238 (ut-docs#7717): the checkin-notice-v3 text, included by the
	// Settings Privacy and Shop details cards and the "Name your shop" page.
	"ui/partials/checkin_notice.html",
	// ut-docs#8212: the fiscal-register reminder (register page, connect page, /admin).
	"ui/partials/fiscal_register_reminder.html",
	// ut-docs#7716: the notice-read screen's choice block (tick, details,
	// status), also re-rendered standalone by POST /api/notice-read/sharing.
	"ui/partials/notice_read_choice.html",
	// ADR-0172 §5 (ut-docs#6287): the automatic tax plugin install's status
	// chip is included by import.html (the setup landing) and settings.html
	// and polled standalone by GET /ui/tax-autoinstall-chip.
	"ui/partials/tax_autoinstall_chip.html",
	// ut-docs#1613: same reasoning — POST /api/backup/restore's success
	// response AND settings.html's own page render (when a restore is
	// already staged from an earlier visit) both need this exact markup,
	// so it's a partial riding along here rather than duplicated inline.
	"ui/partials/backup_restore_staged.html",
	// design-B S7: the Plugins page banner for secrets to enter again after a restore.
	"ui/partials/restored_secrets_banner.html",
	// ADR-0214 D3: the important-plugin-setting-changed notice (Plugins page
	// and a plugin's settings page).
	"ui/partials/plugin_change_notice.html",
	"ui/partials/night_update_guide.html", // ut-docs#9054: settings.html
	"ui/partials/plugin_urgent_notice.html",
	"ui/partials/takeaway_taken_notice.html",
	// ut-docs#6332 S7: the shop-type tile group (setup step 5 + Settings pick
	// step) and the Settings/Menu undo banner are included by file name.
	"ui/partials/shop_type_tiles.html",
	"ui/partials/shop_type_panel.html",
	"ui/partials/shop_type_undo_slot.html",
	"ui/partials/shop_type_undo_banner.html",
	"ui/partials/template_offer.html",
	// ut-docs#1060: same reasoning again — GET /ui/settings/window-mode-status's
	// own htmx poll response AND settings.html's page render both need this
	// exact markup, so it's a partial riding along here too.
	"ui/partials/window_mode_status.html",
	// ut-docs#2742: the Other tills section renders this roster markup
	// (GET /ui/tills/section/others, which tills-tree.js also polls).
	"ui/partials/tills_roster.html",
	"ui/partials/tills_network_key.html",
	"ui/partials/tills_tab_add.html",
	"ui/partials/tills_section_others.html",
	"ui/partials/tills_section_old.html",
	"ui/partials/tills_pin_panel.html",
	"ui/partials/tills_tab_readers.html",
	"ui/partials/tills_tab_settings.html",
	"ui/partials/tills_tab_this.html",
	// ut-docs#1950: items.html's own content template includes this by its
	// {{ define "items_rail" }} name (same as help_topic.html/help_nav.html
	// above) — riding along here is what lets that work through the plain
	// httpx.Render("ui/pages/items.html", ...) call site, with no bespoke
	// RenderWith file set of its own.
	"ui/partials/items_rail.html",
	// ut-docs#6566: the card readers page and its htmx row/add/remove answers
	// render the same list body (card_reader_settings_body.html).
	"ui/partials/card_reader_settings_body.html",
	// The "allow this payment plugin to connect" card of the card readers page
	// (and, through its own file set, of a payment plugin's setup page).
	"ui/partials/payment_connect_allow.html",
	// ut-docs#6458: the Tap to Pay settings page and its htmx answers (setup,
	// grant, status poll) render the same body (tap_settings_body.html).
	"ui/partials/tap_settings_body.html",
	// ut-docs#1957: modifiers.html's own "content"/"modifiers_list" templates
	// call {{ template "modifier_group_admin" ... }} — riding along here is
	// what lets that resolve through the plain httpx.Render("ui/pages/
	// modifiers.html", ...)/RenderContentFragment call sites, same as
	// items_rail.html above.
	"ui/partials/modifier_group_admin.html",
	// ut-docs#2119: the /catalog + /inventory category-filter chip row.
	// /catalog goes through its own bespoke RenderWith file set (see
	// catalog/handlers.go), but /inventory renders through the plain
	// httpx.Render("ui/pages/inventory.html", ...) call site above, same
	// riding-along mechanism as items_rail.html/modifier_group_admin.html.
	"ui/partials/category_filter.html",
	// ut-docs#2165: the collapsed filter-icon trigger + popover shell around
	// the chip row above — same riding-along mechanism, same two call
	// sites (this global list for /inventory, catalog/handlers.go's own
	// bespoke file set for /catalog).
	"ui/partials/category_filter_popover.html",
	// ut-docs#2010: the app-wide list/edit standard's two partials
	// (ut-docs/reference/list-and-dialog-pattern.md). Same mechanism as
	// items_rail.html above — a page includes them by their {{ define }}
	// names through the plain Render/RenderContentFragment call sites. Note
	// the slot contract this depends on: this set is fixed and only the
	// PAGE varies per call, so every page is parsed into its own template
	// set, and two pages may each {{ define "record_dialog_fields" }} with
	// no collision. record_dialog.html therefore ships NO default for its
	// slots (definition order across ParseFiles would silently pick a
	// winner) — a page that uses it must define both, see the partial.
	"ui/partials/list_header.html",
	"ui/partials/record_dialog.html",
	// ut-docs#2008: web/ui/pages/admin.html includes this by its
	// {{ define "admin_tree" }} name — same riding-along mechanism as
	// items_rail.html above, and the only call site today.
	"ui/partials/admin_tree.html",
	// ut-docs#2183 (originally ut-docs#2179, scoped to only three pages):
	// the shared `#pos-alert` request-failure banner. base.html itself
	// (already in this list, line above the block comment on
	// admin_tree.html) now includes this by its {{ define "pos_alert" }}
	// name directly, so every page rendered through the normal layout
	// gets it for free — same riding-along mechanism as admin_tree.html
	// above, just referenced from the layout rather than a specific page.
	"ui/partials/pos_alert.html",
	// ut-docs#3710: index.html's content block includes the guided tour's
	// steps by its {{ define "tour" }} name.
	"ui/partials/tour.html",
	// ut-docs#3127: categories.html includes the "Remove background" offer
	// panel by its "photo_cutout" define name (catalog.html and the
	// variants panel list it in their own RenderWith file sets).
	"ui/partials/photo_cutout.html",
	// ut-docs#4180: the store grid and a listing's own page share the
	// logo/lettermark, badges and state chip by their define names.
	"ui/partials/plugin_store_bits.html",
	// ut-docs#7486: the delivery board (channel_orders.html?view=delivery,
	// and its own re-fetch through RenderBlock "delivery_board") and the
	// card it shares with the kitchen display.
	"ui/partials/delivery_board.html",
	"ui/partials/delivery_card.html",
	"ui/partials/online_orders.html",
}

// ut-docs#2020: web/ui/partials/record_dialog_msg.html is deliberately NOT
// in renderFiles above — unlike list_header.html/record_dialog.html, it is
// never included by name from inside another page's template set (the
// in-dialog message region's wrapper element lives directly in
// record_dialog.html now, so the aria-live node itself is never
// re-rendered — see that partial's own header comment for why). This file
// exists solely to be parsed and executed on its own, standalone, via
// httpx.RenderPartial for a refused mutation's htmx response
// (categories_page.go's renderCategoryDialogError). ClonedTemplate parses
// exactly the one file RenderPartial names, so it needs no place in this
// shared set at all.

// Render full page with layout + page + common partials
func Render(tplPath string, data any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		page := stripWebPrefix(tplPath)

		locale := ResolveLocale(w, r)
		files := append([]string{renderFiles[0], page}, renderFiles[1:]...)
		t := template.Must(ClonedTemplate("httpx.Render:"+page, "base.html", withHelpHref(FuncsFor(locale), r), files...))
		if err := t.ExecuteTemplate(w, "base", data); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}
}

// pageTitleHeader is how RenderContentFragment/RenderPartial tell the
// shared client-side htmx:afterSwap listener (web/public/app.js) what
// document.title should become after the fragment they're answering gets
// swapped in — see writePageTitleHeader's own comment for the full "why".
const pageTitleHeader = "X-UT-Page-Title"

// writePageTitleHeader sets pageTitleHeader from data's "title" field, when
// present and non-empty, so an in-panel htmx swap (/items, /admin,
// /help/{topic}) can refresh document.title (ut-docs#2162) — base.html's
// own <title> tag only ever renders on a full-page response, never on a
// bare fragment, so a swap that changes what's showing left the browser
// tab's title stale.
//
// Percent-encoded (net/url.PathEscape), not written raw: browsers' Fetch/
// XHR getResponseHeader() reads header values as Latin-1, not UTF-8, so a
// literal non-ASCII title (this product ships ar/fa/tr locales) would come
// back corrupted on the client. The paired client-side decodeURIComponent
// reverses it.
//
// PathEscape, deliberately NOT QueryEscape: QueryEscape follows
// application/x-www-form-urlencoded and encodes a space as "+", a
// convention only QueryUnescape (or a form/query decoder) reverses —
// JavaScript's decodeURIComponent (the paired client-side call, in
// web/public/app.js) only unescapes "%XX" sequences and leaves a literal
// "+" untouched, so every multi-word title ("Country settings", "Fiscal
// register", "Tax codes", …) would have round-tripped as
// "Country+settings" — a real, visible bug caught in review, not by the
// original tests (they exercised a non-ASCII title with no space in it).
// PathEscape encodes a space as "%20", which decodeURIComponent does
// reverse correctly, and escapes control characters (CR/LF included) the
// same way QueryEscape does, so the no-header-injection guarantee holds.
//
// A no-op for the great majority of RenderPartial's call sites, whose data
// isn't a title-bearing map[string]any at all (dialog messages, OOB
// refreshes, small in-place fragments) — same "absent = do nothing"
// contract as record-dialog.js/category-filter.js's own attribute-driven
// listeners. Must run before the template executes: a header can't be set
// once body bytes have started writing.
func writePageTitleHeader(w http.ResponseWriter, data any) {
	m, ok := data.(map[string]any)
	if !ok {
		return
	}
	title, ok := m["title"].(string)
	if !ok || title == "" {
		return
	}
	w.Header().Set(pageTitleHeader, url.PathEscape(title))
}

// RenderPartial renders just a template fragment (for HTMX responses)
func RenderPartial(tplPath string, data any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		page := stripWebPrefix(tplPath)

		writePageTitleHeader(w, data)
		locale := ResolveLocale(w, r)
		files := append([]string{page}, partialDeps[page]...)
		t := template.Must(ClonedTemplate("httpx.RenderPartial:"+page, filepath.Base(page), withTranslateMode(FuncsFor(locale), r), files...))
		if err := t.Execute(w, data); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}
}

// partialDeps names the partials a standalone-rendered partial includes by
// {{ template }}: RenderPartial parses only the one file otherwise.
// ut-docs#7173: the live roster's Revoke uses the inline PIN panel.
var partialDeps = map[string][]string{
	"ui/pages/setup.html":                         {"ui/partials/night_update_guide.html"}, // ut-docs#9054
	"ui/partials/night_update_notice.html":        {"ui/partials/night_update_guide.html"},
	"ui/partials/tills_roster.html":               {"ui/partials/tills_pin_panel.html"},
	"ui/partials/self_order_payment_picker.html":  {"ui/partials/self_order_type_toggle.html"},
	"ui/partials/self_order_counter_confirm.html": {"ui/partials/self_order_type_toggle.html"},
	"ui/partials/shop_type_panel.html":            {"ui/partials/shop_type_undo_slot.html"},
	// ut-docs#7486: the kitchen display's rows include delivery orders.
	"ui/partials/orders_list.html": {"ui/partials/delivery_card.html"},
	// ut-docs#7101: the gallery viewer includes its slide template.
	"ui/partials/item_gallery.html": {"ui/partials/item_gallery_slide.html"},
	// ut-docs#7947: the Reports library's report list, sent with the tab and
	// again (out of band) with every run so the chosen chip is marked.
	"ui/partials/reports_tab_library.html":    {"ui/partials/reports_library_chips.html"},
	"ui/partials/reports_library_result.html": {"ui/partials/reports_library_chips.html"},
	"ui/partials/reports_library_lines.html":  {"ui/partials/reports_library_chips.html"},
}

// RenderContentFragment renders just the "content" define block of a full
// page template — base.html + page + the same shared partial set Render(...)
// uses — without base.html's surrounding chrome (no nav, no status bar). For
// a route that is ALSO a full standalone page (so a deep link still works,
// unchanged) and additionally needs to answer an htmx fragment request from
// inside ANOTHER page's own panel (ut-docs#1950: /items' five section
// destinations, embedded in its right-hand panel). Deliberately reuses the
// exact same file set/cache key as Render rather than a separate hand-
// written partial template — a forked copy of a page's markup would drift
// from the real page the moment either one changed and the other didn't;
// this can't drift because it IS the same parsed template, just entered at
// "content" instead of "base". See httpx.IsFragmentSwap for the header
// check a caller uses to decide which of Render/RenderContentFragment a
// given request gets (mirrors renderHelpPage's original, older version of
// that same check for /help/{topic}).
func RenderContentFragment(tplPath string, data any) http.HandlerFunc {
	return RenderBlock(tplPath, "content", data)
}

// RenderBlock is RenderContentFragment for any named {{ define }} block of a
// full page template, not just "content": a page that renders a block
// inline on first load and re-renders ONLY that block for an htmx swap
// (ut-docs#4251's Gift vouchers list, refreshed by its search box) keeps
// one copy of the markup — same no-drift reasoning as RenderContentFragment
// above, same file set and cache key as Render.
func RenderBlock(tplPath, block string, data any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		page := stripWebPrefix(tplPath)

		writePageTitleHeader(w, data)
		locale := ResolveLocale(w, r)
		files := append([]string{renderFiles[0], page}, renderFiles[1:]...)
		t := template.Must(ClonedTemplate("httpx.Render:"+page, "base.html", withHelpHref(FuncsFor(locale), r), files...))
		if err := t.ExecuteTemplate(w, block, data); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}
}

// IsFragmentSwap reports whether r is an ordinary in-page htmx navigation —
// "HX-Request: true" and NOT ALSO "HX-History-Restore-Request: true" — and,
// as a side effect on every call regardless of the result, sets
// "Vary: HX-Request" on w.
//
// The Vary header matters because the two branches this decides between
// return different bodies for the SAME URL: a fragment for an htmx
// navigation, a complete standalone page otherwise. With no Vary header, a
// browser/WebView HTTP cache keys purely on the URL and can serve either
// body to the other kind of request — concretely, a rail swap that fetches
// a page as a fragment and pushes its URL into history, followed by a
// plain navigation back to that URL (e.g. the Android hardware Back
// button), can be served the cached fragment: an unstyled page with no
// <head> (ut-docs#2091). Setting it here, at the one place every dual-mode
// handler already calls to make this decision, means a future dual-mode
// handler inherits the fix automatically instead of having to remember it
// — which is also why renderHelpPage's own former inline copy of this
// exact check (ut-docs#433) was retired in favor of calling this helper
// directly as part of ut-docs#2091, rather than keeping a second place
// this rule could go stale.
//
// The HX-History-Restore-Request exclusion: htmx caps its client-side
// history cache at 10 snapshots, so restoring an older bfcache'd URL makes
// htmx re-request it itself with BOTH headers set, expecting the FULL page
// back (to replace the whole tracked history element) rather than a bare
// swappable fragment — checking HX-Request alone sent the fragment there
// too and left the restored page broken. Shared here so every handler that
// serves both a full standalone page and an htmx fragment of the same
// content at the same route applies the identical rule — /items' five
// section destinations (ut-docs#1950) need it five times over.
func IsFragmentSwap(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Add("Vary", "HX-Request")
	if strings.EqualFold(r.Header.Get("HX-History-Restore-Request"), "true") {
		return false
	}
	// A boosted navigation (ADR-0098) needs the whole document — its
	// #ut-page region and shell signature — never the bare fragment.
	if IsBoosted(r) {
		return false
	}
	return strings.EqualFold(r.Header.Get("HX-Request"), "true")
}
