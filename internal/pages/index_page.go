package pages

import (
	"encoding/json"
	"html/template"
	"net/http"
	"runtime"
	"strings"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

func registerIndex(mux *http.ServeMux, d *common.Deps) {
	registerTour(mux, d) // ut-docs#3710: the sale-screen guided tour's "done"
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/help" {
			renderHelpPage(w, r, d, "")
			return
		}
		// The "/" pattern catches every otherwise-unrouted path. Plugin page
		// entries may register arbitrary routes (e.g. /faq), so dispatch those
		// here; anything else unknown is a 404 rather than silently showing
		// the home page.
		if r.URL.Path != "/" {
			if entry, ok := findPageEntry(r, d); ok {
				servePluginEntry(w, r, d, entry)
				return
			}
			http.NotFound(w, r)
			return
		}
		mode, _, _ := d.Settings.Get(r.Context(), "display.mode")
		// Back-office mode (ADR-0018): this device defaults to the manager
		// dashboard instead of the sale screen. Per-till setting (display.*
		// never LAN-syncs). /backoffice is manager/admin role-gated — a
		// cashier session on a backoffice-mode till falls through to the
		// normal sale screen instead of a dead-end 403 (the mode is a
		// default landing preference, not a role bypass). ut-docs#2146:
		// "stay=1" is that same fall-through, offered to an explicit action
		// too — an operator who just tapped a "Back to sale" link (see
		// saleScreenReturnURL below) has already opted out of the landing
		// preference, so this bypasses it exactly like the non-manager case
		// already does.
		if mode == "backoffice" && r.URL.Query().Get("stay") != "1" && canPerform(d, r, "reports") {
			http.Redirect(w, r, "/backoffice", http.StatusSeeOther)
			return
		}
		// Self-order kiosk mode (ADR-0020): "/" itself requires a session
		// (it's not auth-exempt), so this branch only runs for a request
		// that already carries a LIVE one (e.g. a manager checking what the
		// kiosk shows, or another operator's still-valid session on a
		// second device) — auth.Middleware's own SetAnonymousRootRedirect
		// seam (ut-docs#1259) is what sends a genuinely anonymous "/" to
		// /self-order before this handler is ever reached, since every real
		// kiosk launcher (packaging/linux/unitill-kiosk-launch.sh, the
		// desktop shell, the Android app) opens "/", not /self-order
		// directly. Applies to every authenticated session here too, not
		// just managers: a self-order-mode till isn't meant to show the
		// cashier screen to anyone by default.
		if mode == "self_order" {
			http.Redirect(w, r, "/self-order", http.StatusSeeOther)
			return
		}
		// One query drives both tender UIs: full rows for the Pay tab,
		// their ids for the split-tender select.
		payMethods, _ := data.NewPOSRepo(d.Db).ListActivePaymentMethods(r.Context())
		// The shop's preferred method (ADR-0016 manual mode: the cheaper/
		// house provider) leads the list, so it's the one-tap default.
		if pref, ok, _ := d.Settings.Get(r.Context(), "payments.default_method"); ok && pref != "" {
			for i, m := range payMethods {
				if m.ID == pref && i > 0 {
					payMethods = append([]data.PaymentMethod{m}, append(payMethods[:i], payMethods[i+1:]...)...)
					break
				}
			}
		}
		// The Split <select> gets the FULL list — ut-docs#1832: that's the
		// one place a voucher-type method (the built-in 'voucher' row that
		// pos.CompleteSale keys tracked redemptions on, and the legacy
		// 'gift' row) belongs, next to the voucher-id field app.js reveals
		// for it.
		// ut-docs#4626: the option text is the method's translated Name
		// (the same `T .Name` the Pay grid renders), not its raw id.
		// ut-docs#6755: a split leg cannot do the Paid/Declined step, so the
		// own-terminal method is not offered here.
		methods := withoutExternalCardMethod(payMethods)
		// The Pay grid (its first button is the one-tap preferred method) gets the list WITHOUT
		// voucher-type methods: those buttons tender "everything owed" in
		// one tap with no further input, and a voucher redemption needs a
		// voucher id (and refuses change), which the grid has no field for
		// — CompleteSale would reject the payment, or worse, record an
		// untracked 'gift' tender that debits no voucher at all.
		// Case-folded (ut-docs#1832 review): built-in rows carry a lowercase
		// type, but a PLUGIN-provided method's type comes straight out of
		// its manifest — SyncPluginPaymentMethods lifts it verbatim from
		// config_json's `method_type` with no canonicalization — so a
		// manifest saying "Voucher" would slip a voucher-type method into
		// the one-tap grid. Matches how pos.CompleteSale itself compares a
		// payment's MethodID, and the request-boundary lowercasing
		// ut-docs#1795 established for payment methods generally.
		gridMethods := make([]data.PaymentMethod, 0, len(payMethods))
		for _, m := range payMethods {
			if !strings.EqualFold(strings.TrimSpace(m.Type), "voucher") {
				gridMethods = append(gridMethods, m)
			}
		}
		// ut-docs#6566: methods with several registry readers share ONE "Card"
		// button (the cashier picks a reader, not a provider); every other
		// method keeps its own button unchanged.
		prefMethod, _, _ := d.Settings.Get(r.Context(), "payments.default_method")
		if !tapOfferedOn(effectiveReaderSource(r.Context(), d, readerSourcePOS)) {
			gridMethods = withoutTapEntries(r.Context(), d, gridMethods) // ut-docs#6455 G-6
		} else {
			gridMethods = withoutUnreadyTapEntries(r.Context(), d, gridMethods) // ut-docs#6458: ADR-0198 2 capability
		}
		gridMethods, cardReaders := cardReaderGrid(r.Context(), d, gridMethods, prefMethod)
		// ut-docs#7093 (ux round 2 R2.1/R2.2): on the reader app no card
		// tender that bypasses the built-in reader, in the grid or the Split
		// list. AFTER cardReaderGrid, so the reader button is still decided on
		// the full list. No-ops on every other build.
		readerCardUnavailable, readerCanOpenSettings := false, false
		if buildinfo.OnReaderApp() {
			gridMethods = withoutReaderRecordOnlyCards(r.Context(), d, gridMethods)
			methods = withoutReaderRecordOnlyCards(r.Context(), d, methods)
			cardReaders.LegacyCard = false
			readerCardUnavailable = !cardReaders.Show && !readerOffersTapMethod(r.Context(), d, gridMethods)
			readerCanOpenSettings = canPerform(d, r, "settings")
		}
		// ut-docs#8985: beside a connected card terminal the plain Card has
		// another name, or is gone when the shop hides it. AFTER
		// cardReaderGrid, so the reader button keeps its own name. An unreadable
		// state leaves the list; the tender itself then refuses.
		cardHidden, err := plainCardHidden(r.Context(), d)
		if err != nil {
			logging.L().Warnf("plain card button: %v", err)
		}
		if cardHidden {
			gridMethods, methods = withoutPlainCard(gridMethods), withoutPlainCard(methods)
		}
		plainCardName := plainCardChoiceName(r.Context(), d)
		gridMethods, methods = namePlainCard(gridMethods, plainCardName), namePlainCard(methods, plainCardName)
		// Per-provider fee rules (B4 cost-rules): manager-entered percent
		// (basis points) + fixed (minor units); the tender UI shows a live
		// "≈ fee" hint so the cashier picks the cheaper provider (ADR-0016
		// manual mode).
		// ut-docs#1323: one prefix-scan query for every payments.fee.* row,
		// instead of one Settings.Get per active payment method on every
		// load of this, the product's highest-traffic page.
		fees := map[string]map[string]int64{}
		feeSettings, _ := d.Settings.GetByPrefix(r.Context(), "payments.fee.")
		for _, m := range payMethods {
			if raw, ok := feeSettings["payments.fee."+m.ID]; ok && raw != "" {
				var f struct {
					BP    int64 `json:"bp"`
					Fixed int64 `json:"fixed"`
				}
				if json.Unmarshal([]byte(raw), &f) == nil && (f.BP > 0 || f.Fixed > 0) {
					fees[m.ID] = map[string]int64{"bp": f.BP, "fixed": f.Fixed}
				}
			}
		}
		feesJSON, _ := json.Marshal(fees)
		if len(methods) == 0 {
			methods = []data.PaymentMethod{
				{ID: "cash", Name: "tender.cash"},
				{ID: "card", Name: plainCardName},
			}
			if buildinfo.OnReaderApp() || cardHidden {
				methods = methods[:1] // ut-docs#7093: no record-only Card on the reader
			}
		}
		// Cashier tip entry: the row shows only when the shop turned it on
		// (or is a service shop and never chose). Presets are the shop's
		// percentages; Label is the figure the button shows ("12.5").
		tipsEnabled := common.TipsEnabled(r.Context(), d.Settings)
		type tipPreset struct {
			BP    int64
			Label string
		}
		var tipPresets []tipPreset
		if tipsEnabled {
			for _, bp := range common.TipPresetBPs(r.Context(), d.Settings) {
				tipPresets = append(tipPresets, tipPreset{BP: bp, Label: pos.FormatTipPresets([]int64{bp})})
			}
		}
		defaultMethod := methods[0].ID
		// gridMethods is already preferred-method-first (the reorder above
		// ran on payMethods before the voucher filter), so its head IS the
		// shop's default: the payment panel's first, highlighted Pay-grid
		// button (index.html .pay-default -- the one-tap quick-pay job since
		// ut-docs#2702 moved it off the sale screen, ut-docs#1336). The Split
		// select's preselected method follows the same head (ut-docs#1832):
		// a voucher-type default there would open the tab on a method whose
		// voucher-id field the operator hasn't asked for yet.
		if len(gridMethods) > 0 {
			defaultMethod = gridMethods[0].ID
		}
		// DE+TR fiscal-signing-device hard gate (ADR-0048, fiscal.RequiresHardGate): while an owner override window is
		// active, the sale screen shows a persistent banner — sales are
		// being recorded without a TSE signature, and everyone at the till
		// should see that state, not discover it per-receipt. Rendered via
		// the existing pos-notice surface, never a modal blocker. A gate
		// read error just renders no banner (the gate itself still runs on
		// every tender).
		fiscalOverrideActive := false
		fiscalOverrideUntil := ""
		if g, gErr := evaluateFiscalGate(r.Context(), d); gErr == nil && g.Decision == fiscal.AllowedWithOverride {
			fiscalOverrideActive = true
			fiscalOverrideUntil = g.OverrideUntil.Local().Format("2006-01-02 15:04")
		}
		// ADR-0241 Decision 4.3 (ut-docs#7874): persistent staff banner while
		// the provider's failed mode still needs reporting (stored by the
		// connect screen's test, cleared only by a successful recovery).
		fiscalFailedMode := false
		// Only where recover is reachable (flag on, fiskaltrust active, main till).
		if last, ok := fiscalStatusLast(r.Context(), d); ok && last.needsRecover() && fiscalRecoverReachable(r.Context(), d) {
			fiscalFailedMode = true
		}
		// ut-docs#1174 item D: the setup wizard's completion redirect carries
		// ?tse_setup=rejected when its own synchronous TSE kickoff attempt
		// got a fast definitive rejection, so the operator sees the failure
		// here, immediately, instead of discovering it in Settings (or at the
		// first refused sale). The param alone proves nothing — the banner
		// only renders when the STORED state really is kickoff_rejected, and
		// it reuses the exact Settings message mapping (tseProvisioningViewFor)
		// rather than inventing new copy. One-shot by construction: any plain
		// later visit to "/" has no param and shows nothing.
		var tseRejectedView *tseProvisioningView
		if r.URL.Query().Get("tse_setup") == "rejected" {
			if st, stErr := loadTSEProvisioningState(r.Context(), d); stErr == nil && st != nil && st.Status == tseStatusKickoffRejected {
				tseRejectedView = tseProvisioningViewFor(st)
			}
		}
		// ut-docs#1984: the Payment button lives outside the #basket fragment
		// (like the fee-hint/pay-voucher scripts below, it can't otherwise
		// react to a scan), so its empty-basket label/disabled state needs
		// the CURRENT basket here at first paint -- rendering it correct from
		// the start avoids a flash from a stale default to the real state
		// once htmx's own "load"-triggered /ui/basket fetch lands. A cheap
		// in-memory read (Engine.Basket(), not Scan), same call update_api.go
		// already makes for its own empty-basket check. d.Engine is nil in
		// some test harnesses that only exercise unrelated routes on this
		// same mux (e.g. TestBackofficeModeRedirectsHome) -- payItemCount=0
		// there just renders the empty-basket state, matching an actually-
		// empty basket.
		var payItemCount int
		var payTotal money.Money
		if d.Engine != nil {
			b := d.Engine.Basket()
			payItemCount = b.ItemCount()
			payTotal = b.Total
		}
		data := map[string]any{
			"title":      "Universal Till", // i18n:ignore -- brand name, stays Latin in every locale (ut-docs#2297)
			"saleScreen": true,
			// ut-docs#2193: one-shot success banner for a redirect that just
			// carried a notice (currently only /open-orders' own resume
			// route, on the auto-park case) -- same QueryMsgKey validation
			// (ut-docs#2148) tseKickoffRejected below already relies on, so
			// an unrecognised value falls back to the generic key rather
			// than rendering verbatim.
			"msgKey":               httpx.QueryMsgKey(r),
			"warnKey":              httpx.QueryWarnKey(r), // ut-docs#6602: error-level twin of msgKey
			"nextSteps":            nextStepsView(r, d),   // ut-docs#5058 UT-3: nil unless a manager's till was just set up from the cloud
			"theme":                d.ResolvedTheme(r),
			"menuItems":            d.MenuSnapshot(),
			"currency":             d.CurrentState().Currency,
			"paymentMethods":       methods,
			"paymentFeesJSON":      template.JS(feesJSON),
			"paymentMethodDefault": defaultMethod,
			"payMethods":           gridMethods,
			"tipsEnabled":          tipsEnabled,
			"tipPresets":           tipPresets,
			"cardReaders":          cardReaders,
			"plainCardHidden":      cardHidden,
			"plainCardName":        plainCardName,
			// ut-docs#8075: per-surface button text / manager button name for
			// plugin entries declaring config.button (nil entry = T .Name).
			"payLabels": payButtonLabels(r.Context(), d, methods, runtime.GOOS),
			// ut-docs#7093: reader app only (false elsewhere).
			"readerCardUnavailable": readerCardUnavailable,
			"readerCanOpenSettings": readerCanOpenSettings,
			// ut-docs#3873: a plugin (the AI Assistant, ut-docs#2851)
			// answers catalog.identify — the sell screen shows core's one
			// camera-identify button.
			"pluginIdentify":       identifyPluginID(r.Context(), d) != "",
			"fiscalOverrideActive": fiscalOverrideActive,
			"fiscalFailedMode":     fiscalFailedMode,
			"fiscalFromMy":         easyFromMy(r.Context(), d),
			"fiscalFromMySeen":     canPerform(d, r, "settings"),
			"termsManagerLine":     cashierTermsLine(r, d),
			"fiscalOverrideUntil":  fiscalOverrideUntil,
			// ADR-0124 §4: staff always see why no receipt appears.
			"shadowDocumentsSuppressed": customerDocumentsSuppressed(r.Context(), d),
			"tseKickoffRejected":        tseRejectedView,
			"payItemCount":              payItemCount,
			"payTotal":                  payTotal,
			// ut-docs#2308: the basket/products divider's persisted position
			// (0 = unset, use app.css's own built-in split) — see
			// common.RuntimeState.BasketPanelWidthRem's own doc comment.
			"basketPanelWidthRem": d.CurrentState().BasketPanelWidthRem,
			// ut-docs#2989: the sale screen's tile grid, inline in this first
			// paint instead of a second /ui/buttons request after it. Empty
			// (index.html then keeps the lazy hx-get placeholder) when the
			// render failed.
			"productsHTML": saleGridFirstPaint(d, w, r),
			// ut-docs#3000: the basket, inline in this first paint through
			// the exact /ui/basket render path (basket_page.go) instead of a
			// second request after it. Empty (index.html then keeps the lazy
			// hx-get placeholder) when the render failed.
			"basketHTML": basketFirstPaint(d, w, r),
			// ut-docs#3079: the phone-width Stock button leads to the
			// stock_management-gated /inventory — a cashier (sale-only)
			// doesn't get it, same as the rail's Stock entry.
			"canManageStock": canPerform(d, r, "stock_management") && !railIconHidden(d, "/inventory"),
			// ut-docs#3710: start the guided tour (web/ui/partials/tour.html)
			// — a signed-in operator who hasn't finished it, or ?tour=1.
			"tourStart": tourShouldStart(r.Context(), d, r),
		}
		httpx.Render("ui/pages/index.html", data)(w, r)
	})
}

// saleScreenReturnURL is where an explicit "return to the sale screen"
// action (e.g. /open-orders's own "Back to sale" link, open_orders_page.go)
// should point -- NOT always bare "/", which re-applies whatever
// display.mode landing preference is current rather than necessarily
// showing the sale screen (ut-docs#2146). The two modes handled below need
// OPPOSITE treatment, not one bypass:
//
//   - backoffice (ADR-0018): the redirect above is documented as "a default
//     landing preference, not a role bypass" -- an operator who just took
//     an explicit action asking for the sale screen has already opted out
//     of that default, so this sends them to "/" with "stay=1", which the
//     handler above honors by skipping the /backoffice redirect exactly
//     like it already does for a non-manager session.
//   - self_order (ADR-0020): the opposite call, deliberately. That redirect
//     is kiosk containment, not a preference -- it applies to every
//     authenticated session "since a self-order-mode till isn't meant to
//     show the cashier screen to anyone by default" (see the handler's own
//     comment above). An explicit action still can't open a door ADR-0020
//     says should not exist, so this returns the till to the one screen it
//     is meant to show, not the cashier sale screen.
//
// Any other mode: "/" already renders the sale screen directly, unchanged.
func saleScreenReturnURL(mode string) string {
	switch mode {
	case "self_order":
		return "/self-order"
	case "backoffice":
		return "/?stay=1"
	default:
		return "/"
	}
}

// saleScreenReturnURLWithMsg composes saleScreenReturnURL(mode) with an
// optional one-shot banner key (httpx.QueryMsgKey's own "?msg=" convention,
// ut-docs#2148) -- a caller carrying a message (e.g. open_orders_page.go's
// auto-park notice, ut-docs#2347) must not lose it just because backoffice
// mode's own target already carries "?stay=1", which a bare "?msg=" append
// would silently clobber.
func saleScreenReturnURLWithMsg(mode, msgKey string) string {
	return saleScreenReturnURLWithParam(mode, "msg", msgKey)
}

// saleScreenReturnURLWithWarn is saleScreenReturnURLWithMsg at error level:
// "?warn=<key>" renders as a persistent role=alert notice (ut-docs#6602, an
// abandoned card payment that may still stand must not look like success).
func saleScreenReturnURLWithWarn(mode, warnKey string) string {
	return saleScreenReturnURLWithParam(mode, "warn", warnKey)
}

func saleScreenReturnURLWithParam(mode, param, msgKey string) string {
	target := saleScreenReturnURL(mode)
	if msgKey == "" {
		return target
	}
	sep := "?"
	if strings.Contains(target, "?") {
		sep = "&"
	}
	return target + sep + param + "=" + msgKey
}

// saleGridFirstPaint renders the sale screen's grid for GET /'s first paint
// (ut-docs#2989): measured on a real Android tablet, the tiles arrived only
// after the page had painted, in a second request. The same fragment GET
// /ui/buttons serves — same ButtonsHTTP (saleScreenButtons), same #2501
// cache entry — trusted as template.HTML because it IS our own template's
// output. "" when there is no button store (bare test Deps) or the render was
// not a clean 200: the page then keeps the lazy placeholder, never a blank or
// half-rendered grid. A var so a test can force the failure path.
var saleGridFirstPaint = func(d *common.Deps, w http.ResponseWriter, r *http.Request) template.HTML {
	if d.BtnStore == nil {
		return ""
	}
	h, err := saleScreenButtons(d, w, r, false)
	if err != nil {
		logging.L().Warnf("index: inline sale grid: %v", err)
		return ""
	}
	body, ok := h.ListFragment(r)
	if !ok {
		return ""
	}
	return template.HTML(body) //nolint:gosec // our own html/template output (buttons.html), already escaped
}

// railIconHidden reports whether the shop-type template (or a layout plugin)
// hides the left-rail icon for key and the shop has not restored it. The phone
// fallback link for the same destination follows it (ut-docs#7941).
func railIconHidden(d *common.Deps, key string) bool {
	for _, a := range d.RailAmendmentsSnapshot() {
		if a.Key == key && a.Hide {
			return true
		}
	}
	return false
}
