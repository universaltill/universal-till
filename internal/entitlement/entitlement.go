// Package entitlement is the till-side cache and evaluation of the ADR-0060
// subscription entitlement model (ut-docs#2547): the shop's plan tier as
// last confirmed by the cloud's POST /v1/stores/sync response, cached in the
// settings KV, and EffectivePlan — the one function the till consults to
// decide whether a store-wide paid capability is on. The same sync-response
// block also carries ADR-0117 §2's cloud_link tier (ut-docs#2821) — a
// separate setting family (Key*, LinkTier/LinkMode, CloudLink) cached and
// staled the same way, since it rides the same block and the same
// last_confirmed_at.
//
// NEVER A SALE GATE (ADR-0060 §5 and §7, ADR-0027 §1). Nothing on the sale
// path — basket, tender, fiscal signing, receipt, EOD — may read this
// package. salepath_imports_test.go enforces that internal/pos,
// internal/fiscal and internal/print do not import it, directly or
// transitively. A lapsed or stale entitlement degrades paid cloud surfaces to
// the free Local tier; it never stops a sale and never soft-disables a
// mandated fiscal plugin. The same applies to cloud_link: a stale or
// periodic tier only means the till stays on the 2-minute check-in
// (ADR-0117 §8) — never a sale-path concern.
//
// The vocabulary (plans, capabilities, Allows) mirrors ut-cloud's
// internal/subscription package; both fail closed on unknown values.
package entitlement

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Settings keys of the cached entitlement (ADR-0060 §4). They live here, not
// in internal/pages/common, for the same reason internal/fiscal's Key*
// constants do: the writer (internal/cloudsync) is not a page package.
const (
	// KeyPlan: local | local_plus | shop | pro | chain.
	KeyPlan = "entitlement.plan"
	// KeySubscriptionStatus: active | lapsed | none.
	KeySubscriptionStatus = "entitlement.subscription_status"
	// KeyExpiresAt: UTC RFC3339, or empty. DISPLAY ONLY — never evaluated
	// (ADR-0060 §5).
	KeyExpiresAt = "entitlement.expires_at"
	// KeyLastConfirmedAt: UTC RFC3339 of the till's own clock at the last
	// successful read of a valid entitlement block.
	KeyLastConfirmedAt = "entitlement.last_confirmed_at"
	// KeyLastPaidAt: UTC RFC3339 of the last time a cached block said
	// active on a plan that allows cloud_sync. Anchors the renewal watch's
	// 90 days (ADR-0148 amendment 2026-10-14, ut-docs#4285).
	KeyLastPaidAt = "entitlement.last_paid_at"
	// KeyLapsedSeenAt: UTC RFC3339 of the first time this till saw a
	// lapsed block (written once, cleared by an active block). The watch's
	// anchor for a till with no KeyLastPaidAt (ut-docs#4285).
	KeyLapsedSeenAt = "entitlement.lapsed_seen_at"
	// KeyCloudLinkTier: realtime | periodic (ADR-0117 §2). Deliberately not
	// under the "entitlement." prefix (a different setting family), but
	// rewritten on the same cadence as the block above — PerTillSettingPrefixes
	// excludes "cloud.link_" from admin sync for exactly the same reason
	// (ut-docs#2792): every valid block rewrites it, so syncing it shop-wide
	// would move the main till's admin fingerprint every cloud tick.
	KeyCloudLinkTier = "cloud.link_tier"
	// KeyCloudLinkMode: always | on_demand, only meaningful when
	// KeyCloudLinkTier is "realtime" — empty otherwise (ADR-0117 §2;
	// on_demand is a recorded option, not built).
	KeyCloudLinkMode = "cloud.link_mode"
	// KeyCloudLinkWantedUntil: RFC 3339 deadline of the cloud's on_demand
	// wake-up ("link_wanted_for_s" seconds after the last check-in that said
	// so; ut-docs#7101, ADR-0219). Empty = not wanted. Only read when the mode
	// is on_demand.
	KeyCloudLinkWantedUntil = "cloud.link_wanted_until"
	// KeyCatalogMaster: till | adopting | cloud — who masters the shop's
	// catalogue (ADR-0162 §1, ut-docs#4463). Cached with the block like the
	// rest (and per-till like them: "entitlement." in
	// data.PerTillSettingPrefixes); read through CatalogMaster.
	KeyCatalogMaster = "entitlement.catalog_master"
	// KeyShopCurrency: the shop's ISO 4217 currency as the cloud set it for
	// a store born on my. (ADR-0163 amendment 2026-10-16, ut-docs#4539),
	// normalised to three upper-case ASCII letters; "" when the block
	// carries none (a till-born store, an older cloud) or a malformed one.
	// Per-till like the rest of the block; read through ShopCurrency.
	KeyShopCurrency = "entitlement.shop_currency"
	// KeyShopCurrencyDecimals: the cloud's minor-unit digits for
	// KeyShopCurrency, "0".."4", or "". Informational: the till's own
	// currency table decides the decimals it sells with.
	KeyShopCurrencyDecimals = "entitlement.shop_currency_decimals"
	// KeyShopCurrencyAdopted: the shop currency this till last adopted by
	// itself (ADR-0163 amendment 2026-10-16), or unset. Written by the
	// till, never by Block.Values: a till adopts each shop value once, so
	// a manager who later chooses another currency is never overridden.
	// Per-till like the rest of "entitlement.".
	KeyShopCurrencyAdopted = "entitlement.shop_currency_adopted"
	// KeyStoreClaimed: "true" | "false" — whether the cloud says the store
	// has an owner (ADR-0060 amendment 2026-11, ut-docs#3532). Written only
	// when the block carries a JSON boolean, so a block without it (an
	// older cloud, an owner read that failed there) keeps the last value:
	// nothing ever clears it. No row = never told. Per-till like the rest
	// of "entitlement."; read through StoreClaimed. Wording only: NEVER a
	// sale gate (package doc).
	KeyStoreClaimed = "entitlement.claimed"
	// KeyTestShop: "true" | "false" — whether the cloud marks this shop a
	// test (sandbox) shop (ADR-0204, ut-docs#6739). Written only when the
	// block carries a JSON boolean, so an absent or unreadable value keeps
	// the last one (a failed cloud read never flips a test shop to live).
	// Read through TestShop for display (banner, receipt line), which stops
	// no sale. internal/fiscal reads it for real German signing. No
	// provider name anywhere in core.
	KeyTestShop = "entitlement.test_shop"
	// KeyDEFiscalProduction: "true" | "false" — the cloud's per-shop switch for
	// real German signing (ADR-0241, ut-docs#8924). Written only when the
	// block carries a JSON boolean: a failed cloud read never stops a
	// trading shop. Read by internal/fiscal, under its own name for this key.
	// It is no plan: no unpaid or ended subscription changes it (ADR-0060).
	KeyDEFiscalProduction = "entitlement.de_fiscal_production"
	// KeyCatalogTagsUpload: "true" | "false" — whether the cloud accepts an
	// item's `tags` in a catalogue change upload (contract
	// cloud-catalog-changes.md "Accepted fields": the block's
	// catalog_changes.fields.item lists it; ut-docs#7870, ADR-0246). Always
	// written: a block without the list, or with a list lacking "tags" (an
	// older or rolled-back cloud), writes "false", so the till never sends
	// the field ahead of the cloud. Per-till like the rest of
	// "entitlement."; read through CatalogTagsUpload. NEVER a sale gate.
	KeyCatalogTagsUpload = "entitlement.catalog_tags_upload"
	// KeyOrderTrackingPage: "true" | "false" — whether the cloud serves the
	// customer order-tracking page /o/{token} for this store (the block's
	// order_tracking_page; ADR-0070 amendment 2026-12-24, ut-docs#4238).
	// Always written, "false" when absent (an older or rolled-back cloud),
	// so a till never shows a QR that opens nothing. Per-till like the rest
	// of "entitlement."; read through OrderTrackingPage. NEVER a sale gate.
	KeyOrderTrackingPage = "entitlement.order_tracking_page"
	// KeyOnlineOrders: "true" | "false" — whether the cloud takes orders for
	// pickup from this shop's website (the block's online_orders;
	// ut-docs#1418, ADR-0285). Always written, "false" when absent. Read
	// through OnlineOrders. NEVER a sale gate.
	KeyOnlineOrders = "entitlement.online_orders"
	// KeyMainTillOrderTrackingPage: the same answer as this replica's MAIN
	// till last vouched it (Cached.OrderTrackingPage). Kept apart from the
	// replica's own KeyOrderTrackingPage: a replica's order reaches the
	// cloud only through a main till new enough to pass its token on, and
	// an older one never says true. Read through MainTillOrderTrackingPage.
	KeyMainTillOrderTrackingPage = "entitlement.main_till_order_tracking_page"
	// KeyOrderTrackingRefused holds "main_till_required" while the cloud
	// refuses this till's order-tracking writes because it is not the
	// store's recorded main till (written by cloudsync, ut-docs#4238 round
	// 3; here so the relay can read it without importing cloudsync).
	KeyOrderTrackingRefused = "cloudsync.order_tracking_refused"
	// KeyCatalogAllergens: "true" | "false" — the runtime switch of the
	// allergen editor (ut-docs#8365), default off, turned on in the cloud's
	// admin app without a till release. Always written, so a cloud that
	// stops sending it hides the editor again. It gates the EDITOR only:
	// stored declarations stay, sync and are reported either way. Per-till
	// like the rest of "entitlement."; read through CatalogAllergens. NEVER
	// a sale gate.
	KeyCatalogAllergens = "entitlement.catalog_allergens"
	// KeySetupReports lists, sorted and comma-separated, the parts of this
	// till's set-up the cloud asks for (ut-docs#8963): a printer's network
	// address leaves the till only while it is asked for. Always written, so
	// a cloud that stops asking stops the report. Read through
	// AsksSetupReport.
	KeySetupReports = "entitlement.setup_reports"
	// KeyOptionTaxCodes: "true" | "false" — the runtime switch of the tax code
	// field in the modifier option editor, default off, turned on in the
	// cloud's admin. It switches the field only: a code that is already set
	// always applies and always syncs, because switching it off must never
	// lower a tax. Kept and per till like the rest of "entitlement."; read
	// through OptionTaxCodes. NEVER a sale gate.
	KeyOptionTaxCodes = "entitlement.option_tax_codes"
)

// maxSetupReports bounds the cached list.
const maxSetupReports = 32

func isTrue(ctx context.Context, r Reader, key string) bool {
	v, found, err := r.Get(ctx, key)
	return err == nil && found && v == "true"
}

// OrderTrackingPage reports whether the cloud last said it serves the
// customer order-tracking page for this store (KeyOrderTrackingPage).
func OrderTrackingPage(ctx context.Context, r Reader) bool {
	return isTrue(ctx, r, KeyOrderTrackingPage)
}

// OrderTrackingRefused reports whether the cloud last refused this till's
// order-tracking writes with main_till_required (KeyOrderTrackingRefused).
// Any other refusal, no row or a read error is false.
func OrderTrackingRefused(ctx context.Context, r Reader) bool {
	v, found, err := r.Get(ctx, KeyOrderTrackingRefused)
	return err == nil && found && v == "main_till_required"
}

// OnlineOrders reports whether the cloud last said it takes orders from this
// shop's website (KeyOnlineOrders).
func OnlineOrders(ctx context.Context, r Reader) bool { return isTrue(ctx, r, KeyOnlineOrders) }

// MainTillOrderTrackingPage is OrderTrackingPage as this replica's main till
// vouched it (KeyMainTillOrderTrackingPage).
func MainTillOrderTrackingPage(ctx context.Context, r Reader) bool {
	return isTrue(ctx, r, KeyMainTillOrderTrackingPage)
}

// CatalogAllergens reports whether the allergen editor is switched on
// (KeyCatalogAllergens). No row, any other value or a read error is false.
func CatalogAllergens(ctx context.Context, r Reader) bool {
	v, found, err := r.Get(ctx, KeyCatalogAllergens)
	return err == nil && found && v == "true"
}

// AsksSetupReport reports whether the cloud asks for this part of the till's
// set-up (KeySetupReports). No row or a read error is false.
func AsksSetupReport(ctx context.Context, r Reader, name string) bool {
	v, found, err := r.Get(ctx, KeySetupReports)
	return err == nil && found && slices.Contains(strings.Split(v, ","), name)
}

// OptionTaxCodes reports whether the tax code field of the option editor is
// switched on (KeyOptionTaxCodes).
func OptionTaxCodes(ctx context.Context, r Reader) bool { return isTrue(ctx, r, KeyOptionTaxCodes) }

// CatalogTagsUpload reports whether the cloud last said it accepts an
// item's tags in a catalogue change upload (KeyCatalogTagsUpload). No row,
// any value but "true" or a read error is false: the till keeps a tag edit
// to itself until the cloud says it can take it. No Grace check, like
// CatalogMaster.
func CatalogTagsUpload(ctx context.Context, r Reader) bool {
	v, found, err := r.Get(ctx, KeyCatalogTagsUpload)
	return err == nil && found && v == "true"
}

// TestShop reports whether the cloud last said this is a test shop
// (KeyTestShop). No row, any other value or a read error is false.
func TestShop(ctx context.Context, r Reader) bool {
	v, found, err := r.Get(ctx, KeyTestShop)
	return err == nil && found && v == "true"
}

// knownBool reads one "true"/"false" row; nil for no row, anything else or a
// read error.
func knownBool(ctx context.Context, r Reader, key string) *bool {
	v, _, err := r.Get(ctx, key)
	if err != nil || (v != "true" && v != "false") {
		return nil
	}
	b := v == "true"
	return &b
}

// StoreClaimed is the cloud's last word on whether the store has an owner
// (KeyStoreClaimed). known is true only for the exact values "true" and
// "false"; no row, any other value or a read error is known=false and the
// caller falls back to its own inference. No Grace check — like
// CatalogMaster, it stays what the cloud last said.
func StoreClaimed(ctx context.Context, r Reader) (claimed, known bool) {
	v, found, err := r.Get(ctx, KeyStoreClaimed)
	if err != nil || !found {
		return false, false
	}
	switch v {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

// ShopCurrencyCode normalises a raw shop-currency value: trimmed and
// upper-cased, kept only when it is exactly three ASCII letters; anything
// else is "" (no shop currency). Whether this build knows the code is the
// caller's question, not this package's.
func ShopCurrencyCode(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if len(s) != 3 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 'A' || s[i] > 'Z' {
			return ""
		}
	}
	return s
}

// ShopCurrency is the cached shop currency (ADR-0163 amendment
// 2026-10-16). ok is false when there is none: no cache, an empty or
// malformed value, or a read error. No Grace check — like CatalogMaster,
// it stays what the cloud last said. NEVER a sale gate (package doc): only
// the till's currency reconcile and its status chip read it.
func ShopCurrency(ctx context.Context, r Reader) (code string, ok bool) {
	v, found, err := r.Get(ctx, KeyShopCurrency)
	if err != nil || !found {
		return "", false
	}
	code = ShopCurrencyCode(v)
	return code, code != ""
}

// Catalogue master modes (ADR-0162 §1). The cloud owns the mode; the till
// only caches it.
const (
	CatalogMasterTill     = "till"
	CatalogMasterAdopting = "adopting"
	CatalogMasterCloud    = "cloud"
)

// CatalogMasterMode normalises a raw catalog_master wire or cached value,
// fail safe: only the exact strings "cloud" and "adopting" keep their
// meaning; anything else — missing, an older cloud's omission, a value
// this build doesn't know — is "till", today's behaviour (ADR-0162 §1).
func CatalogMasterMode(raw string) string {
	switch raw {
	case CatalogMasterCloud, CatalogMasterAdopting:
		return raw
	}
	return CatalogMasterTill
}

// CatalogMaster is the cached catalogue master mode (ADR-0162 §1),
// normalised by CatalogMasterMode. Deliberately no Grace check: the ADR
// keeps a cached mode in force until the cloud says otherwise, never
// decided from a clock. No cache or a read error is "till". NEVER a sale
// gate (package doc): it only steers the cloud catalogue pull.
func CatalogMaster(ctx context.Context, r Reader) string {
	v, ok, err := r.Get(ctx, KeyCatalogMaster)
	if err != nil || !ok {
		return CatalogMasterTill
	}
	return CatalogMasterMode(v)
}

// Grace is how long a cached plan is honoured without a fresh confirmation
// from the cloud before EffectivePlan degrades to Local (ADR-0060 §5: one
// number, not per-capability, not configurable per shop).
const Grace = 7 * 24 * time.Hour

// Plan is a subscription tier (ADR-0060 §1).
type Plan string

const (
	PlanLocal Plan = "local" // the free tier; also the effective plan of an unenrolled till
	// PlanLocalPlus is the cheapest paid rung: off-site backup, cloud sync
	// and the browser catalogue, nothing that is Shop's (ut-docs#4243,
	// #5067). Mirrors ut-cloud's subscription.LocalPlus.
	PlanLocalPlus Plan = "local_plus"
	PlanShop      Plan = "shop"
	PlanPro       Plan = "pro"
	PlanChain     Plan = "chain"
)

var rank = map[Plan]int{PlanLocal: 0, PlanLocalPlus: 1, PlanShop: 2, PlanPro: 3, PlanChain: 4}

// Valid reports whether p is one of the five known tiers.
func (p Plan) Valid() bool {
	_, ok := rank[p]
	return ok
}

// Subscription status values as delivered by the cloud (StoreAccount).
const (
	StatusActive = "active"
	StatusLapsed = "lapsed"
	StatusNone   = "none"
)

func validStatus(s string) bool {
	return s == StatusActive || s == StatusLapsed || s == StatusNone
}

// Capability is a store-wide paid capability gated by tier (ADR-0060 §2).
type Capability string

const (
	CapCloudBackup           Capability = "cloud_backup"
	CapCloudSync             Capability = "cloud_sync"
	CapBrowserCatalog        Capability = "browser_catalog"
	CapManagedTSE            Capability = "managed_tse"
	CapOrderTracking         Capability = "order_tracking"
	CapOnlineOrdering        Capability = "online_ordering"
	CapCentralCatalog        Capability = "central_catalog"
	CapConsolidatedReporting Capability = "consolidated_reporting"
)

var minTier = map[Capability]Plan{
	CapCloudBackup:           PlanLocalPlus,
	CapCloudSync:             PlanLocalPlus,
	CapBrowserCatalog:        PlanLocalPlus,
	CapManagedTSE:            PlanShop,
	CapOrderTracking:         PlanShop,
	CapOnlineOrdering:        PlanPro, // table ordering on a guest's phone (owner 2026-12-24)
	CapCentralCatalog:        PlanChain,
	CapConsolidatedReporting: PlanChain,
}

// Capabilities returns every known capability, sorted, so a caller that
// reports the full capability set (GET /api/entitlement) cannot drift from
// minTier when a capability is added.
func Capabilities() []Capability {
	out := make([]Capability, 0, len(minTier))
	for c := range minTier {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Allows reports whether plan includes capability c. Unknown plan or
// capability → false (fail closed, same as ut-cloud's subscription.Allows).
func Allows(plan Plan, c Capability) bool {
	floor, ok := minTier[c]
	if !ok {
		return false
	}
	pr, ok := rank[plan]
	if !ok {
		return false
	}
	return pr >= rank[floor]
}

// PlanAtLeast reports whether plan ranks at or above floor. It is for a
// plan gate that is not a till capability (the cloud-hosted channel plugins,
// ADR-0169 s12.1, ut-docs#7769): a capability would list it among the paused
// features of a lapsed till. An unknown plan is never at least anything.
func PlanAtLeast(plan, floor Plan) bool {
	pr, ok := rank[plan]
	if !ok {
		return false
	}
	fr, ok := rank[floor]
	return ok && pr >= fr
}

// Reader is the slice of the settings store EffectivePlan needs;
// *data.SettingsRepo satisfies it.
type Reader interface {
	Get(ctx context.Context, key string) (string, bool, error)
}

// EffectivePlan is ADR-0060 §5's effectivePlan(): the cached plan when the
// cache says "active" and was confirmed no more than Grace before now;
// PlanLocal otherwise (no cache, unreadable cache, confirmed lapse/none,
// stale past Grace, or an unknown cached plan). A last_confirmed_at up to
// Grace in the future (clock skew) counts as fresh; further ahead is local. KeyExpiresAt is deliberately never
// read here — it is display-only.
func EffectivePlan(ctx context.Context, r Reader, now time.Time) Plan {
	get := func(k string) (string, bool) {
		v, ok, err := r.Get(ctx, k)
		if err != nil || !ok {
			return "", false
		}
		return strings.TrimSpace(v), true
	}
	confirmedRaw, ok := get(KeyLastConfirmedAt)
	if !ok {
		return PlanLocal
	}
	confirmed, err := time.Parse(time.RFC3339, confirmedRaw)
	if err != nil {
		return PlanLocal
	}
	if status, _ := get(KeySubscriptionStatus); status != StatusActive {
		return PlanLocal
	}
	if now.Sub(confirmed) > Grace {
		return PlanLocal
	}
	// Symmetric bound: a confirmation more than Grace in the future was
	// cached while the till's clock was wrong; without this it would stay
	// "fresh" for as long as the skew lasts, with no sync needed.
	if confirmed.Sub(now) > Grace {
		return PlanLocal
	}
	planRaw, _ := get(KeyPlan)
	if p := Plan(planRaw); p.Valid() {
		return p
	}
	return PlanLocal
}

// SyncAllowed is ADR-0148 §1's gate on the periodic cloud check-in
// (POST /v1/stores/sync and everything that rides the tick): true only
// when the last cloud-confirmed entitlement block is present (a parsable
// last_confirmed_at), says subscription_status = active, and its plan
// allows CapCloudSync. No cache, an unreadable cache, lapsed/none, local
// or an unknown plan → false (fail closed).
//
// Deliberately NO Grace/staleness check, unlike EffectivePlan: a paid till
// that was offline longer than Grace must still be allowed to check in and
// re-confirm (ADR-0148 "Alternatives considered"). EffectivePlan's grace
// keeps governing what the paid features themselves do. NEVER a sale gate
// (package doc).
func SyncAllowed(ctx context.Context, r Reader) bool {
	get := func(k string) string {
		v, ok, err := r.Get(ctx, k)
		if err != nil || !ok {
			return ""
		}
		return strings.TrimSpace(v)
	}
	if _, err := time.Parse(time.RFC3339, get(KeyLastConfirmedAt)); err != nil {
		return false
	}
	if get(KeySubscriptionStatus) != StatusActive {
		return false
	}
	return Allows(Plan(get(KeyPlan)), CapCloudSync)
}

// MaxLinkWanted bounds how far ahead a "wanted" deadline is believed: a
// misbehaving cloud (or a skewed clock) cannot hold the socket open longer.
const MaxLinkWanted = 10 * time.Minute

// LinkWantedUntil turns the cloud's link_wanted_for_s into a deadline on the
// till's own clock ("" for none), capped at MaxLinkWanted.
func LinkWantedUntil(now time.Time, secs int64) string {
	if secs <= 0 {
		return ""
	}
	d := time.Duration(secs) * time.Second
	if secs > int64(MaxLinkWanted/time.Second) || d > MaxLinkWanted {
		d = MaxLinkWanted
	}
	return now.UTC().Add(d).Format(time.RFC3339)
}

// LinkWanted reports whether the cloud's on_demand wake-up is still in force
// (ut-docs#7101): a deadline in the future and not further out than
// MaxLinkWanted. Anything unreadable is "not wanted" (fail closed).
func LinkWanted(ctx context.Context, r Reader, now time.Time) bool {
	v, ok, err := r.Get(ctx, KeyCloudLinkWantedUntil)
	if err != nil || !ok {
		return false
	}
	until, err := time.Parse(time.RFC3339, strings.TrimSpace(v))
	if err != nil {
		return false
	}
	return until.After(now) && until.Sub(now) <= MaxLinkWanted
}

// CloudLink is ADR-0117 §2's till-side read of the cached cloud_link tier
// and mode, mirroring EffectivePlan's staleness rule exactly: the cached
// value is honoured only while last_confirmed_at (the same timestamp
// EffectivePlan reads — both are written by the same cacheEntitlement call)
// is no more than Grace old, in either direction (clock-skew symmetric,
// same reasoning as EffectivePlan). No cache, an unparsable confirmation, a
// stale one, or an unrecognised cached tier all degrade to ("periodic",
// "") — fail closed, same as an unenrolled or lapsed till's EffectivePlan.
// NEVER a sale gate (package doc): this is for the cloud-link client
// (pages.cloudLinkTarget, ut-docs#2824) to decide whether to dial, nothing on
// the sale path.
func CloudLink(ctx context.Context, r Reader, now time.Time) (tier, mode string) {
	get := func(k string) (string, bool) {
		v, ok, err := r.Get(ctx, k)
		if err != nil || !ok {
			return "", false
		}
		return strings.TrimSpace(v), true
	}
	confirmedRaw, ok := get(KeyLastConfirmedAt)
	if !ok {
		return "periodic", ""
	}
	confirmed, err := time.Parse(time.RFC3339, confirmedRaw)
	if err != nil {
		return "periodic", ""
	}
	if now.Sub(confirmed) > Grace || confirmed.Sub(now) > Grace {
		return "periodic", ""
	}
	tierRaw, _ := get(KeyCloudLinkTier)
	tier = LinkTier(tierRaw)
	if tier != "realtime" {
		return "periodic", ""
	}
	modeRaw, _ := get(KeyCloudLinkMode)
	return "realtime", LinkMode("realtime", modeRaw)
}

// Block is the optional "entitlement" object of the POST /v1/stores/sync
// response data (ADR-0060 §3).
type Block struct {
	Plan               string  `json:"plan"`
	SubscriptionStatus string  `json:"subscription_status"`
	ExpiresAt          *string `json:"expires_at"`
	// RefreshedAt is the cloud's serve time. Informational only: the cache
	// records the till's own clock as last_confirmed_at, so a skewed cloud
	// clock can never stretch or shrink the grace window.
	RefreshedAt string `json:"refreshed_at"`
	// CloudLink and CloudLinkMode are ADR-0117 §2's realtime/periodic tier
	// fields, present on the same block. Raw and unvalidated: LinkTier/
	// LinkMode normalise them in Values (an older cloud or a block that
	// never sets them defaults to "periodic", never an error — missing =
	// periodic, ADR-0117 §2).
	CloudLink     string `json:"cloud_link"`
	CloudLinkMode string `json:"cloud_link_mode"`
	// LinkWantedForS is the on_demand wake-up (ut-docs#7101, ADR-0219): seconds
	// the cloud wants the link open; absent/0 = not wanted.
	LinkWantedForS *int64 `json:"link_wanted_for_s"`
	// CatalogMaster is ADR-0162 §1's catalogue mode (till | adopting |
	// cloud). Raw: Values normalises it with CatalogMasterMode, so a
	// missing or unknown value caches "till", never an error. A
	// json.RawMessage so a wrong JSON type can never reject the whole
	// block (it reads as till).
	CatalogMaster json.RawMessage `json:"catalog_master"`
	// Currency and CurrencyDecimals are the shop's currency (ISO 4217) and
	// its minor-unit digits, sent only for a store whose currency the
	// cloud set (a my.-born store; ADR-0163 amendment 2026-10-16,
	// ut-docs#4539). Raw like CatalogMaster: absent, null, a wrong JSON
	// type or an out-of-range value caches "" and never rejects the block.
	Currency         json.RawMessage `json:"currency"`
	CurrencyDecimals json.RawMessage `json:"currency_decimals"`
	// Claimed says whether the store has an owner (ADR-0060 amendment
	// 2026-11, ut-docs#3532). Raw like Currency: only a JSON boolean is
	// cached; absent, null or a wrong type writes nothing (the last value
	// stands) and never rejects the block.
	Claimed json.RawMessage `json:"claimed"`
	// Test says whether the cloud marks the shop a test shop (ADR-0204).
	// Raw like Claimed: only a JSON boolean is cached.
	Test json.RawMessage `json:"test"`
	// DEFiscalProduction is the per-shop switch for real German signing
	// (ut-docs#8924). Raw like Claimed: only a JSON boolean is cached.
	DEFiscalProduction json.RawMessage `json:"de_fiscal_production"`
	// CatalogChanges is the cloud's list of the fields it accepts in a
	// catalogue change upload ({"fields": {"item": [...], ...}}, contract
	// cloud-catalog-changes.md "Accepted fields"). Raw like CatalogMaster:
	// absent, null or malformed reads as "nothing beyond the frozen list"
	// and never rejects the block. Only the item list's "tags" entry is
	// read today (acceptsItemTags, ut-docs#7870).
	CatalogChanges json.RawMessage `json:"catalog_changes"`
	// OrderTrackingPage says whether the cloud serves the customer
	// order-tracking page for this store (ut-docs#4238). Raw like Claimed;
	// anything but a JSON true is false.
	OrderTrackingPage json.RawMessage `json:"order_tracking_page"`
	// OnlineOrders says whether the cloud takes orders from the shop's
	// website (ut-docs#1418). Raw like OrderTrackingPage.
	OnlineOrders json.RawMessage `json:"online_orders"`
	// CatalogAllergens switches the allergen editor on (ut-docs#8365). Raw
	// like Claimed: anything but the JSON boolean true is off.
	CatalogAllergens json.RawMessage `json:"catalog_allergens"`
	// OptionTaxCodes switches the tax code field of the option editor on. Raw
	// like Claimed: anything but the JSON boolean true is off.
	OptionTaxCodes json.RawMessage `json:"option_tax_codes"`
	// SetupReports names the parts of the till's set-up the cloud asks for
	// (ut-docs#8963). Raw like Claimed: anything but a list of names is none.
	SetupReports json.RawMessage `json:"setup_reports"`
}

// setupReports is SetupReports as KeySetupReports stores it.
func (b Block) setupReports() string {
	var in, out []string
	if len(b.SetupReports) == 0 || json.Unmarshal(b.SetupReports, &in) != nil {
		return ""
	}
	for _, s := range in {
		if s != "" && len(s) <= 40 && strings.Trim(s, "abcdefghijklmnopqrstuvwxyz_") == "" && len(out) < maxSetupReports {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return strings.Join(out, ",")
}

func (b Block) onlineOrders() bool {
	v, _ := rawBool(b.OnlineOrders)
	return v
}

func (b Block) orderTrackingPage() bool {
	v, _ := rawBool(b.OrderTrackingPage)
	return v
}

// acceptsItemTags reports whether catalog_changes.fields.item lists "tags".
// Anything unreadable is false.
func (b Block) acceptsItemTags() bool {
	var cc struct {
		Fields map[string][]string `json:"fields"`
	}
	if len(b.CatalogChanges) == 0 || json.Unmarshal(b.CatalogChanges, &cc) != nil {
		return false
	}
	for _, f := range cc.Fields["item"] {
		if f == "tags" {
			return true
		}
	}
	return false
}

// rawBool decodes a raw JSON boolean; ok=false for absent, null or any
// other type.
func rawBool(raw json.RawMessage) (v bool, ok bool) {
	var p *bool
	if len(raw) == 0 || json.Unmarshal(raw, &p) != nil || p == nil {
		return false, false
	}
	return *p, true
}

// claimed decodes the raw claimed field. ok only for a JSON boolean: null,
// a string, a number or an object give ok=false.
func (b Block) claimed() (v bool, ok bool) {
	// A pointer so JSON null reads as absent, not as false.
	var p *bool
	if len(b.Claimed) == 0 || json.Unmarshal(b.Claimed, &p) != nil || p == nil {
		return false, false
	}
	return *p, true
}

// shopCurrency decodes the raw currency field: a JSON string normalised by
// ShopCurrencyCode, else "".
func (b Block) shopCurrency() string {
	var s string
	if len(b.Currency) == 0 || json.Unmarshal(b.Currency, &s) != nil {
		return ""
	}
	return ShopCurrencyCode(s)
}

// shopCurrencyDecimals decodes the raw currency_decimals field: a JSON
// integer 0..4 as a decimal string, else "".
func (b Block) shopCurrencyDecimals() string {
	// A pointer so JSON null (which leaves an int untouched) reads as
	// absent, not as 0.
	var n *int
	if len(b.CurrencyDecimals) == 0 || json.Unmarshal(b.CurrencyDecimals, &n) != nil || n == nil || *n < 0 || *n > 4 {
		return ""
	}
	return strconv.Itoa(*n)
}

// catalogMaster decodes the raw catalog_master field: a JSON string, else
// "" (which normalises to till).
func (b Block) catalogMaster() string {
	var s string
	if len(b.CatalogMaster) == 0 || json.Unmarshal(b.CatalogMaster, &s) != nil {
		return ""
	}
	return s
}

// Values validates b and returns the settings rows to write: always
// (the four ADR-0060 §4 rows, ADR-0117 §2's cloud_link tier/mode, ADR-0162
// §1's catalog_master, ADR-0163's shop currency and decimals, whether the
// cloud accepts item tags in a change upload, and the switches of the
// allergen editor and the option tax code field) plus
// KeyStoreClaimed, only when the block carries a boolean `claimed` — leaving
// it out is how the last value is kept (SetMany writes just the map's keys).
// last_confirmed_at = now (UTC). An unknown plan or status is an error — the
// caller keeps its cache. A non-RFC3339 expires_at is stored empty.
func (b Block) Values(now time.Time) (map[string]string, error) {
	plan := Plan(strings.TrimSpace(b.Plan))
	if !plan.Valid() {
		return nil, fmt.Errorf("entitlement: unknown plan %q", b.Plan)
	}
	status := strings.TrimSpace(b.SubscriptionStatus)
	if !validStatus(status) {
		return nil, fmt.Errorf("entitlement: unknown subscription_status %q", b.SubscriptionStatus)
	}
	expires := ""
	if b.ExpiresAt != nil {
		if s := strings.TrimSpace(*b.ExpiresAt); s != "" {
			// Display-only (ADR-0060 §5): an unparsable value is dropped,
			// never allowed to reject the block — that would stop
			// last_confirmed_at moving and degrade a paid till after Grace
			// over a field nothing evaluates.
			if t, err := time.Parse(time.RFC3339, s); err == nil {
				expires = t.UTC().Format(time.RFC3339)
			}
		}
	}
	tier := LinkTier(b.CloudLink)
	allergensOn, _ := rawBool(b.CatalogAllergens)
	optionTaxOn, _ := rawBool(b.OptionTaxCodes)
	m := map[string]string{
		KeyPlan:               string(plan),
		KeySubscriptionStatus: status,
		KeyExpiresAt:          expires,
		KeyLastConfirmedAt:    now.UTC().Format(time.RFC3339),
		KeyCloudLinkTier:      tier,
		KeyCloudLinkMode:      LinkMode(tier, b.CloudLinkMode),
		KeyCatalogMaster:      CatalogMasterMode(b.catalogMaster()),
		// Always written, "" included: a store whose cloud stops sending
		// a currency must clear the cache, not keep a stale one.
		KeyShopCurrency:         b.shopCurrency(),
		KeyShopCurrencyDecimals: b.shopCurrencyDecimals(),
		// Always written, "false" included: a cloud that stops listing the
		// field (a rollback) must stop the upload, not leave it on.
		KeyCatalogTagsUpload: strconv.FormatBool(b.acceptsItemTags()),
		KeyOrderTrackingPage: strconv.FormatBool(b.orderTrackingPage()),
		KeyOnlineOrders:      strconv.FormatBool(b.onlineOrders()),
		KeyCatalogAllergens:  strconv.FormatBool(allergensOn),
		KeySetupReports:      b.setupReports(),
		KeyOptionTaxCodes:    strconv.FormatBool(optionTaxOn),
	}
	if b.LinkWantedForS != nil { // present (0 included) = the cloud's current answer; absent = keep the last, it expires by itself
		m[KeyCloudLinkWantedUntil] = LinkWantedUntil(now, *b.LinkWantedForS)
	}
	if v, ok := b.claimed(); ok {
		m[KeyStoreClaimed] = strconv.FormatBool(v)
	}
	if v, ok := rawBool(b.Test); ok {
		m[KeyTestShop] = strconv.FormatBool(v)
	}
	if v, ok := rawBool(b.DEFiscalProduction); ok {
		m[KeyDEFiscalProduction] = strconv.FormatBool(v)
	}
	return m, nil
}

// LinkTier normalises a raw ADR-0117 §2 cloud_link wire value. Only the
// exact string "realtime" is realtime; anything else — missing, an
// unrecognised value, a future value this build doesn't understand — fails
// closed to "periodic" (same fail-closed convention as Plan/subscription
// status).
func LinkTier(raw string) string {
	if raw == "realtime" {
		return "realtime"
	}
	return "periodic"
}

// LinkMode normalises a raw ADR-0117 §2 cloud_link_mode wire value. Only
// meaningful for a realtime tier: on a periodic tier it is always "". For a
// realtime tier, only the exact string "on_demand" selects it (the recorded
// option ADR-0117 §2 keeps but does not build); anything else — missing,
// "always", an unrecognised value — is "always".
func LinkMode(tier, raw string) string {
	if tier != "realtime" {
		return ""
	}
	if raw == "on_demand" {
		return "on_demand"
	}
	return "always"
}

// Cached is this till's entitlement cache as the main till relays it to a
// replica over the authenticated LAN sync channel (ut-docs#2792): the vouch
// answer of POST /api/sync/cloud-device. entitlement.* is per-till in the
// admin sync (it is rewritten on every cloud tick and would move the admin
// cursor each time), and a replica without its own store token (ut-docs#2730)
// cannot ask the cloud itself — so the main till passes its cache on.
// Relayed verbatim, LastConfirmedAt included: the replica's grace window
// stays anchored to the main till's last real confirmation, so a replica can
// never keep a plan alive that its main till has stopped confirming.
type Cached struct {
	Plan               string `json:"plan"`
	SubscriptionStatus string `json:"subscription_status"`
	ExpiresAt          string `json:"expires_at"`
	LastConfirmedAt    string `json:"last_confirmed_at"`
	// Claimed is KeyStoreClaimed relayed (ut-docs#3532); nil (omitted) when
	// this till was never told. A relay without it leaves the receiver's
	// own value alone.
	Claimed *bool `json:"claimed,omitempty"`
	// OrderTrackingPage is KeyOrderTrackingPage relayed (ut-docs#4238). An
	// older main till does not send it: false, so its replicas show no QR.
	OrderTrackingPage bool `json:"order_tracking_page,omitempty"`
	// DEFiscalProduction and TestShop are KeyDEFiscalProduction and KeyTestShop
	// relayed (ut-docs#8924); nil (omitted) when this till was never told.
	DEFiscalProduction *bool `json:"de_fiscal_production,omitempty"`
	TestShop           *bool `json:"test_shop,omitempty"`
}

// ReadCached reads the four settings rows, plus KeyStoreClaimed when known. ok is false when the cache was
// never confirmed by the cloud (no last_confirmed_at) or is unreadable —
// nothing worth relaying.
func ReadCached(ctx context.Context, r Reader) (c Cached, ok bool) {
	get := func(k string) (string, error) {
		v, _, err := r.Get(ctx, k)
		return strings.TrimSpace(v), err
	}
	var err error
	if c.LastConfirmedAt, err = get(KeyLastConfirmedAt); err != nil || c.LastConfirmedAt == "" {
		return Cached{}, false
	}
	for _, f := range []struct {
		key string
		dst *string
	}{{KeyPlan, &c.Plan}, {KeySubscriptionStatus, &c.SubscriptionStatus}, {KeyExpiresAt, &c.ExpiresAt}} {
		if *f.dst, err = get(f.key); err != nil {
			return Cached{}, false
		}
	}
	// Best-effort: an unknown or unreadable claimed never fails the relay.
	if v, known := StoreClaimed(ctx, r); known {
		c.Claimed = &v
	}
	c.DEFiscalProduction, c.TestShop = knownBool(ctx, r, KeyDEFiscalProduction), knownBool(ctx, r, KeyTestShop)
	// A main till the cloud refuses as not the store's main till prints no
	// QR itself, and vouches the same to its replicas and kiosks (ut-docs#4238
	// round 4, F2).
	c.OrderTrackingPage = OrderTrackingPage(ctx, r) && !OrderTrackingRefused(ctx, r)
	return c, true
}

// RelayValues validates a relayed cache and returns the four settings rows
// (plus KeyStoreClaimed when relayed) to write, verbatim (normalised to UTC RFC3339). Same fail-closed rules as
// Block.Values: an unknown plan or status, or a missing/unparsable
// confirmation time, is an error and the caller keeps its own cache; an
// unparsable expires_at is display-only and stored empty.
func (c Cached) RelayValues() (map[string]string, error) {
	plan := Plan(strings.TrimSpace(c.Plan))
	if !plan.Valid() {
		return nil, fmt.Errorf("entitlement: unknown relayed plan %q", c.Plan)
	}
	status := strings.TrimSpace(c.SubscriptionStatus)
	if !validStatus(status) {
		return nil, fmt.Errorf("entitlement: unknown relayed subscription_status %q", c.SubscriptionStatus)
	}
	confirmed, err := time.Parse(time.RFC3339, strings.TrimSpace(c.LastConfirmedAt))
	if err != nil {
		return nil, fmt.Errorf("entitlement: relayed last_confirmed_at %q: %w", c.LastConfirmedAt, err)
	}
	expires := ""
	if t, err := time.Parse(time.RFC3339, strings.TrimSpace(c.ExpiresAt)); err == nil {
		expires = t.UTC().Format(time.RFC3339)
	}
	m := map[string]string{
		KeyPlan:               string(plan),
		KeySubscriptionStatus: status,
		KeyExpiresAt:          expires,
		KeyLastConfirmedAt:    confirmed.UTC().Format(time.RFC3339),
	}
	if c.Claimed != nil {
		m[KeyStoreClaimed] = strconv.FormatBool(*c.Claimed)
	}
	if c.DEFiscalProduction != nil {
		m[KeyDEFiscalProduction] = strconv.FormatBool(*c.DEFiscalProduction)
	}
	if c.TestShop != nil {
		m[KeyTestShop] = strconv.FormatBool(*c.TestShop)
	}
	return m, nil
}
