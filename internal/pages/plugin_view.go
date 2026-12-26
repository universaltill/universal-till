package pages

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pluginview"
)

// Plugin view pages (ADR-0121 §7, ut-docs#3160; format: ut-docs
// reference/plugin-views.md). A page entry with a `view` is drawn from the
// plugin's answer to ui.view.ask (GET) / ui.action.ask (POST) by core's own
// partials. A slow, broken or invalid answer renders the page chrome with
// an "unavailable" notice — it never blocks anything else.
//
// A failed action (unreadable post, failed/slow/invalid ui.action.ask
// answer, or a job refused as busy) never costs the operator their input
// (ut-docs#3879): an htmx action answers HX-Reswap: none plus the notice
// out of band into #plugin-view-alert, so the form (file and password
// inputs included) stays as typed; the no-JS post re-asks ui.view.ask and
// renders that view with the posted values refilled
// (pluginview.View.Refill) under the notice.

// pluginViewTimeout bounds one view/action ask, on top of the WASM
// runtime's own per-event deadline (whichever is shorter wins). A var so
// tests can shorten it.
var pluginViewTimeout = 5 * time.Second

// Bounds on what a GET forwards to the plugin as params.
const (
	pluginViewMaxParams        = pluginview.MaxParams
	pluginViewMaxParamKeyBytes = 64
	pluginViewMaxParamBytes    = 256
)

// The failure notice is the locale key plugin.view.unavailable, rendered
// by web/ui/partials/pluginview/document.html; a failed action shows
// plugin.view.action_failed (or plugin.job.busy) in pluginview_alert
// (web/ui/pages/plugin_view.html) instead.
const (
	pluginViewAskEvent   = "ui.view.ask"
	pluginActionAskEvent = "ui.action.ask"
	pluginViewPermission = "ui:page"
)

// pluginOverlayTargetID is the container of core's sell-screen plugin
// overlay (#plugin-overlay, inline in web/ui/layouts/base.html, ADR-0149 §6,
// ut-docs#3699). A request for a view entry whose HX-Target names it is
// answered as a fragment into the overlay, like a content slot panel.
const pluginOverlayTargetID = "plugin-overlay-view"

// pluginOwnLocaleKeys returns the keys of the plugin's own locale bundle.
// Overridable in tests (which run without a plugins.Manager).
var pluginOwnLocaleKeys = func(d *common.Deps, pluginID string) map[string]bool {
	if d.Pm == nil {
		return nil
	}
	return d.Pm.OwnLocaleKeys(pluginID)
}

var pluginViewFiles = []string{
	filepath.Join("web", "ui", "layouts", "base.html"),
	filepath.Join("web", "ui", "pages", "plugin_view.html"),
	filepath.Join("web", "ui", "partials", "nav.html"),
	filepath.Join("web", "ui", "partials", "bugreport_panel.html"),
	filepath.Join("web", "ui", "partials", "pos_alert.html"),
	filepath.Join("web", "ui", "partials", "payment_connect_allow.html"),
	filepath.Join("web", "ui", "partials", "pluginview", "document.html"),
	filepath.Join("web", "ui", "partials", "pluginview", "data.html"),
	filepath.Join("web", "ui", "partials", "pluginview", "calendar.html"),
	filepath.Join("web", "ui", "partials", "pluginview", "controls.html"),
	filepath.Join("web", "ui", "partials", "pluginview", "poll.html"),
}

// pluginViewMethodAllowed gates a view entry: GET/HEAD ask for the view,
// POST runs an action. Same session (SameSite=Lax cookie, auth.Middleware)
// as every other POST route. Otherwise 405 with Allow.
func pluginViewMethodAllowed(w http.ResponseWriter, r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodPost:
		return true
	}
	w.Header().Set("Allow", "GET, HEAD, POST")
	http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	return false
}

// pluginViewBody is what pluginview_body renders: the view, the
// unavailable notice, a running job's poll, or a job notice (busy: the
// plugin already runs its maximum jobs; gone: the polled job is unknown,
// expired or not this route's).
type pluginViewBody struct {
	Route       string
	View        pluginview.View
	Unavailable bool
	Job         *pluginJobPoll
	JobBusy     bool
	JobGone     bool
	// Target is the id of the element this body is drawn in and its
	// actions/poll swap into: "" for the page's own #plugin-view, or a
	// content slot panel's id (ut-docs#3872, pluginSlotPanelIDRe).
	Target string
	// RefreshURL: the poll URL of a document that asked to refresh (G2), ""
	// when it did not. Core builds it; the plugin never supplies a URL.
	RefreshURL string
	// ReadOnly draws no actions or forms (setup.wizard.steps: the wizard
	// is auth-exempt, /plugin/ routes are not -- ut-docs#3872).
	ReadOnly bool
	// Chat is core's own interim chat (ut-docs#4132) while a job answers
	// a chat's question (with Job: the transcript, the question and a
	// thinking bubble that is the poll) or after it failed (with
	// Unavailable: the transcript, the failure notice and the question
	// box again).
	Chat *pluginview.ViewChat
}

// TargetID is the id actions, forms and the job poll target.
func (b pluginViewBody) TargetID() string {
	if b.Target == "" {
		return "plugin-view"
	}
	return b.Target
}

// pluginViewAlert is what pluginview_alert renders into an action's
// failure slot: its notice, or nothing. OOB marks the htmx out-of-band
// copy. ID is the slot's id: "" for the page's #plugin-view-alert, or a
// content slot panel's "<panel id>-alert" (slot.html).
type pluginViewAlert struct {
	ID     string
	OOB    bool
	Failed bool // plugin.view.action_failed
	// Unsure: the action ran out of time, so its work may be saved already
	// (plugin.view.action_unsure, ut-docs#8351). ReloadURL is its Reload
	// link; ReloadTarget the panel or overlay it redraws ("" = the page).
	Unsure       bool
	ReloadURL    string
	ReloadTarget string
	Busy         bool // plugin.job.busy
	// PageFailed: a panel's paging request failed (plugin.view.page_failed,
	// ut-docs#4114); the panel still shows the page it had.
	PageFailed bool
	// Key: a refused customer field's own message (owner 2026-12-16); the
	// plugin was not asked.
	Key string
}

// pluginJobPoll is what pluginview_poll renders.
type pluginJobPoll struct {
	ID      string
	HasPct  bool // false: indeterminate progress (nothing reported yet)
	Pct     int
	Message string // the plugin's job_progress message, translated; "" = core's
}

// errPluginNoAnswer: the plugin is not subscribed, or declined to answer.
var errPluginNoAnswer = errors.New("plugin gave no answer")

// refusePanelGet answers 400 to a GET that contradicts its entry: a panel
// target that is not a panel of the entry's slot, or a "slot" param that is
// not the entry's (ut-docs#4114). The plugin is not asked. The header and
// query are untrusted, so they are logged quoted.
func refusePanelGet(w http.ResponseWriter, entry data.PageEntryRow, target, slot string) {
	logging.L().Warnf("plugin view %s %q: refused panel request (target %q, slot %q)", entry.PluginID, entry.Route, target, slot)
	http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
}

// refuseOverlayOnly answers a request for an overlay_only page made outside
// the overlay (ut-docs#7487). A whole-page request gets till chrome with the
// reason and a way back to the sale screen (httpx.RenderError); an htmx
// request gets a small partial, so a stale overlay never nests the page.
func refuseOverlayOnly(w http.ResponseWriter, r *http.Request, htmx bool) {
	if !htmx {
		httpx.RenderErrorTitled(w, r, http.StatusNotFound, "plugin.view.overlay_only_title", "plugin.view.overlay_only", nil)
		return
	}
	msg := httpx.T(httpx.ResolveLocale(w, r), "plugin.view.overlay_only")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `<p class="plugin-view-notice warn" role="alert">`+html.EscapeString(msg)+`</p>`)
}

func servePluginView(w http.ResponseWriter, r *http.Request, d *common.Deps, entry data.PageEntryRow) {
	locale := httpx.ResolveLocale(w, r)
	htmx := r.Header.Get("HX-Request") == "true"
	body := pluginViewBody{Route: entry.Route}
	failStatus := http.StatusBadGateway
	_, isPoll := r.URL.Query()[pluginJobParam]
	isPoll = isPoll && r.Method != http.MethodPost
	fragment := httpx.IsFragmentSwap(w, r)
	// An action or poll from a content slot panel (ut-docs#3872) answers
	// into that panel: htmx names it in HX-Target. Anything else -- no
	// header, an id that is not a slot panel's, or a request answered with
	// the whole page -- is the page's own container, so a request can
	// never point the answer at core markup.
	inSlot := false
	// G3: the PIN dialog's retry answers into the panel's own message box;
	// _pt (core's field, set by core) names the real panel. Core's approval
	// fields are taken out of the post before anything decodes it.
	var apPIN, apPanel string
	if r.Method == http.MethodPost {
		apPIN, apPanel = takeApprovalFields(w, r)
	}
	target := r.Header.Get("HX-Target")
	retried := false
	if apPanel != "" && (target == apPanel+"-alert" || (apPanel == "plugin-view" && target == "plugin-view-alert")) {
		target, retried = apPanel, true
	}
	// G2: a document refresh asks the entry's own route again with core's own
	// _refresh/_seen; an unchanged document answers 204 below.
	refreshReq := r.Method == http.MethodGet && r.URL.Query().Has(pluginRefreshParam)
	// ut-docs#6687: a panel-shaped target must be a panel of THIS entry's
	// slot (as for the paging GET below), else 400 before any ask.
	if t := target; htmx && (r.Method == http.MethodPost || (isPoll && fragment)) && pluginSlotPanelIDRe.MatchString(t) {
		if !pluginSlotPanelOf(entry.Slot, t) {
			refusePanelGet(w, entry, t, "")
			return
		}
		body.Target = t
		inSlot = true
	}
	// ut-docs#4114: "slot" is core's own param for a slot entry. A GET/HEAD
	// (not a poll) of a slot entry naming another slot is refused before
	// any ask.
	if q := r.URL.Query(); entry.Slot != "" && r.Method != http.MethodPost && !isPoll && q.Has(pluginview.SlotParam) && q.Get(pluginview.SlotParam) != entry.Slot {
		refusePanelGet(w, entry, target, q.Get(pluginview.SlotParam))
		return
	}
	// A paging link in a content slot panel (ut-docs#4114): an htmx
	// fragment GET whose HX-Target is a panel id. It must be a panel of THIS
	// entry's slot, else 400 (no ask). Anything not panel-shaped stays a
	// page GET. The panel is asked as the slot draws it (ui:slot:<slot>).
	panelGet := false
	if htmx && fragment && r.Method == http.MethodGet && !isPoll && pluginSlotPanelIDRe.MatchString(target) {
		if !pluginSlotPanelOf(entry.Slot, target) {
			refusePanelGet(w, entry, target, "")
			return
		}
		panelGet = true
		inSlot = true
		body.Target = target
	}
	// The sell-screen overlay (ADR-0149 §6, ut-docs#3699) is drawn like a
	// slot panel -- the body alone, its actions and poll targeting the
	// overlay -- for its opening GET too. Its actions stay on ui:page: the
	// overlay only ever opens an entry with no slot (overlayButtonRoute).
	inOverlay := false
	// The same URL answers differently per HX-Target (a slot panel, the
	// overlay, the page): never one cache entry for all of them.
	w.Header().Add("Vary", "HX-Target")
	if htmx && fragment && entry.Slot == "" && target == pluginOverlayTargetID {
		body.Target = pluginOverlayTargetID
		inOverlay = true
	}
	// ut-docs#7487: an overlay_only page has no tile and no direct route; it
	// answers the sell-screen overlay's own requests only (they all carry
	// HX-Target: plugin-overlay-view, polls and actions included). Refused
	// before any ask, poll lookup or form read, for every method. 404, not
	// 403: there is no page here for anybody. HX-Target is client input, but
	// spoofing it only draws the overlay fragment of a view the same session
	// could open from the sell screen anyway.
	if entry.OverlayOnly && !inOverlay {
		refuseOverlayOnly(w, r, htmx)
		return
	}
	// A panel is drawn under ui:slot:<slot> (contentSlotPanels), so its
	// actions run under that same grant, not ui:page (ut-docs#3963). No
	// slot target, or an entry with no slot, stays on ui:page.
	actionPerm := pluginViewPermission
	if inSlot && entry.Slot != "" {
		actionPerm = "ui:slot:" + entry.Slot
	}

	var doc *pluginview.Document
	var redirect string
	var err error
	// The action post, kept for a no-JS refill; formRead: it parsed.
	var sub pluginview.Submission
	formRead := false
	// customerKey: a refused customer field's message (resolvePostedCustomers).
	customerKey := ""
	unsure := false // the action ran out of time: it may be saved (ut-docs#8351)
	switch {
	case isPoll:
		// A job's poll (ADR-0121 §8): never asks the plugin.
		snap, ok := pluginJobs.poll(r.URL.Query().Get(pluginJobParam), entry.PluginID, entry.Route, r.Method != http.MethodHead)
		switch {
		case !ok:
			body.JobGone = true
		case snap.state == pluginJobRunning && snap.unchanged && htmx && fragment:
			// Nothing new since the last poll: 204, so htmx swaps nothing
			// and the poll's live region (and its every-1s trigger) stays
			// put instead of being re-announced every second. The no-JS
			// page (no HX-Request) always renders.
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusNoContent)
			return
		case snap.state == pluginJobRunning:
			body.Job = &pluginJobPoll{ID: r.URL.Query().Get(pluginJobParam), HasPct: snap.pct >= 0, Pct: snap.pct}
			if snap.key != "" {
				body.Job.Message = httpx.T(locale, snap.key)
			}
			body.Chat = snap.chat.view(locale, false)
		case snap.state == pluginJobFailed:
			err = errors.New("job failed (reason logged when it ended)")
			body.Chat = snap.chat.view(locale, true)
		default:
			doc, redirect = snap.doc, snap.redirect
		}
	case r.Method == http.MethodPost:
		var ups []pluginUpload
		sub, ups, err = readPluginViewForm(w, r, entry)
		if err != nil {
			failStatus = pluginViewFormFailStatus(err)
			break
		}
		formRead = true
		// Owner 2026-12-16: a customer field's id is verified (or a typed new
		// customer matched or created) before the plugin is asked.
		if key := resolvePostedCustomers(r, d, entry.PluginID, &sub); key != "" {
			err, customerKey = errCustomerField, key
			failStatus = http.StatusBadRequest
			break
		}
		// G3: an action the plugin's latest document marked approve:"manager"
		// asks the manager PIN in core's dialog first; the plugin is asked only
		// after. Decided from core's memory of that document, never the post.
		var approval *plugins.ConnectApproval
		if rule, need := approvalFor(entry, sub.Action); need {
			if inOverlay || len(ups) > 0 || isMultipartForm(r) {
				http.Error(w, "this action cannot be approved here", http.StatusBadRequest)
				return
			}
			panelTarget := body.Target
			if panelTarget == "" {
				panelTarget = "plugin-view"
			}
			elev, ok := approvalPrompt(w, r, d, entry, sub.Action, rule, apPIN, panelTarget, r.PostForm)
			if !ok {
				return
			}
			approval = &plugins.ConnectApproval{By: elev.ApproverID, Actor: elev.ActorID, Role: "manager"}
			if retried {
				w.Header().Set("HX-Retarget", "#"+panelTarget)
				w.Header().Set("HX-Reswap", "innerHTML")
			}
		}
		// Staged uploads (ut-docs#3793) never outlive this ask — unless
		// the answer is a job, which then owns them until it ends.
		tokens := uploadTokens(ups)
		jobOwnsUploads := false
		defer func() {
			if !jobOwnsUploads {
				plugins.ReleaseUploads(entry.PluginID, tokens)
			}
		}()
		var ans pluginview.ActionAnswer
		var vctx pluginview.Context
		var payload map[string]any
		// The operator is stamped once, here, so a job started from the
		// answer belongs to the same request (ut-docs#4143).
		actx := withAgentOperator(r.Context())
		if approval != nil {
			actx = plugins.WithConnectApproval(actx, *approval)
		}
		if inOverlay {
			actx = withOverlaySeam(actx) // ut-docs#7206: validated for sell.overlay
		}
		ans, vctx, payload, err = askPluginAction(actx, d, entry, actionPerm, locale, sub, ups)
		unsure = actionOutcomeUnknown(err)
		switch {
		case err != nil:
		case ans.Job != "":
			var id string
			id, err = startPluginJob(withAgentJobSession(actx, d, r), d, entry, ans.Job, payload, vctx, tokens, nil)
			jobOwnsUploads = err == nil
			switch {
			case errors.Is(err, errPluginJobBusy):
				err = nil
				body.JobBusy = true
				failStatus = http.StatusTooManyRequests
			case err == nil:
				body.Job = &pluginJobPoll{ID: id}
				body.Chat = chatInterimFromPayload(payload).view(locale, false)
			}
		default:
			doc, redirect = ans.Document, ans.Redirect
		}
	case panelGet:
		// A panel's own redraw (the document asked to be refreshed: a step in
		// progress) blocks nothing, so it gets a page's bound; a paging link
		// keeps the slot's (ut-docs#4114).
		bound := pluginSlotTimeout
		if refreshReq {
			bound = pluginViewTimeout
		}
		doc, err = askSlotDocumentWithin(r.Context(), d, entry.Slot, entry, locale, pluginViewParams(r), bound)
	default:
		askCtx := r.Context()
		if inOverlay {
			askCtx = withOverlaySeam(askCtx) // ut-docs#7206: validated for sell.overlay
		}
		doc, err = askPluginView(askCtx, d, entry, locale, pluginViewParams(r))
	}

	if err == nil && redirect != "" {
		redirect = sellOverlayRedirect(r, d, entry.PluginID, redirect)
		if htmx {
			w.Header().Set("HX-Redirect", redirect)
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Redirect(w, r, redirect, http.StatusSeeOther)
		return
	}
	switch {
	case err != nil:
		// The reason stays in the log; the operator sees a translated notice.
		logging.L().Warnf("plugin view %s %q (%s %s): %v", entry.PluginID, entry.View, r.Method, entry.Route, err)
		body.Unavailable = true
	case doc != nil:
		body.View = doc.Prepare(locale)
		resolveAgentConfirms(r.Context(), d, &body.View, entry.PluginID, locale)
		resolveCustomerFields(r, d, &body.View)
		body.View.Seal()
		rememberApprovals(entry, body.View)
		if refreshReq && htmx && fragment && body.View.Seen != "" && r.URL.Query().Get(pluginSeenParam) == body.View.Seen {
			// Nothing changed since the last draw: swap nothing, so focus and
			// the screen reader stay where they are.
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if !inOverlay {
			body.RefreshURL = refreshURL(entry.Route, pluginViewParams(r), body.View)
		}
		if inOverlay {
			var inBasket func(string, string) bool
			if d.Engine != nil {
				inBasket = d.Engine.HasPluginRef
			}
			saleCustomer := ""
			if d.Engine != nil {
				saleCustomer = d.Engine.CustomerID()
			}
			signOverlaySuggestions(&body.View, entry.PluginID, inBasket, saleCustomer)
		}
		switch {
		case panelGet:
			// A panel's own paging (ut-docs#4114): links that swap the next
			// page into this panel.
			body.View.LinkPagingPanel(entry.Route, pluginViewParams(r), entry.Slot, body.Target)
		case !inSlot && !inOverlay:
			// A paged table's links (ut-docs#3874): this route with the
			// query the view was asked with. An action's answer in a panel,
			// or the overlay, shows the page indicator alone.
			body.View.LinkPaging(entry.Route, pluginViewParams(r))
		}
	}
	failed := body.Unavailable || body.JobBusy
	if isPoll {
		// A poll answer always replaces the poll, whatever happened.
		failed = false
	}
	// A failed action (ut-docs#3879): the notice goes to #plugin-view-alert
	// and the view stays — untouched (htmx) or re-asked and refilled (no JS).
	// A failed panel page (ut-docs#4114) is kept the same way: the panel
	// keeps the page it shows and only its alert is filled.
	keepFailed := failed && (r.Method == http.MethodPost || panelGet)
	alertID := ""
	if inSlot || inOverlay {
		alertID = body.Target + "-alert"
	}
	alert := pluginViewAlert{ID: alertID}
	if keepFailed {
		alert = pluginViewAlert{ID: alertID, Busy: body.JobBusy, Failed: !body.JobBusy && customerKey == "", Key: customerKey}
		if panelGet {
			alert = pluginViewAlert{ID: alertID, PageFailed: true}
		}
		if unsure {
			alert = pluginViewAlert{ID: alertID, Unsure: true, ReloadURL: pluginReloadURL(r, entry.Route)}
			if inSlot || inOverlay {
				alert.ReloadURL, alert.ReloadTarget = entry.Route+"?"+pluginRefreshParam+"=1", body.Target
			}
		}
	}
	if keepFailed && !htmx {
		var posted map[string][]string
		action := ""
		if formRead {
			// An unread post may be half decoded: refill nothing from it.
			action, posted = sub.Action, sub.Posted
		}
		if v, ok := pluginViewRefilled(r.Context(), d, entry, locale, action, posted); ok {
			resolveCustomerFields(r, d, &v)
			body = pluginViewBody{Route: entry.Route, View: v}
		} else if !unsure {
			// No view to show: the body's own notice, as before. An unsure
			// action keeps its warning above that notice.
			alert = pluginViewAlert{}
		}
	}

	title := httpx.T(locale, entry.Label)
	docTitle := body.View.Title != ""
	if inSlot {
		// A slot panel's heading is the body's own title (pluginview_slot),
		// kept on a failed, busy or job answer too so the operator still
		// sees which plugin's panel it is (ut-docs#3872 review).
		if !docTitle && !pluginSlotCollapsible(entry.Slot) {
			body.View.Title = title
		}
		docTitle = false
	} else if inOverlay {
		// The overlay's head shows the button's label; a document title
		// is drawn inside the overlay by pluginview_body.
		docTitle = false
	} else if docTitle {
		title = body.View.Title
		body.View.Title = "" // shown once, as the page heading
	}
	funcs := httpx.FuncsFor(locale)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if isPoll || panelGet || refreshReq {
		w.Header().Set("Cache-Control", "no-store")
	}

	if htmx && inSlot && entry.Slot == plugins.ProvidersSlot && !failed && autoAddConnectedReaders(r, d, entry.PluginID) {
		// The pairing card just reached "connected": its machine is a reader
		// now, and the reader list on the page redraws itself.
		w.Header().Set("HX-Trigger", "ut-card-readers-changed")
	}
	if htmx && (r.Method == http.MethodPost || (isPoll && fragment) || inOverlay || panelGet || (refreshReq && fragment)) {
		render := httpx.RenderWith(pluginViewFiles, funcs)
		if keepFailed {
			// Swap nothing (the form keeps the operator's input, file and
			// password fields included; submitting again is the retry) —
			// only the alert, out of band. htmx 1.9 still runs OOB swaps
			// under swap style none, and app.js's htmx:beforeSwap
			// force-swaps this non-2xx text/html answer (shouldSwap), so
			// they are processed (ut-docs#3879).
			alert.OOB = true
			w.Header().Set("HX-Reswap", "none")
			w.WriteHeader(failStatus)
			render("pluginview_alert", alert)(w, r)
			return
		}
		render("pluginview_body", body)(w, r)
		if docTitle {
			// Only the body is swapped; a new document title reaches the
			// page heading out of band.
			render("pluginview_title_oob", title)(w, r)
		}
		// Any other answer clears a stale failure notice.
		render("pluginview_alert", pluginViewAlert{ID: alertID, OOB: true})(w, r)
		if inSlot && !body.Unavailable && body.Job == nil {
			// The collapsed card's header line follows the live document.
			render("pluginview_summary_oob", map[string]string{"ID": body.Target, "Summary": slotSummary(body.View)})(w, r)
		}
		return
	}
	page := map[string]any{
		"title":     title,
		"theme":     d.ResolvedTheme(r),
		"menuItems": d.MenuSnapshot(),
		"pv":        body,
		"alert":     alert,
	}
	if entry.Slot == plugins.ProvidersSlot {
		// A payment plugin's own setup page: the same Allow card as on Card
		// readers while the plugin waits for the manager's permission.
		page["connectAllow"] = connectAllowFor(d, r, entry.PluginID)
	}
	if fragment {
		if failed {
			w.WriteHeader(failStatus)
		}
		httpx.RenderWith(pluginViewFiles, funcs)("content", page)(w, r)
		return
	}
	httpx.RenderWith(pluginViewFiles, funcs)("base", page)(w, r)
}

// actionOutcomeUnknown reports whether an action's ask ended because its time
// ran out or it was stopped, after the plugin may have saved its work
// (ut-docs#8351). A call that never started saved nothing: a plain failure.
func actionOutcomeUnknown(err error) bool {
	return plugins.IsPassingCallError(err) && !errors.Is(err, plugins.ErrModuleNotLoaded) && !errors.Is(err, plugins.ErrNoCallSlot)
}

// pluginReloadURL is the page's own address for the Reload link of an unsure
// action: route, with the query the operator's page has (HX-Current-URL) when
// it is this very page. Client input, so nothing but the query is taken.
func pluginReloadURL(r *http.Request, route string) string {
	u, err := url.Parse(r.Header.Get("HX-Current-URL"))
	if err != nil || u.Path != route {
		return route
	}
	q := u.Query()
	for _, k := range []string{pluginJobParam, pluginRefreshParam, pluginSeenParam} {
		q.Del(k)
	}
	if len(q) == 0 {
		return route
	}
	return route + "?" + q.Encode()
}

// pluginViewRefilled re-asks the entry's view (no params) after a no-JS
// action failed and refills the form of action with posted (nil: refill
// nothing). ok is false when the view cannot be shown either.
func pluginViewRefilled(ctx context.Context, d *common.Deps, entry data.PageEntryRow, locale, action string, posted map[string][]string) (pluginview.View, bool) {
	doc, err := askPluginView(ctx, d, entry, locale, map[string]string{})
	if err != nil {
		logging.L().Warnf("plugin view %s %q (re-ask after a failed action, %s): %v", entry.PluginID, entry.View, entry.Route, err)
		return pluginview.View{}, false
	}
	v := doc.Prepare(locale)
	resolveAgentConfirms(ctx, d, &v, entry.PluginID, locale)
	v.LinkPaging(entry.Route, nil)
	if posted != nil {
		v.Refill(action, posted)
	}
	return v, true
}

// pluginViewParams forwards the query string, bounded: the first value of
// at most pluginViewMaxParams keys (sorted), oversize keys/values dropped.
func pluginViewParams(r *http.Request) map[string]string {
	q := r.URL.Query()
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := map[string]string{}
	for _, k := range keys {
		if k == pluginJobParam || k == pluginRefreshParam || k == pluginSeenParam {
			continue // core's job poll and refresh parameters (ADR-0121 §8, G2), never the plugin's
		}
		if len(out) == pluginViewMaxParams {
			break
		}
		v := q.Get(k)
		if k == "" || len(k) > pluginViewMaxParamKeyBytes || len(v) > pluginViewMaxParamBytes {
			continue
		}
		out[k] = v
	}
	return out
}

// readPluginViewForm reads an action post: url-encoded, or multipart when
// the form has a file field (readPluginViewMultipart, ut-docs#3793). The
// uploads are never nil on success ([] without files).
func readPluginViewForm(w http.ResponseWriter, r *http.Request, entry data.PageEntryRow) (pluginview.Submission, []pluginUpload, error) {
	if isMultipartForm(r) {
		return readPluginViewMultipart(w, r, entry)
	}
	r.Body = http.MaxBytesReader(w, r.Body, pluginview.MaxFormBytes)
	if err := r.ParseForm(); err != nil {
		return pluginview.Submission{}, nil, fmt.Errorf("read form: %w", err)
	}
	c := httpx.ActiveCurrency()
	sub, err := pluginview.DecodePost(r.PostForm, c.Decimals, c.Code, httpx.RequestLocale(r))
	return sub, []pluginUpload{}, err
}

// pluginViewContext is what the plugin's answer is validated against: its
// own locale keys and its own page routes.
func pluginViewContext(ctx context.Context, d *common.Deps, pluginID string) (pluginview.Context, error) {
	entries, err := data.NewPluginRepo(d.Db).ListPageEntries(ctx)
	if err != nil {
		return pluginview.Context{}, err
	}
	c := pluginview.Context{PluginID: pluginID, OwnKeys: pluginOwnLocaleKeys(d, pluginID)}
	// link_hosts: the hosts this plugin's own manifest allows a `link` to
	// (none declared, or a manifest that cannot be read: no link is drawn).
	if man, ok, err := plugins.InstalledManifest(ctx, d.Db, pluginID); err == nil && ok && man != nil {
		c.LinkHosts = man.LinkHosts
	}
	for _, e := range entries {
		if e.PluginID != pluginID || e.Route == "" {
			continue
		}
		if _, reserved := plugins.ReservedPageRoutePrefix(e.Route); reserved {
			continue
		}
		c.OwnRoutes = append(c.OwnRoutes, e.Route)
	}
	return c, nil
}

// pluginOperator is a ui.* ask's "operator" (ADR-0149 §6,
// ut-docs#3699): the signed-in operator's user id, role and the core
// permission actions that role holds (sorted; [] when none, or when they
// cannot be read -- fail closed). A plugin may draw less for a role; core
// still gates its own surfaces (admin.pages, reports.panels) itself.
// ok is false when nobody is signed in (sign-in off).
func pluginOperator(ctx context.Context, d *common.Deps) (map[string]any, bool) {
	u, ok := auth.FromContext(ctx)
	if !ok || u.ID == "" {
		return nil, false
	}
	perms := []string{}
	if d.AuthSvc != nil {
		got, err := d.AuthSvc.Repo().RoleGrants(ctx, u.Role)
		if err != nil {
			logging.L().Warnf("plugin ask: read %q grants: %v", u.Role, err)
		} else {
			perms = got
		}
	}
	return map[string]any{"user_id": u.ID, "role": u.Role, "permissions": perms}, true
}

func askPluginView(ctx context.Context, d *common.Deps, entry data.PageEntryRow, locale string, params map[string]string) (*pluginview.Document, error) {
	raw, vctx, err := askPluginUI(ctx, d, entry, pluginViewAskEvent, map[string]any{
		"view":   entry.View,
		"params": params,
		"locale": locale,
	})
	if err != nil {
		return nil, err
	}
	return pluginview.DecodeViewAnswer(raw, vctx)
}

// askPluginAction asks ui.action.ask; it also returns the validation
// context and the payload, which a job answer reuses (startPluginJob). It
// checks perm: ui:page, or ui:slot:<slot> for a slot panel's action.
func askPluginAction(ctx context.Context, d *common.Deps, entry data.PageEntryRow, perm, locale string, sub pluginview.Submission, ups []pluginUpload) (pluginview.ActionAnswer, pluginview.Context, map[string]any, error) {
	invalid := sub.Invalid
	if invalid == nil {
		invalid = []string{}
	}
	if ups == nil {
		ups = []pluginUpload{}
	}
	payload := map[string]any{
		"view":           entry.View,
		"action":         sub.Action,
		"form":           sub.Values,
		"invalid":        invalid,
		"upload_handles": ups,
		"locale":         locale,
	}
	// ut-docs#4132: a chat's question box posts core's _turns; the plugin
	// gets it validated and bounded as "turns" ([] when it was malformed).
	// A post without _turns (not from a chat) carries no "turns" key.
	if sub.TurnsPosted {
		turns := sub.Turns
		if turns == nil {
			turns = []pluginview.HistoryTurn{}
		}
		payload["turns"] = turns
	}
	// ut-docs#7468: a table row button posts core's _row. It is a top-level
	// "row" (never in "form", so it cannot collide with a field name) and
	// present only when posted. The plugin must re-validate and re-authorise
	// it: core does not sign row keys.
	if sub.RowPosted {
		payload["row"] = sub.Row
	}
	// G3: the manager who approved this action with their PIN (core's page
	// layer stamped it on ctx only after the PIN was accepted). Never the PIN.
	if a, ok := plugins.ConnectApprovalFrom(ctx); ok {
		payload["approved"] = map[string]string{"by": a.By, "role": a.Role}
	}
	raw, vctx, err := askPluginUIAs(ctx, d, entry, perm, pluginViewTimeout, pluginActionAskEvent, payload)
	if err != nil {
		return pluginview.ActionAnswer{}, vctx, nil, err
	}
	ans, err := pluginview.DecodeActionAnswer(raw, vctx)
	return ans, vctx, payload, err
}

// askPluginUI checks ui:page, then asks exactly the entry's plugin,
// bounded by pluginViewTimeout (a view page or an action).
func askPluginUI(ctx context.Context, d *common.Deps, entry data.PageEntryRow, event string, payload map[string]any) ([]byte, pluginview.Context, error) {
	return askPluginUIAs(ctx, d, entry, pluginViewPermission, pluginViewTimeout, event, payload)
}

// askPluginUIAs checks perm, then asks exactly the entry's plugin, bounded
// by timeout even if a handler ignores its context. A page asks under
// ui:page (askPluginUI); a content slot under ui:slot:<slot>
// (contentSlotPanels, ut-docs#3872).
func askPluginUIAs(ctx context.Context, d *common.Deps, entry data.PageEntryRow, perm string, timeout time.Duration, event string, payload map[string]any) ([]byte, pluginview.Context, error) {
	if err := plugins.CheckPermission(ctx, d.Db, entry.PluginID, perm); err != nil {
		return nil, pluginview.Context{}, err
	}
	vctx, err := pluginViewContext(ctx, d, entry.PluginID)
	if err != nil {
		return nil, vctx, err
	}
	// A file field is only valid on an entry that declared its size cap.
	vctx.Uploads = entry.UploadMaxMB > 0
	// The sell-screen overlay seam (ut-docs#7206): suggestions with
	// add_to_basket are valid there, for a plugin holding view:sales.
	if inOverlaySeam(ctx) {
		vctx.Seam = pluginview.SeamSellOverlay
		vctx.ViewSales = pluginHoldsViewSales(ctx, d, entry.PluginID)
	}
	// Owner 2026-12-16: a customer field (and an overlay's customer on the
	// sale) for a plugin holding customers:pick.
	vctx.CustomersPick = pluginHoldsCustomersPick(ctx, d, entry.PluginID)
	// ADR-0149 §6 (ut-docs#3699): every ui.* ask says who is asking. Set
	// on the caller's map, so a job started from an action answer
	// (startPluginJob reuses the payload) carries it too.
	if op, ok := pluginOperator(ctx, d); ok {
		payload["operator"] = op
	}
	// ADR-0153 "Who is asking" (ut-docs#2838): the operator, from the
	// session, for action_propose — never from the payload.
	ctx = withAgentOperator(ctx)
	raw, ok, err := boundedAskPlugin(ctx, d, "pages.pluginViewAsk", entry.PluginID, event, payload, timeout)
	switch {
	case err != nil:
		return nil, vctx, err
	case !ok:
		return nil, vctx, errPluginNoAnswer
	}
	return raw, vctx, nil
}
