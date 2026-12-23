package pages

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pluginview"
)

// Plugin content slots (ADR-0121 §7, ut-docs#3872; format: ut-docs
// reference/plugin-views.md). A core-owned region asks every active plugin
// whose page entry declares the slot (manifest "slot", persisted as
// config_json "content_slot") and which holds ui:slot:<slot>, with
// ui.view.ask, in parallel, each bounded by pluginSlotTimeout. The answers
// are validated and drawn by core's own plugin view partials. A slow,
// broken, invalid, permission-less or silent plugin is skipped -- logged
// at warn, never shown, never blocking the region or its page. A
// permission-less plugin is never asked, and its denial is audited and
// warned once per process, not on every load (ut-docs#3945).
//
// Three regions load lazily from GET /ui/slot/{slot} (an htmx placeholder in
// the host page), gated by the host page's own permission. Settings and
// /admin give each entry its own place in their switcher instead
// (ut-docs#3946): a Settings section that loads only its own entry from
// GET /ui/slot/{slot}/{plugin}/{entry}, and an /admin tree row linking the
// entry's own /plugin/ page (pluginSlotSections). The setup
// wizard (auth-exempt, pre-operator) draws setup.wizard.steps inline and
// read-only instead; that slot has no route.

// pluginSlotTimeout bounds one plugin's answer in a slot (ADR-0121 §7:
// 2 s). A var so tests can shorten it.
var pluginSlotTimeout = 2 * time.Second

// pluginSlotMaxEntries caps how many entries one slot asks per render.
const pluginSlotMaxEntries = 8

// pluginProvidersMaxEntries is the cap of payments.providers: a shop in a
// market with many payment providers may have many setup cards, drawn
// collapsed (pluginSlotCollapsible).
const pluginProvidersMaxEntries = 24

// pluginSlotCap is how many entries slot asks per render.
func pluginSlotCap(slot string) int {
	if slot == plugins.ProvidersSlot {
		return pluginProvidersMaxEntries
	}
	return pluginSlotMaxEntries
}

// pluginSlotCollapsible: the slot draws each card collapsed, the plugin's
// label with a one-line status, expanded on press.
func pluginSlotCollapsible(slot string) bool { return slot == plugins.ProvidersSlot }

// setupWizardSlot is drawn inline by the setup wizard (renderSetupSlot).
const setupWizardSlot = "setup.wizard.steps"

// pluginSlotPanelIDRe matches the id core gives a slot panel's container
// (pluginSlotPanelID); servePluginView answers an action into it only when
// HX-Target matches.
var pluginSlotPanelIDRe = regexp.MustCompile(`^plugin-slot-[a-z0-9-]{1,64}$`)

// pluginSlotGates is every lazily drawn slot and the host page's own
// permission, which also gates its route (fail closed).
var pluginSlotGates = map[string]func(d *common.Deps, r *http.Request) bool{
	// The catalog item-edit dialog (catalog.html).
	"item.edit.actions": func(d *common.Deps, r *http.Request) bool { return canPerform(d, r, "catalog_management") },
	// The Reports page (reports.html).
	"reports.panels": func(d *common.Deps, r *http.Request) bool { return canPerform(d, r, "reports") },
	// The End of day tab of Reports (reports_tab_eod.html).
	"eod.footer": func(d *common.Deps, r *http.Request) bool { return canPerform(d, r, "eod_report") },
	// The Settings page (settings.html).
	"settings.sections": func(d *common.Deps, r *http.Request) bool { return canPerform(d, r, "settings") },
	// The Administration page (admin.html): its own gate (at least one
	// visible destination, registerAdmin) AND core reports (ADR-0149 §6).
	"admin.pages": func(d *common.Deps, r *http.Request) bool {
		return canPerform(d, r, "reports") && len(visibleAdminEntries(d, r)) > 0
	},
	// Settings > Payments > Card readers (card_readers.html): a payment
	// plugin's setup card. The page's own gate (settings) AND a till that may
	// hold a provider connection (main or standalone, not the reader app, not
	// a kiosk or additional till), so an action cannot be posted around it.
	plugins.ProvidersSlot: func(d *common.Deps, r *http.Request) bool {
		return canPerform(d, r, "settings") && providersSlotAvailable(r.Context(), d)
	},
}

// providersSlotAvailable: this till may draw payments.providers.
func providersSlotAvailable(ctx context.Context, d *common.Deps) bool {
	return providerConnectBackend{d: d}.Available(ctx)
}

var pluginSlotFiles = []string{
	filepath.Join("web", "ui", "partials", "pluginview", "slot.html"),
	filepath.Join("web", "ui", "partials", "pluginview", "document.html"),
	filepath.Join("web", "ui", "partials", "pluginview", "data.html"),
	filepath.Join("web", "ui", "partials", "pluginview", "calendar.html"),
	filepath.Join("web", "ui", "partials", "pluginview", "controls.html"),
	filepath.Join("web", "ui", "partials", "pluginview", "poll.html"),
}

// pluginSlotPanel is one plugin's answer, ready for pluginview_slot.
type pluginSlotPanel struct {
	ID   string // the container id actions target (pluginSlotPanelIDRe)
	Body pluginViewBody
	// Label and Summary head a collapsed card (pluginSlotCollapsible): the
	// entry's translated label and the first line of status the view drew.
	Label, Summary string
	// Open: a collapsible card drawn open (slotNeedsAction, few cards).
	Open bool
}

// pluginSlotView is what pluginview_slot renders.
type pluginSlotView struct {
	Slot   string
	Panels []pluginSlotPanel
	// Collapsible: each panel is a <details>, closed until pressed.
	Collapsible bool
}

// slotSummary is the one line a collapsed card shows: the first notice, text
// or heading the view drew, shortened.
func slotSummary(v pluginview.View) string {
	for _, c := range v.Components {
		switch c.Type {
		case "notice", "text", "heading":
			if s := strings.TrimSpace(c.Text); s != "" {
				if rs := []rune(s); len(rs) > 120 {
					s = string(rs[:120]) + "..."
				}
				return s
			}
		}
	}
	return ""
}

// pluginProvidersOpenMax: with more cards than this every card starts folded
// (a market with many providers must not push the reader list off the page).
const pluginProvidersOpenMax = 2

// slotStepRefreshS: a document that asks to be redrawn at least this often is
// a step in progress (a code to type, a wait), not a resting status.
const slotStepRefreshS = 5

// slotNeedsAction: the card asks the owner to do something now: it offers a
// primary button (connect, pair) or shows a step in progress. A resting card
// (connected: a status line and at most a secondary or danger button) does
// not. Decided from the document's shape only, never from its words.
func slotNeedsAction(v pluginview.View) bool {
	if v.RefreshS > 0 && v.RefreshS <= slotStepRefreshS {
		return true
	}
	for _, c := range v.Components {
		if c.Type == "button" && c.Style == "primary" {
			return true
		}
	}
	return false
}

// pluginSlotPanelPrefix is the start of every panel id core gives slot.
func pluginSlotPanelPrefix(slot string) string {
	return "plugin-slot-" + strings.ReplaceAll(slot, ".", "-") + "-"
}

// pluginSlotPanelSuffixRe is what follows the prefix: an entry's
// pluginSlotEntryID (16 hex), or a one-digit index (the form whole-slot
// panels had before ut-docs#6687, still accepted so an open page keeps
// working across an update). It has no "-", so "<panel>-alert" and
// "<panel>-pos" never match.
var pluginSlotPanelSuffixRe = regexp.MustCompile(`^(?:[0-9]|[0-9a-f]{16})$`)

// pluginSlotDrawsPanels reports whether slot is drawn as panels with core
// panel ids. admin.pages is not (it is a list of pages, pluginSlotSections),
// so a hand-made panel GET there would go around a revoked ui:page.
func pluginSlotDrawsPanels(slot string) bool {
	_, ok := pluginSlotGates[slot]
	return ok && slot != "admin.pages"
}

// pluginSlotPanelOf reports whether target is a panel id core gives an
// entry of slot (ut-docs#4114). An empty slot has no panels.
func pluginSlotPanelOf(slot, target string) bool {
	if slot == "" || !pluginSlotDrawsPanels(slot) || !pluginSlotPanelIDRe.MatchString(target) {
		return false
	}
	rest, ok := strings.CutPrefix(target, pluginSlotPanelPrefix(slot))
	return ok && pluginSlotPanelSuffixRe.MatchString(rest)
}

// contentSlotEntries returns the entries filling slot for this render, in
// a stable (plugin id, entry key) order, capped at pluginSlotMaxEntries:
// an entry with a view, under /plugin/ and outside every reserved prefix,
// whose plugin holds ui:slot:<slot>. Nothing is asked.
func contentSlotEntries(ctx context.Context, d *common.Deps, slot string) []data.PageEntryRow {
	entries, err := data.NewPluginRepo(d.Db).ListPageEntries(ctx)
	if err != nil {
		logging.L().Warnf("plugin slot %s: list entries: %v", slot, err)
		return nil
	}
	perm := "ui:slot:" + slot
	var fill []data.PageEntryRow
	for _, e := range entries {
		if e.Slot != slot || e.View == "" {
			continue
		}
		// Actions post to the entry's own route, which serves a view only
		// under /plugin/ (servePluginEntry) and never a reserved prefix.
		if !strings.HasPrefix(e.Route, "/plugin/") {
			continue
		}
		if _, reserved := plugins.ReservedPageRoutePrefix(e.Route); reserved {
			continue
		}
		// Checked here, not at ask time, so a revoked entry never takes one
		// of the pluginSlotMaxEntries places.
		granted, first, err := plugins.CheckPermissionAuditOnce(ctx, d.Db, e.PluginID, perm)
		if err != nil {
			logging.L().Warnf("plugin slot %s: %s %q skipped: %v", slot, e.PluginID, e.View, err)
			continue
		}
		if !granted {
			if first {
				logging.L().Warnf("plugin slot %s: %s %q skipped: %s not granted", slot, e.PluginID, e.View, perm)
			}
			continue
		}
		fill = append(fill, e)
	}
	sort.SliceStable(fill, func(i, j int) bool {
		if fill[i].PluginID != fill[j].PluginID {
			return fill[i].PluginID < fill[j].PluginID
		}
		return fill[i].EntryKey < fill[j].EntryKey
	})
	if cap := pluginSlotCap(slot); len(fill) > cap {
		logging.L().Warnf("plugin slot %s: %d entries, drawing the first %d", slot, len(fill), cap)
		fill = fill[:cap]
	}
	return fill
}

// askSlotEntries asks every entry in fill for its view, in parallel, each
// with its own pluginSlotTimeout, so this returns within about one timeout
// whatever the plugins do. views[i] is fill[i]'s prepared view, or nil when
// that plugin was slow, broken, invalid or silent (logged at warn).
func askSlotEntries(ctx context.Context, d *common.Deps, slot, locale string, params map[string]string, fill []data.PageEntryRow) []*pluginview.View {
	p := slotParams(slot, params)

	views := make([]*pluginview.View, len(fill))
	var wg sync.WaitGroup
	for i, e := range fill {
		wg.Add(1)
		go func() {
			defer logging.RecoverAndLog("pages.askSlotEntries")
			defer wg.Done()
			doc, err := askSlotDocument(ctx, d, slot, e, locale, p)
			if err != nil {
				logging.L().Warnf("plugin slot %s: %s %q skipped: %v", slot, e.PluginID, e.View, err)
				return
			}
			v := doc.Prepare(locale)
			resolveAgentConfirms(ctx, d, &v, e.PluginID, locale)
			v.Seal()
			rememberApprovals(e, v)
			if v.Title == "" && !pluginSlotCollapsible(slot) { // a collapsed card's toggle already shows the label
				v.Title = httpx.T(locale, e.Label)
			}
			views[i] = &v
		}()
	}
	wg.Wait()
	return views
}

// slotParams is params plus core's own "slot" (overwriting any value).
func slotParams(slot string, params map[string]string) map[string]string {
	p := make(map[string]string, len(params)+1)
	for k, v := range params {
		p[k] = v
	}
	p[pluginview.SlotParam] = slot
	return p
}

// askSlotDocument asks e for its view as a panel of slot: under
// ui:slot:<slot>, bounded by pluginSlotTimeout, with params (which must
// already carry "slot", see slotParams -- it is added here if not). A
// redirect answer is an error (DecodeViewAnswer). Shared by a slot's draw
// and a panel's paging GET (ut-docs#4114), so both ask identically.
func askSlotDocument(ctx context.Context, d *common.Deps, slot string, e data.PageEntryRow, locale string, params map[string]string) (*pluginview.Document, error) {
	return askSlotDocumentWithin(ctx, d, slot, e, locale, params, pluginSlotTimeout)
}

// askSlotDocumentWithin is askSlotDocument with its own bound. A slot's first
// draw keeps pluginSlotTimeout (ADR-0121 s7: a region never waits long on a
// plugin); the redraw of ONE panel already on screen blocks nothing, so it gets
// a page's bound and a plugin that looks something up while a step is open
// (a pairing code waiting to be typed) is not cut off every few seconds.
func askSlotDocumentWithin(ctx context.Context, d *common.Deps, slot string, e data.PageEntryRow, locale string, params map[string]string, timeout time.Duration) (*pluginview.Document, error) {
	raw, vctx, err := askPluginUIAs(ctx, d, e, "ui:slot:"+slot, timeout, pluginViewAskEvent, map[string]any{
		"view":   e.View,
		"params": slotParams(slot, params),
		"locale": locale,
	})
	if err != nil {
		return nil, err
	}
	return pluginview.DecodeViewAnswer(raw, vctx)
}

// contentSlotPanels asks the plugins filling slot and returns their
// prepared views in a stable (plugin id, entry key) order, failures
// dropped.
func contentSlotPanels(ctx context.Context, d *common.Deps, slot, locale string, params map[string]string) []pluginSlotPanel {
	fill := contentSlotEntries(ctx, d, slot)
	var out []pluginSlotPanel
	for i, v := range askSlotEntries(ctx, d, slot, locale, params, fill) {
		if v == nil {
			continue
		}
		// Keyed by the entry, not its position (ut-docs#6687): a late answer
		// for entry A can never land in the alert of the entry that now sits
		// at A's old index after a reload.
		// payments.providers: an empty document says "nothing to set up here"
		// (another till, no setup for this shop) and hides the card.
		if slot == plugins.ProvidersSlot && len(v.Components) == 0 {
			continue
		}
		id := pluginSlotEntryPanelID(slot, fill[i])
		out = append(out, pluginSlotPanel{ID: id, Label: httpx.T(locale, fill[i].Label), Summary: slotSummary(*v),
			Body: pluginViewBody{Route: fill[i].Route, View: *v, Target: id, RefreshURL: refreshURL(fill[i].Route, params, *v)}})
	}
	if pluginSlotCollapsible(slot) && len(out) <= pluginProvidersOpenMax {
		// Few cards: the one that needs the owner is open, its button on screen.
		for i := range out {
			out[i].Open = slotNeedsAction(out[i].Body.View)
		}
	}
	if pluginSlotCollapsible(slot) {
		// Stable by the plugin's label (many providers): the label, then the id.
		sort.SliceStable(out, func(a, b int) bool {
			la, lb := strings.ToLower(out[a].Label), strings.ToLower(out[b].Label)
			if la != lb {
				return la < lb
			}
			return out[a].ID < out[b].ID
		})
	}
	return out
}

// pluginSlotEntryID is a stable, id-safe token for one entry: the same
// for an entry however other entries are installed, removed or reordered,
// so a section's card id, deep link and panel container never move to
// another plugin's entry (review of ut-docs#3946).
func pluginSlotEntryID(e data.PageEntryRow) string {
	h := sha256.Sum256([]byte(e.PluginID + "\x00" + e.EntryKey))
	return hex.EncodeToString(h[:8])
}

// pluginSlotEntryPanelID is the container id of one entry's panel when a
// host screen draws it on its own (it matches pluginSlotPanelIDRe).
func pluginSlotEntryPanelID(slot string, e data.PageEntryRow) string {
	return pluginSlotPanelPrefix(slot) + pluginSlotEntryID(e)
}

// pluginSlotSection is one entry of a slot its host screen lists as its
// own place in its switcher (ut-docs#3946): settings.sections as a
// Settings section, admin.pages as an /admin tree row.
type pluginSlotSection struct {
	// Key is the section's element id on its host page (keyPrefix +
	// pluginSlotEntryID), stable whatever else is installed.
	Key      string
	LabelKey string // the entry's label as declared (a locale key or text)
	Label    string // LabelKey, translated
	Route    string // the entry's own /plugin/ page
	// URL loads just this entry's panel (GET /ui/slot/{slot}/{plugin}/{entry}).
	URL string
	// Icon is the entry's declared icon name ("" = none declared).
	Icon string
}

// pluginSlotSections lists the entries of slot r's viewer would see, one
// section each, without asking any plugin. Empty when the slot's host
// gate refuses r.
func pluginSlotSections(d *common.Deps, r *http.Request, slot, keyPrefix string) []pluginSlotSection {
	if !pluginEntrySlotAllowed(d, r, slot) {
		return nil
	}
	locale := httpx.RequestLocale(r)
	fill := contentSlotEntries(r.Context(), d, slot)
	out := make([]pluginSlotSection, len(fill))
	for i, e := range fill {
		out[i] = pluginSlotSection{
			Key:      keyPrefix + pluginSlotEntryID(e),
			LabelKey: e.Label,
			Label:    httpx.T(locale, e.Label),
			Route:    e.Route,
			Icon:     e.IconName,
			URL:      "/ui/slot/" + slot + "/" + url.PathEscape(e.PluginID) + "/" + url.PathEscape(e.EntryKey),
		}
	}
	return out
}

// pluginEntrySlotAllowed reports whether r may open a page entry that
// declares slot: an entry with no slot is allowed; otherwise the slot's
// host-page gate decides, failing closed for setup.wizard.steps and unknown
// slots (ut-docs#3973). The Plugins page's Docs button uses it too, so the
// button never disagrees with the route (ut-docs#3994).
func pluginEntrySlotAllowed(d *common.Deps, r *http.Request, slot string) bool {
	if slot == "" {
		return true
	}
	gate, ok := pluginSlotGates[slot]
	return ok && gate(d, r)
}

// registerPluginSlots serves GET /ui/slot/{slot}: the panels of one lazily
// drawn slot as an HTML fragment (empty when no plugin answers). Unknown
// slots and setup.wizard.steps are 404; a viewer without the host page's
// permission gets 403 and no content.
func registerPluginSlots(mux *http.ServeMux, d *common.Deps) {
	// A slot a manifest may declare but no screen draws would silently
	// never render; say so at startup (a new slot needs a host).
	for _, s := range plugins.ContentSlots() {
		if _, ok := pluginSlotGates[s]; !ok && s != setupWizardSlot {
			logging.L().Errorf("plugin content slot %q has no host screen", s)
		}
	}
	mux.HandleFunc("GET /ui/slot/{slot}", func(w http.ResponseWriter, r *http.Request) {
		slot := r.PathValue("slot")
		gate, ok := pluginSlotGates[slot]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if !gate(d, r) {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		locale := httpx.ResolveLocale(w, r)
		params := pluginViewParams(r)
		panels := contentSlotPanels(r.Context(), d, slot, locale, params)
		// A paged table's links swap the next page into its own panel
		// (ut-docs#4114). Not in contentSlotPanels: the setup wizard shares
		// it and shows the indicator only.
		for i := range panels {
			panels[i].Body.View.LinkPagingPanel(panels[i].Body.Route, params, slot, panels[i].ID)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if len(panels) == 0 {
			w.WriteHeader(http.StatusOK)
			return
		}
		httpx.RenderWith(pluginSlotFiles, httpx.FuncsFor(locale))("pluginview_slot", pluginSlotView{Slot: slot, Panels: panels, Collapsible: pluginSlotCollapsible(slot)})(w, r)
	})
	// One entry's panel, for a host screen that gives each entry its own
	// section (ut-docs#3946). Same gate as the whole slot; an entry not
	// filling the slot for this render is 404. A plugin that fails keeps
	// its heading and shows plugin.view.unavailable, never an empty
	// section.
	mux.HandleFunc("GET /ui/slot/{slot}/{plugin}/{entry}", func(w http.ResponseWriter, r *http.Request) {
		slot := r.PathValue("slot")
		gate, ok := pluginSlotGates[slot]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if !gate(d, r) {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		fill := contentSlotEntries(r.Context(), d, slot)
		i := slices.IndexFunc(fill, func(e data.PageEntryRow) bool {
			return e.PluginID == r.PathValue("plugin") && e.EntryKey == r.PathValue("entry")
		})
		if i < 0 {
			http.NotFound(w, r)
			return
		}
		e := fill[i]
		locale := httpx.ResolveLocale(w, r)
		id := pluginSlotEntryPanelID(slot, e)
		body := pluginViewBody{Route: e.Route, Target: id}
		params := pluginViewParams(r)
		if v := askSlotEntries(r.Context(), d, slot, locale, params, fill[i:i+1])[0]; v != nil {
			body.View = *v
			body.RefreshURL = refreshURL(e.Route, params, *v)
			body.View.LinkPagingPanel(e.Route, params, slot, id)
		} else {
			body.View.Title = httpx.T(locale, e.Label)
			body.Unavailable = true
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		httpx.RenderWith(pluginSlotFiles, httpx.FuncsFor(locale))("pluginview_slot_entry", pluginSlotPanel{ID: id, Body: body})(w, r)
	})
}

// renderSetupSlot draws setup.wizard.steps for the setup wizard, inline
// and read-only (no actions: the wizard is auth-exempt and the entries'
// /plugin/ routes are not). "" when no plugin answers.
func renderSetupSlot(r *http.Request, d *common.Deps, locale string) template.HTML {
	panels := contentSlotPanels(r.Context(), d, setupWizardSlot, locale, nil)
	if len(panels) == 0 {
		return ""
	}
	for i := range panels {
		panels[i].Body.ReadOnly = true
	}
	rec := httptest.NewRecorder()
	httpx.RenderWith(pluginSlotFiles, httpx.FuncsFor(locale))("pluginview_slot", pluginSlotView{Slot: setupWizardSlot, Panels: panels})(rec, r)
	if rec.Code != http.StatusOK {
		logging.L().Warnf("plugin slot %s: render failed (%d)", setupWizardSlot, rec.Code)
		return ""
	}
	return template.HTML(rec.Body.String()) //nolint:gosec // core's own html/template output: every plugin value in it was escaped
}
