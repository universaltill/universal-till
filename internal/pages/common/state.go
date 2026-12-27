package common

import (
	"context"
	"errors"
	"fmt"
	"github.com/universaltill/universal-till/internal/shopoverrides"
	"math"
	"strconv"
	"strings"
	"sync"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/settings"
	"github.com/universaltill/universal-till/internal/taxrate"
	"github.com/universaltill/universal-till/internal/uislot"
)

const (
	KeyTheme    = "theme"
	KeyCurrency = "store.currency"
	// KeyCurrencyDisplay is how amounts write the shop currency: auto
	// (the registry decides per currency), symbol or code (ut-docs#5410).
	// Empty reads as auto.
	KeyCurrencyDisplay = "store.currency_display"
	// KeyCurrencyOwnSymbol is the shop's own symbol or word for its
	// currency and where it stands: "CODE:before:TEXT" or "CODE:after:TEXT"
	// (httpx.CurrencyOwnSymbolRecord). Empty: the till's own symbol. The
	// code is part of the value, so the text never applies to another
	// currency. Shop-wide like every store.* key: an additional till gets
	// it from the main till.
	KeyCurrencyOwnSymbol = "store.currency_own_symbol"
	KeyCountry           = "store.country"
	KeyRegion            = "store.region"
	// KeyLocale is the shop's live-switchable default locale (ut-docs#861) —
	// same key internal/settings/runtime.go's LoadRuntimeConfig/SaveRuntimeConfig
	// already read/wrote at boot, but until #861 nothing but that one
	// boot-time round-trip ever touched it. Settings' Language card is the
	// first live writer.
	KeyLocale = "store.locale"
	// KeyLocaleConfirmed marks that an operator has explicitly chosen a
	// locale via Settings' Language card (POST /api/settings/save's
	// "locale" form field) — mirrors KeyCurrencyConfirmed. This is the
	// ONLY writer (ut-docs#1074): the country-derivation paths (ut-docs#1027,
	// setup_page.go / settings_page.go's country-change handling) and the
	// base-plugin post-install catch-up (setup_base_plugins.go,
	// applyDerivedLocaleIfLanguagePackNowAvailable) are themselves DERIVING
	// a locale, not an operator choosing one, and must never set this — or
	// a later, better derivation could never correct an earlier guess.
	KeyLocaleConfirmed = "store.locale_confirmed"
	// KeyLocaleGeneration counts the times the shop has EXPLICITLY set its
	// language (ut-docs#2135). Every per-browser ut_lang override records
	// the generation it was made under, and is ignored once this moves —
	// which is what lets one Settings save retire a stale override on
	// EVERY browser, including a till the save was not made from. Bumped
	// only where an operator genuinely chooses (Settings' Language card, a
	// store.locale write from the all-settings table, finishing setup);
	// never by a derivation, for the same reason KeyLocaleConfirmed isn't.
	KeyLocaleGeneration = "store.locale_generation"
	// KeyStaffLocales is the comma-separated list of locale codes the ☰
	// Menu's language row offers (ut-docs#3086). Unset = the shop's default
	// language plus English; the default language is always included on
	// read (httpx.StaffLocalesFor), so no shop needs a migration.
	KeyStaffLocales      = "store.staff_locales"
	KeyTaxInclusive      = "store.tax_inclusive"
	KeyTaxRate           = "store.tax_rate"
	KeyServiceChargeRate = "store.service_charge_rate_pct"
	// KeyAllowNegativeInventory is the shop-wide "let items sell with no
	// stock behind them" switch, surfaced in Settings as "Sell items
	// without tracking stock" (ut-docs#1843). It has existed and been
	// honoured by CompleteSale since long before that card; what #1843
	// added was any way for a merchant to reach it. Default false, i.e.
	// the stock guard is ON — a shop that never records stock cannot sell
	// anything at all until this is turned on, because an item with no
	// inventory row reads as quantity 0.
	KeyAllowNegativeInventory = data.KeyAllowNegativeInventory
	// KeyBrowsingMode is the sell screen's browsing layout (ut-docs#2499,
	// settings.sell_screen.browsing_mode): one of BrowsingModeCategoryTabs
	// (a grid of category tiles, each opening a popup of that category's
	// every active item with its own search — the ut-docs#2283 Categories
	// tab, promoted to the whole view, plus ut-docs#2372's "all items, not
	// just quick buttons"), BrowsingModeAllFilterChips (the All grid —
	// every active item — with a row of category filter chips above it) or
	// BrowsingModeStripOverflow (the quick-button category strip with the
	// ut-docs#2307 "…" overflow button, exactly today's sell screen). This
	// one enum retired the two booleans that used to shape the strip —
	// "sale.show_all_tab" (ut-docs#2294) and
	// "sell_screen_categories_tab_enabled" (ut-docs#2283): neither is read
	// or written anywhere any more, by decision (dead-flag rule), so a
	// stale row under either key is simply ignored.
	KeyBrowsingMode = "sale.browsing_mode"
	// KeyShopType holds the ADR-0026 shop-type taxonomy value chosen in the
	// setup wizard (cafe|retail|service|hospitality|market_stall|other) —
	// ut-docs#539. Optional: empty/missing is fine.
	KeyShopType = "shop.type"
	// KeyStoreName is the shop's name (ut-docs#3115): printed on receipts
	// and reports, set by the setup wizard and editable under Settings →
	// My shop. Same key as enroll.StoreNameSettingsKey.
	KeyStoreName = "store.name"
	KeyUIScale   = "display.ui_scale"
	// KeyBasketPanelWidth is the sell screen's basket/products divider
	// position (ut-docs#2308), persisted per till: the basket column's
	// width in rem, so it applies at whatever ui_scale/root-font-size is
	// active. Empty/unset (or 0) means "use app.css's own built-in split".
	KeyBasketPanelWidth = "display.basket_panel_width_rem"
	KeyOSK              = "display.osk"
	KeyIdleLock         = "auth.idle_lock_minutes"
	KeyKioskIdleReset   = "kiosk.idle_reset_seconds"
	// KeyKioskPaymentMode is the self-order kiosk's checkout mode
	// (universaltill/ut-docs#582): "kiosk" (default — the existing
	// card/contactless payment-picker flow, ADR-0020) or "counter" (the
	// kiosk takes the order and prints a kitchen ticket, but never charges
	// anything — the customer pays a human at the till afterwards, so no
	// sale/payment row is ever created for a counter-mode checkout). See
	// internal/data/kiosk_counter_orders_repo.go for the record a
	// counter-mode checkout creates instead of a sale.
	KeyKioskPaymentMode = "kiosk.payment_mode"
	// KeyWindowMode is the till's own window/process display mode (ut-docs#608
	// scaffold): fullscreen|kiosk|maximized|normal. This card only stores and
	// surfaces the setting — actually applying it to the OS window is
	// #609 (macOS)/#610 (Windows)/#611 (Linux/Pi).
	KeyWindowMode = "display.window_mode"
	// KeyLaunchOnStartup is the till's autostart-on-boot preference
	// (ut-docs#608 scaffold) — this process (unitill-pos) only stores and
	// surfaces it. OS-level application is the desktop shell's own job
	// (ut-docs#611, Linux desktop) via GET /api/window-mode, since the
	// shell — not this one — is the process actually running as the
	// interactive desktop user; macOS/Windows/Pi kiosk are still future
	// per-platform cards.
	KeyLaunchOnStartup = "display.launch_on_startup"
	// KeyReportRetentionMode is the per-shop report_archive retention
	// destination (ADR-0040): "till" | "cloud" | "both", empty meaning
	// "till". It stays till-owned (ADR-0147 §1, #3390): written only through
	// POST /api/settings/report-retention, reported read-only to the cloud.
	// Defined in internal/data so internal/cloudsync (the uploader) reads
	// the same key without importing a page package.
	KeyReportRetentionMode = data.ReportRetentionModeKey
	// KeyCurrencyConfirmed marks that an operator has explicitly chosen the
	// till's currency at least once — via the setup wizard, Settings, or the
	// import currency-confirmation prompt (ut-docs#970) — as opposed to it
	// still sitting on the compiled-in default (GBP) nobody ever touched.
	// Deliberately separate from KeyCurrency itself: SaveState always writes
	// KeyCurrency (even when nothing changed it from the default), so its
	// mere presence can't distinguish "operator chose this" from "nobody
	// has ever looked." A catalogue import prices its rows in whatever
	// currency ActiveCurrency() reports, so importing into a till whose
	// currency was never confirmed can silently relabel another currency's
	// prices as the default — this key is what import_page.go gates on
	// before committing.
	KeyCurrencyConfirmed = "store.currency_confirmed"
	// KeyCurrencyDecimalsInForce records, as "CODE:N", the decimals the
	// SHOP uses for its currency, decided once. Shop-wide like store.currency
	// (the "store." family syncs from the main till): every till of a shop
	// must write amounts the same way. Written by a change of currency (the
	// data file's decimals), and at start where there is no record yet (two
	// decimals when the shop already has sales under a code that earlier
	// builds wrote with two; the data file's otherwise). It never flips
	// later, so stored amounts keep their meaning.
	KeyCurrencyDecimalsInForce = "store.currency_decimals_in_force"
	// KeyPendingBasePlugins holds the JSON list of still-pending country
	// base-plugin auto-installs (ut-docs#591): populated by the setup wizard
	// the instant a country with a base plugin (basePluginsForCountry) is
	// confirmed,
	// before any network attempt, and drained entry-by-entry as each
	// resolves+installs (wizard's own best-effort attempt, then the
	// background retry). Empty/unset means nothing pending. A merchant can
	// also drop an entry from Settings without installing it — this is a
	// helpful default, not a lock-in.
	KeyPendingBasePlugins = "setup.pending_base_plugins"
	// KeyBasePluginsNotPublished holds the JSON list of pending specs whose
	// last install attempt reached the catalog and found no listing
	// (ut-docs#3243), so the Settings chip can say "not in the catalog yet"
	// instead of "installing… if you're offline". Absent from the list = the
	// last attempt failed for any other reason (catalog unreachable, install
	// error) or has not run yet. Per-till like the queue it annotates: the
	// key sits under data's "setup.pending_base_plugins" per-till prefix.
	KeyBasePluginsNotPublished = "setup.pending_base_plugins_not_published"
	// KeyTaxAutoInstallStatus holds the JSON status of this till's automatic
	// tax-plugin install (ADR-0172 §5): installing, installed, or retrying
	// with its error class. Drives the setup-landing and Settings chips.
	// Per-till (data's "setup.tax_autoinstall." prefix).
	KeyTaxAutoInstallStatus = "setup.tax_autoinstall.status"
	// KeyTaxAutoInstallDeclined holds the id of the tax plugin the operator
	// uninstalled (or dismissed) after it was installed automatically, so the
	// retry never reinstalls it (ADR-0172 §5). Per-till.
	KeyTaxAutoInstallDeclined = "setup.tax_autoinstall.declined"
	// KeyLocaleSwitchPending holds the locale a manager picked in Settings →
	// Language before its language pack was installed (ut-docs#4477, ADR-0160
	// §6), as "<locale>@<unix seconds of the pick>". The pack is queued on
	// KeyPendingBasePlugins; the Language card's status chip applies this
	// locale through the normal save once it is installed (within an hour of
	// the pick), then clears it. Per-till like the queue: the key sits under
	// data's "setup.pending_base_plugins" per-till prefix.
	KeyLocaleSwitchPending = "setup.pending_base_plugins_locale_switch"
	// KeyTSEProvisioningState holds the JSON lifecycle state of the German
	// TSE reseller-provisioning flow (ADR-0053, ut-docs#802): written by the
	// setup wizard the instant a complete business identity is submitted
	// (BEFORE any network attempt, so an offline wizard run survives), moved
	// through pending_kickoff → awaiting_ready by the kickoff call/retry,
	// and cleared on confirmed local receipt of the operational credential.
	// Empty/unset means nothing in flight. Distinct from Germany's
	// per-country posture row (fiscal.SigningDeviceConfiguredKey("DE"),
	// ADR-0083), which only ever flips true on that confirmed receipt —
	// never optimistically.
	KeyTSEProvisioningState = "fiscal.tse_provisioning_state"
	// KeyPendingFiscalSignRetries used to hold the JSON list of sales
	// queued for background re-signing under fiscal.sign.ask's old
	// proceed-and-declare retry loop (ADR-0044 Decision 1, ut-docs#675).
	// That retry mechanism was removed outright (ADR-0056, ut-docs#839 —
	// TSE vendors do not permit belated signing of a completed
	// transaction), so this key is READ ONLY by the one-time boot
	// migration (pages.dropStaleFiscalSignRetryQueue), which clears any
	// value a pre-1.4.0 build left behind. No live code path ever writes
	// it.
	KeyPendingFiscalSignRetries = "fiscal.pending_sign_retries"
)

// Report retention modes (KeyReportRetentionMode values). Till is the
// default/fallback; cloud and both upload to the cloud and need an active
// subscription with cloud_backup to be chosen (ADR-0147 §1).
const (
	ReportRetentionModeTill  = data.ReportRetentionModeTill
	ReportRetentionModeCloud = data.ReportRetentionModeCloud
	ReportRetentionModeBoth  = data.ReportRetentionModeBoth
)

// DefaultIdleLockMinutes locks an unattended till after 10 minutes unless
// configured otherwise (docs: pos-auth.md idle auto-lock).
const DefaultIdleLockMinutes = 10

// DefaultKioskIdleResetSeconds reloads an idle self-order kiosk back to its
// start screen after 60s unless configured otherwise (ADR-0020) — distinct
// from DefaultIdleLockMinutes, which revokes a cashier SESSION; the kiosk
// route is auth-exempt (no session to revoke).
const DefaultKioskIdleResetSeconds = 60

// DefaultWindowMode is the till's window-mode default (ut-docs#608 scaffold)
// until a shop owner picks something else.
const DefaultWindowMode = "normal"

// validWindowModes is the closed enum KeyWindowMode is allowed to hold.
var validWindowModes = map[string]bool{
	"fullscreen": true,
	"kiosk":      true,
	"maximized":  true,
	"normal":     true,
}

// The three sale.browsing_mode values (ut-docs#2499) — see KeyBrowsingMode.
const (
	BrowsingModeCategoryTabs   = "category_tabs"
	BrowsingModeAllFilterChips = "all_filter_chips"
	BrowsingModeStripOverflow  = "strip_overflow"
)

// DefaultBrowsingMode is what a till whose KeyBrowsingMode row is missing
// or unrecognised browses with: category tiles (BA decision on
// ut-docs#2499 — the category-first default the researched competitor
// tills share).
const DefaultBrowsingMode = BrowsingModeCategoryTabs

// validBrowsingModes is the closed enum KeyBrowsingMode is allowed to hold
// — same defensive-clamp shape as validWindowModes above.
var validBrowsingModes = map[string]bool{
	BrowsingModeCategoryTabs:   true,
	BrowsingModeAllFilterChips: true,
	BrowsingModeStripOverflow:  true,
}

// ClampBrowsingMode returns mode unchanged if it's one of the three valid
// values, else DefaultBrowsingMode — used on load (defense against a
// corrupt/hand-edited row) and on save (defense in depth; the HTTP handler
// already validates, mirrors ClampWindowMode below).
func ClampBrowsingMode(mode string) string {
	if validBrowsingModes[mode] {
		return mode
	}
	return DefaultBrowsingMode
}

// ClampWindowMode returns mode unchanged if it's one of the four valid
// values, else DefaultWindowMode — used when loading (defense against
// corrupt/old stored data), when saving (defense in depth: the HTTP handler
// already rejects a bad value, but SaveState has other callers), and by the
// unauthenticated GET /api/window-mode endpoint (ut-docs#611) the desktop
// shell reads at launch, which needs the same normalization without
// duplicating the valid-mode enum. Exported for that last caller, outside
// this package.
func ClampWindowMode(mode string) string {
	if validWindowModes[mode] {
		return mode
	}
	return DefaultWindowMode
}

// IsChromeHiding reports whether mode hides the OS window chrome — the
// pair of modes an operator cannot leave without a working exit
// (ADR-0064). One predicate, used by every server-side site that cares
// (the GET /api/window-mode fail-closed downgrade in particular), so the
// pair can never drift between call sites. The desktop shell's own
// flagsForWindowMode (cmd/unitill-desktop/window_mode.go) encodes the same
// pairing — fullscreen and kiosk both map to undecorated-fullscreen — and
// must be kept in agreement by hand: there is no shared package between
// the two binaries.
func IsChromeHiding(mode string) bool {
	return mode == "fullscreen" || mode == "kiosk"
}

// KioskPaymentModeKiosk is the default self-order checkout mode: the
// existing card/contactless payment-picker flow (ADR-0020). Note this is a
// different axis from KeyWindowMode's own "kiosk" value above (that one is
// the till's window/process display mode) — same word, unrelated settings.
const KioskPaymentModeKiosk = "kiosk"

// KioskPaymentModeCounter is the "pay at counter" self-order checkout mode
// (ut-docs#582): the kiosk takes the order and sends it to the kitchen but
// never charges anything.
const KioskPaymentModeCounter = "counter"

// DefaultKioskPaymentMode is KioskPaymentModeKiosk — an upgraded till with
// no explicit choice yet must keep behaving exactly as it always has.
const DefaultKioskPaymentMode = KioskPaymentModeKiosk

// validKioskPaymentModes is the closed enum KeyKioskPaymentMode is allowed
// to hold — same defensive-clamp shape as validWindowModes above.
var validKioskPaymentModes = map[string]bool{
	KioskPaymentModeKiosk:   true,
	KioskPaymentModeCounter: true,
}

// ClampKioskPaymentMode returns mode unchanged if it's one of the two valid
// values, else DefaultKioskPaymentMode — used when loading (defense against
// corrupt/old stored data) and when saving (defense in depth, mirrors
// ClampWindowMode).
func ClampKioskPaymentMode(mode string) string {
	if validKioskPaymentModes[mode] {
		return mode
	}
	return DefaultKioskPaymentMode
}

// MinBasketPanelWidthRem is the sell-screen basket column's minimum width in
// rem when an operator drags the basket/products divider (ut-docs#2308) —
// matches app.css's own pre-existing `.pos-container` basket-column floor
// (`minmax(22rem, ...)`, ut-docs#213: below this the item-name column wraps
// to 3 lines on classic scrollbars/wider font metrics and pushes the remove
// button off-panel). Also mirrored in app.css's `--pos-basket-min-w` root
// custom property, which is what the live drag handler (index.html) and the
// CSS grid track itself actually clamp against — this constant only bounds
// the value the settings API accepts before it's ever persisted; keep both
// numbers in sync by hand if either ever changes.
const MinBasketPanelWidthRem = 22.0

// MaxBasketPanelWidthRem is a generous sanity ceiling on the PERSISTED
// value alone (mirrored in app.css's `--pos-basket-max-w`) — the real
// day-to-day clamp is enforced live, both by the CSS grid track floor on
// the products/tender column (app.css's own `--pos-products-min-w` on that
// track, so the grid itself refuses to starve the products pane regardless
// of what this says) and by the drag handler's own live
// getBoundingClientRect() measurement (index.html), which never lets a
// drag exceed the CURRENT container's real available width. This bound
// only guards a directly-POSTed or hand-edited value, nowhere near a real
// screen, from being stored at all.
const MaxBasketPanelWidthRem = 60.0

// ClampBasketPanelWidthRem clamps v into [MinBasketPanelWidthRem,
// MaxBasketPanelWidthRem] and rounds to 2 decimal places (a live drag's raw
// pixel-to-rem conversion can carry long float tails; nothing needs more
// precision than that here). v<=0 passes through unchanged as 0 — the
// "unset, use the built-in default" sentinel, never itself a size to clamp
// into range. Used on load (defense against a corrupt/hand-edited row) and
// on save (defense in depth — the HTTP handler already validates, mirrors
// ClampWindowMode/ClampKioskPaymentMode above).
func ClampBasketPanelWidthRem(v float64) float64 {
	if v <= 0 {
		return 0
	}
	if v < MinBasketPanelWidthRem {
		v = MinBasketPanelWidthRem
	}
	if v > MaxBasketPanelWidthRem {
		v = MaxBasketPanelWidthRem
	}
	return math.Round(v*100) / 100
}

// LoadState pulls settings from the DB-backed settings store with cfg defaults.
// A failed read falls back to the default like a missing row; callers that
// must not act on a defaulted value use LoadStateChecked.
func LoadState(ctx context.Context, store *settings.Store, cfg *config.Config) RuntimeState {
	st, _ := LoadStateChecked(ctx, store, cfg)
	return st
}

// LoadStateChecked is LoadState that also returns the first read error, so a
// caller can tell a defaulted value from a stored one (ut-docs#3245: pushing
// a transient read failure's default tax rate to every live basket).
func LoadStateChecked(ctx context.Context, store *settings.Store, cfg *config.Config) (RuntimeState, error) {
	var readErr error
	get := func(key, def string) string {
		v, ok, err := store.Get(ctx, key)
		if err != nil && readErr == nil {
			readErr = fmt.Errorf("read %s: %w", key, err)
		}
		if ok && strings.TrimSpace(v) != "" {
			return v
		}
		return def
	}

	st := RuntimeState{
		Theme:                  get(KeyTheme, cfg.Theme),
		Currency:               get(KeyCurrency, cfg.Locales.Currency),
		CurrencyDisplay:        ClampCurrencyDisplay(get(KeyCurrencyDisplay, httpx.CurrencyDisplayAuto)),
		CurrencyOwnSymbol:      ClampCurrencyOwnSymbol(get(KeyCurrencyOwnSymbol, "")),
		Country:                get(KeyCountry, "GB"),
		Region:                 get(KeyRegion, ""),
		Locale:                 get(KeyLocale, cfg.Locales.Locale),
		TaxRateBP:              cfg.Locales.TaxRateBP,
		TaxInclusive:           cfg.Locales.TaxInclusive,
		AllowNegativeInventory: false,
	}

	if v := get(KeyTaxInclusive, strconv.FormatBool(cfg.Locales.TaxInclusive)); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			st.TaxInclusive = b
		}
	}
	if v := get(KeyUIScale, ""); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			st.UIScale = f
		}
	}
	if v := get(KeyBasketPanelWidth, ""); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			st.BasketPanelWidthRem = ClampBasketPanelWidthRem(f)
		}
	}
	// store.tax_rate is a percent string, fractional allowed ("8.1" →
	// 810 bp, ut-docs#3259); an unreadable value keeps cfg's default.
	if bp, ok := taxrate.ParsePercent(get(KeyTaxRate, "")); ok {
		st.TaxRateBP = bp
	}
	if v := get(KeyServiceChargeRate, "0"); v != "" {
		if bp, ok := ParseServiceChargeRateBasisPoints(v); ok {
			st.ServiceChargeRateBasisPoints = bp
		}
	}
	if v := get(KeyAllowNegativeInventory, strconv.FormatBool(st.AllowNegativeInventory)); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			st.AllowNegativeInventory = b
		}
	}
	st.BrowsingMode = ClampBrowsingMode(get(KeyBrowsingMode, DefaultBrowsingMode))
	st.IdleLockMinutes = DefaultIdleLockMinutes
	if v := get(KeyIdleLock, ""); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			st.IdleLockMinutes = n
		}
	}
	// On-screen keyboard: auto = only on touch screens (pointer: coarse).
	st.OSKMode = get(KeyOSK, "auto")

	st.KioskIdleResetSeconds = DefaultKioskIdleResetSeconds
	if v := get(KeyKioskIdleReset, ""); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			st.KioskIdleResetSeconds = n
		}
	}

	st.KioskPaymentMode = ClampKioskPaymentMode(get(KeyKioskPaymentMode, DefaultKioskPaymentMode))

	st.WindowMode = ClampWindowMode(get(KeyWindowMode, DefaultWindowMode))

	st.LaunchOnStartup = false
	if v := get(KeyLaunchOnStartup, "false"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			st.LaunchOnStartup = b
		}
	}

	return st, readErr
}

// ParseServiceChargeRateBasisPoints parses the decimal-percent string
// persisted under KeyServiceChargeRate (e.g. "12.5") into basis points
// (1250), half-up rounded. A whole-percent string written by a pre-#244
// version ("12") still parses correctly (1200bp) — no migration needed,
// the on-disk key and its string format are unchanged. Returns ok=false
// for a negative, non-finite (NaN/Inf — strconv.ParseFloat accepts
// "NaN"/"Inf"/"Infinity" as valid floats, and float64->int conversion of
// either is undefined behaviour, not a clamped/zero value) or unparsable
// value, so the caller can fall back to a default (LoadState) or reject
// the input outright (the settings-upsert handler).
func ParseServiceChargeRateBasisPoints(v string) (int, bool) {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f < 0 || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return int(math.Round(f * 100)), true
}

// FormatServiceChargeRatePercent renders basis points back to the
// decimal-percent string ParseServiceChargeRateBasisPoints reads (e.g.
// 1250 -> "12.5", 1200 -> "12" — no spurious ".0").
func FormatServiceChargeRatePercent(bp int) string {
	return strconv.FormatFloat(float64(bp)/100, 'f', -1, 64)
}

// ServiceChargeForbidden reports whether the shop's country bans a
// service-charge/cover line on the bill outright (ut-docs#962 — Turkey,
// since the 2026-01-30 Fiyat Etiketi Yönetmeliği amendment). One predicate,
// so the settings-upsert refusal and the engine-config backstop can never
// disagree about which shops are covered.
//
// The match is deliberately lenient (trimmed, case-insensitive) where
// fiscal.RequiresHardGate's "DE" match is deliberately strict: there, a
// loose match would BLOCK a sale, so a mis-cased code must not widen the
// gate; here, a loose match can only omit a line that is illegal to print,
// so leniency is the fail-closed direction. The setup wizard persists
// uppercase, but /api/settings/upsert, a restored backup and a hand-edited
// settings row can all carry any casing.
//
// ADR-0062 Decision 3: the ban covers the WHOLE charge list, not just the
// merchant-rate item — every pos.Config construction site also sets
// ChargesForbidden from this, and the tender handler passes it to
// pos.BuildCharges, so a plugin-declared charge.policy.ask levy is
// suppressed too.
func ServiceChargeForbidden(country string) bool {
	return strings.EqualFold(strings.TrimSpace(country), "TR")
}

// EffectiveServiceChargeRateBP is the service-charge rate actually applied
// by an engine — st.ServiceChargeRateBasisPoints, EXCEPT for Turkey, where
// a service-charge/cover line on a bill has been illegal since the
// 2026-01-30 Fiyat Etiketi Yönetmeliği amendment (ut-docs#962): every
// pos.Config{ServiceChargeRateBasisPoints: ...} construction site in
// internal/pages uses this instead of the raw field, so a stale or
// misconfigured nonzero rate can never reach a Turkish till's basket
// preview or tender path — the line becomes structurally unreachable, not
// a rejected sale. Rejecting the whole sale over an illegal-to-charge
// component the till can simply omit would trade a compliance risk for an
// availability one, which offline-first (ADR-0003) rules out. The
// settings-upsert handler (settings_page.go) is the primary defense that
// refuses to let a TR shop save a nonzero rate in the first place; this is
// the fail-closed backstop for whatever reaches here regardless (a rate
// saved before the shop's country was set to TR, a directly-edited DB,
// etc.).
func EffectiveServiceChargeRateBP(st RuntimeState) int {
	if ServiceChargeForbidden(st.Country) {
		return 0
	}
	return st.ServiceChargeRateBasisPoints
}

// SaveState writes every field in one transaction (store.SetMany), so a
// mid-way failure (disk full, SQLITE_BUSY) never leaves a partial mix of
// old and new settings behind — matching Store.SaveRuntimeConfig's guarantee.
//
// WindowMode and LaunchOnStartup (ut-docs#608 scaffold) are OUT-OF-BAND
// managed: a separate process — the `provision-desktop-kiosk-defaults` CLI,
// run once by packaging/scripts/postinstall.sh — can write them straight to
// the DB without this server process ever observing it in its own cached
// RuntimeState (common.Deps.State, populated once at boot by LoadState).
// Every SaveState caller except the two handlers that deliberately set a
// NEW value (POST /api/settings/window-mode,
// POST /api/settings/launch-on-startup — both set the matching *Changed
// field below) builds st from a stale d.CurrentState() snapshot and was
// never asked to touch these two fields. So unless the caller marks its
// intent, re-read the live persisted value here and let it win, instead of
// silently reverting whatever the out-of-band writer most recently set.
// ut-docs#1555: this is exactly how finishing the first-boot setup wizard
// was reverting a freshly-provisioned Pi's kiosk mode back to windowed —
// postinstall.sh's own `systemctl try-restart` closes most of the window,
// but not all of it (a save that races the restart, or one that runs before
// it). This fix closes the persistence race — the DB row itself can no
// longer be silently reverted — but it is NOT a substitute for that
// restart: SaveState takes st BY VALUE, so its own corrected WindowMode/
// LaunchOnStartup never reaches back to the caller's in-memory
// d.CurrentState()/d.SetState(st) — those still cache whatever stale value
// the caller already had. The restart is what keeps the IN-MEMORY half
// (GET /api/window-mode, the desktop shell's autostart reconciliation)
// correct; removing it on the strength of this fix alone would reopen
// exactly the "shell reads launch_on_startup=false and deletes its own
// autostart entry" failure postinstall.sh's own comment already documents.
// staleStores holds the settings stores whose in-memory RuntimeState is
// known to be behind them: a settings re-derive was skipped because its
// read failed (pages.newRederiveSettings). Cleared by the next re-derive
// that reads the store. Keyed by store so one process with several stores
// (the tests) keeps them apart.
var staleStores sync.Map // *settings.Store -> struct{}

// MarkStateStale records whether the in-memory state is behind store.
func MarkStateStale(store *settings.Store, v bool) {
	if v {
		staleStores.Store(store, struct{}{})
		return
	}
	staleStores.Delete(store)
}

// StateStale reports whether the in-memory state is behind store.
func StateStale(store *settings.Store) bool {
	_, stale := staleStores.Load(store)
	return stale
}

// ErrStateStale is SaveState's refusal while the in-memory state is behind
// the store.
var ErrStateStale = errors.New("settings: the till has not yet read a change to its stored settings; nothing was saved")

func SaveState(ctx context.Context, store *settings.Store, st RuntimeState) error {
	return saveState(ctx, store, st, store.SetMany)
}

// SaveStateBeforeFirstSale is SaveState for a state with another currency: see
// data.SettingsRepo.SetManyBeforeFirstSale.
func SaveStateBeforeFirstSale(ctx context.Context, store *settings.Store, st RuntimeState) error {
	return saveState(ctx, store, st, store.SetManyBeforeFirstSale)
}

func saveState(ctx context.Context, store *settings.Store, st RuntimeState, write func(context.Context, map[string]string) error) error {
	// The Get-then-SetMany is NOT one transaction (ut-docs#1555 review
	// finding F4): a deliberate window-mode/launch-on-startup change racing
	// a concurrent unrelated Settings save could theoretically interleave
	// and lose the deliberate change. Narrow in practice (Settings writes
	// are operator-paced, one operator per till) and accepted rather than
	// wrapped in an explicit store-level transaction for two single-key
	// reads.
	// SaveState rewrites EVERY state key from memory. While memory is behind
	// the store (a pulled or directive-written value not yet re-derived),
	// that would write the old values back over the new ones: refused. The
	// re-derive retries by itself and clears the mark.
	if StateStale(store) {
		return ErrStateStale
	}
	// settings-write:allow the helper itself: every caller in internal/pages is guarded for common.SaveState (ut-docs#2979)
	return write(ctx, StateKV(ctx, store, st))
}

// SaveBootState is SaveState for the boot-time "persist resolved defaults"
// call: identical, except it does not write the theme when no theme row exists
// yet. An unset theme means "the config default" (LoadState falls back to it),
// and persisting it would make the row look chosen, so the joined-till
// per-till template seed — which never overwrites a set theme — could not
// take effect (ut-docs#6347). Every other key is written as SaveState does.
func SaveBootState(ctx context.Context, store *settings.Store, st RuntimeState) error {
	kv := StateKV(ctx, store, st)
	if cur, ok, err := store.Get(ctx, KeyTheme); err != nil || !ok || strings.TrimSpace(cur) == "" {
		delete(kv, KeyTheme)
	}
	// settings-write:allow boot-time twin of SaveState (ut-docs#6347)
	return store.SetMany(ctx, kv)
}

// StateKV is the settings rows SaveState writes for st, with SaveState's
// window-mode/launch-on-startup read-back already applied. Split out for
// the additional-till write-through (ut-docs#2948), which must route the
// shop-wide rows through the main till instead of writing them here.
func StateKV(ctx context.Context, store *settings.Store, st RuntimeState) map[string]string {
	// writeWindowMode/writeLaunchOnStartup: normally always true (both keys
	// are always part of this transaction, like every other field here).
	// Set false only on a transient store.Get error for a field this call
	// wasn't asked to change — leaving the persisted row untouched is safer
	// than either trusting a possibly-stale st value (the bug this whole
	// guard exists to close) or aborting the entire save over one field
	// (ut-docs#1555 review finding F3).
	writeWindowMode, writeLaunchOnStartup := true, true
	if !st.WindowModeChanged {
		v, ok, err := store.Get(ctx, KeyWindowMode)
		switch {
		case err != nil:
			writeWindowMode = false
		case ok && strings.TrimSpace(v) != "":
			st.WindowMode = ClampWindowMode(v)
		}
	}
	if !st.LaunchOnStartupChanged {
		v, ok, err := store.Get(ctx, KeyLaunchOnStartup)
		switch {
		case err != nil:
			writeLaunchOnStartup = false
		case ok && strings.TrimSpace(v) != "":
			if b, err := strconv.ParseBool(v); err == nil {
				st.LaunchOnStartup = b
			}
		}
	}

	kv := map[string]string{
		KeyTheme:                  st.Theme,
		KeyCurrency:               st.Currency,
		KeyCurrencyDisplay:        ClampCurrencyDisplay(st.CurrencyDisplay),
		KeyCurrencyOwnSymbol:      ClampCurrencyOwnSymbol(st.CurrencyOwnSymbol),
		KeyCountry:                st.Country,
		KeyRegion:                 st.Region,
		KeyLocale:                 st.Locale,
		KeyTaxInclusive:           strconv.FormatBool(st.TaxInclusive),
		KeyTaxRate:                taxrate.FormatPercent(st.TaxRateBP), // "19" / "8.1" (ut-docs#3259)
		KeyServiceChargeRate:      FormatServiceChargeRatePercent(st.ServiceChargeRateBasisPoints),
		KeyAllowNegativeInventory: strconv.FormatBool(st.AllowNegativeInventory),
		KeyBrowsingMode:           ClampBrowsingMode(st.BrowsingMode),
		KeyIdleLock:               strconv.Itoa(st.IdleLockMinutes),
		KeyKioskIdleReset:         strconv.Itoa(st.KioskIdleResetSeconds),
		KeyKioskPaymentMode:       ClampKioskPaymentMode(st.KioskPaymentMode),
	}
	// ut-docs#7908: a code default is not a choice. Persisting
	// pos.allow_negative_inventory=false / sale.browsing_mode=category_tabs
	// when no row exists (boot, or any unrelated save) made them look set, so a
	// new shop's shop-type seed skipped them. Every reader falls back to the
	// same default when the row is absent (LoadState, ShopStockUntracked), so
	// leaving it unwritten changes nothing but lets the seed apply. A row that
	// exists (an explicit choice, or any existing shop's) is always written.
	for k, def := range map[string]string{
		KeyAllowNegativeInventory: "false",
		KeyBrowsingMode:           DefaultBrowsingMode,
	} {
		if kv[k] != def {
			continue
		}
		if _, ok, err := store.Get(ctx, k); err == nil && !ok {
			delete(kv, k)
		}
	}
	if writeWindowMode {
		kv[KeyWindowMode] = ClampWindowMode(st.WindowMode)
	}
	if writeLaunchOnStartup {
		kv[KeyLaunchOnStartup] = strconv.FormatBool(st.LaunchOnStartup)
	}
	if st.UIScale > 0 {
		kv[KeyUIScale] = strconv.FormatFloat(st.UIScale, 'f', -1, 64)
	}
	// Unlike UIScale's plain `> 0` guard, a 0 here is written when the
	// caller deliberately means it (BasketPanelWidthRemChanged, set by the
	// reset handler) — see that field's own doc comment (deps.go) for why
	// UIScale's shape alone can't support a real reset affordance.
	if w := ClampBasketPanelWidthRem(st.BasketPanelWidthRem); w > 0 {
		kv[KeyBasketPanelWidth] = strconv.FormatFloat(w, 'f', -1, 64)
	} else if st.BasketPanelWidthRemChanged {
		kv[KeyBasketPanelWidth] = ""
	}
	if st.OSKMode != "" {
		kv[KeyOSK] = st.OSKMode
	}
	return kv
}

func BuildMenu(base []MenuItem, pm *plugins.Manager) []MenuItem {
	items := append([]MenuItem{}, base...)
	for _, p := range pm.MenuPlugins {
		if p.Route == "" || p.Label == "" {
			continue
		}
		// ut-docs#3817: no tile under a core-reserved route — findPageEntry
		// never dispatches one, so the tile would open a 404. Covers a plugin
		// installed before install time refused such a route (ut-docs#3786).
		if _, reserved := plugins.ReservedPageRoutePrefix(p.Route); reserved {
			continue
		}
		items = append(items, MenuItem{Href: p.Route, Label: p.Label, Icon: p.Icon, Slot: p.Slot})
	}
	return items
}

// OverridesDoc reads the shop's own deviations from its shop type (ADR-0254,
// ut-docs#8123): the shop.overrides setting. Nil-safe on the store; a
// malformed value overrides nothing rather than failing the Menu.
func OverridesDoc(ctx context.Context, s *settings.Store) shopoverrides.Doc {
	if s == nil {
		return shopoverrides.Parse("")
	}
	raw, _, err := s.Get(ctx, shopoverrides.Key)
	if err != nil {
		return shopoverrides.Parse("")
	}
	return shopoverrides.Parse(raw)
}

// RestoredMenuKeys are the Menu tiles the shop brought back although a shop
// type or plugin hides them (override state "shown", Settings -> Menu).
func RestoredMenuKeys(ctx context.Context, s *settings.Store) map[string]bool {
	return OverridesDoc(ctx, s).Tiles(shopoverrides.TileShown)
}

// UserHiddenMenuKeys are the Menu tiles the shop hid itself (override state
// "hidden").
func UserHiddenMenuKeys(ctx context.Context, s *settings.Store) map[string]bool {
	return OverridesDoc(ctx, s).Tiles(shopoverrides.TileHidden)
}

// BuildMenuAmendments is BuildMenu's sibling for ADR-0088: the amendments
// the Menu renders with — every active layout plugin's MENU-SLOT amendments
// (ut-docs#1911: pm.LayoutAmendments is now a flat pool spanning every
// registered slot, so this filters to its own before applying restores —
// an Items-slot amendment restoring nothing here, but also never wrongly
// reaching Menu's Resolve call), minus the hides the merchant restored.
// Returns nil when nothing applies, so the zero-plugin render path stays
// uislot.Resolve's length-check fast path. Nil-safe on pm. Read
// pm.LayoutAmendments only under PluginMu (both callers do).
func BuildMenuAmendments(pm *plugins.Manager, restored map[string]bool) []uislot.Amendment {
	if pm == nil || len(pm.LayoutAmendments) == 0 {
		return nil
	}
	out := make([]uislot.Amendment, 0, len(pm.LayoutAmendments))
	for _, a := range pm.LayoutAmendments {
		if a.Slot != uislot.MenuSlot {
			continue
		}
		if a.Hide && restored[a.Key] {
			continue
		}
		out = append(out, a)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// BuildItemsAmendments is BuildMenuAmendments' twin for the Items slot
// (ut-docs#1911) — every active layout plugin's ITEMS-SLOT amendments, out
// of the same flat pm.LayoutAmendments pool. No restored-hides parameter:
// unlike Menu, the Items slot has no "Settings → Hidden ... rows" restore
// surface yet (see Deps.ItemsAmendments' own doc comment for why that's a
// deliberate, flagged gap rather than an oversight), so every active hide
// simply applies. Nil-safe on pm, same zero-plugin fast path as its twin.
func BuildItemsAmendments(pm *plugins.Manager) []uislot.Amendment {
	return buildSlotAmendments(pm, uislot.ItemsSlot)
}

// BuildRailAmendments is BuildItemsAmendments' twin for the rail slot
// (ADR-0088 Decision J, ut-docs#1912): every active layout plugin's
// RAIL-SLOT amendments out of the same flat pm.LayoutAmendments pool. No
// restored-hides parameter for the same reason as Items — hide is refused
// for this slot at install, so there is nothing to restore. Nil-safe on
// pm, same zero-plugin fast path (nil result → uislot.Resolve's
// length-check path, and httpx's prebuilt core rail view).
func BuildRailAmendments(pm *plugins.Manager) []uislot.Amendment {
	return buildSlotAmendments(pm, uislot.RailSlot)
}

// BuildSettingsAmendments is BuildItemsAmendments' twin for the /settings
// sidebar slot (ADR-0088, ut-docs#1913): every active layout plugin's
// SETTINGS-SLOT amendments out of the same flat pm.LayoutAmendments pool.
// No restored-hides parameter for the same reason as Items/Rail — hide is
// refused for this slot at install (settingsSpec's allowHide is false), so
// there is nothing to restore yet.
func BuildSettingsAmendments(pm *plugins.Manager) []uislot.Amendment {
	return buildSlotAmendments(pm, uislot.SettingsSlot)
}

// buildSlotAmendments is the shared body of the restore-less slot builders
// (Items, Rail): filter the flat pool to one slot, nil when nothing
// applies. Read pm.LayoutAmendments only under PluginMu (every caller does
// — guard-plugin-menu-read.sh allowlists their call sites).
func buildSlotAmendments(pm *plugins.Manager, slot string) []uislot.Amendment {
	if pm == nil || len(pm.LayoutAmendments) == 0 {
		return nil
	}
	out := make([]uislot.Amendment, 0, len(pm.LayoutAmendments))
	for _, a := range pm.LayoutAmendments {
		if a.Slot != slot {
			continue
		}
		out = append(out, a)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ClampCurrencyDisplay returns mode if it is a storable currency display
// mode, else auto (the empty/unset value is auto). Validation that must
// refuse a bad value (the settings save) uses httpx.IsCurrencyDisplayMode.
func ClampCurrencyDisplay(mode string) string {
	if httpx.IsCurrencyDisplayMode(mode) {
		return mode
	}
	return httpx.CurrencyDisplayAuto
}

// InitCurrencyFromState publishes the shop currency AND its display mode to
// httpx. Every place that publishes the currency calls this, never
// httpx.InitCurrency alone, so a new publisher cannot leave the display mode
// stale (TestInitCurrencyOnlyThroughStateHelper, ut-docs#5410).
func InitCurrencyFromState(st RuntimeState) {
	httpx.InitCurrency(st.Currency)
	httpx.InitCurrencyDisplay(st.CurrencyDisplay)
	httpx.InitCurrencyOwnSymbol(st.CurrencyOwnSymbol)
}

// ClampCurrencyOwnSymbol returns record if it is a well-formed own-symbol
// record, else "" (no own symbol): a malformed stored value is never
// written on a screen or a receipt.
func ClampCurrencyOwnSymbol(record string) string {
	if _, _, _, ok := httpx.ParseCurrencyOwnSymbol(record); ok {
		return record
	}
	return ""
}

// RailRestoredPrefix marks a rail icon's key in the restored-keys setting, so
// restoring Order status on the rail does not also restore the Menu tile of the
// same path (ADR-0088 amendment, ut-docs#7941).
const RailRestoredPrefix = "rail:"

// RailRestored is the restored rail keys (prefix stripped) out of the shared
// restored-keys set.
func RailRestored(restored map[string]bool) map[string]bool {
	out := map[string]bool{}
	for k, on := range restored {
		if on && strings.HasPrefix(k, RailRestoredPrefix) {
			out[strings.TrimPrefix(k, RailRestoredPrefix)] = true
		}
	}
	return out
}
