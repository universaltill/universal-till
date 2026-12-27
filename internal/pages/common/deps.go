package common

import (
	"context"
	"database/sql"
	"github.com/universaltill/universal-till/internal/galleryfetch"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/bgremove"
	"github.com/universaltill/universal-till/internal/cloudlink"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/deliverytimer"
	"github.com/universaltill/universal-till/internal/discovery"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/netreach"
	"github.com/universaltill/universal-till/internal/notify"
	"github.com/universaltill/universal-till/internal/pairingpush"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/print"
	"github.com/universaltill/universal-till/internal/readerlink"
	"github.com/universaltill/universal-till/internal/settings"
	"github.com/universaltill/universal-till/internal/shoptemplate"
	"github.com/universaltill/universal-till/internal/switchgate"
	"github.com/universaltill/universal-till/internal/ui"
	"github.com/universaltill/universal-till/internal/uislot"
)

// StateMu guards Deps.State: settings handlers replace fields while every
// request renders from them. Readers use CurrentState(), writers UpdateState.
type Deps struct {
	StateMu sync.RWMutex

	// PluginMu serializes the plugin reload-and-rebuild sequence
	// (Pm.Reload + the Menu reassignment, together — see ReloadPlugins)
	// against every read of Menu/Pm.Installed/Pm.MenuPlugins (via
	// MenuSnapshot / InstalledPlugin / MenuPluginByKey below). Since
	// ut-docs#460 that sequence fires routinely from the replica
	// sync-pull goroutine every 30s, not just from HTTP handlers — an
	// RWMutex lets concurrent request handlers keep reading in parallel
	// while still serializing against the reload's writes. Pm.Reload
	// reassigns Installed AND MenuPlugins to fresh maps and repopulates
	// both key-by-key (see plugins.Manager.Reload) — an unlocked
	// concurrent read of EITHER isn't just stale data, it's a fatal
	// concurrent map access (ut-docs#478). Read call sites MUST go
	// through MenuSnapshot / InstalledPlugin / MenuPluginByKey, never
	// touch Menu/Pm.Installed/Pm.MenuPlugins directly — if Manager grows
	// another field reassigned inside Reload's critical section, it
	// needs the same treatment, not just the fields a report happened to
	// name.
	PluginMu sync.RWMutex

	// SwitchGate holds back changing requests for the few seconds a payment
	// plugin is replaced on an idle till (ADR-0287). nil = no such switch.
	SwitchGate *switchgate.Gate

	Cfg      *config.Config
	Pm       *plugins.Manager
	Db       *sql.DB
	Settings *settings.Store
	// PrimaryWatch tracks a replica's contact with its main till and
	// re-finds a main till that moved to a new address (ut-docs#2722).
	// Driven by the replica pull loop; read by the main-till status chip.
	// Nil in tests that don't exercise it — every reader must allow that.
	PrimaryWatch *discovery.PrimaryWatch
	// JoinWatch looks for a main till a STANDALONE till could join
	// (ut-docs#2721). Ticked by the same pull loop while sync.primary_url
	// is empty; read by GET /ui/join-notice. Nil-safe (demo mode, tests).
	JoinWatch *discovery.JoinWatch
	State     RuntimeState
	BaseMenu  []MenuItem
	Menu      []MenuItem
	// MenuAmendments are the Menu-slot amendments in force (ADR-0088):
	// every active `layout` plugin's, minus the entries the merchant
	// restored from Settings → Hidden menu tiles. Rebuilt beside Menu in
	// ReloadPlugins (and by ReloadMenuAmendments after a restore) under
	// PluginMu — read it only through MenuAmendmentsSnapshot
	// (guard-plugin-menu-read.sh enforces this, like Menu).
	MenuAmendments []uislot.Amendment
	// ItemsAmendments are the Items-slot amendments in force (ADR-0088,
	// ut-docs#1911) — MenuAmendments' twin for the /items rail. No restore
	// mechanism exists for this slot yet (unlike Menu's Settings → Hidden
	// menu tiles): a `layout` plugin hiding an Items row has no merchant-
	// facing way back today short of uninstalling the plugin — a known,
	// deliberately deferred gap (this card's demo only relabels, never
	// hides). Rebuilt beside MenuAmendments in ReloadPlugins under
	// PluginMu — read it only through ItemsAmendmentsSnapshot.
	ItemsAmendments []uislot.Amendment
	// RailAmendments are the rail-slot amendments in force (ADR-0088
	// Decision J, ut-docs#1912) — the third twin, for nav.html's primary
	// links. Same deferred-restore gap as ItemsAmendments (hide is refused
	// for this slot at install, so nothing needs restoring yet). Rebuilt
	// beside the other two in ReloadPlugins under PluginMu — read it only
	// through RailAmendmentsSnapshot, which pages.Init hands to
	// httpx.InitRailAmendments so nav.html's railEntries func reads it per
	// request under the lock.
	RailAmendments []uislot.Amendment
	// SettingsAmendments are the /settings sidebar-slot amendments in force
	// (ADR-0088, ut-docs#1913) — the fourth twin, for settings_page.go's own
	// nav resolution. Same deferred-restore gap as ItemsAmendments/
	// RailAmendments (hide is refused for this slot at install, so nothing
	// needs restoring yet). Rebuilt beside the other three in ReloadPlugins
	// under PluginMu — read it only through SettingsAmendmentsSnapshot.
	SettingsAmendments []uislot.Amendment
	// ShopTemplates is the loaded, catalog-validated shop-type template set
	// (ADR-0190); nil when it failed to load or in a bare test Deps, which
	// means no template for any shop (TemplateState).
	ShopTemplates *shoptemplate.Set
	// templateKey and templateAmends record the template state the four
	// slot amendment lists above were built for; both guarded by PluginMu.
	templateKey    string
	templateAmends map[string][]uislot.Amendment
	Engine         *pos.Service
	// KioskEngine is the self-order kiosk's own basket engine — deliberately
	// a SEPARATE instance from Engine (ut-docs#449): the kiosk surface is
	// auth-exempt and reachable by any LAN client, so it must never be able
	// to read or mutate the cashier's live sale (before the split, merely
	// landing on GET /self-order wiped the cashier's in-progress basket).
	KioskEngine *pos.Service
	// SelfOrderSessions holds one independent basket per table-bound
	// self-order guest session (ADR-0103, ut-docs#2261): a guest scanning a
	// table's QR on their own phone gets their own *pos.Service here, keyed
	// by the HttpOnly session cookie pages.selfOrderEngine reads, so several
	// tables can order concurrently instead of sharing KioskEngine's one
	// basket. KioskEngine itself stays the bare walk-up/physical-kiosk
	// basket (no ?table=), unchanged. Set once in pages.Init; handlers
	// nil-check it so bare-Deps tests stay valid (the manager's own methods
	// are nil-receiver-safe too).
	SelfOrderSessions *pos.SessionBasketManager
	BtnStore          *ui.ButtonStore
	CatalogRepo       *marketplace.CatalogRepository
	AuthSvc           *auth.Service
	// AI is the background-removal test seam (ut-docs#3126): nil in
	// production, where the cutout route resolves it per request from the
	// AI plugin's image settings or UT_AI_IMAGE_* env.
	AI *bgremove.Service
	// AICutoutOffered returns the engine this request's photo pickers offer
	// "Remove background" on — "service" | "builtin", "" for none
	// (ut-docs#3127, #4137): pages.aiCutoutOffered, wired by pages.Init for
	// the catalog subpackage (which cannot import pages). nil means "never
	// offer" — bare-Deps tests stay valid.
	AICutoutOffered func(r *http.Request) string
	// WindowCtl is the host-OS hook for the till's own window/process
	// (ut-docs#608 scaffold) — exiting kiosk/fullscreen to the OS desktop,
	// and applying a window-mode change. pages.Init wires the real
	// per-platform implementation (ShellPollWindowController by default
	// since ADR-0064, KioskSystemdWindowController on the Pi appliance);
	// handlers nil-check and fall back to NoopWindowController so
	// bare-Deps tests stay valid.
	WindowCtl WindowController

	// SystemPrinters reports whether this device's OS print system has a
	// destination (ut-docs#6154). Set only on the Pi kiosk appliance; nil
	// elsewhere = "unknown" = the browser's print dialog stays available.
	SystemPrinters interface{ State() print.DestState }

	// Shell is the server-authoritative live window-mode channel the
	// desktop shell long-polls via GET /api/window-mode?control=live
	// (ADR-0064, ut-docs#1039). Set once in pages.Init, seeded from the
	// persisted display.window_mode; ShellPollWindowController writes it,
	// the window-state endpoint serves it (downgrading chrome-hiding modes
	// for any client not holding a live control poll — the fail-closed
	// guarantee), and the Settings Display card reads Attached from it to
	// warn when no shell is holding the window. Nil-checked by readers so
	// bare-Deps tests stay valid.
	Shell *ShellChannel

	// SyncPushNow, when non-nil, nudges the replica journal-push loop
	// (pages.StartSyncPush) to run one push attempt immediately instead of
	// waiting for its next 30s tick (ut-docs#404, ADR-0036). Set once by
	// StartSyncPush at boot, before the server accepts requests; nil in
	// tests/paths that never start the loop. Capacity-1: one pending nudge
	// already covers any number of sales completed before the loop drains it.
	SyncPushNow chan struct{}

	// OrderStatus is the in-process pub/sub for order lifecycle status
	// changes (ut-docs#526): the one-tap status endpoint Publishes on every
	// APPLIED change (stale writes dropped by the conflict rule never
	// publish), and the future KDS/pager/customer-tracking surfaces
	// (#516/#517/#528/#527) Subscribe instead of polling the table. Set once
	// in pages.Init; handlers nil-check it so bare-Deps tests stay valid.
	OrderStatus *pos.OrderStatusBroadcaster

	// PairingPush is the payload-free "pending pairings changed" nudge behind
	// GET /api/pairings/stream (ut-docs#2743, ADR-0114 §2): published on
	// pairing create/approve/deny/expiry, so the manager's browser re-reads
	// the queue within ~1s instead of waiting for its 30s poll. Set once in
	// pages.Init; handlers nil-check it so bare-Deps tests stay valid.
	PairingPush *pairingpush.Broadcaster

	// Link is the main-till link hub (ADR-0114, ut-docs#2734): one
	// WebSocket per linked additional till, served by GET /api/sync/link.
	// Change points call NudgeLink; the hub coalesces nudges into per-peer
	// dirty flags, so a call is O(peers) and never blocks. Set once in
	// pages.Init before the server accepts requests; nil in bare-Deps tests.
	Link *fleetlink.Hub

	// ReaderPay is the remote collector for paired phone card readers
	// (ut-docs#6538 R1b): set with Link in pages.Init, nil without a hub.
	ReaderPay *readerlink.Service

	// RelayReaders is an additional till's view of the main's phone readers
	// and the relay to them (ut-docs#6538 phase 2, ADR-0198 amendment
	// 2026-11-25): a short-lived directory, never persisted. Set in
	// pages.Init; nil in bare-Deps tests. It offers nothing unless the till's
	// link to its main is pinned TLS and the main advertises reader_relay.
	RelayReaders *readerlink.RelayClient

	// PendingLinks holds the joining tills' pending links on the main till
	// (ADR-0114 §2 and its 2026-11-03 amendment, ut-docs#5297): one per
	// pending pair request, resolved by approve/deny, closed on expiry and
	// shutdown. Main till only (a replica refuses at the route). Set once in
	// pages.Init; nil in bare-Deps tests, and every user nil-checks it.
	PendingLinks *fleetlink.PendingHub

	// Notify is the notification centre's API (ADR-0193, ut-docs#6384):
	// producers raise through it and the centre's routes read it. Set once in
	// pages.Init; nil in bare-Deps tests, and every user nil-checks it.
	Notify notify.Notifier

	// LinkClient is this till's side of the main-till link when it is an
	// additional till (ADR-0114 §2–§4, ut-docs#2735): it dials the main
	// till only when advertised, kicks SyncPullNow on every `sync` nudge
	// and sets the pull loop's polling floor. Built once in pages.Init
	// (it idles on a main or standalone till); nil in bare-Deps tests.
	LinkClient *fleetlink.Client

	// CloudLink is the main till's cloud link (ADR-0117, ut-docs#2824): on
	// the realtime tier it holds one socket to the cloud and turns nudges
	// into check-in kicks (CloudSyncNow). Built once in pages.Init (it
	// idles on a replica or a periodic till); nil in bare-Deps tests —
	// its methods are nil-safe.
	CloudLink *cloudlink.Client

	// NetReach probes the cloud host's /healthz for the status-bar light
	// (ut-docs#3095): "No internet" when the network is up but the cloud
	// is not. Display-only. Built once in pages.Init; disabled on a
	// loopback/empty endpoint; nil in bare-Deps tests — its methods are
	// nil-safe.
	NetReach *netreach.Monitor

	// GalleryFetcher downloads the extra pictures of item galleries in the
	// background and keeps them in a disk budget (ut-docs#7101, ADR-0218).
	// Set on every till by StartGalleryFetch (a replica's loop idles: its files
	// arrive over the asset sync); nil in tests and before start-up.
	GalleryFetcher *galleryfetch.Fetcher

	// SignerReach probes each fiscal signer's backend host for the per-signer
	// known-offline check (ut-docs#3137): background, cached, never waited
	// on. nil in bare-Deps tests — nil-safe (every host reads Unknown).
	SignerReach *netreach.Set

	// CloudSyncNow asks the cloudsync loop for a check-in now
	// (cloudsync.Hooks.Kick). Capacity 1: kicks coalesce, and one that
	// arrives during a check-in runs exactly one more. Set once in
	// pages.Init.
	CloudSyncNow chan struct{}

	// OrderTrackingNow wakes the loop that sends changed orders to the
	// customer's status page (cloudsync.StartOrderTracking, ut-docs#4238).
	// Capacity 1: kicks coalesce. Set once in pages.Init; nil = no loop.
	OrderTrackingNow chan struct{}

	// DeliveryTickets is the delivery kitchen-ticket timer (ut-docs#6988 T2):
	// an applied channel order nudges it so an accepted order prints at once.
	// Set once in pages.Init before cloud sync starts; nil-safe (Nudge on nil
	// does nothing) in bare-Deps tests.
	DeliveryTickets *deliverytimer.Runner

	// heldGen counts held-sale (open order) changes this process has seen
	// or been told about (ut-docs#2858): every NudgeLink naming
	// ScopeHeldSales — a park, resume, move or delete here, or one a
	// linked till made through this main till — and every held_sales
	// nudge the link client receives from the main till. The sale screen's
	// hidden watcher polls HeldToken and re-fetches the Open orders badge
	// when it moves, so an order resolved on ANOTHER till clears this
	// till's badge within seconds. In memory only; zero value ready.
	heldGen atomic.Int64

	// mainContact is when this process last reached its main till
	// (ut-docs#2915): the in-memory twin of sync.last_contact_at, kept
	// with its monotonic reading so the link-status chip can order it
	// against the link's loss times across a wall-clock step. Nil until
	// the first contact since start.
	mainContact atomic.Pointer[time.Time]

	// tillsIdle is what each joined till last said about its own sales
	// (NoteTillIdle), by till id. In memory only: after a restart every till is
	// asked again. Zero value ready.
	tillsIdle sync.Map

	// SyncPullNow, when non-nil, asks the replica admin-pull loop
	// (pages.StartSyncPull) for one pull now — the link's nudge. Set once
	// by StartSyncPull at boot; capacity 1, so any number of nudges before
	// the loop drains it coalesce into one pull.
	SyncPullNow chan struct{}

	// SalesMirrorPullNow, when non-nil, asks the additional till's sales-copy
	// pull loop (pages.StartSalesMirrorPull, ut-docs#5074) for one pull now —
	// the link's sales_mirror nudge, or the link coming up. Capacity 1,
	// coalesced like SyncPullNow.
	SalesMirrorPullNow chan struct{}

	// SalesMirrorNudgeNow, when non-nil, wakes the main till's sales-copy
	// nudge watcher (pages.StartSalesMirrorNudge, ut-docs#5074 M4) at once:
	// the journal just applied another till's sales. Capacity 1, coalesced.
	SalesMirrorNudgeNow chan struct{}

	// AsyncWork tracks best-effort, fire-and-forget goroutines started
	// after a request already responded — printReceiptAsync (ut-docs#425)
	// is the first user: checkout must never block on a slow/absent
	// printer (offline-first), so it's dispatched via `go func()` with no
	// caller left holding a handle to it. That's correct for production,
	// but it means the goroutine can still be mid-flight (reading
	// Settings/writing an audit row through Db) after the request that
	// started it has already returned — a real, reproducible bug: a test
	// that closes Db and removes its TempDir right after the HTTP
	// response raced this goroutine's own DB access, intermittently
	// tripping "sql: database is closed" and (via t.TempDir()'s
	// RemoveAll racing SQLite's WAL sidecar files) "directory not empty"
	// on cleanup. Any such goroutine should `AsyncWork.Add(1)` before
	// starting and `defer AsyncWork.Done()`; a test that needs every
	// background effect to have settled before tearing down shared state
	// (closing Db, removing its TempDir) calls WaitForAsyncWork first —
	// same shape as WasmRuntime's own wg/Close (ut-docs#380). Production
	// shutdown drains the same WaitGroup a different way — see
	// WaitForAsyncWork's own doc comment below.
	//
	// Known sharp edge, not yet fixed (ut-docs#513 code review, 2026-08-12):
	// since app.Run's shutdown now drains AsyncWork in production (via
	// app.drainBackgroundServices(&deps.AsyncWork, …), a timeout-bounded
	// Wait — not this package's WaitForAsyncWork, which stays test-only),
	// sync.WaitGroup's own documented misuse case
	// is reachable there — Add taking the counter 0→1 concurrently with an
	// in-flight Wait panics ("WaitGroup misuse: Add called concurrently
	// with Wait"). server.Start bounds its own graceful shutdown at a fixed
	// timeout but does not kill still-running handlers past it, so a
	// tender/invoice handler still executing when that bound elapses could
	// call AsyncWork.Add(1) just as the drain's Wait sees the counter hit
	// zero. Narrow (only reachable on an already-degraded shutdown path)
	// and not yet guarded — a "refuse new Add once shutdown has begun" flag
	// would close it; tracked as a follow-up rather than fixed inline here.
	AsyncWork sync.WaitGroup

	// MainTillUnreachable reports whether this till follows a main till it
	// currently can't reach, from the status chip's cached link state (no
	// network probe). pages.Init sets it; nil (tests, a bare Deps) means
	// "not known to be unreachable". The catalogue pages use it to say up
	// front that a change can be made once the main till is back
	// (ut-docs#2817) — the catalogue write-through refuses it either way.
	MainTillUnreachable func(context.Context) bool

	// ThemeAvailable reports whether a theme key is installed on this till
	// (built-in stylesheet or an active plugin theme entry). pages.Init sets
	// it; nil (tests, a bare Deps) means "don't check". ResolvedTheme uses
	// it so an operator's personal theme that was since uninstalled falls
	// back to the till theme instead of a page with no theme (ut-docs#3440).
	ThemeAvailable func(ctx context.Context, key string) bool

	// sellCacheOnce/sellCache back SellScreenCache below (ut-docs#2989).
	sellCacheOnce sync.Once
	sellCache     *ui.SellScreenCache

	// BrokenRefetchMu guards BrokenRefetch below.
	BrokenRefetchMu sync.Mutex
	// BrokenRefetch tracks consecutive marketplace re-fetch attempts per
	// locally-broken plugin listing (pages.convergePluginSet, ut-docs#368
	// round-2 review): a plugin broken for a reason a re-fetch can never fix
	// (e.g. a binary that installs fine but can never load on this device)
	// must not hammer the marketplace every 30s forever, so past a small
	// attempt cap the loop degrades to a much slower retry cadence. Lazily
	// initialized under BrokenRefetchMu; in-memory only BY DESIGN — the
	// count is retry-policy bookkeeping, not till state, and a restart
	// granting a fresh burst of attempts is exactly the manual-recovery
	// affordance an operator restarting the till would expect.
	BrokenRefetch map[string]*BrokenRefetchState
}

// BrokenRefetchState is one listing's broken-plugin re-fetch bookkeeping —
// see Deps.BrokenRefetch.
type BrokenRefetchState struct {
	// Version the attempts were counted against; the primary moving the
	// listing to a different version resets the count (a new version is a
	// genuinely new thing to try, not the same doomed fetch again).
	Version string
	// Attempts is the count of consecutive re-fetch attempts without an
	// observed heal.
	Attempts int
	// TicksSkipped counts sync ticks skipped since the last attempt, once
	// past the attempt cap.
	TicksSkipped int
}

// WaitForAsyncWork blocks until every in-flight best-effort background
// goroutine tracked via AsyncWork (e.g. printReceiptAsync) has finished.
// Call this before closing Db or removing any directory Db's file lives in
// — see AsyncWork's doc comment for why skipping it is a real race, not a
// theoretical one.
//
// Test helper by design (ut-docs#1566 — kept on
// scripts/ci/deadcode-baseline.txt as test-only-reachable, not a deletion
// candidate): every caller is a test in the pages package (this struct's
// own package is common), either `t.Cleanup(dp.WaitForAsyncWork)` before
// the DB/TempDir teardown, or a test joining a background goroutine —
// print/fiscal-sign among them, but also inventory/journal/receipt-policy/
// invoice tests — before asserting on its side effects. Production
// shutdown does NOT go through it — app.Run drains the
// same WaitGroup via drainBackgroundServices(&deps.AsyncWork, …)
// (ut-docs#513), which bounds the wait with asyncWorkDrainTimeout so a
// wedged printer can't hang shutdown. This method is deliberately the
// UNBOUNDED form: a test wants a leaked goroutine to hang and fail loudly,
// not be timed out and silently pass.
func (d *Deps) WaitForAsyncWork() {
	d.AsyncWork.Wait()
}

// RuntimeState mirrors fields needed from pages.state (theme, tax, currency).
type RuntimeState struct {
	Theme    string
	Currency string
	// CurrencyDisplay is store.currency_display (auto|symbol|code,
	// ut-docs#5410); always valid after LoadState/SaveState (clamped).
	CurrencyDisplay string
	// CurrencyOwnSymbol is store.currency_own_symbol: the shop's own
	// symbol record for its currency ("" = none).
	CurrencyOwnSymbol string
	Country           string
	Region            string
	// Locale is the shop's default locale (ut-docs#861) — settable live via
	// Settings' Language card, distinct from a manager's own per-browser
	// ?lang=/ut_lang cookie preference. Empty means "use the compiled-in/
	// UT_DEFAULT_LOCALE fallback", same as every other RuntimeState field.
	Locale       string
	TaxInclusive bool
	// TaxRateBP is the shop's default VAT rate in basis points (810 = 8.1 %),
	// ut-docs#3259 — fractional standard rates (Switzerland 8.1 %, 5.5 %,
	// 13.5 %) are expressible. Stored as store.tax_rate in percent form
	// (taxrate.FormatPercent: "19", "8.1"). Mixed-version caveat: an
	// additional till still on an older build parses store.tax_rate with
	// strconv.Atoi, so it can't read a fractional value and falls back to
	// its config default; additional tills follow the main till's version
	// (ut-docs#2732), so this window closes on their next update.
	TaxRateBP int
	// ServiceChargeRateBasisPoints (ut-docs#244) is the till-set service
	// charge rate in basis points (1bp = 0.01%), added to the sale total
	// (distinct from tip); 0 = disabled. Basis-point granularity is finer
	// than whole percent, so fractional rates like the UK's standard 12.5%
	// (1250bp) are expressible exactly — same scale as TaxRateBP above
	// (ut-docs#3259 lifted the default tax rate's whole-percent limit).
	ServiceChargeRateBasisPoints int
	AllowNegativeInventory       bool
	UIScale                      float64 // interface scale for this till's screen (0 = unset)
	// BasketPanelWidthRem is the sell screen's basket-column width in rem,
	// set by dragging the basket/products divider (ut-docs#2308); 0 means
	// "unset, use app.css's own built-in split" — same "0 = unset" shape as
	// UIScale above. See common.MinBasketPanelWidthRem/
	// MaxBasketPanelWidthRem/ClampBasketPanelWidthRem (state.go) for the
	// bounds this is clamped to on both load and save.
	BasketPanelWidthRem float64
	// BasketPanelWidthRemChanged marks that THIS save deliberately means to
	// set BasketPanelWidthRem, INCLUDING back to 0 (reset to default) —
	// unlike UIScale, this field has a real "reset" affordance (Settings ->
	// Display's Reset button, and a double-tap/double-click on the divider
	// itself), and a plain `> 0` guard alone (UIScale's own shape) could
	// never tell "reset" apart from "this save just didn't touch it". Same
	// per-save-intent-flag shape as WindowModeChanged/LaunchOnStartupChanged
	// below, minus their out-of-band re-read dance — nothing else writes
	// this key out-of-band, so that extra machinery isn't needed here.
	BasketPanelWidthRemChanged bool
	IdleLockMinutes            int    // idle auto-lock window in minutes (0 = off)
	OSKMode                    string // on-screen keyboard: auto|on|off ("" = auto)
	KioskIdleResetSeconds      int    // self-order kiosk: reload to start after N idle seconds (ADR-0020); 0 = off
	// KioskPaymentMode (ut-docs#582): "kiosk" (default, ADR-0020's own
	// card/contactless payment picker) or "counter" ("pay at counter" — the
	// kiosk takes the order, prints a kitchen ticket, and creates NO sale;
	// the customer pays a human at the till). See
	// common.KioskPaymentModeKiosk/KioskPaymentModeCounter and
	// ClampKioskPaymentMode (state.go).
	KioskPaymentMode string
	WindowMode       string // ut-docs#608 scaffold: fullscreen|kiosk|maximized|normal
	LaunchOnStartup  bool   // ut-docs#608 scaffold: launch this till on OS boot
	// WindowModeChanged/LaunchOnStartupChanged mark that THIS save is
	// deliberately setting a new WindowMode/LaunchOnStartup value, as
	// opposed to carrying forward whatever CurrentState() happened to
	// have cached (ut-docs#1555). Both fields are out-of-band managed —
	// a separate process (provision-desktop-kiosk-defaults, run by
	// packaging/scripts/postinstall.sh) can write them straight to the
	// DB without this server ever observing it in d.State — so
	// SaveState re-reads the live persisted value instead of trusting a
	// possibly-stale st.WindowMode/st.LaunchOnStartup UNLESS the caller
	// sets the matching *Changed flag. Only
	// POST /api/settings/window-mode and
	// POST /api/settings/launch-on-startup (settings_page.go) set these;
	// every other SaveState caller leaves them false by default (the
	// zero value), which is exactly "I'm not touching this field."
	WindowModeChanged      bool
	LaunchOnStartupChanged bool
	// BrowsingMode (ut-docs#2499) — sale.browsing_mode — how the sell
	// screen lets a cashier browse the catalog: category tiles + popup,
	// the All grid + filter chips, or the quick-button strip with "…"
	// overflow. Always one of the three common.BrowsingMode* values
	// (LoadState/SaveState clamp via ClampBrowsingMode; see state.go), so
	// a reader can switch on it without a default arm — except that a
	// hand-built RuntimeState (tests, bare Deps) carries the zero value
	// "", which every reader must clamp first. Replaced the retired
	// ShowAllTabOnSellScreen bool (and the data-package Categories-tab
	// key) outright — see KeyBrowsingMode's own doc comment.
	BrowsingMode string
}

// CurrentState returns a consistent copy of the runtime state for rendering.
// SellScreenCache is the sale screen's rendered-tile cache (ut-docs#2501),
// one per Deps, created on first use. GET /ui/buttons (and its category
// popup) and GET /'s inline first-paint grid (ut-docs#2989) must share it:
// the inline grid is the same cache entry /ui/buttons serves, not a second
// copy of it. Lazy, so a bare test Deps needs no wiring.
func (d *Deps) SellScreenCache() *ui.SellScreenCache {
	d.sellCacheOnce.Do(func() { d.sellCache = ui.NewSellScreenCache() })
	return d.sellCache
}

func (d *Deps) CurrentState() RuntimeState {
	d.StateMu.RLock()
	defer d.StateMu.RUnlock()
	return d.State
}

// UpdateState applies fn to the state under the write lock and returns the
// resulting copy (for persisting via SaveState).
func (d *Deps) UpdateState(fn func(*RuntimeState)) RuntimeState {
	d.StateMu.Lock()
	defer d.StateMu.Unlock()
	fn(&d.State)
	d.State.WindowModeChanged = false
	d.State.LaunchOnStartupChanged = false
	d.State.BasketPanelWidthRemChanged = false
	return d.State
}

// SetState replaces the runtime state wholesale under the write lock. Callers
// that persist a candidate state via SaveState before committing it in
// memory (ut-docs#157) use this instead of UpdateState, so a failed save
// never becomes the new in-memory state — otherwise it would silently ride
// along on the next unrelated successful save.
//
// Always clears WindowModeChanged/LaunchOnStartupChanged before caching
// (ut-docs#1555 review finding F1): those two fields are a PER-SAVE intent
// signal for SaveState ("this call means to change the field"), never a
// property of the cached state itself. Without this, the first deliberate
// window-mode/launch-on-startup change (POST /api/settings/window-mode or
// .../launch-on-startup) would set the flag true on st, this method would
// cache that true value into d.State, and every SUBSEQUENT SaveState call
// for the rest of the process's life — theme, currency, idle-lock, the
// wizard, anything — would read `d.CurrentState()` with the flag still
// true and skip the out-of-band re-read entirely, silently reinstating the
// exact clobber this whole fix exists to prevent. Demonstrated in review
// with a throwaway repro; see TestDeps_SetStateClearsWindowAndLaunchChangedFlags
// / TestDeps_UpdateStateClearsWindowAndLaunchChangedFlags and
// TestSaveState_DeliberateChangeDoesNotStickyBlockLaterOutOfBandProtection
// (deps_test.go) for the permanent regression tests.
func (d *Deps) SetState(st RuntimeState) {
	d.StateMu.Lock()
	defer d.StateMu.Unlock()
	st.WindowModeChanged = false
	st.LaunchOnStartupChanged = false
	st.BasketPanelWidthRemChanged = false
	d.State = st
}

type MenuItem struct {
	Href  string
	Label string
	// Icon is a plugin page entry's own declared default menu-tile icon
	// name (ut-docs#1734), "" for a core item (core tiles carry their icon
	// on uislot.CoreMenu instead) or a plugin entry with no declared icon.
	Icon string
	// Slot is the content slot a plugin page entry declares, "" otherwise
	// (ut-docs#3982). /menu gates such a tile by the slot's host-screen
	// gate, so it is never shown and then refused (403).
	Slot string
}

// SyncPrimaryURL returns the primary's URL when this till is a replica
// (empty otherwise) — admin pages use it for the "edit on the primary"
// banner (ADR-0011 D4: catalog is primary-wins, local edits get overwritten).
func (d *Deps) SyncPrimaryURL(ctx context.Context) string {
	if d.Settings == nil {
		return ""
	}
	v, _, _ := d.Settings.Get(ctx, "sync.primary_url")
	return strings.TrimSpace(v)
}

// SyncTarget reports whether this till follows a main till it can call:
// the main till's base URL (no trailing slash) and this till's sync bearer,
// ok=false when either is missing (a half-enrolled till). The one
// definition behind every additional-till -> main-till call (the pages
// package's replicaSyncTarget and the catalogue write-through,
// internal/pages/catalogsync).
func (d *Deps) SyncTarget(ctx context.Context) (base, bearer string, ok bool) {
	primary := d.SyncPrimaryURL(ctx)
	if primary == "" || d.Settings == nil {
		return "", "", false
	}
	b, _, _ := d.Settings.Get(ctx, "sync.bearer")
	b = strings.TrimSpace(b)
	if b == "" {
		return "", "", false
	}
	return strings.TrimSuffix(primary, "/"), b, true
}

// ReloadPlugins is THE way to refresh plugin-derived state after any plugin
// lifecycle change (install/uninstall/enable/disable/update/rollback/import):
// it reloads the plugin manager and rebuilds the nav menu as one critical
// section under PluginMu, so the background sync-pull goroutine (ut-docs#460)
// and HTTP handlers can never interleave the two writes and corrupt the
// Installed map / Menu. Nil-safe on Pm (deps without a plugin manager are a
// no-op, matching cloudRemovePlugin's historical check). The returned error
// is the reload's — the menu is still rebuilt from whatever loaded, matching
// every call site's historical log-and-continue behavior.
//
// The compiles run BEFORE the lock (ut-docs#8091): WarmInstalled puts every
// active uncompiled wasm module into the compile cache first, on a ctx that
// outlives the caller's (a cancelled request must not push the cold compile
// back under the lock; a ctx already dead on entry skips the warm, as Reload
// fails before compiling anyway), so the Sync under PluginMu only does cache hits and
// the menu render never waits on a cold compile. Its errors are logged by it,
// never returned: Sync stays the one place a module is marked broken.
//
// Also refreshes the status-bar "Plugin updates available" chip
// (RefreshPendingUpdates, ut-docs#2787): every lifecycle change funnels
// through here, including ones a background tick would otherwise leave the
// chip stale about for up to 15 minutes (a manual install/update/uninstall/
// rollback/import, a cloud-directed install/uninstall, or a store install).
// Declared as the FIRST defer, before PluginMu's Unlock defer below, so it
// runs LAST — i.e. after the unlock, never while PluginMu is held — and
// unconditionally, even when d.Pm == nil (a bare Deps still has a DB/catalog
// worth refreshing against).
func (d *Deps) ReloadPlugins(ctx context.Context) error {
	defer d.RefreshPendingUpdates(ctx)
	// Every plugin lifecycle change passes here: tell linked tills to
	// re-read the plugin registry (ADR-0114 §2).
	defer d.NudgeLink(fleetlink.ScopePlugins)
	if d.Pm == nil {
		return nil
	}
	if d.Pm.Wasm != nil && ctx.Err() == nil {
		d.Pm.Wasm.WarmInstalled(context.WithoutCancel(ctx), d.Db) // ut-docs#8091
	}
	d.PluginMu.Lock()
	defer d.PluginMu.Unlock()
	err := d.Pm.Reload(ctx)
	d.Menu = BuildMenu(d.BaseMenu, d.Pm)
	d.rebuildLayoutLocked(ctx)
	return err
}

var layoutSlots = [...]string{uislot.MenuSlot, uislot.ItemsSlot, uislot.RailSlot, uislot.SettingsSlot}

// rebuildLayoutLocked recomputes the four slot amendment lists from the
// plugin pool, the template state and the owner's restores. Caller holds
// PluginMu for writing.
func (d *Deps) rebuildLayoutLocked(ctx context.Context) {
	ts := d.TemplateState(ctx)
	restored := RestoredMenuKeys(ctx, d.Settings)
	d.templateKey = ts.key()
	d.templateAmends = nil
	if ts.Mode != TemplateNone {
		for _, slot := range layoutSlots {
			if am := ts.Amendments(slot); len(am) > 0 {
				if d.templateAmends == nil {
					d.templateAmends = map[string][]uislot.Amendment{}
				}
				d.templateAmends[slot] = am
			}
		}
	}
	t := d.templateAmends
	d.MenuAmendments = withTemplate(t[uislot.MenuSlot], BuildMenuAmendments(d.Pm, restored), restored)
	d.ItemsAmendments = withTemplate(t[uislot.ItemsSlot], BuildItemsAmendments(d.Pm), nil)
	d.RailAmendments = withTemplate(t[uislot.RailSlot], BuildRailAmendments(d.Pm), RailRestored(restored))
	d.SettingsAmendments = withTemplate(t[uislot.SettingsSlot], BuildSettingsAmendments(d.Pm), nil)
}

// ReloadMenuAmendments recomputes MenuAmendments from the plugin manager's
// already-loaded layout rows and the persisted restore set, under PluginMu
// — the cheap refresh a restore / re-hide from Settings needs (no plugin
// reload, nothing re-read from plugin_entries).
func (d *Deps) ReloadMenuAmendments(ctx context.Context) {
	d.PluginMu.Lock()
	defer d.PluginMu.Unlock()
	restored := RestoredMenuKeys(ctx, d.Settings)
	d.MenuAmendments = withTemplate(d.templateAmends[uislot.MenuSlot], BuildMenuAmendments(d.Pm, restored), restored)
	d.RailAmendments = withTemplate(d.templateAmends[uislot.RailSlot], BuildRailAmendments(d.Pm), RailRestored(restored))
}

// MenuAmendmentsSnapshot returns the Menu-slot amendments in force under
// PluginMu's read lock — the render path's only way to read them
// (ADR-0088 Decision I: no query per render; the rows were read at the
// last plugin lifecycle change).
func (d *Deps) MenuAmendmentsSnapshot() []uislot.Amendment {
	d.PluginMu.RLock()
	defer d.PluginMu.RUnlock()
	return d.MenuAmendments
}

// ItemsAmendmentsSnapshot is MenuAmendmentsSnapshot's twin for the Items
// slot (ut-docs#1911) — the render path's only way to read them.
func (d *Deps) ItemsAmendmentsSnapshot() []uislot.Amendment {
	d.PluginMu.RLock()
	defer d.PluginMu.RUnlock()
	return d.ItemsAmendments
}

// RailAmendmentsSnapshot is MenuAmendmentsSnapshot's twin for the rail
// slot (ut-docs#1912) — the render path's only way to read them. Called on
// EVERY page render (nav.html's railEntries, via httpx.InitRailAmendments):
// an RLock/RUnlock pair, no allocation, so the zero-plugin path stays
// Decision I's no-cost one.
func (d *Deps) RailAmendmentsSnapshot() []uislot.Amendment {
	d.PluginMu.RLock()
	defer d.PluginMu.RUnlock()
	return d.RailAmendments
}

// SettingsAmendmentsSnapshot is MenuAmendmentsSnapshot's twin for the
// /settings sidebar slot (ut-docs#1913) — the render path's only way to
// read them.
func (d *Deps) SettingsAmendmentsSnapshot() []uislot.Amendment {
	d.PluginMu.RLock()
	defer d.PluginMu.RUnlock()
	return d.SettingsAmendments
}

// LayoutAmendmentsSnapshot returns every active layout plugin's amendments
// as loaded — restores NOT applied — under PluginMu's read lock. This is
// what Settings → Hidden menu tiles lists: a restored hide is still a hide
// the plugin declares, shown as "restored" with the way back. Nil-safe on
// Pm like InstalledPlugin.
func (d *Deps) LayoutAmendmentsSnapshot() []uislot.Amendment {
	d.PluginMu.RLock()
	defer d.PluginMu.RUnlock()
	if d.Pm == nil {
		return nil
	}
	return d.Pm.LayoutAmendments
}

// MenuSnapshot returns the current nav menu under PluginMu's read lock — the
// only safe way to read Menu, since ReloadPlugins (the sync-pull goroutine,
// every 30s since ut-docs#460, or any plugin lifecycle handler) reassigns it
// concurrently (ut-docs#478). Callers that used to read d.Menu directly (nav
// templates, menu_page.go's active-item lookup) call this instead.
func (d *Deps) MenuSnapshot() []MenuItem {
	d.PluginMu.RLock()
	defer d.PluginMu.RUnlock()
	return d.Menu
}

// InstalledPlugin returns the installed plugin for id (if any) under
// PluginMu's read lock. Manager.Reload repopulates Pm.Installed key-by-key
// into a fresh map, so an unlocked concurrent read racing that isn't just
// stale data — it's a fatal concurrent map read/write crash (ut-docs#478).
// Nil-safe on Pm, matching every existing call site's own nil handling.
func (d *Deps) InstalledPlugin(id string) (plugins.Plugin, bool) {
	if d.Pm == nil {
		return plugins.Plugin{}, false
	}
	d.PluginMu.RLock()
	defer d.PluginMu.RUnlock()
	p, ok := d.Pm.Installed[id]
	return p, ok
}

// MenuPluginByKey returns the registered external menu plugin for key (if
// any) under PluginMu's read lock. Manager.Reload reassigns Pm.MenuPlugins
// to a fresh map and repopulates it key-by-key in the exact same critical
// section as Installed (internal/plugins/plugins.go), so this has the same
// fatal-crash-on-unlocked-read profile as InstalledPlugin (ut-docs#478
// review round 1 — the original sweep grepped for the two field names named
// in the ticket and missed this third one; every field Manager.Reload
// reassigns needs a locked accessor, not just the two the ticket happened
// to name). Nil-safe on Pm.
func (d *Deps) MenuPluginByKey(key string) (plugins.MenuPlugin, bool) {
	if d.Pm == nil {
		return plugins.MenuPlugin{}, false
	}
	d.PluginMu.RLock()
	defer d.PluginMu.RUnlock()
	mp, ok := d.Pm.MenuPlugins[key]
	return mp, ok
}

// RequestSyncPush asks the replica journal-push loop for one immediate push
// attempt — called after a locally completed sale (ut-docs#404, ADR-0036) so
// the primary hears about it in seconds rather than at the next 30s tick.
// Non-blocking and best-effort by design: checkout must never wait on the
// network (ADR-0003). With no loop running (primary/single till, tests) it
// is a no-op, and a full buffer means a push is already pending.
func (d *Deps) RequestSyncPush() {
	// The same call sites (sale, refund, stock adjustment) change the
	// stock levels and orders board linked tills pull on a main till
	// (ADR-0114 §2) — a no-op with no link hub or no linked till.
	d.NudgeLink(fleetlink.ScopeStock, fleetlink.ScopeOrders)
	if d.SyncPushNow == nil {
		return
	}
	select {
	case d.SyncPushNow <- struct{}{}:
	default:
	}
}

// RequestOrderTrackingPush asks for the customers' status page to be brought up
// to date now (ut-docs#4238). Non-blocking and best-effort like
// RequestSyncPush: a sale never waits for it, and the check-in makes good
// whatever it misses.
func (d *Deps) RequestOrderTrackingPush() {
	if d.OrderTrackingNow == nil {
		return
	}
	select {
	case d.OrderTrackingNow <- struct{}{}:
	default:
	}
}

// RequestSyncPull asks the replica admin-pull loop for one pull now.
// Non-blocking and coalesced (a full buffer means a pull is already
// pending); a no-op with no loop running.
func (d *Deps) RequestSyncPull() {
	if d.SyncPullNow == nil {
		return
	}
	select {
	case d.SyncPullNow <- struct{}{}:
	default:
	}
}

// RequestSalesMirrorPull asks the sales-copy pull loop for one pull now
// (ut-docs#5074): the link's sales_mirror nudge, or the link coming up.
// Non-blocking and coalesced; a no-op with no loop running.
func (d *Deps) RequestSalesMirrorPull() {
	if d.SalesMirrorPullNow == nil {
		return
	}
	select {
	case d.SalesMirrorPullNow <- struct{}{}:
	default:
	}
}

// PokeSalesMirrorNudge wakes the sales-copy nudge watcher on the main till.
// Non-blocking and coalesced; a no-op with no watcher running.
func (d *Deps) PokeSalesMirrorNudge() {
	if d.SalesMirrorNudgeNow == nil {
		return
	}
	select {
	case d.SalesMirrorNudgeNow <- struct{}{}:
	default:
	}
}

// NudgeLink tells every linked till that scopes changed, so it pulls now
// instead of at its next poll (ADR-0114 §2). Nudges carry no data and
// coalesce per peer; nil-safe and non-blocking, so any change point —
// including the checkout path — may call it.
//
// A held_sales scope also moves this till's own held generation
// (MarkHeldChanged) — including on a replica, whose Link is nil — so every
// open sale screen here re-reads its Open orders badge (ut-docs#2858).
//
// The orders and held_sales scopes also wake the customer page's push
// (RequestOrderTrackingPush): between them they mark every change to an order
// a customer may be following, made here or on another till.
func (d *Deps) NudgeLink(scopes ...fleetlink.Scope) {
	if slices.Contains(scopes, fleetlink.ScopeOrders) || slices.Contains(scopes, fleetlink.ScopeHeldSales) {
		d.RequestOrderTrackingPush()
	}
	for _, s := range scopes {
		if s == fleetlink.ScopeHeldSales {
			d.MarkHeldChanged()
			break
		}
	}
	if d.Link == nil {
		return
	}
	d.Link.Nudge(scopes...)
}

// heldBoot distinguishes this process's held generations from a previous
// run's: HeldToken is compared for equality only, and a restarted till's
// counter starts again at zero, so a page open across the restart must see
// a different token rather than an accidental match.
var heldBoot = strconv.FormatInt(time.Now().UnixNano(), 36)

// MarkHeldChanged records that the shop's held sales may have changed
// (ut-docs#2858). Non-blocking; safe from any goroutine.
func (d *Deps) MarkHeldChanged() { d.heldGen.Add(1) }

// MarkMainContact records that this till reached its main till at t
// (time.Now(), monotonic reading kept). Safe from any goroutine.
func (d *Deps) MarkMainContact(t time.Time) { d.mainContact.Store(&t) }

// MainContact is the last MarkMainContact time; zero before the first.
func (d *Deps) MainContact() time.Time {
	if t := d.mainContact.Load(); t != nil {
		return *t
	}
	return time.Time{}
}

// HeldToken is the opaque held-sales generation the sale screen's watcher
// compares (GET /ui/open-orders-badge/watch). It changes on every
// MarkHeldChanged and across restarts; nothing else may be read into it.
func (d *Deps) HeldToken() string {
	return heldBoot + "." + strconv.FormatInt(d.heldGen.Load(), 10)
}

type tillIdleReport struct {
	idle bool
	at   time.Time
}

// NoteTillIdle keeps what a joined till says of itself with each pull: idle
// means no open or held sale and none the main till has not got yet.
func (d *Deps) NoteTillIdle(tillID string, idle bool) {
	d.tillsIdle.Store(tillID, tillIdleReport{idle: idle, at: time.Now()})
}

// TillIdle is the last such report; ok is false when it is older than maxAge or
// was never given (a till build that does not send it).
func (d *Deps) TillIdle(tillID string, maxAge time.Duration) (idle, ok bool) {
	v, found := d.tillsIdle.Load(tillID)
	if !found {
		return false, false
	}
	r := v.(tillIdleReport)
	return r.idle, time.Since(r.at) <= maxAge
}
