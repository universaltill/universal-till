package pages

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/devicepay"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paybroker"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#6458 (ADR-0198 3.1, 6; ADR-0203): Settings > Payments > Tap to Pay on
// iPhone. A manager prepares this iPhone for card taps in four steps: the
// iPhone itself, Apple's terms and location (the native Setup), the card
// payment account (read-only here: it is set up on the web) and the explicit
// grant of the two permissions the tap plugin needs. The provider is never
// named in core: it is the one the active plugin's tap entry declares
// (tapSetupDecl, owner ruling 2026-12-16). Nothing on the page is a secret:
// it shows the mode and the source of the account only.

// tapSetupTimeout bounds one native Setup run (Apple's sheet, the terms, the
// connect). It is detached from the HTTP request so a navigating client does
// not cancel Apple's sheet. A var so a test can shorten it.
var tapSetupTimeout = 600 * time.Second

// tapCloudTTL is how long the cloud's answer is reused by the polling status
// route (the page itself always asks fresh).
const tapCloudTTL = 10 * time.Second

// tapGrantPermissions is the fixed allow-list of the grant route: exactly
// these two permissions, on exactly the plugin that owns the provider's tap
// entry. The form carries no permission name (no generic grant surface).
var tapGrantPermissions = []string{plugins.TapDevicePermission, plugins.BrokerNetPermission}

// tapConnectBase is the fixed host of the Connect onboarding page (ut-docs#6463).
// The link is built from this constant, the shop's own store id and the UI
// locale only: no host or path ever comes from a request. Always opened in
// the system browser (target=_blank; the desktop shell and the native apps
// hand a new-window navigation to the default browser).
const tapConnectBase = "https://my.universaltill.com"

// tapConnectURL is the page the Connect button opens, or "" without a store id.
func tapConnectURL(storeID, tillLocale string) string {
	storeID = strings.TrimSpace(storeID)
	if storeID == "" {
		return ""
	}
	q := url.Values{}
	q.Set("store", storeID)
	q.Set("from", "app")
	return tapConnectBase + "/" + enroll.CloudLocale(tillLocale) + "/card-payments?" + q.Encode()
}

// tapConnect is the account step's Connect onboarding button (ut-docs#6458,
// ux-spec section 5). Show: a live link; Offline: the same place, disabled,
// with its reason; neither: hidden (own key, ready, store build, not a manager).
type tapConnect struct {
	Show     bool
	Offline  bool
	Continue bool // the account exists: "Continue" instead of "Set up"
	URL      string
}

// tapCloud is what the panel reads from the broker's onboarding_status.
type tapCloud struct {
	Known  bool // the cloud answered
	Ready  bool
	Source string // own | connect
	// Connected / DetailsSubmitted: the Connect account exists / the owner
	// has sent the provider the details (so a not-ready answer means "more needed").
	Connected        bool
	DetailsSubmitted bool
	Live             bool
	Reason           string
	// ErrCode is the stable code of a failed broker call (Known is false);
	// shown to support under "Details", never as prose.
	ErrCode string
}

// tapStep is one line of the checklist. The slice order is the order a
// manager does them: device, allow, apple, account (ut-docs#6981).
type tapStep struct {
	ID       string // device | allow | apple | account
	Done     bool
	Unknown  bool   // the state could not be read (never "not set up")
	LineKey  string // i18n key of the one muted line
	Action   string // "" | grant | setup
	ActionOK bool
	// HintKey is the i18n key of the visible reason a present Action is
	// disabled ("" when it is enabled, or when the status block already says
	// why). Never a silently disabled button (ADR-0198 3.8).
	HintKey string
	Busy    bool   // the Setup is running (aria-busy)
	IsNext  bool   // this step's button is the status block's one button
	Detail  string // raw code under "Details for support" (account step)
}

type tapSettingsView struct {
	Available  bool   // a native bridge is registered
	NotMain    bool   // this till cannot take Tap to Pay (a satellite or a till with no recorded role)
	Additional bool   // an explicitly additional till: the panel adds its note
	State      string // ready | preparing | needs_setup | unavailable
	Icon       string
	ReasonKey  string
	Test       bool // the provider account answered in test mode
	Steps      []tapStep
	Next       *tapStep // the step whose button is shown in the status block
	Progress   int
	Running    bool
	NoticeKey  string // set when the last Setup failed
	NoticeWhy  string // i18n key of the reason of that failure
	// NoticeDetail is the raw code of that failure for "Details for support".
	NoticeDetail string
	DoneNotice   bool // the last Setup finished
	AlreadyMsg   bool
	// FocusTitle marks the title for focus: set only on the grant's 200 (ut-docs#126).
	FocusTitle bool
	StoreBuild bool
	Connect    tapConnect
	// OnReader: the on-reader app (ADR-0235). The page then shows the reader's
	// settings rows (generic names; the shell holds the real targets) and
	// leaves out the iPhone-only device step and the "How to Tap" guide.
	OnReader   bool
	ReaderRows []readerRow
	// Choices lists the eligible tap entries when there are several
	// (ADR-0266 E266-1): the manager picks one; ChoiceNeeded while none is.
	Choices      []tapChoiceOpt
	ChoiceNeeded bool
	CanChoose    bool
}

// tapChoiceOpt is one option of the Tap to Pay entry choice.
type tapChoiceOpt struct {
	Value, Label string
	Selected     bool
}

// readerRow is one "open the reader's own settings" button.
type readerRow struct{ Name, LabelKey string }

// readerRows is the fixed list the setup page offers a manager on the reader.
func readerRows() []readerRow {
	return []readerRow{
		{"reader_settings", "reader.settings.open_reader"},
		{"network", "reader.settings.open_wifi"},
		{"registration", "reader.settings.open_register"},
		{"appearance", "reader.settings.open_appearance"},
	}
}

// tapSetupRun is the one Setup in flight (or the last one that finished).
type tapSetupRun struct {
	running bool
	done    bool
	res     devicepay.SetupResult
}

type tapSettingsCtl struct {
	d  *common.Deps
	mu sync.Mutex
	// setup is the guarded Setup run; cloud the last broker answer.
	setup   tapSetupRun
	cloud   tapCloud
	cloudAt time.Time
	// lastSource is the source of the last answer that named one, so an
	// offline till does not offer Connect to a shop that uses its own key.
	lastSource string
}

// tapSettingsAvailable reports whether the panel (and its nav link) is offered:
// only a till with a native Tap to Pay bridge has anything to prepare.
func tapSettingsAvailable() bool { return devicepay.RegisteredBridge() != nil }

// tapNativeReason maps the native bridges' reason strings (iOS and Android
// send terms_not_accepted / location_denied) onto the page's vocabulary; the
// short forms stay accepted.
func tapNativeReason(r string) string {
	switch r {
	case "terms_not_accepted":
		return "terms"
	case "location_denied":
		return "location"
	}
	return r
}

// tapReasonKey is the i18n key of a setup / capability reason or of a broker
// error code (ut-docs#6981). code is passed through tapNativeReason by the
// caller; detail is the raw code of an "other" failure: a native one (with
// a space) is the platform's or the provider SDK's own failure, a cloud one
// maps as itself.
func tapReasonKey(code, detail string) string {
	switch code {
	case "ipad", "unsupported_device", "ios_too_old", "not_foreground", "not_main", "timeout", "terms", "location", "not_onboarded", "offline":
		return "tap.settings.reason." + code
	case "device_role_forbidden":
		return "tap.settings.reason.not_main"
	case "device_role_unrecorded", "device_role_unconfirmed", "unauthorized", "token_retired", "device_credential_required":
		return "tap.settings.source.setup_again"
	case "not_enrolled", "insecure_endpoint", "entitlement_missing", "busy":
		return "tap.settings.reason." + code
	case "canceled_by_user":
		return "tap.settings.reason.cancelled"
	case "other":
		// A native platform/SDK code carries a space ("sdk 2900",
		// "NSURLErrorDomain -1009"); anything else is one of our own cloud
		// codes and keeps that code's meaning (review M1).
		if strings.Contains(detail, " ") {
			return "tap.settings.reason.apple_failed"
		}
		if detail != "" && detail != "other" {
			return tapReasonKey(tapNativeReason(detail), "")
		}
	case "auth_unavailable", "provider_unavailable", "response_too_large":
		return "tap.settings.reason.service_unavailable"
	case "not_enabled", "disabled":
		return "tap.settings.reason.not_enabled"
	case "account_not_ready", "profile_incomplete":
		return "tap.settings.reason.not_onboarded"
	case "not_connected", "account_disconnected":
		return "tap.settings.reason.not_connected"
	}
	if len(code) == 8 && strings.HasPrefix(code, "http_5") {
		return "tap.settings.reason.service_unavailable"
	}
	return "tap.settings.reason.generic"
}

// tapDetailText is what a failed Setup shows under "Details for support":
// the reason, plus the native error code when there is one.
func tapDetailText(reason, detail string) string {
	if detail == "" || detail == reason {
		return reason
	}
	return reason + " (" + detail + ")"
}

// readCloud asks the broker for the provider account's state (fresh = skip
// the short cache). A network or 5xx error is an unknown answer, never "not
// set up". provider "" (no plugin declares a tap entry) is an unknown answer
// with nothing sent.
func (c *tapSettingsCtl) readCloud(ctx context.Context, provider string, fresh bool) tapCloud {
	c.mu.Lock()
	if !fresh && !c.cloudAt.IsZero() && time.Since(c.cloudAt) < tapCloudTTL {
		got := c.cloud
		c.mu.Unlock()
		return got
	}
	c.mu.Unlock()
	if provider == "" {
		return tapCloud{ErrCode: "not_supported"}
	}
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out, err := paybroker.Call(cctx, paybroker.CallerCore, provider, "onboarding_status", []byte("{}"))
	var got tapCloud
	var he *paybroker.HTTPError
	switch {
	case errors.As(err, &he) && (he.Code == paybroker.CodeDeviceRoleUnrecorded || he.Code == paybroker.CodeDeviceRoleUnconfirmed):
		// The cloud refused this till's credential (set up before roles were
		// recorded): a known answer, not "unreachable" (UX copy section 4).
		got = tapCloud{Known: true, Reason: paybroker.CodeDeviceRoleUnrecorded} // unconfirmed reads the same
	case err != nil:
		got = tapCloud{ErrCode: paybroker.ErrorCode(err)}
	}
	if err == nil {
		got = tapCloud{ErrCode: "failed"}
		var a struct {
			Ready            bool   `json:"ready"`
			Source           string `json:"source"`
			Livemode         bool   `json:"livemode"`
			Reason           string `json:"reason"`
			Connected        bool   `json:"connected"`
			DetailsSubmitted bool   `json:"details_submitted"`
		}
		if json.Unmarshal(out, &a) == nil {
			got = tapCloud{Known: true, Ready: a.Ready, Source: a.Source, Live: a.Livemode, Reason: a.Reason,
				Connected: a.Connected, DetailsSubmitted: a.DetailsSubmitted}
		}
	}
	c.mu.Lock()
	c.cloud, c.cloudAt = got, time.Now()
	if got.Known && got.Source != "" {
		c.lastSource = got.Source
	}
	c.mu.Unlock()
	return got
}

// tapAccountLine is the account step's line. A failed broker call is named by
// its code: transient answers (no internet, service down, anything unknown)
// are Unknown, never "not set up"; definitive refusals are not. detail is the
// raw code for "Details for support".
func tapAccountLine(c tapCloud, storeBuild bool) (key string, done, unknown bool, detail string) {
	switch {
	case !c.Known:
		code := tapNativeReason(c.ErrCode)
		key = tapReasonKey(code, "")
		switch key {
		case "tap.settings.reason.offline":
			return "tap.settings.source.unreachable", false, true, c.ErrCode
		case "tap.settings.reason.service_unavailable", "tap.settings.reason.generic":
			return key, false, true, c.ErrCode
		}
		return key, false, false, c.ErrCode
	case c.Ready && c.Source == "own":
		return "tap.settings.source.own", true, false, ""
	case c.Ready:
		return "tap.settings.source.connect", true, false, ""
	}
	switch c.Reason {
	case paybroker.CodeDeviceRoleUnrecorded:
		return "tap.settings.source.setup_again", false, false, ""
	case "needs_attention":
		return "tap.settings.source.needs_attention", false, false, ""
	case "address_incomplete":
		return "tap.settings.source.address_incomplete", false, false, ""
	case "country_unsupported":
		return "tap.settings.source.country_unsupported", false, false, ""
	}
	if storeBuild {
		return "tap.settings.source.not_configured_store", false, false, ""
	}
	return "tap.settings.source.not_configured", false, false, ""
}

// tapConnectState decides the Connect button of the account step. Only a
// manager (canGrant) on a build that may link out sees it, never for a shop
// on its own key (ADR-0203: exactly one source), and never once the account
// is ready. Offline it stays in place, disabled (never a silent no-op).
func tapConnectState(c tapCloud, lastSource string, storeBuild, canGrant bool) tapConnect {
	if storeBuild || !canGrant {
		return tapConnect{}
	}
	if !c.Known {
		if tapReasonKey(tapNativeReason(c.ErrCode), "") == "tap.settings.reason.offline" && lastSource != "own" {
			return tapConnect{Offline: true}
		}
		return tapConnect{}
	}
	if c.Source == "own" || c.Ready {
		return tapConnect{}
	}
	switch c.Reason {
	case "", "not_configured":
		return tapConnect{Show: true, Continue: c.Connected || c.DetailsSubmitted}
	}
	return tapConnect{}
}

// tapPermissionsGranted reports whether every permission of the grant
// allow-list is granted to the plugin (a read error is "not granted").
func tapPermissionsGranted(ctx context.Context, d *common.Deps, pluginID string) bool {
	if pluginID == "" {
		return false
	}
	for _, p := range tapGrantPermissions {
		ok, err := plugins.CheckPermissionGranted(ctx, d.Db, pluginID, p)
		if err != nil || !ok {
			return false
		}
	}
	return true
}

// viewFor is buildFor for a request: canGrant from plugin_management, and the
// reader rows from "settings", the exact predicate POST
// /api/reader/open-settings enforces (ut-docs#7093 ux round 2 R2.2 item 4).
func (c *tapSettingsCtl) viewFor(r *http.Request, fresh bool) tapSettingsView {
	return c.buildFor(r.Context(), fresh, canPerform(c.d, r, "plugin_management"), canPerform(c.d, r, "settings"))
}

// buildFor reads the page's state. canGrant is whether the viewer may allow
// card taps (plugin_management); the page needs it to say so up front rather
// than offer a button the POST would refuse. canSettings gates the on-reader
// settings rows on its own ("settings" permission).
func (c *tapSettingsCtl) buildFor(ctx context.Context, fresh, canGrant, canSettings bool) tapSettingsView {
	v := tapSettingsView{Available: tapSettingsAvailable()}
	// ut-docs#7093 (ux round 2 R2.4): on the reader the rows are set before
	// the no-bridge return, so a manager can reach Wi-Fi and registration
	// exactly when the reader is not ready. Nothing else is computed then.
	if buildinfo.OnReaderApp() {
		v.OnReader = true
		if canSettings {
			v.ReaderRows = readerRows()
		}
	}
	if !v.Available {
		return v
	}
	d := c.d
	v.StoreBuild = !buildinfo.CurrentChannel().AccountLinkOutAllowed()
	source := effectiveReaderSource(ctx, d, readerSourcePOS)
	v.NotMain = !tapOfferedOn(source)
	v.Additional = source == readerSourceAdditional
	decl, eligible, needsChoice := tapChoice(ctx, d, false)
	if len(eligible) > 1 {
		v.ChoiceNeeded, v.CanChoose = needsChoice, canGrant
		labels := tapEntryLabels(ctx, d)
		for _, t := range eligible {
			label := labels[t.value()]
			if label == "" {
				label = t.Method
			}
			v.Choices = append(v.Choices, tapChoiceOpt{Value: t.value(), Label: label, Selected: decl.PluginID != "" && t.value() == decl.value()})
		}
	}
	caps := devicepay.Capabilities()[decl.Provider]
	caps.Reason = tapNativeReason(caps.Reason)
	c.mu.Lock()
	run := c.setup
	c.mu.Unlock()
	v.Running = run.running
	v.Progress = caps.Progress

	cloud := c.readCloud(ctx, decl.Provider, fresh)
	v.Test = cloud.Known && cloud.Ready && !cloud.Live
	accountKey, accountDone, accountUnknown, accountDetail := tapAccountLine(cloud, v.StoreBuild)
	c.mu.Lock()
	lastSource := c.lastSource
	c.mu.Unlock()
	v.Connect = tapConnectState(cloud, lastSource, v.StoreBuild, canGrant)
	if v.Connect.Show && v.Connect.Continue {
		accountKey = "tap.settings.connect.due"
	}
	pluginID := decl.PluginID
	allowed := tapPermissionsGranted(ctx, d, pluginID)

	deviceBlocked := caps.Reason == "ipad" || caps.Reason == "unsupported_device" || caps.Reason == "ios_too_old"
	deviceLine := "tap.settings.step.device_ok"
	if deviceBlocked {
		deviceLine = tapReasonKey(caps.Reason, "")
	}
	if v.NotMain {
		deviceLine = "tap.settings.reason.not_main"
	}
	appleDone := caps.Ready || caps.Reason == "not_onboarded"
	appleLine := "tap.settings.apple_line"
	if !appleDone && (caps.Reason == "terms" || caps.Reason == "location") {
		appleLine = tapReasonKey(caps.Reason, "")
	}
	v.Steps = []tapStep{
		{ID: "device", Done: !deviceBlocked && !v.NotMain, LineKey: deviceLine},
		{ID: "allow", Done: allowed, LineKey: "tap.settings.permission_line"},
		{ID: "apple", Done: appleDone && !deviceBlocked, LineKey: appleLine},
		{ID: "account", Done: accountDone, Unknown: accountUnknown, LineKey: accountKey, Detail: accountDetail},
	}

	// Allow card taps comes first: it needs no network and no Apple, and Set
	// up stays visible but disabled, with its reason, until it is done. The
	// gate is guidance only: the Setup route still works without the grant.
	canSetup := !v.NotMain && !deviceBlocked && caps.Reason != "offline" && caps.Reason != "not_foreground"
	blocked := v.NotMain || deviceBlocked
	for i := range v.Steps {
		st := &v.Steps[i]
		if st.Done || blocked {
			continue
		}
		switch st.ID {
		case "allow":
			st.Action = "grant"
			switch {
			case pluginID == "" && needsChoice:
				st.HintKey = "tap.settings.hint.choose_first"
			case pluginID == "":
				st.HintKey = "tap.settings.hint.plugin_missing"
			case !canGrant:
				st.HintKey = "tap.settings.reason.permission"
			}
			st.ActionOK = st.HintKey == ""
		case "apple":
			st.Action = "setup"
			st.Busy = v.Running
			if !v.Running && !allowed {
				st.HintKey = "tap.settings.hint.allow_first"
			}
			st.ActionOK = !v.Running && allowed && canSetup
		}
	}
	// The status block carries the one button that can be (or visibly cannot
	// be) pressed next: Allow while not allowed, else Set up.
	for i := range v.Steps {
		st := &v.Steps[i]
		if !st.Done && st.Action != "" && (st.ActionOK || st.HintKey != "") {
			v.Next, st.IsNext = st, true
			break
		}
	}

	allDone := true
	for _, st := range v.Steps {
		allDone = allDone && st.Done
	}
	switch {
	case v.NotMain:
		v.State, v.Icon, v.ReasonKey = "unavailable", "ℹ", "tap.settings.reason.not_main"
	case deviceBlocked, caps.Reason == "offline", caps.Reason == "not_foreground":
		v.State, v.Icon, v.ReasonKey = "unavailable", "ℹ", tapReasonKey(caps.Reason, "")
	case v.Running || caps.State == "preparing":
		v.State, v.Icon, v.ReasonKey = "preparing", "⌛", "tap.settings.setup_running"
		v.Running = true
	case allDone:
		v.State, v.Icon, v.ReasonKey = "ready", "✓", "tap.settings.lead_ready"
	default:
		v.State, v.Icon = "needs_setup", "ℹ"
		for _, s := range v.Steps {
			if s.Done {
				continue
			}
			v.ReasonKey = s.LineKey
			switch {
			case s.ID == "allow":
				v.ReasonKey = "tap.settings.lead.allow"
			case s.ID == "apple" && s.LineKey == "tap.settings.apple_line":
				v.ReasonKey = "tap.settings.lead.apple"
			}
			break
		}
	}
	if v.State == "preparing" || v.State == "unavailable" {
		// The Set up button stays in the list (disabled) while it runs.
		if v.Next != nil {
			v.Next.IsNext, v.Next = false, nil
		}
	}
	if run.done && !run.running {
		if run.res.OK {
			v.DoneNotice = true
		} else {
			v.NoticeKey = "tap.settings.setup_failed"
			v.NoticeWhy = tapReasonKey(tapNativeReason(run.res.Reason), run.res.Detail)
			v.NoticeDetail = tapDetailText(run.res.Reason, run.res.Detail)
		}
	}
	return v
}

// withConnectURL fills the Connect link (locale-specific, so it needs the
// request). Without a store id the button cannot lead anywhere: hidden.
func (c *tapSettingsCtl) withConnectURL(w http.ResponseWriter, r *http.Request, v tapSettingsView) tapSettingsView {
	if !v.Connect.Show {
		return v
	}
	v.Connect.URL = tapConnectURL(enroll.Effective(c.d.Cfg).Marketplace.StoreID, httpx.ResolveLocale(w, r))
	if v.Connect.URL == "" {
		v.Connect = tapConnect{}
	}
	return v
}

func (c *tapSettingsCtl) renderBody(w http.ResponseWriter, r *http.Request, status int, v tapSettingsView) {
	v = c.withConnectURL(w, r, v)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	httpx.RenderPartial("ui/partials/tap_settings_body.html", v)(w, r)
}

func (c *tapSettingsCtl) audit(actor, provider, action string, payload map[string]any) {
	now := time.Now().UTC().Format(time.RFC3339)
	if err := data.NewPOSRepo(c.d.Db).InsertAudit(context.Background(), nil, actor, "tap_to_pay", provider, action, payload, now, ""); err != nil {
		logging.L().Errorf("tap settings audit: %s failed: %v", action, err)
	}
}

// startSetup starts the native Setup once; it reports false when one is
// already running. The run outlives the request.
func (c *tapSettingsCtl) startSetup(actor, provider string) bool {
	c.mu.Lock()
	if c.setup.running {
		c.mu.Unlock()
		return false
	}
	c.setup = tapSetupRun{running: true}
	c.mu.Unlock()
	go func() {
		defer logging.RecoverAndLog("tap settings setup")
		ctx, cancel := context.WithTimeout(context.Background(), tapSetupTimeout)
		defer cancel()
		res := devicepay.Setup(ctx, provider)
		c.mu.Lock()
		c.setup = tapSetupRun{done: true, res: res}
		c.cloudAt = time.Time{} // re-read the provider account's state after a Setup
		c.mu.Unlock()
		c.audit(actor, provider, "tap_to_pay.setup", map[string]any{"ok": res.OK, "reason": res.Reason, "detail": res.Detail})
	}()
	return true
}

func registerTapSettings(mux *http.ServeMux, d *common.Deps) {
	c := &tapSettingsCtl{d: d}

	mux.HandleFunc("GET /settings/tap-to-pay", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "settings") {
			return
		}
		locale := httpx.ResolveLocale(w, r)
		httpx.Render("ui/pages/tap_settings.html", map[string]any{
			"title":     httpx.T(locale, "page.title.tap_settings"),
			"theme":     d.ResolvedTheme(r),
			"menuItems": d.MenuSnapshot(),
			"tap":       c.withConnectURL(w, r, c.viewFor(r, true)),
		})(w, r)
	})

	mux.HandleFunc("GET /settings/tap-to-pay/status", func(w http.ResponseWriter, r *http.Request) {
		if readerSettingsDenied(d, w, r) {
			return
		}
		// "Check status" after the owner finished on my.: read the cloud fresh.
		c.renderBody(w, r, http.StatusOK, c.viewFor(r, r.URL.Query().Get("check") == "1"))
	})

	mux.HandleFunc("POST /settings/tap-to-pay/setup", func(w http.ResponseWriter, r *http.Request) {
		if readerSettingsDenied(d, w, r) {
			return
		}
		if !tapSettingsAvailable() {
			http.NotFound(w, r)
			return
		}
		if !tapOfferedOn(effectiveReaderSource(r.Context(), d, readerSourcePOS)) {
			// Only the main, standalone and additional tills take Tap to Pay
			// (ADR-0198 2, Amendment 2026-11-23): refused, no native call.
			c.renderBody(w, r, http.StatusConflict, c.viewFor(r, false))
			return
		}
		decl, _ := tapSetupDecl(r.Context(), d)
		started := c.startSetup(settingsActorID(r), decl.Provider)
		v := c.viewFor(r, false)
		v.AlreadyMsg = !started
		c.renderBody(w, r, http.StatusOK, v)
	})

	mux.HandleFunc("POST /settings/tap-to-pay/education", func(w http.ResponseWriter, r *http.Request) {
		if readerSettingsDenied(d, w, r) {
			return
		}
		if !tapSettingsAvailable() {
			http.NotFound(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		decl, _ := tapSetupDecl(r.Context(), d)
		if res := devicepay.ShowEducation(ctx, decl.Provider); !res.OK {
			logging.L().Warnf("tap settings: education: %s", res.Reason)
		}
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("POST /settings/tap-to-pay/grant", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "plugin_management") {
			httpx.RenderError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required", nil)
			return
		}
		// Fresh first-party check (never the cached one) and the manager's
		// choice when several entries qualify (ADR-0266 E266-1).
		decl, _, _ := tapChoice(r.Context(), d, true)
		pluginID := decl.PluginID
		if pluginID == "" {
			c.renderBody(w, r, http.StatusConflict, c.viewFor(r, false))
			return
		}
		for _, perm := range tapGrantPermissions {
			if err := plugins.GrantPermission(r.Context(), d.Db, pluginID, perm); err != nil {
				logging.L().Errorf("tap settings: grant %s: %v", perm, err)
				common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "common.error.server", "tap-settings", err)
				return
			}
		}
		plugins.SharedBus(d.Db).BumpGeneration()
		c.audit(settingsActorID(r), decl.Provider, "tap_to_pay.permissions_granted", map[string]any{"plugin_id": pluginID, "permissions": tapGrantPermissions})
		v := c.viewFor(r, false)
		v.FocusTitle = true
		c.renderBody(w, r, http.StatusOK, v)
	})

	// ADR-0266 E266-1: with several first-party tap entries the manager picks
	// the one this till uses; only a value among the eligible entries is
	// accepted (checked fresh), and the choice is audited.
	mux.HandleFunc("POST /settings/tap-to-pay/choose", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "plugin_management") {
			httpx.RenderError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required", nil)
			return
		}
		want := strings.TrimSpace(r.FormValue("entry"))
		var picked *tapDecl
		for _, t := range tapEligible(r.Context(), d, true) {
			if want != "" && t.value() == want {
				picked = &t
				break
			}
		}
		if picked == nil {
			c.renderBody(w, r, http.StatusBadRequest, c.viewFor(r, false))
			return
		}
		if err := d.Settings.Set(r.Context(), tapChoiceSetting, picked.value()); err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "common.error.server", "tap-settings", err)
			return
		}
		c.audit(settingsActorID(r), picked.Provider, "tap_to_pay.entry_chosen", map[string]any{"plugin_id": picked.PluginID, "method": picked.Method})
		v := c.viewFor(r, false)
		v.FocusTitle = true
		c.renderBody(w, r, http.StatusOK, v)
	})
}
