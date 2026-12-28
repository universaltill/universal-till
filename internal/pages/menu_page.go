package pages

import (
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/notify"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/uislot"
)

// The menu launcher: a full page of big touch tiles (a POS is a touch
// screen, so navigation is buttons, not small text links). Opened from the
// ☰ Menu button on the sale screen.
//
// Since ADR-0088 (ut-docs#1904) the tile list is DATA, not an imperative
// add(...) sequence: core declares its own tiles in uislot.CoreMenu, a
// `layout` plugin amends them (hide / reorder / re-label / re-group /
// re-icon), and this handler resolves both through ONE path —
// uislot.Resolve — so core's tiles are amendable by exactly the mechanism a
// plugin uses (Decision C's dogfooding requirement; if core did not use the
// registry it would rot). With no layout plugin installed Resolve hands the
// declared list straight back (Decision I), and the rendered tiles are
// pinned verbatim by TestMenuPage_GoldenZeroPluginTileOrder.

// menuCloudTile is the Menu's first tile (onboarding, owner 2026-12-07): a paid
// plan shows its name (the way to change or renew it), and so does a shop
// that already has an owner (tablet, 2026-12-21); any other local till gets a
// calm, encouraging way to start the cloud. Never shown to a viewer without the
// settings action or on a public demo till, never a sale gate. Where plan
// purchase wording is not allowed (iOS) the second line says "Connect this till".
type menuCloudTile struct {
	Href, Label, Sub string
	Paid             bool
}

func menuCloudTileFor(d *common.Deps, r *http.Request, locale string) *menuCloudTile {
	if !canPerform(d, r, "settings") || (d.Cfg != nil && d.Cfg.Demo) {
		return nil
	}
	// A paid plan opens the Settings subscription card, never the trial pitch.
	// Store builds (iOS, Play, App Store: ADR-0194 s2.3) get no purchase verb.
	// Not paid in the cache: kick a check-in (throttled) so a plan the cloud has
	// since granted shows on the next view; the menu never waits for it.
	if v, paid := refreshPlanIfUnpaid(d, r, locale, 0); paid {
		name := httpx.T(locale, "subscription.plan."+v.Plan)
		subKey := "menu.cloud.plan_sub"
		if v.NoPlanPurchase {
			subKey = "menu.cloud.plan_sub_nobuy"
		}
		return &menuCloudTile{Href: subscriptionCardHref, Paid: true, Label: fmt.Sprintf(httpx.T(locale, "menu.cloud.plan"), name), Sub: httpx.T(locale, subKey)}
	}
	v := subscriptionViewFor(r.Context(), d.Settings, time.Now(), locale)
	// A shop that already has an owner but no paid plan shows its plan too:
	// the trial or a plan is chosen from the plan card, never by claiming
	// the shop again (tablet, 2026-12-21).
	if storeClaimed(d, r) {
		subKey := "menu.cloud.claimed_sub" // neutral: store builds show it too
		if v.NoPlanPurchase {
			subKey = "menu.cloud.plan_sub_nobuy"
		}
		// A free shop reads Local; a lapsed or unconfirmed paid plan keeps
		// its own name, as the card it opens does ("Shop · ended").
		plan := v.Plan
		if v.State == string(entitlement.StateFree) {
			plan = string(entitlement.PlanLocal)
		}
		name := httpx.T(locale, "subscription.plan."+plan)
		return &menuCloudTile{Href: subscriptionCardHref, Label: fmt.Sprintf(httpx.T(locale, "menu.cloud.plan"), name), Sub: httpx.T(locale, subKey)}
	}
	const href = "/cloud"
	sub := httpx.T(locale, "menu.cloud.connect_sub")
	if v.NoPlanPurchase {
		sub = httpx.T(locale, "menu.cloud.connect_sub_nobuy")
	}
	return &menuCloudTile{Href: href, Label: httpx.T(locale, "menu.cloud.connect"), Sub: sub}
}

type menuTile struct {
	Href, Label string
	// IconSVG is a drawn glyph from the shared icon set
	// (internal/httpx/icons.go). Every core entry declares one — see
	// uislot.CoreMenu — so this is never empty for a rendered tile; a
	// plugin-contributed route with no mapping falls back to
	// genericFallbackIcon (menuIcon below).
	IconSVG template.HTML
	// GroupHeading, when set, is a locale key drawn as a heading before
	// this tile. Set only where consecutive tiles change group, so a till
	// with no grouped amendment renders exactly the markup it always did.
	GroupHeading string
}

// iconSVGFor maps a nav route that is NOT a declared core menu entry to a
// drawn icon name. This map used to cover every core route (started by
// ut-docs#1720 for Bluetooth, extended by ut-docs#1845 to retire the last
// emoji — see internal/httpx/icons.go for that history); those icons now
// live on the entries themselves in uislot.CoreMenu, one source per key
// (TestMenuPage_EveryCoreVisibleIfPredicateIsRegistered refuses a key in
// both). What remains here are routes that only ever reach the menu
// through d.Menu — a configured nav item or a test fixture — rather than
// the declared table.
//
// This map, like the table, only ever covers CORE routes — core cannot
// enumerate the routes a plugin brings with it, so a plugin-contributed
// tile can never get an entry here. See genericFallbackIcon below for that
// case (ut-docs#1722).
var iconSVGFor = map[string]string{
	// "/" is not a declared uislot.CoreMenu entry (ut-docs#1829's
	// TestBaseMenu_NoRedundantHomeTile / its ADR-0088 successor keep it
	// that way), so this key is unreachable through the tile-rendering
	// path today -- kept only so a future caller doesn't have to guess.
	// "shopping-cart", not "receipt": matches nav.html's own
	// sale-entry-point icon (ut-docs#1896).
	"/":          "shopping-cart",
	"/inventory": "package",
	"/catalog":   "tag",
	"/tills":     "monitor",
}

// genericFallbackIcon is the deliberate generic glyph a menu tile falls
// back to when neither its entry nor iconSVGFor/its own declared icon names
// one — replacing the old "▪️" fallback (ut-docs#1722), which read as a
// rendering failure (the exact way it was reported, ut-docs#1371) rather
// than a deliberate icon.
//
// A plugin CAN now declare its own default icon NAME for a type:"page" entry
// (ut-docs#1734, closing the gap this comment used to describe): a `page`
// entry's manifest.ManifestEntry.IconName, validated at install time against
// uislot.IsKnownIconName's closed set, flows through data.MenuEntryRow ->
// plugins.MenuPlugin.Icon -> common.MenuItem.Icon -> menuSlotEntries below,
// same as a file-path icon never can be here (that's IconPath, button-only —
// plugin_icons.go's traversal-guarded route is the prior art for that
// separate case). A `layout` plugin's Decision H re-icon amendment cannot
// reach a plugin tile today (amendment keys are restricted to core
// destinations at install); if that ever changes, uislot.Resolve already
// lets the amendment win and keeps the plugin's default as IconFallback
// (TestMenuPage_LayoutAmendmentStillWinsOverPluginDeclaredIcon pins that
// ordering). An unknown/unset name at any point in the chain — including a
// legacy file path left in icon_path by a pre-#1734 install — falls back to
// this one, because httpx.Icon is a bounded lookup.
const genericFallbackIcon = "puzzle"

// pluginSlotPredicatePrefix marks a VisibleIf name core builds for a plugin
// page entry that declares a content slot (ut-docs#3982): "plugin_slot:<slot>"
// resolves through pluginSlotGates, so the tile shows only to a viewer who
// passes the same gate servePluginEntry applies to the route.
const pluginSlotPredicatePrefix = "plugin_slot:"

// pluginSlotGate looks a slot up in pluginSlotGates. Set in init: a direct
// reference would be an initialization cycle (the admin.pages gate calls
// visibleAdminEntries, which reaches menuVisibility.visible).
var pluginSlotGate func(slot string) (func(d *common.Deps, r *http.Request) bool, bool)

func init() {
	pluginSlotGate = func(slot string) (func(d *common.Deps, r *http.Request) bool, bool) {
		g, ok := pluginSlotGates[slot]
		return g, ok
	}
}

// menuVisibility evaluates a core entry's VisibleIf predicate, memoized per
// request: canPerform can hit role_permissions, and nine tiles share the
// "settings" gate, so it is answered once, not nine times — the same single
// evaluation the old add(...) sequence did.
type menuVisibility struct {
	d    *common.Deps
	r    *http.Request
	memo map[string]bool
}

// visible resolves a predicate NAME (uislot.Entry.VisibleIf). "" is always
// visible; an unregistered name fails closed — a tile is never shown on a
// gate nobody defined (TestMenuPage_EveryCoreVisibleIfPredicateIsRegistered
// keeps the table and this map in step).
func (v *menuVisibility) visible(name string) bool {
	if name == "" {
		return true
	}
	if got, ok := v.memo[name]; ok {
		return got
	}
	var got bool
	if slot, isSlot := strings.CutPrefix(name, pluginSlotPredicatePrefix); isSlot {
		// A slot with no gate (setup.wizard.steps, unknown) fails closed:
		// servePluginEntry 403s its route for everyone.
		gate, ok := pluginSlotGate(slot)
		if !ok {
			return false
		}
		got = gate(v.d, v.r)
	} else {
		pred, ok := menuPredicates[name]
		if !ok {
			return false
		}
		got = pred(v)
	}
	if v.memo == nil {
		v.memo = make(map[string]bool, len(menuPredicates))
	}
	v.memo[name] = got
	return got
}

// menuPredicateChecker adapts menuPredicates to httpx.InitRailVisibility's
// shape (ut-docs#3079): a fresh menuVisibility per call — httpx memoizes
// per request on its side — so the rail and the status-bar links answer
// exactly as the /menu grid does. An unregistered name fails closed.
func menuPredicateChecker(d *common.Deps) func(r *http.Request, predicate string) bool {
	return func(r *http.Request, predicate string) bool {
		v := &menuVisibility{d: d, r: r}
		return v.visible(predicate)
	}
}

// menuPredicates are the visibility predicates a core menu entry may name
// (ADR-0088 Decision C). A NAME, never an expression, and that is a
// security decision: these are real authorization and jurisdiction gates,
// and a plugin that could author one could author an authorization bypass.
// Plugins reference predicates; only core defines them, here. Populated in
// init because the fiscal predicates compose the memoized "settings" one
// through visible(), which reads this map — a package-level literal would
// be an initialization cycle.
var menuPredicates map[string]func(v *menuVisibility) bool

func init() {
	menuPredicates = map[string]func(v *menuVisibility) bool{
		// Manager-only destinations (mirrors the session chip).
		//
		// ut-docs#866: audited, not wired onto checkOrElevate. This gate
		// controls which NAV TILES render, not a mutating+audit-writing
		// action — checkOrElevate's own doc comment (elevation.go) scopes
		// the mechanism to exactly that shape. Un-gating tile visibility
		// wouldn't itself grant any capability (each destination page is
		// independently gated), it would only let a cashier attempt
		// navigation to a page that then bounces them — the same
		// visible-but-blocked problem #870 tracks for the receipt-designer
		// link, deliberately not solved here too.
		"settings": func(v *menuVisibility) bool {
			return canPerform(v.d, v.r, "settings")
		},
		// ut-docs#903: locations_page.go/registers_page.go moved off the
		// generic "settings" action onto their own dedicated
		// "stock_location_management" (migration 060) -- reusing "settings"
		// meant a super_admin editing that one row in role_permissions
		// (runtime-editable, permission_settings_page.go) moved stock-
		// location/register administration in lockstep with every other
		// settings-gated admin surface, with no way to grant or withhold it
		// independently. This tile gate must track that same action or the
		// tile/page desync ut-docs#901 fixed once already reappears.
		"stock_location_management": func(v *menuVisibility) bool {
			return canPerform(v.d, v.r, "stock_location_management")
		},
		// ut-docs#2312: /designer and /items both lead to Designer/catalog
		// mutation routes that now gate on catalog_management
		// (checkOrElevate in buttons_api.go, requireCatalogManagement in
		// catalog/handlers.go) -- same "hide the tile nobody granted"
		// shape as stock_location_management above, not
		// checkOrElevate-wired here either (this predicate controls tile
		// VISIBILITY, not a mutating+audit-writing action -- see
		// "settings"'s own doc comment on that distinction).
		"catalog_management": func(v *menuVisibility) bool {
			return canPerform(v.d, v.r, "catalog_management")
		},
		// ut-docs#3135: the /report-issue tile gates on the same action the
		// page, its nav chip and its API do (issueReportingAction) -- it used
		// to borrow "settings", so a role granted one but not the other saw
		// a tile that 403'd or reached the page with no tile.
		"issue_reporting": func(v *menuVisibility) bool {
			return canPerform(v.d, v.r, issueReportingAction)
		},
		// ut-docs#3079 (cashier is sale-only): the /reports tile — the page
		// itself 403s on the same action (requirePage, reports_page.go).
		"reports": func(v *menuVisibility) bool {
			return canPerform(v.d, v.r, "reports")
		},
		// ut-docs#7946: the /customers tile; the page and its routes 403 on
		// the same action (customer PII incl. email, like /api/data/customers).
		"data_management": func(v *menuVisibility) bool {
			return canPerform(v.d, v.r, "data_management")
		},
		// ADR-0193 (ut-docs#6385): the Notifications tile exists only while the
		// centre is switched on, and only for a viewer the page itself admits
		// (a cashier is sale-only: no tile, 403 on the route).
		"notifications.view": func(v *menuVisibility) bool {
			return notify.CenterOn() && canPerform(v.d, v.r, noticesViewAction)
		},
		// ut-docs#3079: the /plugins tile and base.html's plugin/language-
		// pack update links — /plugins and /plugins/store 403 on it too.
		"plugin_management": func(v *menuVisibility) bool {
			return canPerform(v.d, v.r, "plugin_management")
		},
		// ut-docs#3079: the rail's Stock entry and the sell screen's phone
		// stock link (migration 052) — /inventory and the goods-in /
		// override writes 403 on it. Used by uislot.CoreRail, evaluated
		// through httpx.InitRailVisibility (wired in init.go).
		"stock_management": func(v *menuVisibility) bool {
			return canPerform(v.d, v.r, "stock_management")
		},
		// §146a Abs. 4 AO fiscal register (ut-docs#665): the nav TILE shows
		// only when exactly one active plugin provides `fiscal.register` for
		// the shop's country (ADR-0129 §3, ut-docs#3180 6a), so no other
		// market sees it and a country-only shop with no plugin (the exact
		// objection ut-docs#1026 raised) does not either. The page ROUTE
		// itself stays ungated (a docs-shots constraint; see
		// fiscalRegisterTileVisible), so this is visibility-only. The
		// predicate NAME is renamed in 6b together with its uislot and
		// permission_groups keys. Nested under the manager gate.
		"fiscal_register_de": func(v *menuVisibility) bool {
			return v.visible("settings") && fiscalRegisterTileVisible(v.r.Context(), v.d, v.d.CurrentState().Country)
		},
		// Türkiye fiscal-device page (YN ÖKC, fiscal_device_page.go):
		// same shape as the German tile — country AND the Turkish
		// fiscal-device plugin installed and active, so a TR shop with
		// no plugin (shadow mode beside its existing register) never
		// sees a tile for a device the till isn't driving.
		// ut-docs#1750 (review F7): normalized like fiscalDeviceMarketActive,
		// which gates the actions this tile leads to — otherwise a shop
		// stored as "tr" gets no tile but fully working actions on the
		// direct URL.
		"fiscal_device_tr": func(v *menuVisibility) bool {
			return v.visible("settings") && strings.EqualFold(strings.TrimSpace(v.d.CurrentState().Country), "TR") && fiscalDevicePluginActive(v.r.Context(), v.d)
		},
		// Settings > Fiscal / TSE provider (ADR-0226, the Connect screen's way in):
		// under the manager gate, signingProviderAvailable (the flag, a market that
		// lets a shop choose, and an enabled signing add-on or a provider already
		// chosen). The page and its POSTs answer 404 on exactly the same
		// conditions, so a tile never leads to a refusal.
		"signing_provider_choice": func(v *menuVisibility) bool {
			return v.visible("settings") && signingProviderAvailable(v.r.Context(), v.d)
		},
		// Unsigned sales (owner decision 2026-12-11): manager gate AND either the
		// provider choice exists here or this till already holds an unsigned sale.
		"unsigned_sales_listed": func(v *menuVisibility) bool {
			if !v.visible("settings") {
				return false
			}
			if signingProviderAvailable(v.r.Context(), v.d) {
				return true
			}
			n, err := data.NewPOSRepo(v.d.Db).CountUnsignedSales(v.r.Context(), "", "")
			return err == nil && n > 0
		},
		// ut-docs#2008: gates the /admin tile itself -- visible only when the
		// viewer can see at least one of the six destinations /admin would
		// list, so the tile is never shown-then-refused (the same shape every
		// other gate here already follows).
		"administration": func(v *menuVisibility) bool {
			return len(visibleAdminEntries(v.d, v.r)) > 0
		},
	}
}

// visibleAdminEntries is the Group: "menu.group.administration" entries
// this viewer is actually allowed to see, filtered through the SAME
// menuVisibility.visible(e.VisibleIf) check used to build menu.html's own
// .Tiles -- shared by registerMenu (gating the /admin tile itself, via the
// "administration" predicate above) and registerAdmin (admin_page.go: both
// the page's own 403 gate and what it renders), so there is exactly one
// place that decides which of these a given request can reach.
//
// Resolves the SAME uislot.Resolve(menuSlotEntries(...), amendments) list
// registerMenu itself builds -- NOT raw uislot.CoreMenu (found in review,
// ut-docs#2008): reading CoreMenu directly silently broke three amendment
// cases a `layout` plugin already relies on --
//   - hiding one of the six became a no-op (registerMenu's own /menu skip
//     already dropped it from the flat grid, but the raw-CoreMenu read
//     here still listed it inside /admin);
//   - regrouping some OTHER core entry INTO "menu.group.administration"
//     (a supported, validated amendment -- ADR-0088 Decision F) vanished
//     from BOTH surfaces: registerMenu's skip keys on the RESOLVED Group
//     so it left .Tiles, but this function's raw-CoreMenu read never saw
//     the amended Group so it never entered the tree either;
//   - regrouping one of the six OUT of that group duplicated it: back on
//     the flat grid (resolved Group no longer matches registerMenu's skip)
//     AND still inside /admin (raw CoreMenu's original Group still matched
//     here).
//
// Reading the identical resolved list registerMenu builds is what keeps
// "which surface renders this entry" agreeing in both directions.
//
// Explicitly excludes Key=="/admin" regardless of its (amended) Group:
// /admin is uislot.ProtectedMenuKeys, and protected keys stay re-groupable
// by design (only hide/relabel/re-icon are refused) -- so a plugin
// amendment `{"key":"/admin","group":"menu.group.administration"}` is
// otherwise valid and would make /admin a member of its own tree. Since
// the "administration" VisibleIf predicate (menuPredicates above) computes
// itself as len(visibleAdminEntries(...))>0, /admin appearing in its own
// result would recompute that same predicate for itself on every call --
// unbounded recursion, a stack-overflow crash on every /menu and /admin
// request, not merely a display glitch. TestVisibleAdminEntries_ExcludesAdminItselfEvenIfRegroupedIntoItsOwnGroup
// pins this directly.
func visibleAdminEntries(d *common.Deps, r *http.Request) []uislot.Entry {
	resolved := uislot.Resolve(menuSlotEntries(d.MenuSnapshot()), d.MenuAmendmentsSnapshot())
	vis := &menuVisibility{d: d, r: r}
	var out []uislot.Entry
	for _, e := range resolved {
		// Both conditions guard the same recursion (found in review,
		// ut-docs#2008): Key=="/admin" is the identity check for the one
		// key this can happen to today; VisibleIf=="administration" is the
		// actual recursive trigger (vis.visible on THIS predicate is what
		// calls back into visibleAdminEntries) and stays the guard even
		// against a hypothetical future core entry that reused this
		// VisibleIf under some other Key — not plugin-reachable (Amendment
		// has no VisibleIf field), but a core-declared one wouldn't need to
		// be.
		if e.Key == "/admin" || e.VisibleIf == "administration" {
			continue
		}
		if e.Group != "menu.group.administration" {
			continue
		}
		if vis.visible(e.VisibleIf) {
			out = append(out, e)
		}
	}
	return out
}

// menuSlotEntries assembles the Menu slot for one render: the nav
// snapshot's items in their own order — a declared core key becomes its
// table entry, anything else (a plugin `page` entry, ADR-0037, or a
// configured route the table doesn't declare) becomes a page entry at
// uislot.PluginPagesOrder+i — followed by every core entry that is not
// InNav, in declared order. That is exactly the sequence the old add(...)
// calls produced, now as data uislot.Resolve can amend.
func menuSlotEntries(snapshot []common.MenuItem) []uislot.Entry {
	entries := make([]uislot.Entry, 0, len(snapshot)+len(uislot.CoreMenu))
	pages := 0
	for _, m := range snapshot {
		if e, ok := uislot.CoreMenuEntry(m.Href); ok {
			entries = append(entries, e)
			continue
		}
		// iconSVGFor stays authoritative for any core route reaching this
		// path (it only ever covers core routes — see its own doc comment);
		// a plugin's own declared default (ut-docs#1734) is the fallback for
		// everything else, "" if it declared none, in which case menuIcon's
		// own fallback chain reaches genericFallbackIcon as before.
		icon := iconSVGFor[m.Href]
		if icon == "" {
			icon = m.Icon
		}
		e := uislot.Entry{
			Key:      m.Href,
			Href:     m.Href,
			LabelKey: m.Label,
			Icon:     icon,
			Order:    uislot.PluginPagesOrder + pages,
		}
		// ut-docs#3982: core derives VisibleIf from the entry's slot; a
		// plugin cannot author one (amendments have no such field).
		if m.Slot != "" {
			e.VisibleIf = pluginSlotPredicatePrefix + m.Slot
		}
		entries = append(entries, e)
		pages++
	}
	for _, e := range uislot.CoreMenu {
		if !e.InNav {
			entries = append(entries, e)
		}
	}
	return entries
}

// menuLabel is ADR-0088 Decision G: a re-labelled entry's label_key
// resolves through the normal translator; if it does not resolve for this
// locale (T hands the key back), the CORE label renders — a missing
// translation degrades to English, never to `template.service.services` on a
// merchant's screen. An unamended entry has no fallback and renders its
// own key through {{ T }} in the template as before.
func menuLabel(locale string, e uislot.Entry) string {
	if e.LabelFallback != "" && httpx.T(locale, e.LabelKey) == e.LabelKey {
		return e.LabelFallback
	}
	return e.LabelKey
}

// menuIcon is Decision H's fallback chain: the entry's icon name (amended
// or declared), then the core icon an amendment displaced, then
// genericFallbackIcon.
func menuIcon(e uislot.Entry) template.HTML {
	if svg := httpx.Icon(e.Icon); svg != "" {
		return svg
	}
	if svg := httpx.Icon(e.IconFallback); svg != "" {
		return svg
	}
	return httpx.Icon(genericFallbackIcon)
}

func registerMenu(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("/menu", func(w http.ResponseWriter, r *http.Request) {
		// RequestLocale, not ResolveLocale: Render resolves (and sets the
		// ?lang= cookie) itself below; resolving twice would emit the
		// cookie twice.
		locale := httpx.RequestLocale(r)
		// ut-docs#2154: same mode-aware "Back to sale" destination
		// open_orders_page.go already uses -- see saleScreenReturnURL's own
		// doc comment (index_page.go) for why backoffice/self_order need
		// opposite treatment.
		mode, _, _ := d.Settings.Get(r.Context(), "display.mode")
		staffLocales, _, _ := d.Settings.Get(r.Context(), common.KeyStaffLocales)
		resolved := uislot.Resolve(menuSlotEntries(d.MenuSnapshot()), d.MenuAmendmentsSnapshot())
		vis := &menuVisibility{d: d, r: r}
		userHidden := common.UserHiddenMenuKeys(r.Context(), d.Settings)
		tiles := make([]menuTile, 0, len(resolved))
		prevGroup := ""
		for _, e := range resolved {
			// ut-docs#2008: the six Group: "menu.group.administration"
			// entries no longer get their own tiles (or #1959's group
			// heading) on this flat grid -- they render inside /admin
			// instead, reached through the single "/admin" tile above them
			// (also declared in uislot.CoreMenu, gated by its own
			// "administration" VisibleIf so it hides when this viewer can
			// see none of them -- see visibleAdminEntries).
			//
			// Key != "/admin" is deliberate and load-bearing (found in
			// second-round review, ut-docs#2008 -- see ADR-0088 Decision
			// E's 2026-09-10 amendment): /admin is itself Protected and
			// stays re-groupable by design, so a `layout` plugin amendment
			// {"key":"/admin","group":"menu.group.administration"} installs
			// cleanly under that permission. Without this exemption, /admin's
			// OWN resolved entry would then satisfy this same skip -- making
			// the tile that is the ONLY path to /fiscal-register and
			// /fiscal-device vanish from the flat grid via the ordinary
			// group-skip mechanism, with no hide amendment involved at all.
			// visibleAdminEntries carries the mirror-image guard (excluding
			// Key=="/admin" from its own tree) for the same reason from the
			// other direction. TestMenuPage_AdminTileRendersRegardlessOfGroupAmendment
			// pins this directly.
			if e.Group == "menu.group.administration" && e.Key != "/admin" {
				continue
			}
			if !vis.visible(e.VisibleIf) {
				continue
			}
			// The shop hid this tile itself (Settings > Menu tiles). Only the
			// tile goes: its route stays reachable by URL, as for any hide.
			if userHidden[e.Key] && !menuTileProtected(e.Key) {
				continue
			}
			tile := menuTile{Href: e.Href, Label: menuLabel(locale, e), IconSVG: menuIcon(e)}
			if e.Group != "" && e.Group != prevGroup {
				tile.GroupHeading = e.Group
			}
			prevGroup = e.Group
			tiles = append(tiles, tile)
		}
		httpx.Render("ui/pages/menu.html", map[string]any{
			"title": httpx.T(locale, "page.title.menu"),
			"theme": d.ResolvedTheme(r),
			// menuScreen collapses the small-text top nav: the touch tiles below
			// ARE the navigation, so the header stays clean (logo + lock).
			"menuScreen": true,
			"menuItems":  d.MenuSnapshot(),
			"Tiles":      tiles,
			"cloudTile":  menuCloudTileFor(d, r, locale),
			// Always-visible way into the full tile list, for a viewer who may
			// open Settings (a cashier would only meet a 403).
			"canCustomise": canPerform(d, r, "settings"),
			// ADR-0190: a manager sees one quiet line when the shop-type
			// template tucks tiles away, with the way to restore them.
			"templateTucked": menuTemplateTucked(d, r),
			// ut-docs#7941: bottle-deposit payouts have no place in a barber / salon / service shop.
			"showPfand": menuShowsPfand(d, r),
			// ut-docs#8927: empty unless a signer needs the VAT rate of a deposit.
			"depositRates": depositRates(r.Context(), d),
			// S7: the 7 day "shop type changed" undo strip (manager, main till).
			"shopTypeBanner": shopTypeUndoBannerFor(d, r, locale),
			"backToSaleURL":  saleScreenReturnURL(mode),
			// ut-docs#3086: only the languages the shop chose for staff; the
			// template hides the row when there's just one.
			"staffLocales": httpx.StaffLocales(staffLocales),
		})(w, r)
	})
}

// menuTemplateTucked reports whether the Menu should show the "some tiles
// are tucked away for your shop type" line (ADR-0190): the template is in
// effect (not legacy mode: a shop that predates templates sees today's
// menu unchanged), the viewer may open Settings, and the template hides at
// least one Menu tile the shop has not restored. A cashier never sees it.
func menuTemplateTucked(d *common.Deps, r *http.Request) bool {
	ctx := r.Context()
	if d.TemplateState(ctx).Mode != common.TemplateActive || !canPerform(d, r, "settings") {
		return false
	}
	restored := common.RestoredMenuKeys(ctx, d.Settings)
	for _, a := range d.TemplateLayoutAmendments() {
		if a.Slot == uislot.MenuSlot && a.Hide && !restored[a.Key] {
			return true
		}
	}
	return false
}

// menuShowsPfand reports whether the Menu shows the Deposit refund tile: every
// shop type except service (barber, salon), which never takes bottle deposits.
func menuShowsPfand(d *common.Deps, r *http.Request) bool {
	t, _, _ := d.Settings.Get(r.Context(), "shop.type")
	return strings.TrimSpace(t) != "service"
}

// menuTileProtected: the ADR-0088 Decision E protected keys (Settings, Administration,
// the fiscal pages, Journal, Plugins, Help, Report an issue) can never be hidden: Settings
// is the way back to this page, the others are statutory or recovery surfaces.
func menuTileProtected(key string) bool { return uislot.IsProtectedMenuKey(key) }
