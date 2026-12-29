package pos

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/money"
)

type PriceResolver interface {
	Resolve(code string) (BasketLine, bool)
}

// ExactResolver is an optional PriceResolver extension (ut-docs#4342):
// ResolveExact resolves by code only (barcode, shortcut, SKU), never by a
// fuzzy name match. A resolver without one has no fuzzy tier, so Resolve
// already is exact.
type ExactResolver interface {
	ResolveExact(code string) (BasketLine, bool)
}

type Service struct {
	// addStaff is the staff member of the add in progress (ScanQtyStaff);
	// set and cleared under mu, read only by scanQty.
	addStaff LineStaff
	// mu guards all mutable state below (ut-docs#449): a Service instance is
	// shared by every request handler (one goroutine per request, net/http's
	// normal model), so exported methods must serialize access themselves.
	//
	// Locking pattern — mu is a plain, NON-reentrant Mutex, so every EXPORTED
	// method takes it exactly once at its own top and then only ever calls
	// unexported lock-free cores (scanQty, removeLocked, resetLocked, ...),
	// never another exported method on the same receiver. Unexported methods
	// assume mu is already held. Breaking this convention self-deadlocks
	// (hangs, not fails) the first time the reentrant path is exercised.
	//
	// One sanctioned exception (ut-docs#1317): recomputeTotals may briefly
	// RELEASE and re-acquire mu around its plugin asks (see its doc comment)
	// — it still always returns with mu held, so callers' `defer
	// s.mu.Unlock()` stays correct. Consequence: an exported mutator that
	// triggers this path is no longer atomic end-to-end — e.g. Scan() can be
	// observed (by another goroutine calling Lines()/Basket() mid-call)
	// with the new line already in s.lines but s.basket not yet reflecting
	// it. This is transient display staleness only, not a money-safety gap:
	// it self-heals on the next recompute, and the tender path
	// (pos_api.go's completeTender) already composes its demanded total
	// from separate lock acquisitions (Lines(), SaleDiscount(),
	// ChargePolicy()), so it was never atomic across those calls anyway.
	mu sync.Mutex

	cfg       Config
	basket    Basket
	resolver  PriceResolver
	lines     []BasketLine // persisted after completion
	scanCache map[string]BasketLine
	// noSellableVariants memoizes, per itemID, that ut-docs#2227's variant
	// guard already checked this item this session and found zero sellable
	// variants — so a repeat scan of the same parent code can skip the
	// ItemVariantsFor DB round trip and fall straight through to the
	// scanCache/HasLine fast path below it (ut-docs#2244). Same lifetime as
	// scanCache (reset in resetLocked, including on Restore) so it can never
	// outlive the session it was observed in, and only ever populated from a
	// live guard check in THIS process — never from a restored snapshot —
	// which is what keeps it from reintroducing #2227 review finding F1.
	noSellableVariants map[string]bool
	// discount can be fixed amount or percentage basis points (1% = 100)
	discountType      string
	discountValue     money.Money // fixed discount amount (minor units)
	discountPercentBP int64       // percentage discount as basis points (a rate, not money)
	customerID        string
	customerName      string
	// orderType is "" (no explicit choice) or OrderTypeTakeaway. Since
	// ut-docs#1181 (ADR-0073) it is the DEFAULT a newly added line inherits,
	// not the tax context of every current line -- each BasketLine carries
	// its own OrderType, which is what taxAsker is asked with. What (if
	// anything) the mode does to tax is entirely up to taxAsker.
	orderType string
	// orderTypeChosen (ut-docs#2282) is true once SetOrderType has been
	// called for the CURRENT sale -- distinguishes "never asked" from
	// "explicitly chose dine-in" (orderType == "" either way). Drives the
	// settings-configurable prompt-placement feature: a "before first item"
	// or "at Pay" prompt gates on this being false. Cleared on every new
	// sale (resetLocked) and after a completed Tender; set true by
	// RestoreHeld (a resumed held sale must never re-prompt).
	orderTypeChosen bool
	// tableID/tableLabel (ut-docs#820, ADR-0054) are the dining table this
	// sale is assigned to — both empty when unassigned. tableLabel is
	// carried alongside the id purely for display (the basket header, the
	// held-orders strip, receipts/tickets) so those surfaces never need a
	// tables-repo lookup just to render; the id is what actually persists
	// and what a "move to a different table" operation keys on.
	tableID    string
	tableLabel string
	// heldOrigin (ut-docs#1918) is the parked held_sales row this basket
	// was resumed from -- see HeldOrigin in hold.go. Zero when the basket
	// was never parked. Set only by RestoreHeld; cleared by resetLocked and
	// Tender, so it can never leak into the next customer's sale.
	heldOrigin HeldOrigin
	// orderDisplayNo (ut-docs#2703) comes from a resumed kiosk
	// pay-at-counter order's snapshot (BasketSnapshot.DisplayNo). Cleared
	// together with heldOrigin: it describes the order that basket came
	// from, never the next sale.
	orderDisplayNo string
	// orderTrackingToken (ut-docs#4206) is the resumed order's
	// BasketSnapshot.TrackingToken; cleared wherever orderDisplayNo is.
	orderTrackingToken string
	// customerLocale (ut-docs#4705) is the self-order kiosk customer's
	// language pick for this basket's order (BasketSnapshot.CustomerLocale);
	// cleared wherever orderDisplayNo is. Only the customer's printed
	// receipt reads it — the sale itself is recorded in the shop's language.
	customerLocale string
	// taxAsker, when set, can override a line's tax rate per the current
	// order type — see TaxRateAsker. nil (the default) means core just uses
	// each line's own configured rate, unaffected by order type.
	taxAsker TaxRateAsker
	// chargeAsker, when set, supplies the market's service-charge/tip
	// policy (ADR-0061) — see ChargePolicyAsker (charge_policy.go). nil, or
	// an asker with no answer, means core's fail-closed default: charge
	// permitted, taxed at the sale's own per-line rates.
	chargeAsker ChargePolicyAsker
	// recomputeGen (ut-docs#1317) is the optimistic-recompute generation
	// counter. recomputeTotals bumps it on entry (and on each retry), and
	// any locked mutation of totals-relevant state that does NOT itself call
	// recomputeTotals (resetLocked, Tender, SetCustomerID, setCustomerLocked)
	// must bump it too, so an in-flight recompute that dropped s.mu to make
	// its plugin asks detects the race after re-locking and refuses to commit
	// a snapshot that no longer matches current state. Guarded by mu.
	recomputeGen uint64
	// tenderAttemptID anchors a stable idempotency identity for the CURRENT
	// basket's payment-authorize retries (ut-docs#1762): a payment/fiscal-
	// device plugin gate needs the SAME request id on every retry of the
	// same tender attempt so it can recognise a repeat and answer once
	// instead of taking the money (and printing the fiscal receipt) twice.
	// Minted lazily by TenderAttemptID on first read after a reset; cleared
	// by resetLocked so the next, genuinely different basket mints its own.
	tenderAttemptID string
	// tenderLock (ut-docs#6600) is the signature of the tender whose card
	// outcome is UNKNOWN: until that tender settles, only the identical tender
	// may be retried (same authorize request id), so a possibly-charged card
	// is never followed by another payment. Cleared with tenderAttemptID.
	tenderLock string
	// tenderInFlight (ut-docs#6909) is true while a cashier tender request
	// runs on this engine; TryBeginTender sets it BEFORE draining admitted
	// basket edits, and while set BeginBasketEdit refuses (ut-docs#6919).
	// Set and cleared ONLY by TryBeginTender/EndTender,
	// never by Reset*, SettleTender, LockTender, rotation, park or resume: the
	// completed sale's own Reset runs inside the guarded request. Guarded by mu.
	tenderInFlight bool
	// lastSale is the cashier's last completed sale, for recovery after a
	// lost tender response (ut-docs#6925); lastSaleNow is the test clock
	// (nil = time.Now). Guarded by mu.
	lastSale    *CompletedSale
	lastSaleNow func() time.Time
	// tenderReqs / curTenderReq (ut-docs#8076, ADR-0277): the client's
	// tender request ids the till has seen or spent, and the id of the tender
	// running now ("" for a tender with no id). Guarded by mu.
	tenderReqs   map[string]*tenderReq
	curTenderReq string
	// basketEdits counts cashier basket mutations admitted by BeginBasketEdit
	// and not yet ended; editsIdle is closed when it drops to 0 (nil while 0).
	// Guarded by mu (ut-docs#6919).
	basketEdits int
	editsIdle   chan struct{}
	// committing (ut-docs#6923) is true from the moment a tender commits its
	// sale (BeginTenderCommit) until the basket of that sale is reset
	// (EndTenderCommit). While set, BeginAbandon refuses. Independent of
	// tenderInFlight: a tender that is only authorizing never sets it, so
	// #6602 abandons still work then. Set and cleared ONLY by
	// BeginTenderCommit/EndTenderCommit, never by Reset*, EndTender, park,
	// resume or rotation. Guarded by mu.
	committing bool
	// abandons counts abandon operations (clear, park, resume, open-orders
	// open) admitted by BeginAbandon and not yet ended; abandonsIdle is closed
	// when it drops to 0 (nil while 0). Guarded by mu.
	abandons     int
	abandonsIdle chan struct{}
	// pendingTender (ut-docs#6602) is what the locked tender leaves behind:
	// the legs already captured (to reverse if the tender is abandoned) and
	// the legs of unknown outcome (to warn about). Same lifetime as
	// tenderLock; set by LockTender, cleared by SettleTender, the reset
	// core and RotateTenderAttemptID. abandonHandler receives it (outside
	// mu) when a reset drops it; abandonNotice is the one-shot result.
	pendingTender  PendingTender
	abandonHandler AbandonedTenderHandler
	abandonNotice  *AbandonResult
	// handedOff holds the authorize request ids of captured legs a reset
	// passed to the abandon handler (ut-docs#6602 review M1): a tender still
	// in flight on the old basket must not reverse them a second time.
	// Request ids embed the attempt uuid, so they are never reused; guarded by mu.
	handedOff map[string]bool
	// ageChecks (ut-docs#3340) holds the ID-check outcome the cashier
	// recorded for each age-restricted ITEM in the current sale, keyed by
	// ItemID — per item, not per LineKey, so a line that later merges,
	// splits (SetLineOrderType) or is re-rung keeps its answer for this
	// customer. ageCheckOrder keeps first-recorded order so the persisted
	// age_verifications rows read in the order the checks happened.
	// In-memory only: cleared by resetLocked (a completed/abandoned sale,
	// or a held sale being resumed), never part of a snapshot — a resumed
	// basket asks again rather than trusting an answer from another time.
	ageChecks     map[string]AgeCheck
	ageCheckOrder []string
}

type Config struct {
	TaxInclusive       bool
	TaxRateBasisPoints int // e.g. 2000 = 20.00%
	// ServiceChargeRateBasisPoints (ut-docs#72) is the till-set service
	// charge rate, applied to (subtotal - discount) and added on top --
	// live/display-only here (it drives what the basket shows BEFORE
	// tender); CompleteSale itself is given the already-computed amount,
	// not this rate, so a synced/replayed sale never recomputes against
	// whatever rate happens to be configured at replay time.
	ServiceChargeRateBasisPoints int
	// ChargesForbidden (ADR-0062 Decision 3) is set when the shop's country
	// bans an additive charge line outright (ut-docs#962 — populated from
	// common.ServiceChargeForbidden at every Config construction site in
	// internal/pages, next to ServiceChargeRateBasisPoints). The rate above
	// is already 0 then; this additionally suppresses every
	// plugin-declared charge.policy.ask item in the preview, mirroring the
	// tender handler, so a plugin can't put a banned line on the bill.
	ChargesForbidden bool
}

// OrderTypeTakeaway is a value merchants may use for OrderType — dine-in vs.
// takeaway is a genuinely common distinction (other POS systems share it),
// so core keeps the label as a shared convention. What (if anything) it does
// to a line's tax rate is entirely up to an installed TaxRateAsker: core has
// no built-in notion of any country's tax rules.
const OrderTypeTakeaway = "takeaway"

// OrderTypeMixed (ut-docs#1181, ADR-0073) is a SUMMARY value only: a basket
// or completed sale whose lines carry both dine-in ("") and takeaway. It is
// never a valid value for a single line -- NormalizeLineOrderType clamps
// anything but OrderTypeTakeaway to "" -- and never a valid default for new
// lines. It exists so a mixed sale's header is distinguishable from an
// all-dine-in one on receipts, kitchen tickets, the order board, LAN sync
// and integrations, rather than silently reusing "" for both.
const OrderTypeMixed = "mixed"

// NormalizeLineOrderType clamps a LINE order type to the two values a line
// may carry: "" (dine-in) or OrderTypeTakeaway. OrderTypeMixed and any
// unknown string are dine-in -- the same clamp every HTTP handler already
// applies, centralised so no caller can smuggle a summary value onto a line.
func NormalizeLineOrderType(orderType string) string {
	if orderType == OrderTypeTakeaway {
		return OrderTypeTakeaway
	}
	return ""
}

// SummarizeOrderType derives the header/summary order type from the lines
// (ADR-0073 Decision 1): "" when every line is dine-in, OrderTypeTakeaway
// when every line is takeaway, OrderTypeMixed when both occur. With no
// lines it reports def -- the default the next scanned line will inherit --
// so an empty basket's control still shows what the cashier chose.
func SummarizeOrderType(lines []BasketLine, def string) string {
	if len(lines) == 0 {
		return NormalizeLineOrderType(def)
	}
	dineIn, takeaway := false, false
	for _, l := range lines {
		if NormalizeLineOrderType(l.OrderType) == OrderTypeTakeaway {
			takeaway = true
		} else {
			dineIn = true
		}
	}
	switch {
	case dineIn && takeaway:
		return OrderTypeMixed
	case takeaway:
		return OrderTypeTakeaway
	default:
		return ""
	}
}

// TaxRateAsker lets an installed plugin override a line's effective tax
// rate — e.g. a country-specific order-type VAT switch (Germany's §12 UStG:
// some items tax differently for takeaway than dine-in). ok=false means the
// plugin has no opinion on this line; the line's own configured rate is
// used, same as when no asker is set at all. blocked=true (ut-docs#368)
// means the AUTHORITY for this line's rate exists but is unavailable right
// now — a registered tax plugin whose binary is broken — which is NOT "no
// opinion": the caller must refuse to complete a sale for that line rather
// than silently fall back to the base rate (fail closed on tax). ok and
// blocked are mutually exclusive: an actual answer proves the authority is
// working. Wired from internal/pages via Service.SetTaxRateAsker, calling
// into the plugin event bus — internal/pos itself never talks to the plugin
// subsystem, keeping this package's only dependency on "what a country's
// tax rules are" as a pluggable interface.
type TaxRateAsker interface {
	AskTaxRateBP(l BasketLine, orderType string) (bp int, ok bool, blocked bool)
}

// effectiveTaxRateBP resolves the basis points to actually charge for one
// line under the current order type: ask the installed TaxRateAsker (if
// any) first, then fall back to the line's own configured rate — the same
// plain default as before any tax plugin existed. blocked reports the
// asker's fail-closed signal (ut-docs#368); the fallback rate is still
// computed so the live basket preview keeps rendering — blocking a sale is
// the TENDER path's job (it must not complete while any line is blocked),
// not this display computation's.
func (s *Service) effectiveTaxRateBP(l BasketLine) (int, bool) {
	return effectiveTaxRateBPFor(l, s.taxAsker, l.OrderType, s.cfg.TaxRateBasisPoints)
}

// effectiveTaxRateBPFor is effectiveTaxRateBP's pure core: it reads no
// *Service state, so recomputeTotals can call it on a snapshot with s.mu
// released (ut-docs#1317) — the asker's wasm call can take ~100ms on a cache
// miss and must not serialize unrelated requests behind the service lock.
//
// A line with an option that carries a tax code is charged the highest rate
// among the item's code and its options' (option_tax_code.go), and is blocked
// when any of them is.
func effectiveTaxRateBPFor(l BasketLine, taxAsker TaxRateAsker, orderType string, defaultRateBP int) (int, bool) {
	choices := taxChoices(l, l.Modifiers)
	if len(choices) < 2 {
		return singleCodeTaxRateBP(l, taxAsker, orderType, defaultRateBP)
	}
	highest, blocked := 0, false
	for _, c := range choices {
		bp, b := codeTaxRateBP(l, c, taxAsker, orderType, defaultRateBP)
		highest, blocked = max(highest, bp), blocked || b
	}
	return highest, blocked
}

// singleCodeTaxRateBP is effectiveTaxRateBPFor for the line's own tax code.
func singleCodeTaxRateBP(l BasketLine, taxAsker TaxRateAsker, orderType string, defaultRateBP int) (int, bool) {
	blocked := false
	if taxAsker != nil {
		bp, ok, askerBlocked := taxAsker.AskTaxRateBP(l, orderType)
		if ok {
			return bp, false
		}
		blocked = askerBlocked
	}
	// ut-docs#3250: a line WITH a tax code is charged that code's rate, 0%
	// included (zero-rated, exempt). Only a line with no tax code falls back
	// to the shop's default — TaxRateBP == 0 alone can't tell the two apart.
	if l.TaxCodeID != "" {
		return l.TaxRateBP, blocked
	}
	standard := l.TaxRateBP
	if standard == 0 {
		standard = defaultRateBP
	}
	// ut-docs#3392: deliberately NO "defaultRateBP == 0 means unconfigured,
	// use 20%" fallback here. The default reaching this function is always a
	// real value — config.Init resolves UT_TAX_RATE (falling back to 20% only
	// when the string is unreadable) and common.LoadStateChecked / every
	// settings writer only overwrite it with a value taxrate.ParsePercent
	// accepted — so 0 is a shop that chose 0% (the US and "Other" presets).
	// Re-adding such a fallback silently charges those shops 20%.
	return standard, blocked
}

func NewServiceWithResolver(cfg Config, r PriceResolver) *Service {
	return &Service{cfg: cfg, resolver: r, scanCache: map[string]BasketLine{}}
}

// SetTaxRateAsker installs (or clears, with nil) the plugin-backed tax-rate
// override hook and recomputes totals so the change is reflected immediately.
func (s *Service) SetTaxRateAsker(a TaxRateAsker) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.taxAsker = a
	s.recomputeTotals()
}

// SetConfig swaps the tax configuration IN PLACE, keeping the basket.
// Background config refreshes (e.g. the LAN-sync pull) must use this
// rather than replacing the service — a replacement engine is empty and
// would silently discard a sale in progress.
func (s *Service) SetConfig(cfg Config) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg
	s.recomputeTotals()
}

// Config returns the service's current tax configuration.
func (s *Service) Config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

type BasketLine struct {
	LineKey      string      `json:"lineKey,omitempty"` // stable per-line id, assigned when a line is first appended (ADR-0020) — the only safe way to address ONE line once modifiers let several share a SKU
	SKU          string      `json:"sku"`
	Name         string      `json:"name"`
	Qty          float64     `json:"qty"`
	PriceCents   money.Money `json:"priceCents"` // effective unit price: base + sum(Modifiers deltas)
	LineDiscount money.Money `json:"lineDiscount,omitempty"`
	LineTotal    money.Money `json:"lineTotal,omitempty"`
	ImageURL     string      `json:"imageUrl,omitempty"`
	ItemID       string      `json:"-"`
	VariantID    string      `json:"-"`
	TaxRateBP    int         `json:"-"`
	// TaxCodeID identifies which tax code this line's rate came from (empty
	// if the item has none and it's using the shop's global default rate) —
	// passed to TaxRateAsker so a tax plugin can distinguish item categories
	// without core needing to know what any of them mean.
	TaxCodeID string `json:"-"`
	// ItemTax is the item's own tax code when an option's is the dearer one
	// (option_tax_code.go), else nil: the item's is asked again when the
	// order type changes. SnapshotLine carries it through hold/resume.
	ItemTax   *TaxChoice              `json:"-"`
	IsWeighed bool                    `json:"-"`
	Modifiers []data.SelectedModifier `json:"modifiers,omitempty"` // ADR-0020: chosen customizations, already folded into PriceCents
	// QtyFromCode (ADR-0059 §3, ut-docs#934): the scanned code itself fixed
	// this line's Qty — a weight-embedded scale label decoded its weight
	// into Qty, or a price-embedded label fixed Qty at 1. scanQty must keep
	// the resolver-set Qty instead of overwriting it with the caller/client
	// supplied quantity (the label, not the keypad, is the authority).
	QtyFromCode bool `json:"-"`
	// NoMerge (ADR-0059 §3): never merge this line into an existing same-SKU
	// line. Set for price-embedded labels: each label states an absolute
	// price for one specific unit, and mergeResolved's combine step
	// overwrites PriceCents — merging two differently-priced labels would
	// silently drop money. A double scan of the same label yields two
	// visible lines the operator can void (accepted ADR trade-off).
	NoMerge bool `json:"-"`
	// PluginRef / PluginRefBy (ut-docs#7206, ADR-0121 amendment 2026-11-28):
	// the opaque per-line ref a page plugin attached when it added this line
	// from the sell-screen overlay, and that plugin's id. Set only by
	// ScanRefLine (such a line is always NoMerge). Carried through
	// hold/resume and stored on the sale line; "" on an ordinary line. Never
	// personal data (the validator allows ids only) and not on the basket's
	// wire.
	PluginRef   string `json:"-"`
	PluginRefBy string `json:"-"`
	// StaffID / StaffName (ut-docs#7941, owner 2026-12-06): which staff
	// member did (or sold) this line, picked on the sell screen when the
	// shop or the item asks. A line field like any other: carried through
	// hold/resume, stored on the sale line (id + name snapshot) and copied by
	// a refund. NOT a till user (no PIN, no login). "" = nobody picked.
	// Part of merge identity (mergeResolved): two lines of one item done by
	// different staff stay two lines.
	StaffID   string `json:"staffId,omitempty"`
	StaffName string `json:"staffName,omitempty"`
	// OrderType (ut-docs#1181, ADR-0073) is THIS line's consumption mode:
	// "" (dine-in) or OrderTypeTakeaway, never OrderTypeMixed. Set from the
	// Service's default when the line is added, changed per line by
	// SetLineOrderType, converted in bulk by SetOrderType. It is part of
	// merge identity (mergeResolved) and is what the TaxRateAsker is asked
	// with. Serialized so the basket partial can render the per-line
	// control; SnapshotLine carries it through hold/resume.
	OrderType string `json:"orderType,omitempty"`
	// KitchenSentQty (ut-docs#2703) is how much of this line's Qty has
	// already been printed on a kitchen ticket -- a table-QR order prints
	// at checkout, before the guests pay. The tender path prints only the
	// rest (KitchenPendingQty), so items the cashier adds to a recalled
	// order still reach the kitchen and nothing is made twice. It is set
	// ONLY once the print actually succeeded; a merged scan raises Qty but
	// never this. Not on the wire (json:"-"): SnapshotLine carries it
	// through hold/resume.
	KitchenSentQty float64 `json:"-"`
	// AgeRestricted (ut-docs#3340) is the item's items.age_restricted flag,
	// set by the price resolver when the line is rung up (a variant line
	// carries its parent item's). The basket shows a "needs ID check" badge
	// on such a line and the tender path refuses to complete until the
	// cashier has recorded an accepted ID check for its ItemID
	// (Service.RecordAgeCheck). The tender path ALSO re-reads the current
	// flag from the DB as a backstop (MarkAgeRestricted), so a line restored
	// from a snapshot that predates the flag cannot slip through. Not on
	// the wire (json:"-"); SnapshotLine carries it through hold/resume.
	AgeRestricted bool `json:"-"`
	// ItemType (ut-docs#4214) is the item's items.item_type, set by the
	// price resolver ("standard" or "gift_voucher"; a variant line carries
	// its parent item's). A gift_voucher item is never added as goods —
	// see IsGiftVoucherItem. Not on the wire.
	ItemType string `json:"-"`
	// GiftVoucher (ut-docs#4214) is set on a line that SELLS a gift voucher
	// (AddGiftVoucherLine): PriceCents is the face value, and checkout turns
	// the line into a voucher issue, never a sale line. Serialized so the
	// basket partial can show the voucher number; SnapshotLine carries it
	// through hold/resume.
	GiftVoucher *GiftVoucherLine `json:"giftVoucher,omitempty"`
	// modSig/modSigSet (ut-docs#1359) memoize ModifierSignature() so
	// mergeResolved's per-add scan over every existing line reads a cached
	// string instead of re-sorting and re-joining that line's Modifiers from
	// scratch on every single add — the audit's finding: a till with 40
	// modifier-bearing lines already rung up redid 40 fresh signature
	// computations on every subsequent tap. Unexported, so encoding/json
	// already skips both (no tag needed) — never part of the wire format.
	//
	// INVARIANT (load-bearing — a stale value here silently merges a plain
	// line into a customized one, losing the customization AND its price
	// delta): the pair is valid only for the Modifiers slice it was
	// computed from. BasketLine is a value type handed out by Basket() and
	// Lines() with the cache already populated, so a caller that re-uses a
	// handed-out line as the base of a new add would otherwise carry a
	// signature belonging to the OLD modifier set. Therefore EVERY
	// assignment to an existing line's Modifiers field must go through
	// setModifiers below, which clears the memo — and nothing may mutate a
	// SelectedModifier's OptionID in place through a shared backing array
	// (mergeResolved's merge branch aliases the incoming line's slice), as
	// that would change the signature without any assignment to observe.
	// Freshly-built lines (composite literals, JSON, hold/resume Restore)
	// are safe for free: modSigSet is false in the Go zero value, so the
	// first read computes it from the Modifiers actually present.
	modSig    string
	modSigSet bool
}

// setModifiers is the ONLY sanctioned way to change an existing line's
// Modifiers (ut-docs#1359). It invalidates the memoized signature, so the
// cache can never outlive the selection it describes. Assigning
// l.Modifiers directly on a line that may already be cached is a money bug
// — see the invariant on modSig/modSigSet above.
func (l *BasketLine) setModifiers(mods []data.SelectedModifier) {
	l.Modifiers = mods
	l.modSig = ""
	l.modSigSet = false
}

// ModifierSignature is a stable key for two lines' modifier selections —
// used to decide whether adding the same item again merges quantity into
// an existing line or starts a new one. Two identical selections (same
// options, any order) merge; anything else is a distinct line, since they
// price and print differently. Pure and uncached — use this for one-off
// comparisons; mergeResolved's hot loop uses cachedModifierSignature below.
func (l BasketLine) ModifierSignature() string {
	if len(l.Modifiers) == 0 {
		return ""
	}
	ids := make([]string, len(l.Modifiers))
	for i, m := range l.Modifiers {
		ids[i] = m.OptionID
	}
	sort.Strings(ids)
	return strings.Join(ids, ",")
}

// cachedModifierSignature is ModifierSignature with memoization: computed
// once per line and reused on every later call (ut-docs#1359). Trustworthy
// only because setModifiers invalidates the memo on every reassignment of
// Modifiers — see the invariant on modSig/modSigSet above. Pointer
// receiver (it writes the memo back), so it needs an addressable line;
// ModifierSignature stays a value method for one-off comparisons on
// non-addressable values.
func (l *BasketLine) cachedModifierSignature() string {
	if !l.modSigSet {
		l.modSig = l.ModifierSignature()
		l.modSigSet = true
	}
	return l.modSig
}

// ScanChoice is one row of the sale screen's "this code is more than one
// thing" chooser (ut-docs#4344). Kind is what /api/pos/scan acts on when
// the row is picked; Label and Detail are already translated/formatted.
type ScanChoice struct {
	Kind   string `json:"kind"`
	Label  string `json:"label"`
	Detail string `json:"detail,omitempty"`
}

type Basket struct {
	Lines    []BasketLine `json:"lines"`
	Subtotal money.Money  `json:"subtotal"`
	Tax      money.Money  `json:"tax"`
	Total    money.Money  `json:"total"`
	Discount money.Money  `json:"discount"`
	// ServiceCharge (ut-docs#72) is already folded into Total -- broken out
	// here, like Tax and Discount, so the sale screen can show it as its
	// own line rather than leaving the gap between Subtotal+Tax and Total
	// unexplained.
	ServiceCharge money.Money `json:"serviceCharge,omitempty"`
	DiscountType  string      `json:"discountType,omitempty"` // amount|percent
	DiscountRaw   int64       `json:"discountRaw,omitempty"`  // minor units or basis points (kept raw)
	CustomerID    string      `json:"customerId,omitempty"`
	CustomerName  string      `json:"customerName,omitempty"`
	ToastMessage  string      `json:"toastMessage,omitempty"`
	// ToastLevel classifies ToastMessage for the sale screen's single
	// notification surface (ut-docs#213): "info" (default), "success" or
	// "error". Errors persist until dismissed; info/success auto-expire.
	ToastLevel string `json:"toastLevel,omitempty"`
	// TapPanel (ut-docs#6455) is the card-present payment screen to show:
	// the pending state of a locked tap tender, or a result a Check again /
	// resolve just reached. Per-render only.
	TapPanel *TapPanel `json:"-"`
	// ScanChoices (ut-docs#4344) are the kinds a just-scanned code matched
	// when it matched more than one (an item AND a voucher, ...): the sale
	// screen asks which one, and nothing is added or applied until the
	// cashier picks. ScanChoiceCode/ScanChoiceQty/ScanChoiceSrc are the scan to re-post
	// with the picked kind. Per-render only, like ToastMessage: set on the
	// copy Basket() returns, never stored on the Service.
	ScanChoices    []ScanChoice `json:"scanChoices,omitempty"`
	ScanChoiceCode string       `json:"scanChoiceCode,omitempty"`
	ScanChoiceQty  float64      `json:"scanChoiceQty,omitempty"`
	// ScanChoiceSrc is the scan's src, re-posted with the pick so a device
	// read stays exact-only after the cashier chooses (ut-docs#4342).
	ScanChoiceSrc string `json:"scanChoiceSrc,omitempty"`
	// OrderType is the derived SUMMARY (ADR-0073, SummarizeOrderType): ""
	// (every line dine-in), OrderTypeTakeaway (every line takeaway) or
	// OrderTypeMixed. With no lines it is the default the next line
	// inherits, so the control shows the cashier's choice on an empty basket.
	OrderType string `json:"orderType,omitempty"`
	// OrderTypeChosen (ut-docs#2282) is true once the cashier has explicitly
	// set the order type for THIS sale (SetOrderType called at least once
	// since the last reset/tender), false on a fresh/resumed-empty basket
	// that has never been asked. See Service.orderTypeChosen's own doc
	// comment -- this is its published, per-render copy, refreshed by
	// commitTotalsLocked same as OrderType above. Drives the settings
	// "before first item"/"at Pay" prompt placements: the sale screen's own
	// JS reads it off #basket's data attribute to decide whether an
	// intercept modal is still owed before the action it's about to take.
	OrderTypeChosen bool `json:"orderTypeChosen,omitempty"`
	// TableID/TableLabel (ut-docs#820) are the assigned dining table, both
	// empty when the sale has none.
	TableID    string `json:"tableId,omitempty"`
	TableLabel string `json:"tableLabel,omitempty"`
	// VoucherID/VoucherBalance (ut-docs#1833) are the Gutschein a scan just
	// resolved and is now offered as tender -- both empty/zero when no
	// voucher is pending. VoucherBalance is the balance AT SCAN TIME (never
	// re-read live), money.Money per this repo's money rule, never a float.
	// Set by Service.SetPendingVoucher, cleared by resetLocked directly on
	// sale completion (same point CustomerID/CustomerName
	// are cleared) so a redeemed or abandoned voucher never leaks into the
	// next sale. Neither field is totals-relevant -- commitTotalsLocked
	// never touches them, so, like ToastMessage, they survive every
	// recompute untouched until explicitly changed.
	VoucherID      string      `json:"voucherId,omitempty"`
	VoucherBalance money.Money `json:"voucherBalance,omitempty"`
	// AddByHand (ut-docs#2703, reopened) is BasketSnapshot.AddByHand of the
	// held sale this basket was resumed from: customer-ordered lines the
	// cashier must ring up by hand, shown as a sticky notice on every basket
	// render. Not totals-relevant (commitTotalsLocked never touches it);
	// cleared by resetLocked/Tender (s.basket = Basket{}) and
	// DismissAddByHand only -- deliberately NOT by voiding every line, since
	// the cashier may be about to add exactly these.
	AddByHand []ByHandLine `json:"addByHand,omitempty"`
	// AgeChecks (ut-docs#3340) is the published, read-only copy of the
	// sale's recorded ID-check outcomes, ItemID -> "accepted"/"refused"
	// (AgeVerificationOutcome values) — what basket.html reads to render
	// each restricted line's badge state. Replaced wholesale (never mutated
	// in place) by RecordAgeCheck, so a Basket copy handed to a renderer
	// never sees a later write. Not totals-relevant: commitTotalsLocked
	// never touches it; resetLocked clears it with the rest of s.basket.
	AgeChecks map[string]string `json:"-"`
	// AgeCheckOpenKey (ut-docs#3340) is a PER-RESPONSE render hint, never
	// set on the Service's own basket: the LineKey whose ID-check sheet
	// should open itself on this render (the tender gate's blocked
	// response, or a just-refused line showing its "remove the item"
	// guidance). Handlers set it on their own Basket copy.
	AgeCheckOpenKey string `json:"-"`
	// DiscountErrorKey (ut-docs#4627) is a PER-RESPONSE render hint like
	// AgeCheckOpenKey: the LineKey whose qty/discount update /api/pos/line
	// just refused because the discount would be more than the line's
	// total. basket.html shows the reason under that line's discount box,
	// with DiscountErrorLimit (the line total at the requested qty) as the
	// most the discount can be. Handlers set both on their own Basket copy.
	DiscountErrorKey   string      `json:"-"`
	DiscountErrorLimit money.Money `json:"-"`
	// LineChangedKey (ut-docs#5417) is a PER-RESPONSE render hint like
	// DiscountErrorKey: the LineKey whose /api/pos/line update was refused
	// because the line changed (or went) since the handler read it.
	// basket.html notes it under that line, or above the totals when no
	// line carries the key any more.
	LineChangedKey string `json:"-"`
}

// HasDineInLine reports whether any line is consumed on the premises --
// the table-eligibility predicate (ADR-0073 Decision 5): a table is allowed
// whenever at least one dine-in line exists (dine-in or mixed basket),
// never for an all-takeaway one. An EMPTY basket follows the default, so a
// cashier can still pick a table before the first item is rung up.
func (b Basket) HasDineInLine() bool {
	return hasDineInLine(b.Lines, b.OrderType)
}

func hasDineInLine(lines []BasketLine, def string) bool {
	if len(lines) == 0 {
		return NormalizeLineOrderType(def) != OrderTypeTakeaway
	}
	for _, l := range lines {
		if NormalizeLineOrderType(l.OrderType) != OrderTypeTakeaway {
			return true
		}
	}
	return false
}

// ItemCount is the total quantity in the basket for the sale screen's
// count badge: unit lines contribute their quantity, weighed lines
// (0.35 kg of cheese) read as one item each rather than a fraction.
func (b Basket) ItemCount() int {
	n := 0
	for _, l := range b.Lines {
		n += lineItemCount(l)
	}
	return n
}

// lineItemCount is one line's contribution to ItemCount (and to the
// per-item tile badges): weighed lines read as 1, unit lines as rounded qty.
func lineItemCount(l BasketLine) int {
	if l.IsWeighed {
		return 1
	}
	return int(l.Qty + 0.5)
}

// ItemCountsByItem sums lineItemCount per catalog item (ut-docs#3241), for
// the phone sale screen's "in basket" tile badges. Variant, modifier,
// NoMerge and mixed-order-type lines all add into the parent ItemID; lines
// without an ItemID (open price, voucher) and items netting to <= 0 are absent.
func (b Basket) ItemCountsByItem() map[string]int {
	m := map[string]int{}
	for _, l := range b.Lines {
		if l.ItemID == "" {
			continue
		}
		m[l.ItemID] += lineItemCount(l)
	}
	for k, v := range m {
		if v <= 0 {
			delete(m, k)
		}
	}
	return m
}

// ItemCountsJSON is ItemCountsByItem as deterministic JSON ("{}" when empty),
// rendered into #basket's data-item-counts attribute.
func (b Basket) ItemCountsJSON() string {
	out, err := json.Marshal(b.ItemCountsByItem())
	if err != nil {
		return "{}"
	}
	return string(out)
}

// basketCopyLocked returns a pointer to a private copy of the current basket,
// safe for the caller to read (and decorate with e.g. ToastMessage) after
// s.mu is released. Returning &s.basket directly would alias live state that
// the next locked call rewrites under the reader. The Lines slice inside the
// copy is safe to share: recomputeTotals always publishes a freshly allocated
// slice and nothing writes to its elements afterwards. Caller must hold s.mu.
func (s *Service) basketCopyLocked() *Basket {
	b := s.basket
	return &b
}

func (s *Service) Scan(code string) (*Basket, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scanQty(code, 1)
	return s.basketCopyLocked(), nil
}

// ResolveBase resolves code to its plain, pre-modifier BasketLine via the
// configured PriceResolver WITHOUT adding it to the basket (ADR-0020) — the
// modifier-selection step needs the item's base price/name before the
// operator has chosen any customization, to build the picker and then call
// AddLineWithModifiers once they have.
//
// Deliberately NOT locked: it only reads s.resolver, which is set once at
// construction (NewServiceWithResolver) and never reassigned — verify that
// still holds before adding any resolver-swapping method.
func (s *Service) ResolveBase(code string) (BasketLine, bool) {
	code = strings.TrimSpace(code)
	if s.resolver == nil || code == "" {
		return BasketLine{}, false
	}
	return s.resolver.Resolve(code)
}

// ResolveExact is ResolveBase restricted to exact code matches (ExactResolver,
// ut-docs#4342) — what a scanner or camera read may resolve to. Unlocked for
// the same reason as ResolveBase.
func (s *Service) ResolveExact(code string) (BasketLine, bool) {
	code = strings.TrimSpace(code)
	if s.resolver == nil || code == "" {
		return BasketLine{}, false
	}
	if er, ok := s.resolver.(ExactResolver); ok {
		return er.ResolveExact(code)
	}
	return s.resolver.Resolve(code)
}

// ScanQty is the quantity-taking sibling of Scan without the `found` result.
// Every production caller needs that result — the sell-screen scan/qty
// handlers in internal/pages/pos_api.go and the kiosk's
// internal/pages/self_order_shop.go all call ScanQtyWithResult, so they
// can tell a merged/added line from an unknown code — which leaves ScanQty
// reachable only from _test.go files (30 call sites across 10 test files
// at the time of writing: 8 in this package, plus internal/pages'
// pos_api_test and stock_ownership_test — all using it as the shortest way
// to seed a basket). `deadcode -test=false` therefore reports it as
// unreachable and it carries an entry in scripts/ci/deadcode-baseline.txt:
// the "test-only-reachable" shape that guard's own header documents, NOT
// dead code. Kept deliberately (ut-docs#1566) rather than churning those
// call sites onto the three-result form.
func (s *Service) ScanQty(code string, qty float64) (*Basket, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scanQty(code, qty)
	return s.basketCopyLocked(), nil
}

func (s *Service) ScanQtyWithResult(code string, qty float64) (*Basket, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, found := s.scanQty(code, qty)
	return s.basketCopyLocked(), found, nil
}

// LineStaff is the staff member picked for a line being added (ut-docs#7941).
// The zero value means nobody.
type LineStaff struct{ ID, Name string }

// ScanQtyStaff is ScanQtyWithResult for a line done by a picked staff member:
// the new line carries the staff, and only merges into a line with the same
// one.
func (s *Service) ScanQtyStaff(code string, qty float64, st LineStaff) (*Basket, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.addStaff = st
	defer func() { s.addStaff = LineStaff{} }()
	_, found := s.scanQty(code, qty)
	return s.basketCopyLocked(), found, nil
}

// SetLineStaff changes (or, with an empty id, clears) the staff on the line
// with this key. false = no such line.
func (s *Service) SetLineStaff(key string, st LineStaff) (*Basket, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.lines {
		if s.lines[i].LineKey == key {
			s.lines[i].StaffID, s.lines[i].StaffName = st.ID, st.Name
			s.recomputeTotals()
			return s.basketCopyLocked(), true
		}
	}
	return s.basketCopyLocked(), false
}

// SetItemImage points every open-sale line (and cached scan) of itemID at
// imageURL — "" clears it — so a photo added, replaced or removed in the
// item editor mid-sale shows on that sale's basket row without a re-ring
// (ut-docs#4838). Without it the lines keep the ImageURL resolved when the
// item was first rung up and the scan cache replays it on every repeat
// scan; mergeResolved never overwrites with an empty one. No-op for an
// empty itemID. Republishes the basket when anything changed.
func (s *Service) SetItemImage(itemID, imageURL string) {
	if itemID == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for i := range s.lines {
		if s.lines[i].ItemID == itemID && s.lines[i].ImageURL != imageURL {
			s.lines[i].ImageURL = imageURL
			changed = true
		}
	}
	for code, l := range s.scanCache {
		if l.ItemID == itemID && l.ImageURL != imageURL {
			l.ImageURL = imageURL
			s.scanCache[code] = l
		}
	}
	if changed {
		s.recomputeTotals()
	}
}

// scanQty is the lock-free core shared by Scan/ScanQty/ScanQtyWithResult.
// Caller must hold s.mu.
func (s *Service) scanQty(code string, qty float64) (*Basket, bool) {
	if qty <= 0 {
		qty = 1
	}
	code = strings.TrimSpace(code)
	var resolved BasketLine
	var ok bool

	if code != "" {
		if cached, found := s.scanCache[code]; found {
			// A code-embedded quantity (weight/price label) is authoritative
			// over the caller-supplied qty — the cached line already carries
			// the decoded value (ADR-0059 §3).
			if !cached.QtyFromCode {
				cached.Qty = qty
			}
			cached.OrderType = s.orderType
			cached.StaffID, cached.StaffName = s.addStaff.ID, s.addStaff.Name
			s.mergeResolved(cached)
			return &s.basket, true
		}
	}

	if s.resolver != nil && code != "" {
		resolved, ok = s.resolver.Resolve(code)
	}
	if ok && resolved.IsGiftVoucherItem() {
		// ut-docs#4214: a gift voucher item is only ever added through its
		// popup (AddGiftVoucherLine, via /api/pos/scan) — never as goods at
		// its stored price, never cached.
		s.recomputeTotals()
		return &s.basket, false
	}
	if ok {
		if !resolved.QtyFromCode {
			resolved.Qty = qty
		}
		// ADR-0073: a new line inherits the current default mode. Stamped
		// BEFORE merge so same-mode rescans merge and cross-mode ones don't.
		resolved.OrderType = s.orderType
		// The scan cache keeps the line WITHOUT staff: the staff belongs to
		// this add, never to the next scan of the same code.
		withStaff := resolved
		withStaff.StaffID, withStaff.StaffName = s.addStaff.ID, s.addStaff.Name
		s.mergeResolved(withStaff)
		s.cacheScan(code, resolved)
		return &s.basket, true
	}

	if code != "" {
		// Last-resort fallback when the resolver no longer answers for a
		// code already in the basket. Never bump a NoMerge (price-embedded)
		// line this way: its Qty is fixed at 1 for one specific label, and
		// qty+1 would double an absolute price (ADR-0059 §3).
		if idx := s.findLineIndexForMode(code, s.orderType); idx >= 0 && !s.lines[idx].NoMerge && s.lines[idx].GiftVoucher == nil && s.lines[idx].StaffID == s.addStaff.ID {
			s.lines[idx].Qty += qty
			s.recomputeTotals()
			return &s.basket, true
		}
	}
	s.recomputeTotals()
	return &s.basket, false
}

// ScanRefLine adds ONE new line for code at qty, priced by the same resolver
// a scan uses (the catalogue price: a plugin never names a price), and stamps
// it with the opaque per-line ref and the plugin that set it
// (ut-docs#7206). The line is NoMerge, so two services with the same SKU
// stay two lines each with its own ref, and a later plain scan never absorbs
// it. It is never cached: the scan cache must not carry a ref into plain
// scans. A gift voucher item or an unknown code adds nothing (ok false).
// A non-empty ref names one line: while a line with the same (plugin, ref)
// is in the basket a second pick adds nothing (ok true), so a double tap
// never charges twice; removing that line frees the ref again.
func (s *Service) ScanRefLine(code string, qty float64, pluginID, ref string) (*Basket, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ref != "" && s.hasPluginRefLocked(pluginID, ref) {
		s.recomputeTotals()
		return s.basketCopyLocked(), true
	}
	if qty <= 0 {
		qty = 1
	}
	code = strings.TrimSpace(code)
	var line BasketLine
	var ok bool
	if cached, found := s.scanCache[code]; found && code != "" {
		line, ok = cached, true
	} else if s.resolver != nil && code != "" {
		line, ok = s.resolver.Resolve(code)
	}
	if !ok || line.IsGiftVoucherItem() {
		s.recomputeTotals()
		return s.basketCopyLocked(), false
	}
	if !line.QtyFromCode {
		line.Qty = qty
	}
	line.OrderType = s.orderType
	line.LineKey = "" // a fresh line, never the cached one's key
	line.NoMerge = true
	line.PluginRef, line.PluginRefBy = ref, pluginID
	s.mergeResolved(line)
	return s.basketCopyLocked(), true
}

// HasPluginRef reports whether the basket holds a line stamped with this
// plugin's ref (ut-docs#7206), so the sell-screen overlay can draw that
// suggestion as already in the basket.
func (s *Service) HasPluginRef(pluginID, ref string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hasPluginRefLocked(pluginID, ref)
}

func (s *Service) hasPluginRefLocked(pluginID, ref string) bool {
	if ref == "" {
		return false
	}
	for _, l := range s.lines {
		if l.PluginRef == ref && l.PluginRefBy == pluginID {
			return true
		}
	}
	return false
}

// AddLineWithModifiers adds a resolved base line to the basket with chosen
// customizations applied (ADR-0020) — used by the modifier-selection step,
// not the plain barcode-scan path. Price deltas are folded into PriceCents
// here so the rest of the money pipeline (totals, tax, receipts, held-sale
// snapshots) needs no changes; Modifiers is kept purely as a display/
// persistence snapshot. base must already be resolved (via PriceResolver or
// equivalent catalog lookup) with its plain, pre-modifier PriceCents.
func (s *Service) AddLineWithModifiers(base BasketLine, qty float64, mods []data.SelectedModifier) *Basket {
	return s.AddLineWithModifiersStaff(base, qty, mods, LineStaff{})
}

// AddLineWithModifiersStaff is AddLineWithModifiers for a line done by a
// picked staff member (ut-docs#7941): the new line carries the staff and only
// merges into a line with the same one. The zero LineStaff means nobody.
func (s *Service) AddLineWithModifiersStaff(base BasketLine, qty float64, mods []data.SelectedModifier, st LineStaff) *Basket {
	base = s.withOptionTaxCode(base, mods)
	s.mu.Lock()
	defer s.mu.Unlock()
	if base.IsGiftVoucherItem() {
		// ut-docs#4214: never as goods — see scanQty.
		return s.basketCopyLocked()
	}
	if qty <= 0 {
		qty = 1
	}
	line := base
	if !base.QtyFromCode {
		line.Qty = qty
	}
	// else: a code-embedded quantity (weight/price label, ADR-0059 §3) is
	// the label's, not the picker's — line already carries base.Qty.
	// setModifiers, not a bare assignment: base is caller-supplied and may
	// be a line handed out by Basket()/Lines(), which carries a memoized
	// signature for its OWN (different) modifier set. Copying that memo
	// onto a line whose Modifiers we are about to replace would make
	// mergeResolved below compare the wrong key — merging e.g. a plain
	// coffee into the "extra shot" line, silently dropping the shot and
	// its price delta (ut-docs#1359 review).
	line.setModifiers(append([]data.SelectedModifier{}, mods...))
	for _, m := range mods {
		line.PriceCents = line.PriceCents.Add(money.FromMinor(m.PriceDeltaMinor))
	}
	line.OrderType = s.orderType // ADR-0073: inherit the default, same as scanQty
	line.StaffID, line.StaffName = st.ID, st.Name
	s.mergeResolved(line)
	return s.basketCopyLocked()
}

func (s *Service) HasLine(code string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	code = strings.TrimSpace(code)
	return code != "" && s.findLineIndex(code) >= 0
}

func (s *Service) HasScanCache(code string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	code = strings.TrimSpace(code)
	if code == "" {
		return false
	}
	_, ok := s.scanCache[code]
	return ok
}

// HasNoSellableVariants reports whether the ut-docs#2227 variant guard has
// already checked itemID this session and found zero sellable variants —
// callers use this to skip a redundant ItemVariantsFor DB query on a repeat
// scan of the same parent code (ut-docs#2244).
func (s *Service) HasNoSellableVariants(itemID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if itemID == "" {
		return false
	}
	return s.noSellableVariants[itemID]
}

// MarkNoSellableVariants records that itemID was just checked (this
// session, this process — never from a restored snapshot) and has zero
// sellable variants, per HasNoSellableVariants above. Never call this on a
// query error — memoizing a transient failure as "no variants" would fail
// OPEN instead of closed, the opposite of ut-docs#2227's guard.
func (s *Service) MarkNoSellableVariants(itemID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if itemID == "" {
		return
	}
	if s.noSellableVariants == nil {
		s.noSellableVariants = map[string]bool{}
	}
	s.noSellableVariants[itemID] = true
}

func (s *Service) cacheScan(code string, line BasketLine) {
	if code == "" {
		return
	}
	if s.scanCache == nil {
		s.scanCache = map[string]BasketLine{}
	}
	if len(s.scanCache) >= 1024 {
		// drop one entry to avoid unbounded growth in long sessions
		for k := range s.scanCache {
			delete(s.scanCache, k)
			break
		}
	}
	s.scanCache[code] = line
}

func (s *Service) mergeResolved(line BasketLine) {
	if line.NoMerge {
		// Price-embedded lines (ADR-0059 §3) always append as a new,
		// distinct line: the combine loop below sums Qty but OVERWRITES
		// PriceCents, which for two differently-priced labels of the same
		// item would silently replace one label's price with the other's —
		// a real money bug (e.g. €3.50 + €7.20 merging to qty 2 × €7.20).
		if line.LineKey == "" {
			line.LineKey = uuid.NewString()
		}
		s.lines = append(s.lines, line)
		s.recomputeTotals()
		return
	}
	line.OrderType = NormalizeLineOrderType(line.OrderType)
	sig := line.cachedModifierSignature()
	for i := range s.lines {
		if NormalizeLineOrderType(s.lines[i].OrderType) != line.OrderType {
			// ADR-0073 Decision 3: the same product rung up once per
			// consumption mode is TWO lines -- merging would collapse one
			// VAT context into the other (a real money/tax bug), silently
			// and depending on scan order.
			continue
		}
		if s.lines[i].StaffID != line.StaffID {
			// ut-docs#7941: the same item done by a different staff member
			// (or by none) is its own line, so each line names one person.
			continue
		}
		if s.lines[i].NoMerge {
			// An existing price-embedded line must never be merged INTO
			// either: a later plain scan of the same item would sum Qty and
			// overwrite the label's absolute price with the per-unit rate.
			continue
		}
		if s.lines[i].cachedModifierSignature() != sig {
			// Same item/SKU but a different customization (e.g. "extra
			// shot" vs. plain) prices and prints differently — must stay a
			// distinct line, not merge quantity into the wrong one.
			continue
		}
		if s.lines[i].SKU == line.SKU || (s.lines[i].ItemID == line.ItemID && s.lines[i].VariantID == line.VariantID) {
			s.lines[i].Qty += line.Qty
			s.lines[i].Name = line.Name
			s.lines[i].PriceCents = line.PriceCents
			s.lines[i].TaxRateBP = line.TaxRateBP
			// ut-docs#1351: refresh TaxCodeID alongside TaxRateBP — a
			// TaxRateAsker (tax plugin) keys its order-type overrides on the
			// tax code, so a merged line keeping a stale code was asked about
			// the wrong code even though its base rate was current.
			s.lines[i].TaxCodeID = line.TaxCodeID
			s.lines[i].ItemTax = line.ItemTax
			s.lines[i].ItemID = line.ItemID
			s.lines[i].VariantID = line.VariantID
			s.lines[i].IsWeighed = line.IsWeighed
			// The signatures were just proven equal, so the memo would in
			// fact survive here — but go through setModifiers anyway so
			// the invariant is "no bare Modifiers assignment, ever" rather
			// than a case-by-case argument a later edit could invalidate.
			// Costs at most one recompute of this one line on a later add.
			s.lines[i].setModifiers(line.Modifiers)
			// ut-docs#934 review finding F7: keep the surviving line's
			// QtyFromCode in sync with the incoming scan — a second
			// weight-embedded label merging into an existing line is still
			// a code-derived quantity, not an operator-typed one.
			s.lines[i].QtyFromCode = line.QtyFromCode
			if line.ImageURL != "" {
				s.lines[i].ImageURL = line.ImageURL
			}
			s.recomputeTotals()
			return
		}
	}
	if line.LineKey == "" {
		line.LineKey = uuid.NewString()
	}
	s.lines = append(s.lines, line)
	s.recomputeTotals()
}

// findLineIndexForMode is findLineIndex restricted to lines in the given
// order-type mode (ADR-0073): the resolver-less rescan fallback must bump a
// line of the SAME mode, never fold a takeaway rescan into a dine-in line.
func (s *Service) findLineIndexForMode(code, orderType string) int {
	orderType = NormalizeLineOrderType(orderType)
	for i := range s.lines {
		if NormalizeLineOrderType(s.lines[i].OrderType) != orderType {
			continue
		}
		if s.lines[i].SKU == code || s.lines[i].ItemID == code || s.lines[i].VariantID == code {
			return i
		}
	}
	return -1
}

func (s *Service) findLineIndex(code string) int {
	for i := range s.lines {
		if s.lines[i].SKU == code || s.lines[i].ItemID == code || s.lines[i].VariantID == code {
			return i
		}
	}
	return -1
}

// totalsSnapshot is everything computeTotals needs, copied out of the
// Service under s.mu so the computation — including the plugin asks — can
// run with the lock released (ut-docs#1317). lines is a private copy of
// s.lines; computeTotals fills each element's LineTotal in place.
type totalsSnapshot struct {
	lines             []BasketLine
	cfg               Config
	orderType         string
	discountType      string
	discountValue     money.Money
	discountPercentBP int64
	customerID        string
	customerName      string
	tableID           string
	tableLabel        string
	taxAsker          TaxRateAsker
	chargeAsker       ChargePolicyAsker
}

// computedTotals is computeTotals' result — every basket field
// recomputeTotals publishes, staged so commitTotalsLocked can write it under
// s.mu in one step. commitTotalsLocked writes these fields individually
// rather than replacing s.basket wholesale so that ToastMessage/ToastLevel
// (set only on the *copies* basketCopyLocked hands out, e.g. pos_api.go's
// completeTender — never on s.basket itself) are never disturbed by a field
// this type doesn't carry.
type computedTotals struct {
	subtotal      money.Money
	discount      money.Money
	tax           money.Money
	serviceCharge money.Money
	total         money.Money
}

// snapshotForTotalsLocked copies the totals-relevant state. Caller must hold s.mu.
func (s *Service) snapshotForTotalsLocked() totalsSnapshot {
	return totalsSnapshot{
		lines:             append([]BasketLine{}, s.lines...),
		cfg:               s.cfg,
		orderType:         s.orderType,
		discountType:      s.discountType,
		discountValue:     s.discountValue,
		discountPercentBP: s.discountPercentBP,
		customerID:        s.customerID,
		customerName:      s.customerName,
		tableID:           s.tableID,
		tableLabel:        s.tableLabel,
		taxAsker:          s.taxAsker,
		chargeAsker:       s.chargeAsker,
	}
}

// vatLinePool and chargeTaxLinePool (ut-docs#1358) hand computeTotals a
// reusable scratch slice for its two per-call, per-line accumulators
// instead of allocating a fresh one on every single basket mutation — the
// 2026-08-30 performance audit's finding: "a full O(n) walk twice plus
// three fresh slice allocations per call." Pooling is safe across
// recomputeTotals' optimistic unlocked path (ut-docs#1317): each
// computeTotals call Gets its own exclusive buffer and Puts it back only
// after it is done reading from it, so two concurrent unlocked calls never
// share one backing array. Neither VATBandsForSale nor ChargesTax
// retains the slice it's given past the call (both only aggregate from it),
// so it's safe to reuse the instant they return.
var vatLinePool = sync.Pool{New: func() any { s := make([]VATLine, 0, 16); return &s }}
var chargeTaxLinePool = sync.Pool{New: func() any { s := make([]ChargeTaxLine, 0, 16); return &s }}

// computeTotals derives the basket totals from snap alone — it touches no
// *Service state, so recomputeTotals may run it with OR without s.mu held.
// This is where the plugin asks happen (the per-line AskTaxRateBP loop and
// the AskChargePolicy call), which on a cache miss can take ~100ms each.
// Line totals are written into snap.lines (the snapshot's private copy).
//
// Single-pass over snap.lines (ut-docs#1358): the per-line discount/subtotal
// derivation and the per-line tax-rate/VAT-line derivation are independent
// of each other — the tax pass only reads l.LineTotal (which THIS pass just
// set) and snap.cfg, never the whole-basket `discount` computed below from
// `sub` — so both used to walk snap.lines separately for no reason. Fusing
// them halves the per-call line-walk cost; whole-basket `discount` still has
// to wait until `sub` is fully known, so it's computed once after the loop,
// same as before.
func computeTotals(snap totalsSnapshot) computedTotals {
	var c computedTotals
	var sub money.Money
	var total money.Money

	vatLinesPtr := vatLinePool.Get().(*[]VATLine)
	chargeTaxLinesPtr := chargeTaxLinePool.Get().(*[]ChargeTaxLine)
	defer vatLinePool.Put(vatLinesPtr)
	defer chargeTaxLinePool.Put(chargeTaxLinesPtr)
	vatLines := (*vatLinesPtr)[:0]
	chargeTaxLines := (*chargeTaxLinesPtr)[:0]

	// ut-docs#4214: gift voucher lines (GiftVoucher != nil) sit outside the
	// goods: never in `sub` (so no basket discount and no service charge is
	// computed on them). An any-purchase voucher is a 0% liability added to
	// the total after the clamp; a specific-item one is taxed now at its
	// item's rate, so it joins vatLines/chargeTaxLines like a line. Exactly
	// the split the tender handler and pos.computeSaleTotals apply to the
	// IssueVouchers these lines become at checkout.
	var voucherLiability, singlePurposeNet money.Money
	hasVoucherLines := false
	for i := range snap.lines {
		l := &snap.lines[i]
		if l.GiftVoucher != nil {
			hasVoucherLines = true
			face := AmountForQuantity(l.PriceCents, l.Qty)
			l.LineTotal = face
			if !l.GiftVoucher.IsSinglePurpose() {
				voucherLiability = voucherLiability.Add(face)
				continue
			}
			rateBP, _ := effectiveTaxRateBPFor(*l, snap.taxAsker, l.OrderType, snap.cfg.TaxRateBasisPoints)
			lineTax, lineTotal := ComputeTaxBasisPoints(face, rateBP, snap.cfg.TaxInclusive)
			singlePurposeNet = singlePurposeNet.Add(face)
			total = total.Add(lineTotal)
			vatLines = append(vatLines, VATLine{RateBP: rateBP, LineTotal: lineTotal.Minor(), TaxAmount: lineTax.Minor(), SinglePurposeVoucher: true})
			chargeTaxLines = append(chargeTaxLines, ChargeTaxLine{RateBP: rateBP, Net: face})
			continue
		}
		lineBase := AmountForQuantity(l.PriceCents, l.Qty)
		lineNet := lineBase.Sub(l.LineDiscount)
		if lineNet.IsNegative() {
			lineNet = 0
		}
		l.LineTotal = lineNet
		sub = sub.Add(lineNet)

		// ADR-0073: each line is rated for ITS OWN mode, not the basket's.
		rateBP, _ := effectiveTaxRateBPFor(*l, snap.taxAsker, l.OrderType, snap.cfg.TaxRateBasisPoints)
		lineTax, lineTotal := ComputeTaxBasisPoints(l.LineTotal, rateBP, snap.cfg.TaxInclusive)
		total = total.Add(lineTotal)
		vatLines = append(vatLines, VATLine{RateBP: rateBP, LineTotal: lineTotal.Minor(), TaxAmount: lineTax.Minor()})
		chargeTaxLines = append(chargeTaxLines, ChargeTaxLine{RateBP: rateBP, Net: l.LineTotal})
	}
	// Write back through the pointer: append above may have grown past the
	// pooled buffer's original capacity and returned a new backing array.
	*vatLinesPtr = vatLines
	*chargeTaxLinesPtr = chargeTaxLines

	// The displayed subtotal includes the vouchers being sold, so the
	// panel's Subtotal/Tax/Total add up; the discount and charge bases
	// below stay goods-only (`sub`).
	c.subtotal = sub.Add(singlePurposeNet).Add(voucherLiability)
	var discount money.Money
	switch snap.discountType {
	case "percent":
		if snap.discountPercentBP > 0 && sub.IsPositive() {
			// round to nearest minor unit (unchanged: (sub*bp + 9999)/10000)
			discount = money.FromMinor((sub.Minor()*snap.discountPercentBP + 9999) / 10000)
		}
	default:
		discount = snap.discountValue
	}
	if discount.IsNegative() {
		discount = 0
	}
	if hasVoucherLines && discount > sub {
		// ut-docs#4214: a basket discount never reaches a voucher being
		// sold — capped at the goods it can apply to.
		discount = sub
	}
	c.discount = discount
	// Per-line, not a single subtotal-wide rate: lines can carry different
	// tax codes, and the order-type dine-in/takeaway switch (§12 UStG) only
	// changes SOME lines' rate — a flat sub-wide engine can't represent that.
	// ut-docs#1035 (basket surface): tax below is derived from
	// VATBandsForSale, same as computeSaleTotals's persisted sales.tax_total
	// -- a flat per-line sum here (the pre-fix shape) never reduced for
	// `discount` on an inclusive-priced sale, so the live basket panel would
	// show a different VAT figure than the receipt/invoice for exactly the
	// sales that fix corrected.
	// serviceCharge=0: orthogonal to the chargeTax fold below, same
	// reasoning as computeSaleTotals (internal/pos/sales.go).
	var tax money.Money
	for _, b := range VATBandsForSale(vatLines, discount.Minor(), snap.cfg.TaxInclusive, nil) {
		tax = tax.Add(money.FromMinor(b.Tax))
	}
	if tax.IsNegative() {
		// An over-discount (discount > subtotal) can drive a band's Gross
		// negative -- total is already floored below; mirror that here so
		// the panel never shows a negative tax figure.
		tax = 0
	}
	// Charges (ut-docs#72, ADR-0061, ADR-0062): built by the SAME shared
	// BuildCharges the tender handler (pos_api.go) calls, off the same
	// base — the lines-only, post-discount net subtotal — and the same
	// charge.policy.ask answer, so what's shown here, before tender, is
	// exactly what CompleteSale will demand: the merchant-rate service
	// charge (unless the answer forbids it) plus every plugin-declared
	// levy at its own rate, the whole list suppressed for a banned country.
	// With no answer (the normal no-plugin case) the one merchant item is
	// taxed at the sale's own per-line rates (the fail-closed default).
	var policy ChargePolicy
	answered := false
	if snap.chargeAsker != nil {
		policy, answered = snap.chargeAsker.AskChargePolicy()
	}
	charges := BuildCharges(sub.Sub(discount), snap.cfg.ServiceChargeRateBasisPoints, snap.cfg.ChargesForbidden, policy, answered)
	serviceCharge := SumCharges(charges)
	chargeTax := ChargesTax(charges, chargeTaxLines, snap.cfg.TaxInclusive)
	c.tax = tax.Add(chargeTax)
	// The SUM of every charge (the itemized basket display is ut-docs#986).
	c.serviceCharge = serviceCharge
	total = total.Sub(discount).Add(serviceCharge)
	if !snap.cfg.TaxInclusive {
		// Exclusive pricing: each charge's tax goes on top, same as each
		// line's own; inclusive already carries it inside the charge.
		total = total.Add(chargeTax)
	}
	if total.IsNegative() {
		total = 0
	}
	// Any-purchase vouchers ride on top after the clamp, mirroring the
	// tender handler's voucherIssueTotal fold (ut-docs#1008/#4214).
	c.total = total.Add(voucherLiability)
	return c
}

// commitTotalsLocked publishes a finished computation. snap.lines (already
// carrying each LineTotal) becomes the basket's published Lines slice — it
// is freshly allocated and never written again after this point, which is
// what basketCopyLocked's aliasing contract relies on. Caller must hold s.mu
// and MUST have already verified len(s.lines) == len(snap.lines) — on the
// optimistic path that means a generation match (see recomputeTotals); the
// fast and fallback paths never unlock between snapshot and commit, so it's
// trivially true there. This is not re-checked here: an unguarded index into
// s.lines below fails loudly (an out-of-bounds panic) rather than silently
// truncating the write-back if that precondition is ever violated — a
// silent partial LineTotal update is a worse outcome on the checkout path
// than a panic surfacing a real bug immediately.
func (s *Service) commitTotalsLocked(snap totalsSnapshot, c computedTotals) {
	// Index into s.lines freshly — never through a slice header captured
	// before an unlock, which a concurrent append could have reallocated.
	for i := range s.lines {
		s.lines[i].LineTotal = snap.lines[i].LineTotal
	}
	s.basket.Lines = snap.lines
	s.basket.Subtotal = c.subtotal
	s.basket.Discount = c.discount
	s.basket.DiscountType = snap.discountType
	if snap.discountType == "percent" {
		s.basket.DiscountRaw = snap.discountPercentBP
	} else {
		s.basket.DiscountRaw = snap.discountValue.Minor()
	}
	s.basket.CustomerID = snap.customerID
	s.basket.CustomerName = snap.customerName
	s.basket.OrderType = SummarizeOrderType(snap.lines, snap.orderType)
	s.basket.OrderTypeChosen = s.orderTypeChosen
	s.basket.TableID = snap.tableID
	s.basket.TableLabel = snap.tableLabel
	s.basket.Tax = c.tax
	s.basket.ServiceCharge = c.serviceCharge
	s.basket.Total = c.total
}

// recomputeTotals re-derives the published basket from current state.
// Caller must hold s.mu; the function ALWAYS returns with s.mu held (every
// caller's `defer s.mu.Unlock()` depends on it).
//
// ut-docs#1317: the plugin asks inside computeTotals (AskTaxRateBP per line,
// AskChargePolicy once) can take ~100ms each on a cache miss, and holding
// s.mu across them stalls every other request sharing this Service. So when
// an asker is installed this runs optimistically: snapshot under the lock,
// RELEASE the lock for the computation (the asks included), re-acquire, and
// commit only if the generation counter proves no other mutation landed in
// the unlocked window — otherwise re-snapshot and retry against the newer
// state. Retries are bounded; if contention is so pathological that every
// attempt races, the final fallback computes under the lock exactly as the
// pre-fix code did (a plugin ask CAN happen locked on this path — it is the
// deliberate safety valve that guarantees termination, traded off against
// the general no-lock-across-a-plugin-ask goal only in that pathological
// case), so the function always terminates with correct data.
//
// Note: `internal/pages/init.go` installs both askers unconditionally on
// every engine it constructs, so in production this method is always on
// the optimistic path — the taxAsker==nil&&chargeAsker==nil fast path below
// exists for tests and any future asker-less configuration, not as the
// common case.
func (s *Service) recomputeTotals() {
	// Invalidate any concurrent optimistic recompute currently in its
	// unlocked window: its snapshot predates whatever state change brought
	// us here, so it must retry rather than commit over our result.
	s.recomputeGen++
	if s.taxAsker == nil && s.chargeAsker == nil {
		// Fast path — no plugin hooks installed, nothing can block: compute
		// in place without ever dropping the lock (pre-fix behavior).
		snap := s.snapshotForTotalsLocked()
		s.commitTotalsLocked(snap, computeTotals(snap))
		return
	}
	const maxAttempts = 4
	for attempt := 0; attempt < maxAttempts; attempt++ {
		myGen := s.recomputeGen
		snap := s.snapshotForTotalsLocked()
		s.mu.Unlock()
		var c computedTotals
		func() {
			// Re-acquire even if a plugin ask panics, so the caller's
			// deferred Unlock still operates on a locked mutex and the
			// panic propagates with the documented postcondition intact.
			defer s.mu.Lock()
			c = computeTotals(snap)
		}()
		// The generation match is the real guarantee (every totals-relevant
		// mutation bumps it, see recomputeGen's doc comment). The length
		// check is the hard gate commitTotalsLocked's own precondition
		// relies on — kept as an explicit, independent check here (not
		// folded away as "implied by the gen match") so a future gap in gen-
		// bump coverage fails safe (retry) instead of committing a
		// length-mismatched write.
		if s.recomputeGen == myGen && len(s.lines) == len(snap.lines) {
			s.commitTotalsLocked(snap, c)
			return
		}
		// Stale: another mutation (a recompute-triggering one, or a
		// gen-bumping one like Reset/Tender) landed while we were unlocked.
		// Bump again so any OTHER in-flight optimistic pass also retries,
		// then re-snapshot current state and recompute.
		s.recomputeGen++
	}
	// Pathological contention: every optimistic attempt raced. Compute under
	// the lock — today's exact pre-fix behavior — which cannot be raced and
	// therefore always terminates with correct, current data.
	snap := s.snapshotForTotalsLocked()
	s.commitTotalsLocked(snap, computeTotals(snap))
}

// Tender is NOT the product's tender path. The real one is completeTender in
// internal/pages/pos_api.go (behind POST /api/pos/tender): it persists the
// sale through pos.CompleteSale, runs the fiscal/receipt/voucher hooks, and
// only then clears the basket via Reset() (resetLocked, which also clears
// the discount, customer, scan cache and tender-attempt id this method
// leaves behind). This method is the demo-era stub that preceded it — it
// records nothing and just wipes the in-memory basket — and it has no
// production caller: its only callers are one call site each in three
// _test.go files in this package (order_type_chosen_test, hold_test,
// concurrency_test), which use it as a "sale completed, basket cleared"
// shorthand. `deadcode -test=false` therefore reports it as unreachable and
// it carries an entry in scripts/ci/deadcode-baseline.txt (the "test-only-
// reachable" shape that guard's own header documents). Kept as-is by the
// ut-docs#1566 burn-down rather than swapping those tests onto Reset() in a
// cleanup slice; do not add a production caller — go through the handler.
func (s *Service) Tender(amount money.Money, method string) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Mutates totals-relevant state without recomputing — must invalidate
	// any in-flight optimistic recompute (see recomputeGen's doc comment).
	s.recomputeGen++
	// reset basket for demo
	s.basket = Basket{}
	s.lines = nil
	s.orderType = ""
	s.orderTypeChosen = false
	s.tableID = ""
	s.tableLabel = ""
	s.heldOrigin = HeldOrigin{}
	s.orderDisplayNo = ""
	s.orderTrackingToken = ""
	s.customerLocale = ""
	return map[string]any{"status": "ok", "method": method, "amount": amount}, nil
}

// OrderType returns the current sale's order type ("" or OrderTypeTakeaway).
func (s *Service) OrderType() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.orderType
}

// EffectiveLineTaxRateBP resolves the basis points to actually charge line l
// under the sale's current order type — the single source of truth callers
// (recomputeTotals' live preview, and the tender handler recording the final
// sale) must both use, so what a cashier sees pre-payment matches what gets
// recorded/receipted. blocked=true (ut-docs#368) means the line's tax
// authority — a registered tax plugin — is broken right now: the tender
// path must refuse to complete a sale containing this line rather than
// record it at the fallback rate (fail closed on tax; the rest of the
// basket, lines whose rate needs no broken authority, stays sellable once
// the blocked line is removed).
func (s *Service) EffectiveLineTaxRateBP(l BasketLine) (rateBP int, blocked bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.effectiveTaxRateBP(l)
}

// SetOrderType sets the sale's order type and re-derives every current
// line's effective tax rate for it — including lines added before the
// order type was chosen or changed (a customer switching eat-in/takeaway
// mid-order, per docs/germany-pos-parity-backlog.md's dine-in/takeaway VAT
// section). Each line's own TaxRateBP/TakeawayRateBP are untouched (they
// stay the line's dine-in/takeaway pair); only recomputeTotals' downstream
// tax total reflects the switch.
//
// Gross-inclusive invariant (ut-docs#1014): when the till's catalog is
// tax-inclusive (Config.TaxInclusive), this switch never changes what the
// customer owes — Basket.Total is unaffected, and only Basket.Tax (and the
// net it's split from) moves to the new rate. l.LineTotal, computed purely
// from PriceCents/Qty/discount in recomputeTotals, never depends on the
// order type or tax rate at all, which is what makes this true structurally
// rather than by coincidence — see ComputeTaxBasisPoints's own doc comment
// for the arithmetic. A tax-exclusive catalog is the deliberate mirror
// image: there the switch DOES move Basket.Total, because it's the net
// that's held fixed.
//
// ADR-0073 Decision 2: this is the whole-basket BULK action and default
// setter in one -- it converts every current line to orderType AND makes
// orderType the mode new lines inherit. Per-line changes go through
// SetLineOrderType. The invariant that a basket with no dine-in line has no
// table (ut-docs#1355) is enforced by applyTablePolicyLocked.
func (s *Service) SetOrderType(orderType string) *Basket {
	s.mu.Lock()
	defer s.mu.Unlock()
	orderType = NormalizeLineOrderType(orderType)
	s.orderType = orderType
	// ut-docs#2282: ANY call marks the choice made for this sale, even
	// picking dine-in explicitly -- the cashier answered the prompt, the
	// zero value just happens to match what was already the default.
	s.orderTypeChosen = true
	for i := range s.lines {
		s.lines[i].OrderType = orderType
	}
	s.applyTablePolicyLocked()
	s.recomputeTotals()
	return s.basketCopyLocked()
}

// SetLineOrderType changes ONE line's consumption mode by LineKey
// (ut-docs#1181, ADR-0073 Decision 2), leaving every other line and the
// default for new lines untouched. ok=false for an unknown key or for a
// value that is not a valid LINE mode (OrderTypeMixed is a summary, never a
// line value -- rejected rather than clamped so a caller's bug surfaces).
// A line that, after the change, is identical to another line in the same
// mode is NOT auto-coalesced: the cashier sees two visible lines they can
// void, the same accepted trade-off as NoMerge (ADR-0059 §3), and a later
// rescan still merges normally.
//
// A line with Qty > 1 does NOT flip as a whole: one UNIT moves to the
// other mode (product owner, live on the tablet 2026-09-02: "suppose I
// have 2 americano, one takeaway and the other one dine in"). The line's
// Qty drops by one and the moved unit lands on an existing line of the
// same item/modifiers/price in the target mode if there is one (so
// repeated taps walk units across one at a time and never leave two lines
// in the same mode), else on a new line right after the source. A
// per-line discount is prorated by unit so the discount total is
// unchanged by the split. Weighed lines and code-priced lines (a scale
// label's weight, a price-embedded label's single unit) flip whole — a
// "unit" isn't meaningful there. Tapping the mode the line already has
// is a no-op.
//
// ut-docs#2282/#2309: this method is deliberately KEPT even though the
// cashier-facing per-line control and its POST /api/pos/line-order-type
// handler (its only production caller) were removed — the data model it
// writes through stays for history/reporting/DSFinV-K, and a resumed held
// sale or a synced legacy peer can still carry genuinely different
// per-line values. With no production caller left it is only reachable
// from _test.go files, so `deadcode -test=false` reports it as
// unreachable: it therefore carries an entry in
// scripts/ci/deadcode-baseline.txt (the "test-only-reachable" shape that
// guard's own header documents), NOT because it is dead.
func (s *Service) SetLineOrderType(key, orderType string) (*Basket, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if orderType != "" && orderType != OrderTypeTakeaway {
		return s.basketCopyLocked(), false
	}
	idx := -1
	for i := range s.lines {
		if s.lines[i].LineKey == key {
			idx = i
			break
		}
	}
	if idx < 0 {
		return s.basketCopyLocked(), false
	}
	src := s.lines[idx]
	if NormalizeLineOrderType(src.OrderType) == orderType {
		return s.basketCopyLocked(), true
	}
	splittable := !src.IsWeighed && !src.QtyFromCode && !src.NoMerge && src.Qty > 1 && src.Qty == float64(int64(src.Qty))
	moveQty, moveDisc := src.Qty, src.LineDiscount
	if splittable {
		moveQty = 1
		moveDisc = money.FromMinor(src.LineDiscount.Minor() / int64(src.Qty))
	}
	// An existing line of the same item/modifiers/price already in the
	// target mode absorbs the moved quantity (never two lines in one mode
	// for one item). Never into or out of a NoMerge line (ADR-0059 §3).
	target := -1
	if !src.NoMerge {
		sig := src.ModifierSignature()
		for j := range s.lines {
			if j == idx || s.lines[j].NoMerge || NormalizeLineOrderType(s.lines[j].OrderType) != orderType {
				continue
			}
			if s.lines[j].ModifierSignature() != sig || s.lines[j].PriceCents != src.PriceCents || s.lines[j].IsWeighed != src.IsWeighed {
				continue
			}
			if s.lines[j].SKU == src.SKU || (s.lines[j].ItemID == src.ItemID && s.lines[j].VariantID == src.VariantID) {
				target = j
				break
			}
		}
	}
	switch {
	case target >= 0 && !splittable:
		s.lines[target].Qty += moveQty
		s.lines[target].LineDiscount = s.lines[target].LineDiscount.Add(moveDisc)
		s.lines = append(s.lines[:idx], s.lines[idx+1:]...)
	case target >= 0:
		s.lines[target].Qty += 1
		s.lines[target].LineDiscount = s.lines[target].LineDiscount.Add(moveDisc)
		s.lines[idx].Qty = src.Qty - 1
		s.lines[idx].LineDiscount = src.LineDiscount.Sub(moveDisc)
	case !splittable:
		s.lines[idx].OrderType = orderType
	default:
		s.lines[idx].Qty = src.Qty - 1
		s.lines[idx].LineDiscount = src.LineDiscount.Sub(moveDisc)
		unit := src
		unit.Qty = 1
		unit.LineDiscount = moveDisc
		unit.OrderType = orderType
		unit.LineKey = uuid.NewString()
		s.lines = append(s.lines, BasketLine{})
		copy(s.lines[idx+2:], s.lines[idx+1:])
		s.lines[idx+1] = unit
	}
	s.applyTablePolicyLocked()
	s.recomputeTotals()
	return s.basketCopyLocked(), true
}

// HasDineInLine is the table-eligibility predicate (ADR-0073 Decision 5)
// over the live basket -- see Basket.HasDineInLine.
func (s *Service) HasDineInLine() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return hasDineInLine(s.lines, s.orderType)
}

// applyTablePolicyLocked clears the table once no dine-in line remains
// (ut-docs#1355, generalised by ADR-0073 Decision 5): a table assignment
// doesn't make sense for a to-go order. Switching a line back to dine-in
// afterwards does NOT restore it; the cashier re-picks a table. Caller must
// hold s.mu.
func (s *Service) applyTablePolicyLocked() {
	if !hasDineInLine(s.lines, s.orderType) {
		s.tableID = ""
		s.tableLabel = ""
	}
}

// TableID returns the id of the table the current sale is assigned to, or
// "" if unassigned.
func (s *Service) TableID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tableID
}

// TableLabel returns the display label of the table the current sale is
// assigned to, or "" if unassigned.
func (s *Service) TableLabel() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tableLabel
}

// SetTable assigns (or, moving from one table to another, re-assigns) the
// current sale's table (ut-docs#820, ADR-0054). label is the table's
// display label at the time of assignment, resolved by the caller (the
// handler, via the tables repo) — kept alongside the id purely for display,
// mirroring how SetCustomer carries both id and name. Passing an empty
// tableID is equivalent to ClearTable.
//
// ut-docs#1355: a no-op while the sale's order type is Takeaway, same as
// ClearTable would be. This is the enforcement point, not just
// registerTablePicker's UI soft-gate -- the picker hides the button, but
// /api/pos/table is reachable directly regardless (a second cashier client
// with a stale, pre-switch page still showing the dialog; a table POST
// already in flight when an order-type switch lands first). Without this,
// hiding the picker only stops the common path, not the one the ticket's
// own title called out ("...is offered (and works) in Takeaway mode").
func (s *Service) SetTable(tableID, label string) *Basket {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !hasDineInLine(s.lines, s.orderType) {
		// ADR-0073 Decision 5: no dine-in line (all-takeaway, or an empty
		// basket whose default is takeaway) -> no table.
		tableID = ""
		label = ""
	}
	s.tableID = tableID
	if tableID == "" {
		label = ""
	}
	s.tableLabel = label
	s.recomputeTotals()
	return s.basketCopyLocked()
}

// ClearTable removes the current sale's table assignment — the "no table"
// choice, same convention as SetOrderType("").
func (s *Service) ClearTable() *Basket {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tableID = ""
	s.tableLabel = ""
	s.recomputeTotals()
	return s.basketCopyLocked()
}

// Lines returns a copy of the current basket lines.
func (s *Service) Lines() []BasketLine {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]BasketLine{}, s.lines...)
}

// Basket returns the current basket snapshot.
func (s *Service) Basket() Basket {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recomputeTotals()
	b := s.basket
	if l, _, ok := s.pendingTender.TapUnknownLeg(); ok && s.tenderLock != "" {
		// ut-docs#6455: a locked tap tender always shows its pending screen.
		b.TapPanel = &TapPanel{State: "pending", Method: l.MethodID, Amount: l.Amount, Reason: l.TapReason}
		if l.TapPaid {
			b.TapPanel = &TapPanel{State: "paid_already", Method: l.MethodID, Amount: l.Amount, Brand: l.TapBrand, Last4: l.TapLast4}
		}
	}
	return b
}

// MarkTapPaid records that the locked tap leg with requestID was confirmed
// paid by core; Basket then shows it as paid until the tender completes.
func (s *Service) MarkTapPaid(requestID, brand, last4 string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.pendingTender.Unknown {
		if s.pendingTender.Unknown[i].RequestID == requestID {
			s.pendingTender.Unknown[i].TapPaid = true
			s.pendingTender.Unknown[i].TapBrand = brand
			s.pendingTender.Unknown[i].TapLast4 = last4
		}
	}
}

// SetTapReason records why the locked tap leg with requestID is pending.
func (s *Service) SetTapReason(requestID, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.pendingTender.Unknown {
		if s.pendingTender.Unknown[i].RequestID == requestID {
			s.pendingTender.Unknown[i].TapReason = reason
		}
	}
}

// Remove removes a line by SKU (or item/variant ID fallback) and recomputes totals.
//
// Matches every line sharing sku — was always safe before modifiers
// existed (mergeResolved guaranteed at most one line per SKU), but once
// AddLineWithModifiers can leave two lines with the same SKU in the basket
// (e.g. plain "Flat White" and "Flat White + extra shot"), this removes
// BOTH. The cashier UI uses RemoveLine (by LineKey) instead, which targets
// exactly one line; this SKU-based version is kept for callers that only
// ever have one line per SKU (nothing modifier-bearing).
func (s *Service) Remove(sku string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeLocked(sku)
}

// removeLocked is Remove's lock-free core — also called by updateLineLocked
// when an update zeroes a quantity. Caller must hold s.mu.
func (s *Service) removeLocked(sku string) {
	filtered := s.lines[:0]
	for _, l := range s.lines {
		if l.SKU == sku {
			continue
		}
		filtered = append(filtered, l)
	}
	s.lines = filtered
	s.clearCacheForCode(sku)
	s.applyTablePolicyLocked() // ADR-0073 D5: voiding the last dine-in line clears the table
	if len(s.lines) == 0 {
		// ut-docs#1918 (independent review finding): voiding every line one
		// at a time -- instead of Reset() -- otherwise leaves heldOrigin
		// pointing at a held_sales row that no longer describes this
		// basket. An unrelated sale rung up afterward and parked would
		// then be upserted under the OLD order's id/label/created_at,
		// silently replacing it on the Open orders page.
		s.heldOrigin = HeldOrigin{}
		s.orderDisplayNo = ""
		s.orderTrackingToken = ""
		s.customerLocale = ""
	}
	s.recomputeTotals()
}

// RemoveLine removes the single line matching key exactly (ADR-0020) —
// safe even when multiple lines share a SKU because they carry different
// modifiers, unlike Remove(sku) which would delete all of them.
func (s *Service) RemoveLine(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeLineLocked(key)
}

// removeLineLocked is RemoveLine's lock-free core — also called by
// updateLineByKeyLocked when an update zeroes a quantity. Caller must hold s.mu.
func (s *Service) removeLineLocked(key string) {
	filtered := s.lines[:0]
	for _, l := range s.lines {
		if l.LineKey == key {
			s.clearCacheForCode(l.SKU)
			continue
		}
		filtered = append(filtered, l)
	}
	s.lines = filtered
	s.applyTablePolicyLocked() // ADR-0073 D5: voiding the last dine-in line clears the table
	if len(s.lines) == 0 {
		// ut-docs#1918: same reasoning as removeLocked above.
		s.heldOrigin = HeldOrigin{}
		s.orderDisplayNo = ""
		s.orderTrackingToken = ""
		s.customerLocale = ""
	}
	s.recomputeTotals()
}

// Reset clears basket and lines after completion.
func (s *Service) Reset() { s.ResetBecause(AbandonCleared) }

// ResetBecause is Reset naming why, for the abandoned-tender handoff
// (ut-docs#6602). The handler runs after s.mu is released.
func (s *Service) ResetBecause(r AbandonReason) {
	s.mu.Lock()
	p := s.resetLocked()
	s.mu.Unlock()
	s.handOffAbandoned(r, p)
}

// ResetAndSnapshotIf clears the basket like Reset and returns what it held,
// under one lock (ut-docs#1122: a scan landing between a separate Snapshot
// and Reset would be wiped without being in the snapshot), as a
// compare-and-set (ut-docs#5416): it clears only if the basket still holds fromLines lines (priced lines plus
// add-by-hand entries) at fromTotal, the basket a New sale approval was given
// for. Otherwise ErrLineChanged and nothing is reset.
func (s *Service) ResetAndSnapshotIf(fromLines int, fromTotal money.Money) (BasketSnapshot, error) {
	s.mu.Lock()
	snap := s.snapshotLocked()
	if len(snap.Lines)+len(snap.AddByHand) != fromLines || snap.Total != fromTotal {
		s.mu.Unlock()
		return BasketSnapshot{}, ErrLineChanged
	}
	p := s.resetLocked()
	s.mu.Unlock()
	s.handOffAbandoned(AbandonCleared, p)
	return snap, nil
}

// TenderAttemptID returns a stable id for the current basket's tender
// attempt, minting one on first call after the last reset (ut-docs#1762).
// Every retried tender POST against the SAME basket (the operator re-
// tapping Pay after a decline/timeout) gets the same id back; Reset()
// (a completed sale, or the basket being cleared) clears it so the next
// basket mints its own — this must never be reused across two different
// sales.
func (s *Service) TenderAttemptID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tenderAttemptID == "" {
		s.tenderAttemptID = uuid.NewString()
	}
	return s.tenderAttemptID
}

// TenderAttemptIs reports whether id is still the live tender attempt of this
// basket. False once a reset (clear, park, resume, completed sale) or a
// rotation dropped it, so a tender still in flight learns that its basket was
// abandoned under it (ut-docs#6602 review M1). Never mints an id.
func (s *Service) TenderAttemptIs(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return id != "" && s.tenderAttemptID == id
}

// RotateTenderAttemptIDIf is RotateTenderAttemptID, but only while id is
// still the live attempt: a tender whose basket was abandoned must not
// clear the lock of whatever basket came next. Reports whether it rotated.
func (s *Service) RotateTenderAttemptIDIf(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" || s.tenderAttemptID != id {
		return false
	}
	s.tenderAttemptID = ""
	s.tenderLock = ""
	s.pendingTender = PendingTender{}
	return true
}

// NotHandedOff returns the legs whose request id no reset has already handed
// to the abandon handler (which reverses them itself).
func (s *Service) NotHandedOff(legs []CapturedLeg) []CapturedLeg {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []CapturedLeg
	for _, l := range legs {
		if !s.handedOff[l.RequestID] {
			out = append(out, l)
		}
	}
	return out
}

// LockTender records sig as the only tender this basket may attempt next
// (ut-docs#6600) plus what it leaves behind (ut-docs#6602); TenderLock
// returns the signature ("" = unlocked); SettleTender clears both once the
// provider has answered definitively. A retry of the same tender merges.
func (s *Service) LockTender(sig string, p PendingTender) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tenderLock == sig {
		s.pendingTender = mergePending(s.pendingTender, p)
	} else {
		s.pendingTender = mergePending(PendingTender{}, p)
	}
	s.tenderLock = sig
}

// PendingTender returns a copy of what the locked tender left behind.
func (s *Service) PendingTender() PendingTender {
	s.mu.Lock()
	defer s.mu.Unlock()
	return PendingTender{
		Captured: append([]CapturedLeg(nil), s.pendingTender.Captured...),
		Unknown:  append([]UnknownLeg(nil), s.pendingTender.Unknown...),
	}
}

// tenderDrainTimeout bounds how long TryBeginTender waits for basket edits
// admitted before it (ut-docs#6919). On timeout the claim is dropped and the
// tender is refused like a second tender.
var tenderDrainTimeout = 10 * time.Second

// BeginBasketEdit admits one cashier basket mutation (ut-docs#6919): false
// while a tender (or a tap check/resolve) holds the engine. The caller defers
// EndBasketEdit. Edits never exclude each other; nested edits are fine.
// Never call TryBeginTender while holding an edit: it would wait on itself
// until tenderDrainTimeout.
func (s *Service) BeginBasketEdit() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tenderInFlight {
		return false
	}
	if s.basketEdits == 0 {
		s.editsIdle = make(chan struct{})
	}
	s.basketEdits++
	return true
}

// EndBasketEdit releases one edit admitted by BeginBasketEdit; an unmatched
// call is a no-op.
func (s *Service) EndBasketEdit() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.basketEdits == 0 {
		return
	}
	s.basketEdits--
	if s.basketEdits == 0 {
		close(s.editsIdle)
		s.editsIdle = nil
	}
}

// BasketEditActive reports whether a basket edit admitted by BeginBasketEdit
// is still running (ut-docs#8118: the till-restart gate's second check sees
// an edit that claimed the engine just before the restart flag was set).
func (s *Service) BasketEditActive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.basketEdits > 0
}

// TryBeginTender claims the engine for one tender (ut-docs#6909): false when
// another tender already runs on it. From the moment the claim is set no new
// basket edit is admitted; it then waits (bounded) for edits already admitted
// so the tender reads a settled basket (ut-docs#6919). The caller defers
// EndTender.
func (s *Service) TryBeginTender() bool { return s.TryBeginTenderFor("", "") }

// TryBeginTenderFor is TryBeginTender for a tender that carries the client's
// request id (ut-docs#8076, ADR-0277). An id the till has already seen or
// spent is refused, so a tender whose re-read was answered "did not go
// through" can never run late. reqID "" = no id (kiosk, tap callers).
func (s *Service) TryBeginTenderFor(reqID, actor string) bool {
	s.mu.Lock()
	if s.tenderInFlight {
		s.mu.Unlock()
		return false
	}
	if reqID != "" {
		if _, seen := s.tenderReqs[reqID]; seen {
			s.mu.Unlock()
			return false
		}
		now := s.lastSaleClock()
		if s.tenderReqs == nil {
			s.tenderReqs = map[string]*tenderReq{}
		}
		s.tenderReqs[reqID] = &tenderReq{actor: actor, running: true, at: now}
		s.pruneTenderReqsLocked(now, reqID)
	}
	s.curTenderReq = reqID
	s.tenderInFlight = true
	s.lastSale = nil // ut-docs#6925: a new tender supersedes the last sale
	idle := s.editsIdle
	s.mu.Unlock()
	if idle == nil {
		return true
	}
	t := time.NewTimer(tenderDrainTimeout)
	defer t.Stop()
	select {
	case <-idle:
		return true
	case <-t.C:
		s.EndTender()
		return false
	}
}

// EndTender releases the claim TryBeginTender took.
func (s *Service) EndTender() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tenderInFlight = false
	if r := s.tenderReqs[s.curTenderReq]; r != nil && s.curTenderReq != "" {
		r.running = false
		r.at = s.lastSaleClock()
	}
	s.curTenderReq = ""
}

// BeginAbandon admits one abandon operation (ut-docs#6923): false while a
// tender commits its sale. The caller defers EndAbandon and holds the
// admission over its WHOLE read -> write -> reset span. Abandons never exclude
// each other; nested admissions are fine (resume's auto-park). Never call
// BeginTenderCommit while holding one.
func (s *Service) BeginAbandon() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.committing {
		return false
	}
	if s.abandons == 0 {
		s.abandonsIdle = make(chan struct{})
	}
	s.abandons++
	return true
}

// EndAbandon releases one admission from BeginAbandon; unmatched is a no-op.
func (s *Service) EndAbandon() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.abandons == 0 {
		return
	}
	s.abandons--
	if s.abandons == 0 {
		close(s.abandonsIdle)
		s.abandonsIdle = nil
	}
}

// BeginTenderCommit is the tender's commit point (ut-docs#6923): it stops new
// abandons, waits (bounded by tenderDrainTimeout) for abandons admitted before
// it, then succeeds only if attemptID is still the live attempt. On false the
// flag is already dropped and the tender must refuse as abandoned. On true the
// caller must call EndTenderCommit (idempotent) once the sale's basket is
// reset. It does not require tenderInFlight and never waits on edits.
func (s *Service) BeginTenderCommit(attemptID string) bool {
	s.mu.Lock()
	if s.committing {
		s.mu.Unlock()
		return false
	}
	s.committing = true
	idle := s.abandonsIdle
	s.mu.Unlock()
	if idle != nil {
		t := time.NewTimer(tenderDrainTimeout)
		defer t.Stop()
		select {
		case <-idle:
		case <-t.C:
			s.EndTenderCommit()
			return false
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if attemptID == "" || s.tenderAttemptID != attemptID {
		s.committing = false
		return false
	}
	if r := s.tenderReqs[s.curTenderReq]; r != nil && s.curTenderReq != "" {
		r.commitReached = true // ut-docs#8076
	}
	return true
}

// EndTenderCommit releases the commit point; idempotent.
func (s *Service) EndTenderCommit() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.committing = false
}

// TenderInFlight reports whether a tender request is running on this engine.
func (s *Service) TenderInFlight() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tenderInFlight
}

func (s *Service) TenderLock() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tenderLock
}

// SettleTender clears the tender lock and returns the stash it held.
func (s *Service) SettleTender() PendingTender {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pendingTender
	s.pendingTender = PendingTender{}
	s.tenderLock = ""
	return p
}

// dropTenderLocked clears the tender attempt id, lock and stash, marks the
// captured legs handed off, and returns the stash (ut-docs#6601). Clearing the
// attempt id makes an in-flight tender reverse only legs not handed off.
// Caller must hold s.mu.
func (s *Service) dropTenderLocked() PendingTender {
	s.tenderAttemptID = ""
	s.tenderLock = ""
	dropped := s.pendingTender
	s.pendingTender = PendingTender{}
	for _, l := range dropped.Captured {
		if s.handedOff == nil || len(s.handedOff) > 4096 {
			s.handedOff = map[string]bool{}
		}
		s.handedOff[l.RequestID] = true
	}
	return dropped
}

// resetLocked is Reset's lock-free core — also called by Restore before
// loading a snapshot. Caller must hold s.mu.
// It returns the pending-tender stash it dropped (ut-docs#6602): callers hand
// it to handOffAbandoned once s.mu is released.
func (s *Service) resetLocked() PendingTender {
	// Mutates totals-relevant state without recomputing — must invalidate
	// any in-flight optimistic recompute (see recomputeGen's doc comment).
	s.recomputeGen++
	s.basket = Basket{}
	s.lines = nil
	s.discountType = ""
	s.discountValue = 0
	s.discountPercentBP = 0
	s.customerID = ""
	s.customerName = ""
	s.basket.CustomerID = ""
	s.basket.CustomerName = ""
	s.scanCache = map[string]BasketLine{}
	s.noSellableVariants = nil
	s.orderType = ""
	s.orderTypeChosen = false
	s.tableID = ""
	s.tableLabel = ""
	dropped := s.dropTenderLocked()
	s.heldOrigin = HeldOrigin{}
	s.orderDisplayNo = ""
	s.orderTrackingToken = ""
	s.customerLocale = ""
	// ut-docs#3340: an ID check belongs to ONE sale's customer — never
	// carried into the next basket. (s.basket = Basket{} above already
	// clears the published AgeChecks copy.)
	s.ageChecks = nil
	s.ageCheckOrder = nil
	// ut-docs#1833: s.basket = Basket{} above already zeroes
	// VoucherID/VoucherBalance, same as it does for CustomerID/CustomerName
	// -- a completed/abandoned sale's pending voucher must never leak into
	// the next one. Unlike customerID/tableID, voucher state has no
	// separate private mirror field to also clear here (nothing reads it
	// outside the Basket itself).
	return dropped
}

func (s *Service) clearCacheForCode(code string) {
	if code == "" || len(s.scanCache) == 0 {
		return
	}
	for key, line := range s.scanCache {
		if line.SKU == code || line.ItemID == code || line.VariantID == code {
			delete(s.scanCache, key)
		}
	}
}

// LineDiscountTooLargeError (ut-docs#4627) is UpdateLineByKey / UpdateLineByKeyIf
// refusing a discount above the line's total at the requested qty: Limit
// is that total, the most the discount can be. The line is left as it was.
type LineDiscountTooLargeError struct {
	LineKey string
	Limit   money.Money
}

func (e *LineDiscountTooLargeError) Error() string {
	return fmt.Sprintf("line discount above line total %d for line %s", e.Limit.Minor(), e.LineKey)
}

// lineDiscountRefusal applies LineDiscountExceeds to an update of l. qty 0
// (a void) and a gift voucher line (its discount is forced to 0 by
// lockedGiftVoucherQty) are never refused.
func lineDiscountRefusal(l BasketLine, qty float64, discount money.Money) error {
	if qty == 0 || l.GiftVoucher != nil || !LineDiscountExceeds(l.PriceCents, qty, discount) {
		return nil
	}
	return &LineDiscountTooLargeError{LineKey: l.LineKey, Limit: AmountForQuantity(l.PriceCents, qty)}
}

// lockedGiftVoucherQty (ut-docs#4214): a gift voucher line is always qty 1
// with no line discount — only a zero qty (remove the line) gets through.
// Any other line takes qty/discount as given.
func lockedGiftVoucherQty(l BasketLine, qty float64, discount money.Money) (float64, money.Money) {
	if l.GiftVoucher == nil {
		return qty, discount
	}
	if qty == 0 {
		return 0, 0
	}
	return 1, 0
}

// ErrLineChanged (ut-docs#5417): the line is gone or its qty/discount is no
// longer the one the caller read (or, for ResetAndSnapshotIf, the basket is
// no longer the one the caller saw, or the sale discount for SetDiscountIf);
// nothing was changed.
var ErrLineChanged = errors.New("basket line changed since it was read")

// UpdateLineByKey sets qty/discount for the single line matching key
// exactly (ADR-0020) — safe even when multiple lines share a SKU. A
// discount above the line's total is refused (LineDiscountTooLargeError).
func (s *Service) UpdateLineByKey(key string, qty float64, discount money.Money) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.lines {
		if s.lines[i].LineKey == key {
			return s.updateLineAtLocked(i, qty, discount)
		}
	}
	return nil
}

// UpdateLineByKeyIf is UpdateLineByKey as a compare-and-set (ut-docs#5417,
// #5416): it applies only if the line still has the qty and line discount the
// caller read (fromQty/fromDiscount: the values its gate decision was made
// against). A line that is gone, or whose qty or discount changed meanwhile,
// returns ErrLineChanged and nothing is modified. The comparison is exact:
// both sides are the same stored values.
func (s *Service) UpdateLineByKeyIf(key string, fromQty float64, fromDiscount money.Money, qty float64, discount money.Money) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.lines {
		if s.lines[i].LineKey == key {
			if s.lines[i].Qty != fromQty || s.lines[i].LineDiscount != fromDiscount {
				return ErrLineChanged
			}
			return s.updateLineAtLocked(i, qty, discount)
		}
	}
	return ErrLineChanged
}

// updateLineAtLocked applies qty/discount to s.lines[i]; s.mu must be held.
func (s *Service) updateLineAtLocked(i int, qty float64, discount money.Money) error {
	if qty < 0 {
		qty = 0
	}
	if err := lineDiscountRefusal(s.lines[i], qty, discount); err != nil {
		return err
	}
	s.lines[i].Qty, s.lines[i].LineDiscount = lockedGiftVoucherQty(s.lines[i], qty, discount)
	if s.lines[i].Qty == 0 {
		s.removeLineLocked(s.lines[i].LineKey)
		return nil
	}
	s.recomputeTotals()
	return nil
}

// SetDiscount sets the sale-level discount (minor units) and recomputes totals.
func (s *Service) SetDiscount(discount money.Money) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setDiscountLocked(discount)
}

func (s *Service) setDiscountLocked(discount money.Money) {
	if discount.IsNegative() {
		discount = 0
	}
	s.discountType = "amount"
	s.discountValue = discount
	s.discountPercentBP = 0
	s.recomputeTotals()
}

// SetDiscountIf is SetDiscount as a compare-and-set (ut-docs#6858): it applies
// to only if the current computed sale discount (the value SaleDiscount
// returns: a percent promo resolved to its amount) still equals from, the
// value the caller's gate decided against. Otherwise ErrLineChanged and
// nothing changes. Compared under s.mu after recomputeTotals, so a promo scan
// between the caller's read and this call is never silently overwritten.
func (s *Service) SetDiscountIf(from, to money.Money) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recomputeTotals()
	if s.basket.Discount != from {
		return ErrLineChanged
	}
	s.setDiscountLocked(to)
	return nil
}

// SaleDiscount returns the current sale-level discount.
func (s *Service) SaleDiscount() money.Money {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recomputeTotals()
	return s.basket.Discount
}

// SetDiscountPercent sets a sale-level percentage discount (basis points, 1% = 100).
func (s *Service) SetDiscountPercent(bp int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if bp < 0 {
		bp = 0
	}
	s.discountType = "percent"
	s.discountPercentBP = bp
	s.discountValue = 0
	s.recomputeTotals()
}

// CustomerID returns the current customer attached to the basket.
func (s *Service) CustomerID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.customerID
}

// SetCustomerID attaches the basket to a customer (or clears when empty).
func (s *Service) SetCustomerID(customerID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Mutates totals-relevant state without recomputing — must invalidate
	// any in-flight optimistic recompute (see recomputeGen's doc comment),
	// which would otherwise overwrite the new customer with its snapshot's.
	s.recomputeGen++
	s.customerID = customerID
	s.basket.CustomerID = customerID
}

// SetCustomer sets both id and name for the basket.
func (s *Service) SetCustomer(id, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setCustomerLocked(id, name)
}

// setCustomerLocked is SetCustomer's lock-free core — also called by Restore
// when loading a snapshot. Caller must hold s.mu.
func (s *Service) setCustomerLocked(id, name string) {
	// Same recomputeGen rule as SetCustomerID above.
	s.recomputeGen++
	s.customerID = id
	s.customerName = name
	s.basket.CustomerID = id
	s.basket.CustomerName = name
}

// SetPendingVoucher stashes the voucher a scan just resolved (ut-docs#1833)
// on the Basket so the sale screen can offer its balance as a tender
// option. Not totals-relevant, so unlike SetCustomerID this never bumps
// recomputeGen -- no in-flight optimistic recompute (ut-docs#1317) can
// overwrite it, because commitTotalsLocked never writes
// VoucherID/VoucherBalance at all (same reasoning as ToastMessage, see its
// own doc comment). No separate private mirror field, unlike
// customerID/tableID -- nothing outside the Basket needs a direct getter.
func (s *Service) SetPendingVoucher(id string, balance money.Money) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.basket.VoucherID = id
	s.basket.VoucherBalance = balance
}

// // simple in-memory resolver
// type mapResolver map[string]BasketLine

// func (m mapResolver) Resolve(code string) (BasketLine, bool) {
// 	v, ok := m[code]
// 	return v, ok
// }
