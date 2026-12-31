package pages

import (
	"context"
	"database/sql"
	"github.com/universaltill/universal-till/internal/noticeread"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/actiontrail"
	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/bgremove"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/diagnostics"
	"github.com/universaltill/universal-till/internal/discovery"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/issuereport"
	"github.com/universaltill/universal-till/internal/languard"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/netaccess"
	"github.com/universaltill/universal-till/internal/netreach"
	"github.com/universaltill/universal-till/internal/pages/catalog"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pairingpush"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/print"
	"github.com/universaltill/universal-till/internal/readerlink"
	"github.com/universaltill/universal-till/internal/releasenotes"
	"github.com/universaltill/universal-till/internal/settings"
	"github.com/universaltill/universal-till/internal/shellguard"
	"github.com/universaltill/universal-till/internal/ui"
	"github.com/universaltill/universal-till/internal/uislot"
	"github.com/universaltill/universal-till/web/locales"
)

// baseMenu is the Menu launcher's core tile list (ut-docs#1829: no "nav.home"
// entry -- the menu screen's own back_to_sale button, "← Back to sale", is
// the only way back to selling; a redundant "Home"/"Start" tile that led to
// the same screen read as meaningless and named it a third, inconsistent way).
// ut-docs#1897: "Catalog" and "Inventory" folded into one "Items" tile
// opening a section list (Library/Categories/Inventory/Modifiers/Option
// sets) — like other POS apps' Items area, on the pilot merchant's own comparison
// (ut-docs#1830). /catalog and /inventory are unchanged routes, still
// directly reachable as sections from /items.
var baseMenu = coreNavMenu()

// coreNavMenu derives the nav item list from the declared Menu slot
// (ADR-0088 Decision C): the InNav entries of uislot.CoreMenu, in their
// declared order. One table feeds both the compact nav and the launcher,
// so a core tile is amendable by a layout plugin from the day it is added.
func coreNavMenu() []common.MenuItem {
	var items []common.MenuItem
	for _, e := range uislot.CoreMenu {
		if e.InNav {
			items = append(items, common.MenuItem{Href: e.Href, Label: e.LabelKey})
		}
	}
	return items
}

// Init builds the page mux and returns the *common.Deps instance it wired
// every handler with, so app.Run can join Deps.AsyncWork (best-effort
// print/kitchen/invoice goroutines started after a request already
// responded, ut-docs#425) into its own shutdown drain — without this, Deps
// was constructed and kept entirely inside Init, and Run's deferred
// database.Close() had no way to wait for those goroutines to actually
// finish touching Db first (ut-docs#513). bgCtx and wg belong to app.Run's
// background-service drain. bgCtx (not ctx) is load-bearing for anything
// joined on wg:
// app.Run's stopBg() cancels ONLY bgCtx, so a wg-joined loop hung off ctx
// would never be signalled on the return paths where the caller's ctx is
// still live (an early startup error, server.Start's own bind failure) and
// the drain would eat its full 10s timeout on every shutdown —
// app.TestRun_JoinsBackgroundGoroutinesOnEarlyServerError gates exactly this.
// StartCloudSync, StartSyncPush, StartSyncPull, StartEODScheduler and
// StartAutoUpdateScheduler are all wired this way now (ut-docs#153).
// internal/plugins.Supervisor's monitorProcess goroutines and the wasm
// runtime's per-plugin event-channel drainer are joined too now, though not
// both the same way (ut-docs#380, #503). Supervisor.Shutdown waits on its
// own internal WaitGroup and IS reached via this wg (server.Start's
// wg-tracked shutdown goroutine calls it). Manager.Close is deliberately
// NOT called from that same goroutine: it closes the same subscriber
// channels EventBus.publish sends on, and racing that close against a
// still-live publisher on this wg (cloudsync's ticker, in particular) is a
// real "send on closed channel" panic (ut-docs#503). app.Run calls
// Manager.Close from its own deferred cleanup instead, strictly after this
// wg's drain has joined everything, publishers included.
func Init(ctx, bgCtx context.Context, cfg *config.Config, pm *plugins.Manager, db *sql.DB, catalogRepo *marketplace.CatalogRepository, wg *sync.WaitGroup) (http.Handler, *common.Deps) {
	log := logging.L()
	mux := http.NewServeMux()

	// Point the plugin page/theme/icon asset dirs at the resolved data
	// directory (paths.Init ran in config.Init). These stay package vars so
	// tests can override them, but production reads them from the stable
	// data dir.
	pluginPagesDir = paths.Plugins()
	pluginThemesDir = paths.Plugins()
	pluginIconsDir = paths.Plugins()
	pluginFontsDir = paths.Plugins()
	issuereport.PendingDir = paths.Data("issue-reports", "pending")
	// Diagnostic-mode pending batches (ADR-0092 §3, ut-docs#2169) — same
	// stable-data-dir convention; diagnostics.Flush MkdirAlls it before the
	// first write.
	diagnostics.PendingDir = paths.Data("diagnostics", "pending")

	// settings + state
	setStore := settings.NewStore(db)
	state := common.LoadState(ctx, setStore, cfg)
	// ADR-0092 §1: a diagnostic session persisted as settings rows comes
	// back active across restart/reboot/update. Non-fatal (offline-first:
	// a boot must never be blocked on this) — a failed read leaves the
	// till inactive, the fail-safe direction. The inventory events are
	// emitted once dp exists (below), so the session opens with the
	// till's identity every boot.
	if err := diagnostics.LoadSession(ctx, setStore); err != nil {
		log.Errorf("diagnostics: restore session: %v", err)
	}
	// Ensure defaults are persisted (e.g., theme). Non-fatal on error
	// (offline-first: a boot must never be blocked on a settings write) —
	// the in-memory state above is already correct for this boot either way.
	// Pass the RuntimeState LoadState just resolved, not a hand-copied
	// subset of its fields — a prior partial literal here silently dropped
	// IdleLockMinutes/KioskIdleResetSeconds (ut-docs#177), disabling
	// auto-lock and kiosk idle-reset from the second boot onward.
	// MUST run before the UT_UI_SCALE resolution below: state.UIScale is
	// still whatever LoadState found in the store (0 if never configured),
	// so SaveState's own `> 0` guard (state.go) skips writing it here —
	// this is what keeps the env-derived provisioning scale from being
	// persisted per-till (see the rederiveSettings comment further down).
	// Moving this call after the UIScale resolution would silently start
	// persisting UT_UI_SCALE as if a manager had set it.
	if err := common.SaveBootState(ctx, setStore, state); err != nil {
		log.Errorf("persist default settings: %v", err)
	}

	// i18n / currency
	// state.Locale (not cfg.Locales.Locale directly), same as
	// httpx.InitCurrency(state.Currency) below: a shop that switched its
	// default language via Settings (ut-docs#861) persists to the same
	// "store.locale" key LoadState just resolved above, and that persisted
	// choice must win over the env-only UT_DEFAULT_LOCALE on the next boot.
	i18n, err := config.NewI18nFS(locales.FS, state.Locale)
	if err != nil {
		log.Fatalf("failed to load locales: %v", err)
	}
	i18n.SetKeyAliases(retiredLayoutKeyAliases())
	httpx.InitI18n(i18n, state.Locale)
	// UT_TEST_I18N_OVERLAY_DIR (test/e2e harness only -- never a production
	// plugin-install path, never signature-verified, never documented to a
	// shop owner): loads every *.json file in the named directory as I18n
	// overlays keyed by filename stem (e.g. de.json -> locale "de"), so an
	// e2e run can exercise a language-pack's translations without a full
	// Ed25519 WASM plugin install. See scripts/ci/audit-locale-render.sh.
	//
	// Wired as a wrapper AROUND the translator the plugin manager publishes
	// to, not as a one-shot SetPluginLocales call after SetLocalizer: the manager
	// re-publishes its overlays from scratch on every Reload (ReloadPlugins),
	// which atomically replaces them -- a one-shot call is silently dropped
	// the first time anything reloads plugins, including the boot-time
	// builtin-layout reconciliation further down this function and the setup
	// wizard's own shop-type step. See testI18nOverlayLocalizer.
	localizer := plugins.Localizer(i18n) // language-pack plugins merge into the translator
	if dir := os.Getenv("UT_TEST_I18N_OVERLAY_DIR"); dir != "" {
		testLocalizer, err := newTestI18nOverlayLocalizer(i18n, dir)
		if err != nil {
			log.Fatalf("UT_TEST_I18N_OVERLAY_DIR: %v", err)
		}
		localizer = testLocalizer
	}
	// ut-docs#4398: a language pack that arrives after setup renames the
	// gift voucher item setup seeded in English (seededGiftVoucherRenamer).
	pm.SetLocalizer(seededGiftVoucherRenamer{Localizer: localizer, db: db})
	// Shop translation overrides (manager edits) win over base + plugin
	// strings; loaded once here, refreshed by the /translations editor.
	if overrides, err := data.NewTranslationRepo(db).ListOverrides(ctx); err == nil {
		i18n.SetShopOverrides(overrides)
	}
	// Dedicated till: larger touch targets, no text selection (UT_KIOSK=1).
	httpx.InitKiosk(os.Getenv("UT_KIOSK") == "1")
	// Interface scale: the saved setting wins; UT_UI_SCALE env is the
	// provisioning default for a till that hasn't been configured yet.
	if state.UIScale <= 0 {
		state.UIScale = 1
		if v := strings.TrimSpace(os.Getenv("UT_UI_SCALE")); v != "" {
			if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
				state.UIScale = f
			}
		}
	}
	// UT_AUTH is read once by config.Init (the demo start gate refuses
	// Demo with it off — ADR-0113 §1.9 — and must see the same value).
	authDisabled := cfg.AuthDisabled
	// Every settings-derived process global (currency, theme, locale,
	// display/self-order mode, dine-in/takeaway prompt, idle lock, ...) is
	// published by ONE function, shared with the post-sync re-derive, so a
	// setting pulled from the main till can't stay stale here until a
	// restart (ut-docs#2790).
	publishCachedSettings(ctx, setStore, state, authDisabled)
	// The decimals this till uses for its currency, decided once and stored
	// (currency_decimals_in_force.go): an upgraded till that already sold
	// under a code earlier builds wrote with two decimals keeps them.
	// The app's boot loop has already decided this before Init
	// (CheckCurrencyDecimalsAtStart, with the boot-failure screen on a
	// fault), so here it only reads the decision in force. The Fatalf is the
	// backstop for a caller that skipped that check: never a guess and never
	// the earlier decimals.
	if err := settleCurrencyDecimals(ctx, setStore, db, state.Currency); err != nil {
		log.Fatalf("%v", err)
	}

	// Boot sweep: drop THIS till's own live-basket table claims
	// (ut-docs#1390). The engine constructed just below always starts with an
	// empty basket, so any of its own table_claims rows still present belong
	// to a process that ended without releasing them (crash, kill, power
	// loss) — stale by construction, every time, with nothing per-row to
	// decide. Without this a table claimed right before an unclean shutdown
	// stays unbookable forever (independent review, ut-docs#1390): the picker
	// filters occupied tables out and both table-assignment handlers
	// reject a pick on one, so nothing else ever revisits an orphaned row.
	//
	// Own rows ONLY, since ut-docs#1703 gave claims an owner: on a primary
	// this table also holds the live claims of REPLICAS that are still
	// running, and wiping those on a primary restart would re-open the very
	// cross-till double-claim #1703 closes. Those are reconciled by TTL in
	// POSRepo.ClaimTableForTill instead — see ClearLocalTableClaims.
	//
	// Non-fatal, same offline-first "a boot must never be blocked on a
	// settings write" convention as SaveState above — a failed sweep just
	// means recovery waits for the next restart, not a boot failure. Never
	// touches held_sales: a parked order surviving a restart is durability
	// working as intended, not a leftover to clear.
	//
	// This sweep is unconditional by design and does NOT distinguish a
	// genuinely abandoned live-basket pick from a held order's own claim
	// (ut-docs#1704 kept those alive through the whole park, in the same
	// table_claims rows this sweep clears) — it wipes both. The "boot
	// re-claim" step below, once dp exists, re-establishes the held-order
	// case; letting this sweep clear everything first and re-claiming after
	// is simpler and safer than teaching it to special-case held_sales here.
	if err := data.NewPOSRepo(db).ClearLocalTableClaims(ctx); err != nil {
		log.Errorf("clear stale table claims: %v", err)
	}

	btnStore := ui.NewButtonStore(db)
	resolver := ui.PriceResolverAdapter{Store: btnStore}
	engine := pos.NewServiceWithResolver(pos.Config{
		TaxInclusive:                 state.TaxInclusive,
		TaxRateBasisPoints:           state.TaxRateBP,
		ServiceChargeRateBasisPoints: common.EffectiveServiceChargeRateBP(state),
		ChargesForbidden:             common.ServiceChargeForbidden(state.Country),
	}, resolver)
	// Country-specific tax rules (e.g. Germany's dine-in/takeaway VAT
	// switch) are entirely a plugin's call — core has no built-in opinion,
	// see pluginTaxRateAsker. ONE shared asker instance for both engines
	// below: it's self-locked and its cache is keyed only by
	// (ItemID, TaxCodeID, TaxRateBP, OrderType) — nothing basket-specific —
	// so sharing is safe and reuses the cache.
	taxAsker := &pluginTaxRateAsker{db: db}
	engine.SetTaxRateAsker(taxAsker)
	// Service-charge/tip country policy (ADR-0061): same plugin seam, same
	// one-shared-instance reasoning — the answer is store-level (the payload
	// carries nothing basket-specific), so both engines share one asker and
	// its per-generation cache.
	chargeAsker := &pluginChargePolicyAsker{db: db}
	engine.SetChargePolicyAsker(chargeAsker)
	// The self-order kiosk gets its OWN engine (ut-docs#449) — see
	// common.Deps.KioskEngine for why this must never be the same instance
	// the cashier's handlers use. The resolver is a stateless read-only
	// adapter, safe to share.
	kioskEngine := pos.NewServiceWithResolver(pos.Config{
		TaxInclusive:                 state.TaxInclusive,
		TaxRateBasisPoints:           state.TaxRateBP,
		ServiceChargeRateBasisPoints: common.EffectiveServiceChargeRateBP(state),
		ChargesForbidden:             common.ServiceChargeForbidden(state.Country),
	}, resolver)
	kioskEngine.SetTaxRateAsker(taxAsker)
	kioskEngine.SetChargePolicyAsker(chargeAsker)
	// Table-QR guest sessions (ADR-0103, ut-docs#2261) each get their OWN
	// engine from this factory, built exactly like kioskEngine above — same
	// resolver, same shared askers (the same one-shared-instance reasoning:
	// nothing in either cache is basket-specific) — so a session basket
	// behaves identically to the kiosk basket in everything but lifetime.
	// The Config is read off kioskEngine at mint time, not captured from
	// boot-time `state`: the settings handlers push tax/service-charge
	// changes to kioskEngine via SetConfig, so a session minted after such
	// a change starts on the current rates (and live sessions get the same
	// push through SelfOrderSessions.SetConfig at those sites).
	selfOrderSessions := pos.NewSessionBasketManager(func() *pos.Service {
		s := pos.NewServiceWithResolver(kioskEngine.Config(), resolver)
		s.SetTaxRateAsker(taxAsker)
		s.SetChargePolicyAsker(chargeAsker)
		return s
	})

	// One auth service for the whole till: login, sessions AND manager-PIN
	// approvals share a single device-wide lockout.
	authSvc := auth.NewService(db)
	// Idle auto-lock (docs: pos-auth.md): server-side check + audit hook.
	// The client timer (data-idle-lock), which also revokes through POST
	// /api/auth/idle-lock (ut-docs#3005), is only published when the
	// middleware actually enforces sessions.
	authSvc.SetIdleLockMinutes(state.IdleLockMinutes)
	// ut-docs#7601: dark flag, read live; exactly "true" is on, anything
	// else (or a read error) is off.
	slidingFlagStore := settings.NewStore(db)
	authSvc.SetSlidingLockoutCheck(func() bool {
		v, ok, err := slidingFlagStore.Get(context.Background(), "auth.lockout_sliding_window")
		return err == nil && ok && strings.TrimSpace(v) == "true"
	})
	idleAuditRepo := data.NewPOSRepo(db)
	authSvc.SetIdleLockAudit(func(ctx context.Context, userID string) {
		_ = idleAuditRepo.InsertAudit(ctx, nil, userID, "user", userID, "idle_lock", nil,
			time.Now().UTC().Format(time.RFC3339), "")
	})
	// ut-docs#1259: an anonymous "/" on a self-order-mode till goes to the
	// kiosk landing, not the login keypad — see auth.Middleware's own
	// comment for why this matters (every kiosk launcher opens "/", and a
	// self-order switch now revokes the acting session).
	authSvc.SetAnonymousRootRedirect(func(ctx context.Context) string {
		if mode, _, _ := setStore.Get(ctx, "display.mode"); mode == "self_order" {
			return "/self-order"
		}
		return ""
	})

	// Background removal (ut-docs#3126) resolves PER REQUEST via
	// cutoutService: the AI plugin's image settings first, UT_AI_IMAGE_*
	// env as the dev override, otherwise off. Never on the checkout path
	// (ADR-0003). Deps.AI stays nil here — it is a test seam. Camera
	// identify and "Ask your till" run in the AI plugin (ut-docs#2851).
	if bgremove.New(bgremove.FromEnv()).CanCutout() {
		log.Infof("background-removal env override present (UT_AI_IMAGE_*) — the AI plugin's image settings take precedence when it is active and sets them")
	}

	// Shell channel + WindowCtl (ut-docs#608/#611/#882/#883, reshaped by
	// ADR-0064 / ut-docs#1039): the shell channel is the
	// server-authoritative live window mode the desktop shell long-polls
	// via GET /api/window-mode?control=live — seeded from the persisted
	// preference so the shell's launch fetch and the live channel can
	// never start out disagreeing. See newWindowController below for how
	// the controller is picked.
	shellChannel := common.NewShellChannel(state.WindowMode)
	windowCtl := newWindowController(shellChannel, piKioskServiceInstalled(), runtime.GOOS)

	shopTemplates, tmplErr := loadShopTemplates(i18n)
	if tmplErr != nil {
		// No templates: every shop renders as it did before them.
		log.Errorf("shop-type templates did not load, running without them: %v", tmplErr)
	}
	// ADR-0254 (ut-docs#8123): the shop's own deviations live in one setting;
	// fold the old ledger/menu keys into it once, before anything reads them.
	setupSettingHistory(ctx, setStore)
	migrateShopOverrides(ctx, setStore)
	dp := &common.Deps{
		SwitchGate:    newSwitchGate(),
		ShopTemplates: shopTemplates,
		Cfg:           cfg,
		Pm:            pm,
		Db:            db,
		Settings:      setStore,
		State:         state,
		BaseMenu:      baseMenu,
		Menu:          common.BuildMenu(baseMenu, pm),
		// ADR-0088: the layout amendments in force, read once here and
		// again on every ReloadPlugins — never per render.
		MenuAmendments: common.BuildMenuAmendments(pm, common.RestoredMenuKeys(ctx, setStore)),
		// ADR-0088 / ut-docs#1911: the Items-slot twin, same read-once-then-
		// on-reload lifecycle.
		ItemsAmendments: common.BuildItemsAmendments(pm),
		// ADR-0088 Decision J / ut-docs#1912: the rail-slot twin, same
		// lifecycle; handed to httpx just below so nav.html can read it.
		RailAmendments: common.BuildRailAmendments(pm),
		// ADR-0088 / ut-docs#1913: the fourth twin, for the /settings
		// sidebar. Same read-once-then-on-reload lifecycle as the three
		// above — independent review of this same card found this line
		// missing on its first pass: without it, a `layout` plugin's
		// Settings-slot amendment stayed silently inert until SOME other
		// change happened to trigger ReloadPlugins (e.g. a shop_type
		// switch), because ReloadPlugins is this field's only OTHER
		// assignment site and boot only calls it conditionally
		// (ut-docs#2006's "skip a genuine no-op reload" optimization).
		SettingsAmendments: common.BuildSettingsAmendments(pm),
		Engine:             engine,
		KioskEngine:        kioskEngine,
		SelfOrderSessions:  selfOrderSessions,
		BtnStore:           btnStore,
		CatalogRepo:        catalogRepo,
		AuthSvc:            authSvc,
		// Order-status pub/sub (ut-docs#526): one instance for the process —
		// the one-tap endpoint publishes, future KDS/pager surfaces subscribe.
		OrderStatus: pos.NewOrderStatusBroadcaster(),
		// Pairing-queue push (ut-docs#2743): payload-free nudge, capped streams.
		PairingPush: pairingpush.New(pairingStreamCap),
		WindowCtl:   windowCtl,
		Shell:       shellChannel,
	}
	// ut-docs#6154: the Pi kiosk's cached `lpstat` probe (never on other tills).
	if isPiKioskAppliance(windowCtl) {
		sp := print.NewCachedProber(print.LpstatProber{}, 60*time.Second)
		dp.SystemPrinters = sp
		go func() { // warm-up; lpstat absent → instant
			defer logging.RecoverAndLog("pages.init.printProbe")
			sp.Refresh(context.Background())
		}()
	}
	// ADR-0088 Decision J / ut-docs#1912: nav.html is a shared partial with
	// no per-page data of its own, so its railEntries template func reads
	// the rail-slot amendments through this PluginMu-locked accessor rather
	// than a page handler threading them in — internal/httpx can't import
	// common (common imports httpx), so the accessor is handed over here.
	httpx.InitRailAmendments(dp.RailAmendmentsSnapshot)
	// ut-docs#3079: the rail's VisibleIf entries (Stock) and base.html's
	// `allowed` status-bar links are evaluated per request against the same
	// menuPredicates the /menu grid uses — so a cashier sees neither.
	httpx.InitRailVisibility(menuPredicateChecker(dp))
	httpx.InitOfficeNav(func(r *http.Request) *httpx.OfficeNav { return officeNav(dp, r) })
	// ut-docs#3180 6a: settingNoticeKey (no ctx) asks "is this the AI provider?" through this DB.
	setAIProviderDB(dp.Db)
	// ut-docs#4370: translate mode (ADR-0160 §7) — the T helper tags
	// strings with their keys only for a request translateModeActive allows.
	httpx.InitTranslateMode(func(r *http.Request) bool { return translateModeActive(dp, r) })
	// ut-docs#3735: <body data-window-toggle> (F11 window toggle) per request.
	httpx.InitWindowToggle(func(r *http.Request) bool { return windowToggleOffered(dp, r) })
	// ut-docs#6154: a Pi kiosk with no OS print destination never opens the
	// browser's PDF-only print dialog. Live per-request check; no probe or
	// exec on any other till.
	httpx.InitBrowserPrint(func(r *http.Request) bool { return browserPrintOff(dp, r) })
	// ut-docs#3091: record this till's running version (and when it first
	// ran it) and publish whether the after-update "what's new" chip shows.
	recordRunningVersion(ctx, dp.Settings, releasenotes.Builtin(), buildinfo.Version, time.Now())
	// ADR-0193 (ut-docs#6384): the notification centre API, and its dark
	// switch (default off: the till behaves exactly as before).
	initNotifications(ctx, dp)

	// ADR-0190 (ut-docs#6332): the salon layout plugin earlier builds
	// installed for every service shop is gone — the service template carries
	// its layout. Remove a leftover copy once, then build the template
	// amendments for the shop's type (a plugin reload already does).
	// Never without the templates: a failed template load must not also take
	// the salon layout away from a service shop (nothing would replay it).
	// A till that joined a main till after setup seeds its own per-till
	// template keys (theme); the wizard never ran on it (ut-docs#6347).
	seedJoinedTillTemplate(ctx, dp)
	if shopTemplates != nil && removeRetiredLayoutPlugins(ctx, db, dp.Settings) {
		if err := dp.ReloadPlugins(ctx); err != nil {
			log.Warnf("boot: could not reload plugins after removing the retired layout plugin: %v", err)
		}
	} else {
		dp.ReloadTemplate(ctx)
	}

	// Boot-time release-all (ut-docs#1712), then boot re-claim (ut-docs#1704)
	// — two steps sharing one list of this till's currently-held orders,
	// fetched once here. Order matters: release-all must run BEFORE
	// re-claim, not after (see release-all's own comment for why the
	// reverse ordering was tried and rejected).
	//
	// Release-all tells the primary to drop every claim this till owns
	// EXCEPT the tables in keepTableIDs (this till's own held orders,
	// computed below), clearing whatever a crashed LIVE (not-yet-held)
	// basket left behind on a table nobody — including this same till —
	// ever revisits again. Without it, that claim sits orphaned on the
	// primary forever: ClaimTableForTill's staleness check only ever runs
	// when someone attempts a NEW claim on that SAME table, and this till
	// looks "online" again the moment it talks to the primary about
	// anything at all (tills.last_seen_at) — so the staleness disjunct
	// never fires (independent review of ut-docs#1703/#1704, finding 7,
	// the recommended follow-up left for this card).
	//
	// keepTableIDs is NOT optional here — a held order's table_claims row
	// survives a restart BY DESIGN (ut-docs#1704: it's the only signal that
	// makes a parked order's occupancy visible cross-till) and must never
	// be wiped just because release-all can't otherwise tell it apart from
	// a genuine live-basket orphan. An earlier version of this call omitted
	// the keep list and relied on the re-claim loop below to restore a held
	// order's claim from nothing afterward; independent review (2026-09-07)
	// found that turns a durable, self-healing row into a delete-then-
	// restore-over-the-network window with no rollback (see
	// POSRepo.ReleaseAllTableClaimsForTill's doc comment for the full
	// failure scenario this closes). Best-effort and non-fatal, same
	// offline-first stance as every other step here:
	// releaseAllTableClaimsOnPrimary already logs its own failure reason
	// internally (not a replica, or any network/timeout/non-200/
	// malformed-body failure) — there is nothing further to do locally on
	// failure, since the local mirror was already cleared by
	// ClearLocalTableClaims above regardless of whether the primary is
	// reachable.
	//
	// Boot re-claim (ut-docs#1704, independent review 2026-09-07): with
	// release-all now keep-list-scoped, a held order's PRIMARY-side claim
	// never actually left in the first place — this loop's job is the
	// refresh/self-heal it always was, not a from-nothing restore. The
	// sweep further above (ClearLocalTableClaims) unconditionally wipes
	// every till_id='' row, which is correct for an abandoned live-basket
	// pick (that sweep's whole point) but wrong for a held order's: its
	// held_sales row survives the restart on purpose (durability, not a
	// leftover — see that sweep's own comment), yet nothing re-created its
	// LOCAL table_claims mirror. Re-claiming restores this till's own local
	// row and re-affirms the primary's (refreshing claimed_at, and
	// self-healing the rare case where release-all's own primary round-trip
	// raced something else). Best-effort and non-fatal — logged, never
	// blocks boot, same offline-first stance as the sweep above; a failed
	// re-claim here just means this table's cross-till visibility stays
	// wrong until the next restart or a manual Free-table, not that the
	// till fails to start.
	// A held-sales list failure skips BOTH steps below, not just re-claim:
	// without the list, release-all cannot build a keep list, and calling
	// it with an empty one would wipe a held order's claim exactly like the
	// unconditional version this diff replaced — failing closed here (skip
	// release-all rather than guess an empty keep list) is what keeps that
	// guarantee intact even on this rare error path.
	if held, err := data.NewHeldSalesRepo(db).List(ctx); err != nil {
		log.Errorf("boot release-all/re-claim: list held sales: %v", err)
	} else {
		keepTableIDs := make([]string, 0, len(held))
		for _, h := range held {
			if h.TableID != "" {
				keepTableIDs = append(keepTableIDs, h.TableID)
			}
		}
		_ = releaseAllTableClaimsOnPrimary(ctx, dp, tableClaimProxyClient, keepTableIDs)

		reaffirmHeldOrderTableClaims(ctx, dp, data.NewPOSRepo(db), held, "boot re-claim", true)
	}

	// Register routes
	registerStatic(mux)
	registerIndex(mux, dp)
	registerDesigner(mux, dp)
	registerSettings(mux, dp)
	registerThemes(mux, dp)
	registerThemeSync(mux, dp) // ut-docs#2343: base.html's every-30s theme-sync poll
	registerPluginIcons(mux)
	registerPluginFonts(mux, dp) // language-bundle fonts (ADR-0160 §8, ut-docs#4374)
	registerPluginsPage(mux, dp)
	registerPluginAPI(mux, dp)
	registerPluginPages(mux, dp)
	registerButtonsAPI(mux, dp)
	registerDesignerCategoriesAPI(mux, dp) // Designer category CRUD (ut-docs#2174)
	registerPOSAPI(mux, dp)
	registerNoSaleAPI(mux, dp)       // "No sale" drawer open (ut-docs#2558)
	registerVoucherAPI(mux, dp)      // voucher liability balance query (ut-docs#1008)
	registerFiscalAPI(mux, dp)       // German TSE hard-gate owner override (ADR-0048)
	registerPOSModifiersAPI(mux, dp) // item customization step, ADR-0020
	registerAICutout(mux, dp)        // background removal for tile photos (ut-docs#3126)
	registerCutoutTile(mux, dp)      // squares a built-in (in-browser) cut-out (ut-docs#4137)
	registerPluginIdentify(mux, dp)  // catalog.identify camera seam (ADR-0121 §7, ut-docs#3873)
	registerPrintAPI(mux, dp)
	registerKitchenPrintAPI(mux, dp)
	registerBackupAPI(mux, dp)
	registerOffsiteBackup(mux, dp)  // off-site encrypted backup: card + restore page (ut-docs#5066)
	registerEntitlementAPI(mux, dp) // ADR-0060 read surface: cached plan + effective plan (ut-docs#2547)
	registerSubscriptionUI(mux, dp) // status-bar subscription chip (ut-docs#2569)
	registerDataAPI(mux, dp)
	registerEODAPI(mux, dp)
	registerReportArchiveAPI(mux, dp) // ADR-0040 card 1: report retention mode + archive export
	registerImport(mux, dp)
	registerVoucherImport(mux, dp) // opening voucher-balance CSV import (ut-docs#1834)
	registerCustomers(mux, dp)     // Customers page: list, detail, visits, notes (ut-docs#7946)
	registerVouchers(mux, dp)      // Gift vouchers page: list/history/export + the import form (ut-docs#4251)
	registerReceiptDesigner(mux, dp)
	registerPluginSettings(mux, dp)
	registerTaxCodes(mux, dp) // ut-docs#259: tax-code management UI
	enrolTokens := registerSyncAPI(mux, dp)
	registerPairingAPI(mux, dp, authSvc, enrolTokens) // ADR-0033 part 2/3
	registerDiscoveryAPI(mux, dp)                     // ADR-0033 part 1/3
	registerPairingJoinAPI(mux, dp, bgCtx, wg)        // ADR-0033 part 3/3 (replica side)
	registerPendingPairingsUI(mux, dp)                // ADR-0033 part 3/3 (primary side)
	registerReaderManagement(mux, dp)                 // phone card readers: pair requests, list, rename, revoke (ut-docs#6538)
	registerJoinNoticeUI(mux, dp)                     // ADR-0033 amendment: standalone till offers to join a found main till (ut-docs#2721)
	registerShopNameNoticeUI(mux, dp)                 // ut-docs#3114: "Name your shop" banner while store.name is a placeholder
	registerNameShop(mux, dp)                         // ut-docs#4391: ask a manager on an unnamed main till for the shop/till name
	registerNightUpdateAsk(mux, dp)                   // ut-docs#9054: Android asks once for what a night update needs
	registerNoticeRead(mux, dp)                       // ut-docs#7716: the "notice read" screen, its tick and reminder banner
	registerTermsNotice(mux, dp)                      // ADR-0289: the terms change notice page and its two buttons
	registerReplacedBanner(mux, dp)                   // ut-docs#5058: "Replaced by <name>" banner on a replaced main till
	registerNextStepsUI(mux, dp)                      // ut-docs#5058 UT-3: dismiss the "Next steps" card after a cloud setup
	registerMoveApproval(mux, dp)                     // ut-docs#5127 UT-1b: approve or decline a move into another shop
	registerSyncSales(mux, dp)
	registerSyncSalesMirror(mux, dp)    // ut-docs#5074: the read-only sales copy's feed, main-till side (ships dark)
	registerSyncPeerCloses(mux, dp)     // ut-docs#5074 M7: additional tills' own day closes for the copy
	registerSalesMirrorStatus(mux, dp)  // ut-docs#5074: this till's copy status (manager)
	registerSalesMirrorUI(mux, dp)      // ut-docs#5074 M5: the Tills page's sales-copy card
	registerSyncNoSales(mux, dp)        // ut-docs#3562: replica no-sale opens (LAN sync D3)
	registerSyncOrderNo(mux, dp)        // ADR-0259: shared order-number sequence, main-till issuer
	registerSyncItemPhotos(mux, dp)     // owner 2026-12-13: item photos taken on an additional till
	registerSyncPluginRecords(mux, dp)  // ut-docs#3697: replica plugin records (plugin-records channel)
	registerSyncClearedBaskets(mux, dp) // ut-docs#4711: replica cleared baskets (LAN sync D3)
	registerSyncShrinkageStock(mux, dp) // owner 2026-12-20: replica comp/waste stock removals (LAN sync D3)
	registerSyncOrders(mux, dp)         // cross-till orders board, primary side (ut-docs#1350)
	registerSyncReceipts(mux, dp)       // ut-docs#3707: main till's today receipts for a replica (default off)
	registerSyncTables(mux, dp)         // cross-till table occupancy, read-only, primary side (ut-docs#1392)
	registerSyncTablesClaim(mux, dp)    // cross-till table-claim write-through, primary side (ut-docs#1703)
	registerSyncVouchers(mux, dp)       // cross-till voucher lookup + redemption write-through, primary side (ut-docs#1668)
	registerSyncHeldSales(mux, dp)      // cross-till held-sale (open order) write-through + list, primary side (ADR-0093, ut-docs#1920)
	registerSyncUsers(mux, dp)          // additional-till user/PIN write-through, main-till side (ADR-0115 §1, ut-docs#2755)
	registerSyncDirectiveKey(mux, dp)   // main till's directive public key for sealed PINs (ut-docs#7417)
	// ut-docs#2791: built here (it only closes over dp/i18n) so the
	// settings write-through re-derives this till's cached globals exactly
	// like a LAN pull or cloud directive does; StartSyncPull/StartCloudSync
	// below take the same hook.
	rederiveSettings := newRederiveSettings(bgCtx, dp, authDisabled, i18n)
	registerSyncSettings(mux, dp, rederiveSettings) // additional-till shop-wide settings write-through, main-till side (ut-docs#2791)
	dp.MainTillUnreachable = func(ctx context.Context) bool {
		return tillFollowsMain(ctx, dp) && replicaLinkView(ctx, dp).mainTillGone()
	}
	wireThemeAvailable(dp)       // personal theme validity for ResolvedTheme (ut-docs#3440)
	registerSyncCatalog(mux, dp) // additional-till catalogue write-through, main-till side (ut-docs#2817); dispatches into the catalogue handlers on this same mux
	syncAdminRepo := registerSyncAdmin(mux, dp)
	// ADR-0114 (ut-docs#2734): the main-till link. Set before the server
	// accepts requests; the revoke handler and every NudgeLink change point
	// read dp.Link at request time.
	dp.Link = newSyncLinkHub(dp, fleetlink.DefaultConfig(), syncAdminRepo)
	// ut-docs#6538 phase 2: an additional till's relay to its main's phones.
	// Built before wireReaderLink, which binds it; it reads dp.LinkClient (set
	// below) when it is used, and offers nothing without a pinned link.
	dp.RelayReaders = readerlink.NewRelayClient(func() readerlink.RelayConn {
		if dp.LinkClient == nil {
			return nil
		}
		if p := dp.LinkClient.Link(); p != nil {
			return p
		}
		return nil
	}, nil)
	wireReaderLink(dp) // ut-docs#6538 R1b: paired phone card readers ride the same hub (dark behind card_readers.phone_pairing)
	// Always built: a till becomes a main till without restarting (a replica
	// refuses the pending-link route before it is used).
	dp.PendingLinks = fleetlink.NewPendingHub(fleetlink.DefaultConfig())
	registerSyncLink(mux, dp)
	registerSyncCloudDevice(mux, dp) // replica's own cloud device identity, main-till side (ut-docs#2730)
	registerSyncAssets(mux, dp)
	registerSyncQuarantinePage(mux, dp) // ut-docs#1133: quarantined LAN-sync journal entries, primary-only admin panel (ADR-0065 follow-up)
	registerPrimaryProof(mux, dp)       // main till answers a moved-till challenge (ut-docs#2722)
	registerSyncBearerRotate(mux, dp)   // a replica swaps its LAN sync bearer, main-till side (ut-docs#5198)
	registerMainTillStatus(mux, dp)     // replica's main-till connectivity chip (ut-docs#2722, #2742)
	registerCloudAuthChip(mux, dp)      // refused cloud credential chip (ADR-0116 D6, ut-docs#3524)
	registerTestShopChip(mux, dp)       // TEST shop chip (ADR-0204)
	registerCloudSyncChip(mux, dp)      // last cloud sync chip + Sync now (ut-docs#6977)
	registerHealCheckAgain(mux, dp)     // deleted-shop "Check again" (ut-docs#2630)
	registerTaxAutoInstallChip(mux, dp) // automatic tax plugin install status (ADR-0172 §5, ut-docs#6287)
	registerDiskSpaceChip(mux, dp)      // low-disk chip for managers (ut-docs#3121)
	registerItemGallery(mux, dp)        // read-only picture gallery viewer, any signed-in operator (ut-docs#7101)
	registerBackupCopyChip(mux, dp)     // copy-a-backup-off reminder (ut-docs#5071)
	registerShopCurrencyChip(mux, dp)   // shop currency differs, for managers (ut-docs#4539)
	registerReportArchiveChip(mux, dp)  // refused report upload chip (ADR-0147, ut-docs#574)
	registerRefdataLookup(mux, dp)      // address form suggestions from the downloaded packs
	registerRefdataChip(mux, dp)        // "Updating address data" while reference packs download
	registerCatalogSyncChip(mux, dp)    // "N offline changes replaced" chip + dismiss (ADR-0162 §5, ut-docs#7452)
	registerTillsTabs(mux, dp)          // the one Tills & devices page: tab fragments, stale removal (ut-docs#7057)
	registerTillRole(mux, dp)           // till role change, Tills page + joined till's own report (ut-docs#2781)
	registerTillUpdateNow(mux, dp)      // Tills page "Update now" over the main-till link (ut-docs#2945)
	registerTillRotateTLSKey(mux, dp)   // Tills page "Change network key" (ut-docs#4423)
	// ut-docs#3095: the status-bar light's cloud reachability. Probes run
	// lazily on /ui/net-status polls, each bounded by netreach's 5 s
	// timeout and cancelled by bgCtx on shutdown.
	dp.NetReach = netreach.New(netreach.Options{Endpoint: cfg.Marketplace.EndpointURL, Ctx: bgCtx})
	// No-internet chip incident: bug-report bundles carry the last probe's
	// failure code (cached read, never a probe).
	issuereport.NetReachReason = func() string {
		r, _ := dp.NetReach.LastFailure() // cleared by a successful probe
		return r
	}
	// ut-docs#8118: bug-report bundles carry the last manager restart (time,
	// mechanism, never the approver). Bounded so a save never waits on it.
	restartRepo := data.NewPOSRepo(db)
	issuereport.LastRestartLookup = func(since time.Time) (issuereport.Restart, bool, error) {
		ctx, cancel := context.WithTimeout(bgCtx, 2*time.Second)
		defer cancel()
		tr, ok, err := restartRepo.LastTillRestartSince(ctx, since)
		return issuereport.Restart{At: tr.At, Mechanism: tr.Mechanism, Platform: tr.Platform}, ok, err
	}
	// ut-docs#8773: the names and voucher numbers a report's log lines must
	// not carry. Bounded for the same reason.
	issuereport.PrivateValuesLookup = func(text string) (issuereport.PrivateValues, error) {
		ctx, cancel := context.WithTimeout(bgCtx, 2*time.Second)
		defer cancel()
		return reportPrivateValues(ctx, dp, text)
	}
	// ut-docs#3137: per-signer backend probes for the fiscal known-offline
	// check; a short TTL, since a false skip costs a signature (ADR-0056).
	// The client dials direct like plugin egress (no environment proxy, no
	// redirect follow), so the probe sees what the signer's request would.
	// Refresh keeps held hosts fresh between sales.
	dp.SignerReach = netreach.NewSet(netreach.SetOptions{Ctx: bgCtx, Client: signerProbeClient(), TTL: 30 * time.Second, Timeout: 3 * time.Second, Path: "/", DownOnly: true})
	netaccess.StartService("signer backend probe refresh", func() {
		go func() {
			defer logging.RecoverAndLog("netreach.signer-refresh")
			dp.SignerReach.RunRefresh(bgCtx, 10*time.Second)
		}()
	})
	registerNetStatus(mux, dp)
	dp.PrimaryWatch = discovery.NewPrimaryWatch(dp.Settings, discovery.Browse)
	// ut-docs#2774: when mDNS finds nothing, ask the cloud where the main
	// till is — a candidate for the same proof, never a shortcut.
	dp.PrimaryWatch.SetCloudLookup(discovery.NewCloudLookup(primaryWatchCloudCredentials(dp)))
	// ut-docs#2721: a standalone till's look for a main till to join. No
	// ticker of its own — the LAN sync pull loop (StartSyncPull, every 30s
	// on every till) ticks it while sync.primary_url is empty.
	dp.JoinWatch = discovery.NewJoinWatch(dp.Settings, discovery.Browse)
	// ADR-0114 (ut-docs#2735): this till's side of the main-till link. Built
	// before StartSyncPull, which reads its link state for the polling floor.
	dp.LinkClient = newSyncLinkClient(dp, fleetlink.DefaultClientOptions())
	// ADR-0117 (ut-docs#2824): the main till's cloud link. Set before the
	// server accepts requests; the sale path reads dp.CloudLink.
	dp.CloudSyncNow = make(chan struct{}, 1)
	dp.OrderTrackingNow = make(chan struct{}, 1)
	// ADR-0200 (ut-docs#6559): once the background loop has registered this
	// till, open the operator check-in window so the cloud sees its device
	// report at once (ADR-0148 section 2), like every other registration.
	enroll.SetRegisteredHook(func() { requestOperatorCheckin(dp, operatorCheckinWindow) })
	dp.CloudLink = newCloudLinkClient(dp)
	// ut-docs#3049: the payment broker (iOS Tap to Pay, later the plugin
	// host fn #6455) reaches the cloud with the live enrolment.
	wirePayBroker(dp.Cfg)
	wireCloudRecords(dp)    // cloud_snapshot_put gate (ut-docs#8637)
	wireProviderConnect(dp) // payment_connect host function: core's side of a provider's connect flow
	wireCredentialGate(dp)  // ADR-0260: only a main or standalone till may hold a provider app token; provider ids come from the installed payment plugins
	wireTapProviders(dp)    // owner 2026-12-16: the device tap allow-list is the active plugins' declared tap providers
	bootWireProviderSource(dp)
	wirePayAttempts(db) // ut-docs#6455: native session_create must equal core's attempt row
	// ADR-0260 amendment 2b C.6: an app shop's token is refreshed at half life; joined by app.Run's drain.
	netaccess.StartService("card access token prefetch", func() { startTokenPrefetch(bgCtx, dp, wg) })
	// Network services start through netaccess.StartService, which skips them
	// on the public demo till (ADR-0113 §1.6, ut-docs#2795); the local loops
	// (EOD, sweeps, reconciles) and the main till's inbound link hub always run.
	netaccess.StartService("LAN sync push", func() { StartSyncPush(bgCtx, dp, wg) })                                  // replica journal loop (ADR-0011 D3); joined by app.Run's drain
	StartSyncLink(bgCtx, dp, wg, syncAdminRepo)                                                                       // main-till link: admin-change watch + bye on shutdown (ADR-0114); joined by app.Run's drain
	netaccess.StartService("LAN sync pull", func() { StartSyncPull(bgCtx, dp, rederiveSettings, wg) })                // joined by app.Run's drain
	dp.SalesMirrorPullNow = make(chan struct{}, 1)                                                                    // before the link client, which kicks it (M4)
	netaccess.StartService("sales mirror pull", func() { StartSalesMirrorPull(bgCtx, dp, wg) })                       // ut-docs#5074: the additional till's read-only sales copy; idle while off; joined by app.Run's drain
	netaccess.StartService("main-till link client", func() { StartSyncLinkClient(bgCtx, dp, wg) })                    // replica side of the main-till link (ADR-0114); joined by app.Run's drain
	netaccess.StartService("held-order table-claim re-affirm", func() { StartHeldOrderClaimReaffirm(bgCtx, dp, wg) }) // periodic held-order table-claim re-affirm (ut-docs#1724); joined by app.Run's drain
	StartSelfOrderSessionSweep(bgCtx, dp, wg)                                                                         // evict idle table-QR self-order sessions (ADR-0103 D5, ut-docs#2261); joined by app.Run's drain
	StartTemplateStateReconcile(bgCtx, dp, wg)                                                                        // template layout follows a pulled/remote shop_type or ledger (ut-docs#2793, ADR-0190); joined by app.Run's drain
	netaccess.StartService("cloud credential self-heal", func() { StartCredHeal(bgCtx, dp, wg) })                     // ADR-0222: a dead cloud credential is recovered by proving the approval key; joined by app.Run's drain
	StartDeliveryTickets(bgCtx, dp, wg)                                                                               // ut-docs#6988 T2: delivery kitchen tickets on accept/confirm and at a scheduled start, on the till's own clock; before cloud sync, whose hook nudges it; joined by app.Run's drain
	StartGalleryFetch(bgCtx, dp, wg)                                                                                  // ut-docs#7101: extra gallery pictures downloaded in the background, bounded; joined by app.Run's drain
	netaccess.StartService("cloud sync", func() { StartCloudSync(bgCtx, dp, rederiveSettings, wg) })                  // ADR-0018 cloud heartbeat + directives; joined by app.Run's drain
	netaccess.StartService("cloud link", func() { StartCloudLink(bgCtx, dp, wg) })                                    // ADR-0117 main-till cloud link on the realtime tier; joined by app.Run's drain
	netaccess.StartService("stock upload", func() { cloudsync.StartStockUpload(bgCtx, dp.Cfg, dp.Db, wg) })           // ADR-0169 §8 main-till on-hand upload to the cloud's stock mirror, realtime tier (ut-docs#4763); joined by app.Run's drain
	StartSalesMirrorMaintenance(bgCtx, dp, wg)                                                                        // ut-docs#5074: prune the sales copy's change log; idle while the copy is off; joined by app.Run's drain
	dp.SalesMirrorNudgeNow = make(chan struct{}, 1)
	StartSalesMirrorNudge(bgCtx, dp, wg)                                                                         // ut-docs#5074 M4: nudge linked tills to pull the sales copy within a second; idle with no peer or the copy off; joined by app.Run's drain
	netaccess.StartService("fiscal export files", func() { StartFiscalExports(bgCtx, dp, wg) })                  // ut-docs#8977: the signing service's export files of each day closing, into the shop's cloud archive; joined by app.Run's drain
	StartEODScheduler(bgCtx, dp, wg)                                                                             // background Z-report (docs: G30); joined by app.Run's drain
	netaccess.StartService("auto-update scheduler", func() { StartAutoUpdateScheduler(bgCtx, dp, wg) })          // background unattended update (ut-docs#79); joined by app.Run's drain
	netaccess.StartService("plugin update scheduler", func() { StartPluginUpdateScheduler(bgCtx, dp, wg) })      // background installed-plugin update check + language-pack auto-apply (ut-docs#1953); joined by app.Run's drain
	netaccess.StartService("urgent payment plugin updates", func() { StartUrgentPluginUpdates(bgCtx, dp, wg) })  // ADR-0287: urgent fixes of our own payment plugins, only while the till is idle; joined by app.Run's drain
	StartFiscalSignReconcileSweep(bgCtx, dp, wg)                                                                 // periodic fiscal.sign.reconcile.ask sweep over backend-failure unsigned sales (ADR-0077 D3, ut-docs#1520); joined by app.Run's drain
	backfillRegionalLocaleFromCountry(ctx, dp)                                                                   // ut-docs#5751: unconfirmed same-language locale takes the country's region (en-US -> en-GB); before #1892's backfill and the base-plugin retry
	backfillLocaleConfirmedForDivergedPendingTills(ctx, dp)                                                      // ut-docs#1892: one-time backfill before any pending language install can silently override a pre-#1074 manual locale choice
	netaccess.StartService("base-plugin auto-install retry", func() { StartBasePluginRetry(bgCtx, dp, wg) })     // retry country base-plugin auto-install while offline (ut-docs#591); joined by app.Run's drain
	bootTSECredentialCheck(ctx, dp)                                                                              // ut-docs#7050: backfill the held-credential marker, then flag a restored main till whose TSE credential did not travel (no network; never blocks boot)
	closeStaleSigningOutageAtBoot(dp)                                                                            // reviewer 2026-12-11: an outage a restart left open is closed unless the owner's switch is off
	StartUnsignedSalesSender(bgCtx, dp, wg)                                                                      // owner decision 2026-12-11: background send of the unsigned-sales list; starts only with UNSIGNED_SALES_SEND_ENABLED, mode auto and a destination; joined by app.Run's drain
	StartSigningDevice(bgCtx, dp, wg)                                                                            // ADR-0229 hardware signing card: starts only with the build tag, DE_TSE_PROVIDER_CHOICE_ENABLED and the hardware provider all on; joined by app.Run's drain
	netaccess.StartService("TSE provisioning retry", func() { StartTSEProvisionRetry(bgCtx, dp, wg) })           // retry German TSE provisioning kickoff while offline (ADR-0053, ut-docs#802); joined by app.Run's drain
	netaccess.StartService("order-status stream bridge", func() { StartOrderStatusStreamBridge(bgCtx, dp, wg) }) // replica: hold the primary's order-status SSE stream open and republish locally (ADR-0079, ut-docs#1571); joined by app.Run's drain
	// ADR-0079: release every open order-status SSE stream (browser
	// EventSources, and on a primary the replicas' bridges) the instant
	// shutdown begins — server.Start's own Shutdown fires on this same
	// bgCtx.Done(), and would otherwise wait its full timeout on connections
	// that never end on their own. Joined by app.Run's drain.
	wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("pages.orderStatusClose")
		defer wg.Done()
		<-bgCtx.Done()
		dp.OrderStatus.Close()
		dp.PairingPush.Close() // ut-docs#2743: same release for the pairing-queue streams
	}()
	// ADR-0270 section 4 (ut-docs#8637): main-till upload of queued plugin
	// snapshots; joined by app.Run's drain.
	netaccess.StartService("plugin snapshot upload", func() { cloudsync.StartPluginSnapshotUpload(bgCtx, dp.Cfg, dp.Db, wg) })
	schedulePendingPairingExpiryNudges(bgCtx, dp) // ut-docs#2743: re-arm expiry nudges for requests already pending across a restart
	dropStaleFiscalSignRetryQueue(bgCtx, dp)      // one-time drop of the pre-1.4.0 re-sign queue — retry-signing removed (ADR-0056, ut-docs#839)
	registerInvoices(mux, dp)                     // VAT invoices + credit notes (G31)
	registerHoldAPI(mux, dp)
	registerOpenOrders(mux, dp)      // Open orders list page: every parked (held) order (ut-docs#1918)
	registerOpenOrdersBadge(mux, dp) // sale screen Open orders count badge (ut-docs#2702)
	registerSuggestions(mux, dp)
	registerTablePicker(mux, dp) // basket table-assignment picker (ut-docs#820, ADR-0054)
	registerInventoryAPI(mux, dp)
	registerInventoryPage(mux, dp)
	registerItemsPage(mux, dp) // Items section list (ut-docs#1897): the new top-level "Items" nav tile's destination
	registerShiftsAPI(mux, dp)
	registerShiftsPage(mux, dp)
	registerReportsPage(mux, dp)
	registerBackofficePage(mux, dp)        // manager dashboard (ADR-0018 back-office home)
	registerSelfOrder(mux, dp)             // self-order kiosk shell, auth-exempt (ADR-0020)
	wireKioskPinReady(dp)                  // ut-docs#8000: Android pins only when a manager PIN can unpin
	registerSelfOrderShop(mux, dp)         // kiosk browse/search/customize/cart, auth-exempt (ADR-0020 Phase 3)
	registerAuditPage(mux, dp)             // manager-only audit-trail browse/filter page
	registerChannelOrdersPage(mux, dp)     // manager-only read-only Online orders list (ADR-0169 §9, ut-docs#4768)
	registerDeliveryAPI(mux, dp)           // delivery order state-machine JSON API (ADR-0215, ut-docs#6581)
	registerOnlineOrders(mux, dp)          // website orders for pickup (ADR-0285, ut-docs#1418)
	registerDeliveryUI(mux, dp)            // delivery strip, board fragment, taps (ut-docs#7486)
	registerNotificationsSettings(mux, dp) // POST /api/settings/notifications: the dark switch of the notification centre (ADR-0193)
	registerNotificationsPages(mux, dp)    // the notification centre: page, bell, strip, toast (ADR-0193, ut-docs#6385)
	registerNoticesPages(mux, dp)          // notices from Universal Till/partners: bell, inbox, toast, critical strip (ADR-0176, ut-docs#5366)
	registerMyDisplayPage(mux, dp)         // per-operator theme + browsing mode (ut-docs#3440)
	registerIssueReportPage(mux, dp)       // manager-only "report an issue" capture (ADR-0022)
	registerMyReportsPage(mux, dp)         // manager-only sent-report tracking list (ut-docs#348)
	registerDiagnosticsSettings(mux, dp)   // diagnostic mode: nav chip, code redemption, local stop (ADR-0092, ut-docs#2169)
	emitDiagnosticsInventory(ctx, dp)      // no-op unless a session was restored above
	registerHelp(mux, dp)
	registerAbout(mux, dp)              // About screen: privacy, terms, licences, delete-account links on every channel (ut-docs#6402)
	setUpdateApplyBackground(bgCtx, wg) // the manual apply runs on the background context and drain (ut-docs#7799)
	registerUpdateAPI(mux, dp)
	registerMenu(mux, dp)
	// Onboarding: the simple "Start your cloud" page the Menu's first tile opens.
	registerCloudConnect(mux, dp, data.NewPOSRepo(db))
	registerRecentChanges(mux, dp, data.NewPOSRepo(dp.Db)) // ADR-0254: Settings > Recent changes
	registerMenuLayoutSettings(mux, dp)                    // ADR-0088 Decision D: the hidden-tiles findability surface
	registerAdmin(mux, dp)                                 // /admin tree page the Menu launcher's gated "Administration" tile opens (ut-docs#2008)
	wireCutoutOffer(dp)                                    // ut-docs#3127: before catalog.Register, which reads it per request
	catalog.Register(mux, dp)
	registerBasket(mux, dp)
	registerJournal(mux, dp)
	registerAgentProposals(mux, dp) // AI-agent confirm card routes (ADR-0153 Decision 3, ut-docs#2838)
	registerOrderStatus(mux, dp)    // order lifecycle status one-tap surface (ut-docs#526)
	registerHealth(mux)
	registerWindowState(mux, dp) // desktop shell reads this pre-login at launch (ut-docs#611)
	registerReloadReason(mux)    // ut-docs#2788: base.html reports why a whole page just reloaded
	registerExternalProxy(mux, dp)
	registerPluginStore(mux, dp) // Marketplace plugin store
	registerMarketplaceV1Stub(mux, dp)

	// Operator PIN login (docs: architecture/pos-auth.md). UT_AUTH=off is
	// the CI/dev-tooling escape hatch; a real till runs with auth on.
	registerAuth(mux, dp, authSvc)
	registerRefund(mux, dp)
	registerUsers(mux, dp, authSvc)
	registerPermissionSettings(mux, dp)  // super_admin-only role→action grant matrix editor (ut-docs#556)
	registerCardReaders(mux, dp)         // ut-docs#6566: per-till card reader registry: picker + manager page
	registerTapPay(mux, dp)              // ut-docs#6455: tap payment Check again + manager resolve
	registerReaderApp(mux, dp)           // ADR-0235: on-reader cancel + open-settings
	registerCardCancel(mux, dp)          // cashier Cancel while a plugin card reader waits for the card
	registerTapAttention(mux, dp)        // ut-docs#6795: tap attempts left open by a restart / New sale / park
	registerLegAttention(mux, dp)        // ut-docs#6653: payment legs needing attention: list, Retry, Resolve
	registerFiscalSignAttention(mux, dp) // ut-docs#7021: "Signed, no sale" list + Mark as handled
	registerLocations(mux, dp)
	registerRegisters(mux, dp)             // registers admin: create/rename/deactivate tills (ut-docs#651)
	registerFiscalRegisterDE(mux, dp)      // §146a Abs. 4 AO fiscal register (ut-docs#665)
	registerFiscalProviderConnect(mux, dp) // ADR-0226 amendment 2026-12-03: Connect screen for a cloud signing account (flag-gated; ut-docs#7296)
	registerFiscalUnsignedSales(mux, dp)   // owner decision 2026-12-11: unsigned-sales list, CSV/JSON export, optional send (send flag-gated, default OFF)
	registerFiscalProvider(mux, dp)        // ADR-0226 till slice: Settings > Fiscal / TSE provider (flag-gated, default OFF; ut-docs#7349)
	registerFiscalDeviceHardware(mux, dp)  // hardware signing card: status, setup wizard, unblock, export (flag-gated; ut-docs#7349)
	registerFiscalDeviceTR(mux, dp)        // Türkiye YN ÖKC fiscal-device status page (ut-docs#1280 core half)
	registerPromotions(mux, dp)            // promo-code admin: create/edit/deactivate/list (ut-docs#634)
	registerKitchenStations(mux, dp)       // kitchen station routing (ut-docs#516)
	registerKitchenDisplay(mux, dp)        // per-station kitchen display screen, HDMI-local (ut-docs#544)
	registerBluetoothDevices(mux, dp)      // in-POS Bluetooth HID pairing panel (ut-docs#76, ADR-0078)
	registerTables(mux, dp)                // table floor plan (ut-docs#814, ADR-0054)
	registerStaffPage(mux, dp)             // Settings > Staff: roster + "ask who did it" (ut-docs#7941)
	registerLineStaff(mux, dp)             // change the staff on a basket line (ut-docs#7941)
	registerItemAskStaff(mux, dp)          // item form: current "ask who did it" value (ut-docs#7941)
	registerCategories(mux, dp)            // categories admin (ut-docs#1898)
	registerCountrySettings(mux, dp)       // per-country defaults (ut-docs#659)
	registerTranslations(mux, dp, i18n)
	registerSetup(mux, dp, authSvc)
	termsFirst := registerTermsOpening(mux, dp) // ADR-0289: the terms to sign open the till
	// Report-only CSP (ut-docs#2913): the header and the /csp-report sink
	// exist only with UT_CSP_REPORT_ONLY on; off, the chain is unchanged.
	cspWrap := func(h http.Handler) http.Handler { return h }
	if cfg.CSPReportOnly {
		// The inventory is settings-tier data (page paths, script samples).
		registerCSPReport(mux, newCSPReportStore(cspReportMaxEntries), func(r *http.Request) bool {
			return canPerform(dp, r, "settings")
		})
		authSvc.EnableCSPReportSink()
		cspWrap = cspReportOnlyMiddleware
		log.Infof("UT_CSP_REPORT_ONLY on — sending Content-Security-Policy-Report-Only, collecting reports at /csp-report")
	}
	// Boosted navigation (ADR-0098) is addressed per response, innermost so
	// auth's own HX-Redirect for an expired session is untouched.
	// The action trail (ut-docs#7792) wraps mux directly: only there is r.Pattern set.
	// The switch gate (ADR-0287) sits next to them: only signed-in, allowed
	// requests reach it, so nobody outside can keep an update waiting.
	boosted := httpx.BoostedNavigation(catalogKickWrap(dp.SwitchGate.Middleware(actiontrail.Middleware(mux, trailSkip)), dp))
	// Public demo mode (ADR-0113, ut-docs#2687): the demo middleware is the
	// outermost handler inside recoverMiddleware, installed only in demo
	// mode — with demo off the chain is exactly what it always was.
	demoWrap := func(h http.Handler) http.Handler { return h }
	if cfg.Demo {
		demoWrap = func(h http.Handler) http.Handler { return newDemoMiddleware(h, mux, cfg.DemoToken) }
	}
	// LAN guard (ADR-0157, ut-docs#4261): outside demo and auth (only the CSP
	// header wrap and panic recovery sit outside it), so a caller on the shop network reaches only the till-to-till sync
	// surface and the guest pages — never the PIN screen. The public demo is
	// public by design and runs without it.
	lanWrap := func(h http.Handler) http.Handler { return h }
	if !cfg.Demo {
		allow, err := languard.ParseCIDRs(strings.Split(cfg.UIAllowCIDRs, ","))
		if err != nil {
			log.Errorf("%v — ignoring UT_UI_ALLOW_CIDRS; only this machine can open the till", err)
			allow = nil
		}
		lanWrap = func(h http.Handler) http.Handler { return languard.New(h, allow) }
	}
	// On-reader app (ADR-0235): every loopback request also needs the
	// per-process shell cookie. A pass-through on every other channel.
	lanInner := lanWrap
	lanWrap = func(h http.Handler) http.Handler { return shellguard.Middleware(lanInner(h)) }
	if authDisabled {
		log.Warnf("UT_AUTH=off — operator login disabled")
		return recoverMiddleware(cspWrap(lanWrap(demoWrap(termsFirst.gate(boosted))))), dp
	}
	// recoverMiddleware wraps auth.Middleware itself (ut-docs#1271), not just
	// mux, so a panic anywhere in the chain gets a clean response. The CSP
	// header wrap sits just inside it so login/setup pages, auth redirects
	// and recovered 500s all carry the header too.
	return recoverMiddleware(cspWrap(lanWrap(demoWrap(auth.Middleware(termsFirst.gate(nameShopGate(noticeReadGate(termsNoticeGate(boosted, dp), dp), dp)), authSvc))))), dp
}

// rederiveRetryWait is the first wait before a skipped settings re-derive
// is tried again; it doubles up to rederiveRetryMaxWait.
var (
	rederiveRetryWait    = 2 * time.Second
	rederiveRetryMaxWait = 30 * time.Second
)

// rederiveRetry runs a skipped settings re-derive again until one run has
// read the store (stale answers false), waiting 2 s, 4 s, 8 s, 16 s and
// then 30 s between tries. It belongs to the till's background work: its
// waits and its runs hang off bg, so it stops at shutdown and starts
// nothing after it.
//
// One retry at a time. "Is one running" and "is the state still behind"
// are read and changed together under mu: a re-derive that fails just as
// the retry sees "caught up" either finds the retry still running before
// that look, or starts a new one after it. There is no moment where the
// mark stays with nobody retrying.
type rederiveRetry struct {
	bg    context.Context
	stale func() bool                               // common.StateStale for this till's store
	run   func(context.Context)                     // the re-derive
	wait  func(context.Context, time.Duration) bool // waitOrDone; a test records the waits

	mu       sync.Mutex
	running  bool
	nextWait time.Duration // survives a recovered panic, so the waits keep growing
}

// start begins a retry unless one runs or the till is shutting down.
func (r *rederiveRetry) start() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running || r.bg.Err() != nil {
		return
	}
	r.running = true
	if r.nextWait <= 0 {
		r.nextWait = rederiveRetryWait
	}
	go func() {
		defer logging.RecoverAndLog("pages.rederiveRetry")
		r.loop()
	}()
}

// finished reports, and records in the same step, that the retry is over:
// the state is no longer behind the store, or the till is shutting down.
func (r *rederiveRetry) finished() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.bg.Err() == nil && r.stale() {
		return false
	}
	r.running = false
	r.nextWait = 0
	return true
}

func (r *rederiveRetry) loop() {
	clean := false
	defer func() {
		if clean {
			return
		}
		// A run panicked (the caller's RecoverAndLog logs it). The state is
		// still behind the store: let go and start again, with the next,
		// longer wait first.
		r.mu.Lock()
		r.running = false
		r.mu.Unlock()
		r.start()
	}()
	for !r.finished() {
		wait := r.nextWait
		if r.nextWait *= 2; r.nextWait > rederiveRetryMaxWait {
			r.nextWait = rederiveRetryMaxWait
		}
		if !r.wait(r.bg, wait) {
			// Shutdown cut the wait short: let go, run nothing more.
			r.mu.Lock()
			r.running = false
			r.mu.Unlock()
			break
		}
		if r.finished() {
			break
		}
		ctx, cancel := context.WithTimeout(r.bg, 15*time.Second)
		func() {
			defer cancel()
			r.run(ctx)
		}()
	}
	clean = true
}

// newRederiveSettings builds the shared settings re-derive: everything
// Init computed from settings, redone with the same moves the settings
// handlers make on a manual edit. Shared by the replica drift loop
// (ADR-0011 D2b), cloud set_setting directives (ADR-0018) and the main
// till's settings write-through endpoint (ut-docs#2791). Extracted
// from Init's body (review of ut-docs#1039, finding 9 / ut-docs#1058) so
// it is testable against a hand-built Deps: the drift path was reloading
// RuntimeState — WindowMode included — without ever telling the live shell
// channel, so a directive setting kiosk left the Settings page claiming
// kiosk with a shell attached while the window stayed put until the next
// restart. Everything it needs beyond Deps travels as explicit params.
func newRederiveSettings(bgCtx context.Context, dp *common.Deps, authDisabled bool, i18n *config.I18n) func(context.Context) {
	// A skipped re-derive is tried again by itself, on the till's background
	// context (it stops at shutdown).
	retry := &rederiveRetry{bg: bgCtx, wait: waitOrDone, stale: func() bool { return common.StateStale(dp.Settings) }}
	rederive := func(c context.Context) {
		// A read that fails (a cancelled context, a locked or faulty
		// database) must change nothing: the unchecked LoadState answered
		// every setting's default, so one failed re-derive put an RWF till
		// on the default currency ("£15.00" for 1500 francs, a typed 1500
		// stored as 150000) until the next healthy one. Same rule as
		// applyEngineConfig (ut-docs#3245): keep the last good state; the
		// next pull, directive or save re-derives.
		st, loadErr := common.LoadStateChecked(c, dp.Settings, dp.Cfg)
		if loadErr != nil {
			// The store may now hold values memory does not: marked, so a
			// state save cannot write the old values back over them
			// (common.SaveState), and tried again until one read succeeds.
			common.MarkStateStale(dp.Settings, true)
			logging.L().Errorf("settings re-derive skipped, the till keeps its current settings and tries again: %v", loadErr)
			retry.start()
			return
		}
		common.MarkStateStale(dp.Settings, false)
		applied := dp.UpdateState(func(s *common.RuntimeState) {
			// display.ui_scale is per-till; when unset keep the env-derived
			// value Init resolved instead of LoadState's zero.
			if st.UIScale <= 0 {
				st.UIScale = s.UIScale
			}
			*s = st
		})
		// ut-docs#2790: every cached process global, through the same
		// publisher boot uses — a replica drift pull or a cloud directive
		// must reach them all, not just the ones someone remembered to add
		// here (sale.order_type_prompt and the default locale were missed).
		publishCachedSettings(c, dp.Settings, applied, authDisabled)
		// A decision is in force by now, so this never fails: a fault or a
		// pull without the row keeps what is in force.
		if err := settleCurrencyDecimals(c, dp.Settings, dp.Db, applied.Currency); err != nil {
			logging.L().Errorf("currency decimals: %v", err)
		}
		// ut-docs#7716: a receipt written on another till arrives with the
		// settings; the quiet status-bar item must follow (one receipt stops
		// the reminder shop-wide). Never in the public demo.
		if dp.Cfg != nil && !dp.Cfg.Demo {
			noticeread.PublishPending(c, dp.Settings)
		}
		// In-place tax swap: replacing the engine (as the settings
		// handlers do) would empty the basket of a sale in progress.
		// Both engines: the kiosk's separate instance (ut-docs#449) must
		// see the same tax config or a kiosk checkout would silently
		// charge stale rates after a settings drift.
		// Read and compared inside applyEngineConfig's lock (ut-docs#3245).
		applyEngineConfig(c, dp)
		dp.AuthSvc.SetIdleLockMinutes(applied.IdleLockMinutes)
		if overrides, err := data.NewTranslationRepo(dp.Db).ListOverrides(c); err == nil {
			i18n.SetShopOverrides(overrides)
		}
		// Push the re-derived window mode onto the live shell channel
		// (review of ut-docs#1039, finding 9 / ut-docs#1058) — the same
		// move the window-mode settings handler makes via ApplyMode, so a
		// cloud set_setting directive or replica drift takes live effect
		// instead of waiting for a restart. Guarded by a Snapshot compare
		// rather than calling SetMode unconditionally: SetMode also closes
		// the one-shot server-restart adoption window (finding 7), and a
		// re-derive that changes nothing carries no operator intent — it
		// must not stop AdoptIfUntouched from keeping an escaped window
		// escaped across a crash/upgrade restart.
		if dp.Shell != nil {
			if cur, _ := dp.Shell.Snapshot(); cur != common.ClampWindowMode(applied.WindowMode) {
				dp.Shell.SetMode(applied.WindowMode)
			}
		}
		// The replica drift loop / cloud directives can rewrite
		// plugin_settings rows (sync_admin ApplyAdmin) without a plugin
		// reload — cached ".ask" answers must not survive that
		// (ut-docs#222 review finding).
		plugins.SharedBus(dp.Db).BumpGeneration()
		// menu.restored_keys is shop-wide (ut-docs#2999): a restore applied
		// from an additional till, or pulled from the main till, must reach
		// the cached Menu amendments, not only the settings row.
		dp.ReloadMenuAmendments(c)
	}
	retry.run = rederive
	return rederive
}

// publishCachedSettings republishes every process global derived from a
// settings row — the httpx template/RenderError caches that have no
// *common.Deps to read fresh from. Called by BOTH pages.Init at boot and
// newRederiveSettings after a LAN admin pull or cloud directive, so the two
// can't drift (ut-docs#2790: the re-derive once missed the order-type
// prompt and the default locale, leaving an additional till on its
// boot-time values until restart). TestCachedSettingsGlobals_AllPublishedByOneHelper
// fails if an httpx Init*/Set* global is added without landing here.
//
// display.mode and sale.order_type_prompt are deliberately NOT part of
// RuntimeState, so they are read straight from the store; a read error
// leaves the published value as it was rather than resetting it.
func publishCachedSettings(ctx context.Context, store *settings.Store, st common.RuntimeState, authDisabled bool) {
	httpx.InitCurrency(st.Currency)
	httpx.InitCurrencyDisplay(st.CurrencyDisplay) // ut-docs#5410
	httpx.InitCurrencyOwnSymbol(st.CurrencyOwnSymbol)
	// The shop's stored decimals decision for its currency
	// (currency_decimals_in_force.go); a read fault or a missing row keeps
	// what is in force, and settleCurrencyDecimals decides and stores it
	// where there is none yet.
	httpx.InitCurrencyDecimalsInForce(currencyDecimalsToPublish(ctx, store, st.Currency))
	// ut-docs#2362: RenderError's cached theme — a themed till must render
	// its error pages themed from the first request and after a theme sync.
	httpx.InitTheme(st.Theme)
	// ut-docs#861: the shop's default locale (store.locale). No-op on "".
	httpx.SetDefaultLocale(st.Locale)
	// ut-docs#2135: the persisted locale generation, so per-browser ut_lang
	// overrides retired on the main till stay retired here too.
	loadLocaleGeneration(ctx, store)
	// Per-till display.* values: re-publishing them from this till's own
	// store is a no-op after a sync (they never sync), but keeps one path.
	httpx.InitUIScale(st.UIScale)
	httpx.InitOSKMode(st.OSKMode)
	// ADR-0119 (ut-docs#2859): the visual effects level. Auto resolves to
	// the host detection, re-run here only when the hardware fingerprint
	// changed — local file reads, never the network.
	httpx.InitEffectsLevel(resolveEffectsLevel(ctx, store))
	httpx.InitZoomExtended(zoomExtendedSetting(ctx, store)) // ut-docs#7449, dark by default
	// ut-docs#2154: the display mode error_page.html's "Back to sale" link
	// needs.
	if mode, _, err := store.Get(ctx, "display.mode"); err == nil {
		httpx.InitDisplayMode(mode)
	} else {
		logging.L().Warnf("settings: read display.mode: %v", err)
	}
	// ut-docs#2282: the dine-in/takeaway prompt placement the sale screen's
	// JS reads (data-order-type-prompt-mode); "" (unset) falls back to top.
	if mode, _, err := store.Get(ctx, data.OrderTypePromptModeKey); err == nil {
		httpx.InitOrderTypePromptMode(mode)
	} else {
		logging.L().Warnf("settings: read %s: %v", data.OrderTypePromptModeKey, err)
	}
	// The cosmetic client idle timer is only published when the auth
	// middleware actually enforces sessions.
	if !authDisabled {
		httpx.InitIdleLock(st.IdleLockMinutes)
	}
}

// newWindowController picks Deps.WindowCtl (ut-docs#608/#611/#882/#883,
// ADR-0064 / ut-docs#1039). The Pi headless kiosk appliance and the desktop
// shell (macOS/Windows/Linux) are the two platforms wired to a real OS
// effect — GOOS gated for the kiosk case (not just the env check) so a
// manually-set UT_KIOSK=1 on macOS/Windows (touch-UI styling only, see
// httpx.InitKiosk in Init) never shells out to a `sudo systemctl` that
// doesn't exist there.
//
// The default — every non-Pi session, including a plain browser one — is
// ShellPollWindowController over the shell channel, NOT the old
// NoopWindowController (that default was the ut-docs#1039 field trap: on a
// .deb install the shell attaches to the already-running systemd service,
// no env handoff ever happens, and exit-to-os PIN-checked, audited, called
// a no-op and answered "Exited to OS." while the window stayed
// fullscreen-undecorated). The polled controller works identically in
// attach and spawn mode because all traffic is shell → server; whether the
// shell spawned this process no longer matters. When no shell is attached
// it reports so honestly (503 at the handler), and the window-state
// endpoint's fail-closed downgrade guarantees an unattended chrome-hiding
// preference can never seal a window. NoopWindowController itself is kept
// for bare-Deps tests — it is just no longer the production default.
//
// ut-docs#882's env-handed channel (UT_DESKTOP_CONTROL_ADDR, set only when
// unitill-desktop spawned this process) survives as the polled
// controller's fallback for a spawn-mode shell too old to poll — ADR-0064
// Decision 5. It is never set on the Pi kiosk path (no shell process
// exists there).
//
// Pi kiosk detection is UT_KIOSK=1 OR the kiosk unit file already being
// present (independent review, ut-docs#883): unitill-kiosk-setup.sh's own
// is_pi_appliance gate deliberately never re-runs on an upgrade, so a box
// already kiosked before ut-docs#883 landed has unitill-kiosk.service on
// disk without pos.env ever gaining UT_KIOSK=1. Env-only detection would
// leave that box silently on the wrong controller forever — the unit-file
// probe is what makes it instead attempt the real systemctl call and
// surface a clear "missing sudoers grant" error, which is that card's
// acceptance criteria's own named scenario. The kiosk branch wins last, as
// before.
//
// INVARIANT (review of ut-docs#1039, blocker 2): the shell channel is
// marked as the exit path — and GET /api/window-mode will serve
// chrome-hiding modes to a live poller — ONLY when this function wires
// ShellPollWindowController, whose constructor is the single place that
// marks it. On the kiosk branch the channel stays unmarked on purpose:
// nothing consumes it there (exit-to-os drives systemd), so a control=live
// GTK shell pointed at a kiosk-detected box must still be served "normal"
// — this detection is a sticky file-presence probe, the documented disable
// path leaves the unit file on disk, and the setup script runs on desktop
// images and non-Pi Debian boxes, so that combination is reachable in the
// field, not theoretical.
//
// Android (ut-docs#1254, review blocker 1): mobile.Start's gomobile-bind
// entry point runs this same Init on GOOS=="android", with no shell
// process, no UT_KIOSK, and no UT_DESKTOP_CONTROL_ADDR ever set — which
// used to fall all the way through to ShellPollWindowController with a nil
// fallback, exactly the topology TestAttachModeWindowControllerIsReal below
// pins as an honest ErrNoWindowControl/503. That's correct on the .deb
// desktop path this function was designed for, but wrong on Android: the
// PIN was already verified by the handler before WindowCtl.ExitToOS() is
// ever called, and MainActivity.KioskBridge's exitLockdown() unlock only
// fires when login.html/settings.html see a 2xx from that same call — so a
// 503 here didn't just fail to change a window, it silently broke the
// kiosk's only documented way out. Checked before the Pi branch (mutually
// exclusive GOOS values anyway, but explicit ordering keeps this immune to
// either branch's condition ever loosening).
func newWindowController(shell *common.ShellChannel, piKioskUnitPresent bool, goos string) common.WindowController {
	if goos == "android" {
		// Deliberately NOT shell.MarkExitPath() — same reasoning as the
		// kiosk branch below: nothing consumes the shell channel on this
		// platform (MainActivity's own WebView IS the window; there is no
		// separate GTK shell process to poll), so marking it would
		// incorrectly let GET /api/window-mode serve chrome-hiding modes to
		// a live poller that can never exist here.
		return common.AndroidNativeWindowController{}
	}
	if goos == "linux" && (os.Getenv("UT_KIOSK") == "1" || piKioskUnitPresent) {
		// Deliberately NOT shell.MarkExitPath() — see the invariant above.
		return common.NewKioskSystemdWindowController()
	}
	var fallback common.WindowController
	if hc, ok := common.NewHTTPWindowControllerFromEnv(); ok {
		fallback = hc
	}
	return common.NewShellPollWindowController(shell, fallback)
}
