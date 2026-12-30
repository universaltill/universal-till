package pos

import (
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/money"
)

// SnapshotLine is a BasketLine with every field serialized — BasketLine hides
// ItemID/VariantID/TaxRateBP/IsWeighed from the wire (json:"-"), but a held
// sale must restore them so pricing and completion behave identically.
type SnapshotLine struct {
	LineKey      string      `json:"line_key,omitempty"`
	SKU          string      `json:"sku"`
	Name         string      `json:"name"`
	Qty          float64     `json:"qty"`
	PriceCents   money.Money `json:"price_cents"`
	LineDiscount money.Money `json:"line_discount,omitempty"`
	ImageURL     string      `json:"image_url,omitempty"`
	ItemID       string      `json:"item_id,omitempty"`
	VariantID    string      `json:"variant_id,omitempty"`
	TaxRateBP    int         `json:"tax_rate_bp,omitempty"`
	IsWeighed    bool        `json:"is_weighed,omitempty"`
	// TaxCodeID (ut-docs#1381): BasketLine's own copy is json:"-" (added in
	// ut-docs#1351, after this struct was written — never added here). A
	// dine-in/takeaway tax-rate plugin (TaxRateAsker) keys its override by
	// TaxCodeID, not TaxRateBP, so a restored line with this dropped falls
	// back to its own flat configured rate — silently losing any per-line
	// order-type VAT switch on resume regardless of whether OrderType
	// itself (below) round-trips correctly.
	TaxCodeID string                  `json:"tax_code_id,omitempty"`
	ItemTax   *TaxChoice              `json:"item_tax,omitempty"`  // BasketLine.ItemTax
	Modifiers []data.SelectedModifier `json:"modifiers,omitempty"` // ADR-0020: a held sale must not silently drop customizations on recall
	// QtyFromCode/NoMerge (ADR-0059 §3, ut-docs#934) must survive a
	// hold/resume cycle for the same reason as the fields above: dropping
	// NoMerge would let a later plain scan of the same item merge INTO a
	// restored price-embedded line, overwriting its absolute label price —
	// exactly the money bug the flag exists to prevent.
	QtyFromCode bool `json:"qty_from_code,omitempty"`
	NoMerge     bool `json:"no_merge,omitempty"`
	// PluginRef / PluginRefBy (ut-docs#7206): see BasketLine. A held basket
	// must keep them or the plugin would never see its ref on the sale.
	PluginRef   string `json:"plugin_ref,omitempty"`
	PluginRefBy string `json:"plugin_ref_by,omitempty"`
	// StaffID / StaffName (ut-docs#7941): see BasketLine. A held basket keeps
	// who did each line, also when it is recalled on another till. Both
	// omitempty: absent on every payload saved before this field existed.
	StaffID   string `json:"staff_id,omitempty"`
	StaffName string `json:"staff_name,omitempty"`
	// OrderType (ut-docs#1181, ADR-0073) is this line's own consumption
	// mode. omitempty: absent on every pre-ADR-0073 payload, where Restore
	// falls back to the header (a legacy "takeaway" header meant EVERY line
	// was takeaway).
	OrderType string `json:"order_type,omitempty"`
	// KitchenSentQty (ut-docs#2703): see BasketLine.KitchenSentQty. A
	// table-QR order parked after its kitchen ticket printed carries it on
	// every line; omitted (0) everywhere else, so the tender path prints
	// the whole line as before.
	KitchenSentQty float64 `json:"kitchen_sent_qty,omitempty"`
	// AgeRestricted (ut-docs#3340) carries BasketLine.AgeRestricted through
	// hold/resume — including a kiosk pay-at-counter order parked for the
	// till — so the resumed line shows its "needs ID check" badge straight
	// away. The ID-check OUTCOME is deliberately not snapshotted: a resumed
	// basket asks again. Omitted (false) in a payload saved before this
	// field existed; the tender gate's DB backstop still catches that line.
	AgeRestricted bool `json:"age_restricted,omitempty"`
	// GiftVoucher (ut-docs#4214) carries a voucher-sale line's number,
	// holder and use through hold/resume, so a parked sale still issues the
	// same voucher when it is paid.
	GiftVoucher *GiftVoucherLine `json:"gift_voucher,omitempty"`
	// ItemType (ut-docs#4214): the line's items.item_type at add time.
	ItemType string `json:"item_type,omitempty"`
}

// KitchenPendingQty (ut-docs#2703) is how much of l still has to go to the
// kitchen: Qty minus what already printed, never negative (a line voided
// down after sending prints nothing, it never "un-prints").
func KitchenPendingQty(l BasketLine) float64 {
	if d := l.Qty - l.KitchenSentQty; d > 0 {
		return d
	}
	return 0
}

// BasketSnapshot captures the full in-progress sale state for hold/resume.
type BasketSnapshot struct {
	Lines             []SnapshotLine `json:"lines"`
	DiscountType      string         `json:"discount_type,omitempty"`
	DiscountValue     money.Money    `json:"discount_value,omitempty"`
	DiscountPercentBP int64          `json:"discount_percent_bp,omitempty"`
	CustomerID        string         `json:"customer_id,omitempty"`
	CustomerName      string         `json:"customer_name,omitempty"`
	// OrderType (ut-docs#1381) carries the sale's dine-in/takeaway choice
	// through a hold/resume cycle. Without it, Restore's resetLocked() call
	// zeroed orderType back to "" (dine-in) on every resume, silently
	// changing a resumed takeaway sale's VAT basis (EffectiveLineTaxRateBP/
	// recomputeTotals both key off orderType, §12 UStG) — a compliance bug,
	// not just a display one. Same convention as TableID/TableLabel below.
	// Since ADR-0073 it is the derived SUMMARY (SummarizeOrderType) --
	// "", "takeaway" or "mixed" -- and the per-line truth rides on each
	// SnapshotLine.OrderType. A legacy payload (no line values) with a
	// "takeaway" header restores every line as takeaway; "mixed" is never
	// applied to a line.
	OrderType string `json:"order_type,omitempty"`
	// TableID/TableLabel (ut-docs#820) carry the assigned dining table
	// through a hold/resume cycle, same convention as CustomerID/Name.
	TableID    string      `json:"table_id,omitempty"`
	TableLabel string      `json:"table_label,omitempty"`
	Total      money.Money `json:"total"`
	// DisplayNo (ut-docs#2703) is the customer-facing order number a kiosk
	// pay-at-counter order was placed under ("C-12"), "" for a basket rung
	// up on the till. The tender path uses it as the sale's display_no, so
	// the receipt, the kitchen ticket printed at payment and the order
	// board all show the number the customer is holding.
	DisplayNo string `json:"display_no,omitempty"`
	// TrackingToken (ut-docs#4206) is the customer's order-tracking token
	// a kiosk pay-at-counter order was placed with on a Shop-plan till ("",
	// omitted, for every other basket). Carried exactly like DisplayNo:
	// every resume and re-park keeps it, and the tender path hands it to
	// the paid sale (sales.tracking_token), so the QR the customer scanned
	// at the kiosk keeps working once the order is paid. Until then
	// the cloud push reports the parked order by this payload field.
	TrackingToken string `json:"tracking_token,omitempty"`
	// CustomerLocale (ut-docs#4705) is the language a self-order kiosk
	// customer picked (ut-docs#4200) for a pay-at-counter order, "" when
	// they kept the shop's. Carried like TrackingToken, so the receipt
	// printed when the cashier takes payment is in the customer's language.
	// Device input on a replica's payload: the print path accepts only an
	// installed locale.
	CustomerLocale string `json:"customer_locale,omitempty"`
	// AddByHand (ut-docs#2703, reopened) lists the lines of a legacy
	// pay-at-counter order that could not be matched to the catalog when it
	// was converted into this held sale. Carried IN the payload so it
	// travels with the order everywhere the held sale goes (every resume,
	// every re-park, replica sync) and the sale screen keeps telling the
	// cashier to ring them up until the sale is paid or cleared, or the
	// cashier dismisses the notice. Omitted for every other basket.
	AddByHand []ByHandLine `json:"add_by_hand,omitempty"`
}

// ByHandLine (ut-docs#2703, reopened) is one customer-ordered line the till
// could not price: the name, quantity and modifier names exactly as the
// customer ordered them, shown on the sale screen for the cashier to add by
// hand. Never sold as-is -- it has no price.
type ByHandLine struct {
	Name      string   `json:"name"`
	Qty       float64  `json:"qty"`
	Modifiers []string `json:"modifiers,omitempty"`
}

// Label is the line as the customer ordered it, "Name (mod, mod)" -- the
// sale screen adds the locale-formatted quantity.
func (l ByHandLine) Label() string {
	if len(l.Modifiers) == 0 {
		return l.Name
	}
	return l.Name + " (" + strings.Join(l.Modifiers, ", ") + ")"
}

// DismissAddByHand clears the live basket's "add by hand" lines -- the
// cashier has dealt with them -- so neither the sale screen nor the next
// park of this order carries them any more.
func (s *Service) DismissAddByHand() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.basket.AddByHand = nil
}

// HeldOrigin (ut-docs#1918) identifies the parked held_sales row the live
// basket was resumed from -- the order's stable identity across a
// park -> resume -> re-park cycle. Before this, every re-park minted a
// fresh `hold-<unixnano>` id and re-ran the label fallback chain, so one
// order changed identity (and possibly name) every time it was touched.
//
// Carried on the engine, NOT inside BasketSnapshot: it is per-live-basket
// state like tableID/customerID (a fact about which row this basket came
// from), not part of the order's own content that gets serialized into
// held_sales.payload -- writing it into the payload would make the row
// describe itself, which is circular and survives nothing the engine
// doesn't already know. The zero value (ID == "") means "never parked" --
// the next hold mints a fresh id and runs the label fallback chain exactly
// as before.
//
// Label and CreatedAt ride along with the ID because the resume handler
// deletes the held_sales row the moment the order goes live (so a stale
// duplicate never sits in the DB while the order is being edited), and
// re-parking recreates the row under the same id -- so the original label
// and first-parked timestamp have to be remembered here, or they'd be
// re-derived (a different clock-time label, an "age" that resets on every
// re-park).
type HeldOrigin struct {
	ID        string
	Label     string
	CreatedAt string
	// Claimed (ut-docs#3034) records that resuming this order took it OFF
	// the shop's authority (ADR-0093 Amendment B: heldSaleClaimForResume's
	// claim on the primary, or the equivalent local claim on a standalone/
	// primary till) -- so no OTHER copy of this order is confirmed anywhere
	// any more, however stale a previously-confirmed local mirror might
	// read. A re-park of this same order that falls back to writing
	// LOCAL-ONLY (the primary unreachable; a refusal is not local-only --
	// it proves the primary holds a newer copy, so that row stays confirmed) must
	// therefore never keep a stale confirmed-mirror (primary_synced=1)
	// flag: doing so would be indistinguishable from a genuinely still-
	// confirmed row, and the next successful ReconcileWithPrimary would
	// drop it as "resolved elsewhere" -- losing the order outright even
	// though this till alone now holds it. False for a basket that was
	// never resumed from a claim (a first park, or a resume that fell back
	// to a local, never-claimed row): that re-park's own local-only
	// fallback keeps the ordinary MAX-sticky Upsert behaviour, unchanged.
	Claimed bool
	// PrimarySynced (ut-docs#3621) records that the row this basket was
	// resumed from was a confirmed mirror of an order the primary holds.
	// Resuming it while the primary was unreachable claims nothing
	// (Claimed false), so the primary STILL holds the order; a local-only
	// re-park must re-insert the row as a confirmed mirror, or it would read
	// as an outage-parked order this till alone owns -- and a Cancel during
	// the outage would act on it while the primary's copy lives on.
	PrimarySynced bool
}

// IsZero reports whether this basket has no held-sale origin, i.e. it was
// never parked (or has been reset/tendered since it was resumed).
func (o HeldOrigin) IsZero() bool { return o.ID == "" }

// HeldOrigin returns the held sale the current basket was resumed from, or
// the zero HeldOrigin when it was never parked.
func (s *Service) HeldOrigin() HeldOrigin {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.heldOrigin
}

// OrderDisplayNo (ut-docs#2703) returns the customer-facing order number
// this basket was resumed under (a kiosk pay-at-counter order's "C-12"),
// or "" for a basket rung up on the till.
func (s *Service) OrderDisplayNo() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.orderDisplayNo
}

// OrderTrackingToken (ut-docs#4206) returns the order-tracking token this
// basket was resumed with (a kiosk pay-at-counter order placed on a
// Shop-plan till), or "" for any other basket. Same lifecycle as
// OrderDisplayNo.
func (s *Service) OrderTrackingToken() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.orderTrackingToken
}

// CustomerLocale (ut-docs#4705) returns the self-order customer's language
// pick for this basket's order, or "" (print in the shop's language). Same
// lifecycle as OrderDisplayNo.
func (s *Service) CustomerLocale() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.customerLocale
}

// SetCustomerLocale records the self-order customer's language pick ("" for
// none) on the kiosk's basket just before its checkout; Reset clears it.
func (s *Service) SetCustomerLocale(locale string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.customerLocale = locale
}

// HasItems reports whether the current basket has any priced lines.
func (s *Service) HasItems() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.lines) > 0
}

// HasItemsOrByHand reports whether the current basket has any priced lines
// OR any "add by hand" entries (ut-docs#3586). A kiosk pay-at-counter order
// whose lines all failed to match the catalog resumes with zero priced
// lines and only AddByHand ones (open_orders_counter.go) -- HasItems() alone
// is false for it, even though it is still a real order a caller must not
// treat as an empty basket: resumeHeldSale's busy check and POST
// /api/pos/hold's empty-basket refusal both need this, not just HasItems().
func (s *Service) HasItemsOrByHand() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.lines) > 0 || len(s.basket.AddByHand) > 0
}

// Snapshot captures the current basket so it can be held and later restored.
func (s *Service) Snapshot() BasketSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked()
}

// snapshotLocked is Snapshot's lock-free core — also called by
// ResetAndSnapshotIf. Caller must hold s.mu.
func (s *Service) snapshotLocked() BasketSnapshot {
	s.recomputeTotals()
	snap := BasketSnapshot{
		DiscountType:      s.discountType,
		DiscountValue:     s.discountValue,
		DiscountPercentBP: s.discountPercentBP,
		CustomerID:        s.customerID,
		CustomerName:      s.customerName,
		OrderType:         SummarizeOrderType(s.lines, s.orderType),
		TableID:           s.tableID,
		TableLabel:        s.tableLabel,
		Total:             s.basket.Total,
		DisplayNo:         s.orderDisplayNo,
		TrackingToken:     s.orderTrackingToken,
		CustomerLocale:    s.customerLocale,
		AddByHand:         append([]ByHandLine(nil), s.basket.AddByHand...),
	}
	for _, l := range s.lines {
		snap.Lines = append(snap.Lines, SnapshotLine{
			LineKey: l.LineKey,
			SKU:     l.SKU, Name: l.Name, Qty: l.Qty,
			PriceCents: l.PriceCents, LineDiscount: l.LineDiscount,
			ImageURL: l.ImageURL, ItemID: l.ItemID, VariantID: l.VariantID,
			TaxRateBP: l.TaxRateBP, IsWeighed: l.IsWeighed,
			TaxCodeID:   l.TaxCodeID,
			ItemTax:     l.ItemTax,
			Modifiers:   l.Modifiers,
			QtyFromCode: l.QtyFromCode, NoMerge: l.NoMerge,
			PluginRef: l.PluginRef, PluginRefBy: l.PluginRefBy,
			StaffID: l.StaffID, StaffName: l.StaffName,
			OrderType:      l.OrderType,
			KitchenSentQty: l.KitchenSentQty,
			AgeRestricted:  l.AgeRestricted,
			GiftVoucher:    cloneGiftVoucher(l.GiftVoucher),
			ItemType:       l.ItemType,
		})
	}
	return snap
}

// RestoreHeld (ut-docs#1918) replaces the current basket with a previously
// held snapshot and records origin as the held_sales row this basket now
// belongs to, atomically under the lock, so the next hold re-parks it
// under the same id/label instead of minting new ones. Pass the zero
// HeldOrigin{} for a basket with no held-sale origin (e.g. restoring a
// basket that was never parked) -- the restored basket then reads as never
// parked, and its next hold mints a fresh id, exactly as the old bare
// `Restore` used to (removed: `deadcode` flagged it unreachable in
// production once hold_api.go's only caller switched to this one).
// Origin is set here rather than by a separate setter afterward because
// resetLocked() below clears any previous origin -- a caller that set it
// first would have it silently wiped.
//
// A locked tender the restore drops is handed to the abandoned-tender handler
// AFTER s.mu is released (ut-docs#6602).
func (s *Service) RestoreHeld(snap BasketSnapshot, origin HeldOrigin) {
	s.mu.Lock()
	p := s.restoreHeldLocked(snap, origin)
	s.mu.Unlock()
	s.handOffAbandoned(AbandonReplaced, p)
}

// restoreHeldLocked is RestoreHeld's body; caller holds s.mu. It returns the
// pending-tender stash the reset dropped.
func (s *Service) restoreHeldLocked(snap BasketSnapshot, origin HeldOrigin) PendingTender {
	// Lock-free cores, NOT s.Reset()/s.SetCustomer() — s.mu is non-reentrant
	// and already held here (see the locking-pattern comment on Service.mu).
	p := s.resetLocked()
	s.heldOrigin = origin
	s.orderDisplayNo = snap.DisplayNo
	s.orderTrackingToken = snap.TrackingToken
	s.customerLocale = snap.CustomerLocale
	s.basket.AddByHand = append([]ByHandLine(nil), snap.AddByHand...)
	// ADR-0073 legacy rule: a pre-ADR-0073 payload has no per-line values
	// and its header IS the mode of every line. A new payload always writes
	// an explicit "takeaway" on every takeaway line, so only a "takeaway"
	// header ever needs to fill in omitted lines; "mixed"/"" fall to dine-in.
	legacyLineMode := ""
	if snap.OrderType == OrderTypeTakeaway {
		legacyLineMode = OrderTypeTakeaway
	}
	for _, l := range snap.Lines {
		key := l.LineKey
		lineMode := NormalizeLineOrderType(l.OrderType)
		if l.OrderType == "" {
			lineMode = legacyLineMode
		}
		if key == "" {
			// Self-heal a held sale saved before LineKey existed — an empty
			// key would otherwise collide across every such line restored
			// together (RemoveLine("") would match all of them).
			key = uuid.NewString()
		}
		// ut-docs#7206: the snapshot is JSON that also arrives from other
		// tills (/api/sync/held-sales/upsert), so the ref is re-validated
		// here rather than trusted; an invalid pair is dropped, the line kept.
		pluginRef, pluginRefBy := l.PluginRef, l.PluginRefBy
		if !validPluginLineRef(pluginRef, pluginRefBy) {
			pluginRef, pluginRefBy = "", ""
		}
		s.lines = append(s.lines, BasketLine{
			LineKey: key,
			SKU:     l.SKU, Name: l.Name, Qty: l.Qty,
			PriceCents: l.PriceCents, LineDiscount: l.LineDiscount,
			ImageURL: l.ImageURL, ItemID: l.ItemID, VariantID: l.VariantID,
			TaxRateBP: l.TaxRateBP, IsWeighed: l.IsWeighed,
			TaxCodeID:   l.TaxCodeID,
			ItemTax:     l.ItemTax,
			Modifiers:   l.Modifiers,
			QtyFromCode: l.QtyFromCode, NoMerge: l.NoMerge,
			PluginRef: pluginRef, PluginRefBy: pluginRefBy,
			StaffID: l.StaffID, StaffName: l.StaffName,
			OrderType:      lineMode,
			KitchenSentQty: l.KitchenSentQty,
			AgeRestricted:  l.AgeRestricted,
			GiftVoucher:    cloneGiftVoucher(l.GiftVoucher),
			ItemType:       l.ItemType,
		})
	}
	s.discountType = snap.DiscountType
	s.discountValue = snap.DiscountValue
	s.discountPercentBP = snap.DiscountPercentBP
	s.setCustomerLocked(snap.CustomerID, snap.CustomerName)
	// ut-docs#1381: restored directly (not via SetOrderType) same as
	// TableID/TableLabel below — the Takeaway-clears-table invariant
	// SetOrderType/SetTable enforce is normally already satisfied by the
	// time a snapshot is taken. Independent review: that's not quite
	// guaranteed for every caller — internal/pages/hold_api.go's Resume
	// handler overwrites TableID/TableLabel from the held_sales.table_id
	// DB column (the authoritative source post-move, ut-docs#820) AFTER
	// unmarshalling, and a defensive caller-side check there can itself
	// fail open on error — so enforce it here too, structurally, rather
	// than trust every caller to have kept it true. A no-op whenever the
	// invariant already holds (the normal case); harmless on a legacy
	// pre-#1381 payload (OrderType decodes to "", never Takeaway).
	// The default for NEW lines after a resume: takeaway only when the held
	// sale was uniformly takeaway; a mixed or dine-in sale defaults to
	// dine-in (the product's standing default). Never OrderTypeMixed.
	s.orderType = legacyLineMode
	// ut-docs#2282: a resumed sale must never re-trigger the "before first
	// item"/"at Pay" prompt -- whatever lines it carries already had their
	// order type settled (or it was parked empty, in which case there is
	// nothing to prompt about yet either way, same as a brand-new basket
	// until its own first SetOrderType call).
	s.orderTypeChosen = true
	s.tableID = snap.TableID
	s.tableLabel = snap.TableLabel
	s.applyTablePolicyLocked()
	s.recomputeTotals()
	return p
}

// cloneGiftVoucher copies a voucher-sale line's details so a snapshot and
// the live basket never share one *GiftVoucherLine.
func cloneGiftVoucher(v *GiftVoucherLine) *GiftVoucherLine {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}

// pluginLineRefRe is the per-line ref shape a sell.overlay pick accepts
// (pluginview suggestionRefRe, ADR-0121 amendment, ut-docs#7206);
// pluginLineRefByRe is the plugin-id shape (plugins.validatePluginID, which
// internal/pos cannot import).
var (
	pluginLineRefRe   = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)
	pluginLineRefByRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
)

// validPluginLineRef reports whether a restored ref/plugin pair is one a
// pick could have produced: both set (or both empty, the plain line),
// the ref in the ref shape and the plugin a well-formed plugin id.
func validPluginLineRef(ref, by string) bool {
	if ref == "" && by == "" {
		return true
	}
	return pluginLineRefRe.MatchString(ref) &&
		pluginLineRefByRe.MatchString(by) && !strings.Contains(by, "..")
}

// WhileIdle runs fn while this engine has no sale under way and none can start:
// no line, by-hand entry, tender, taken card money, basket edit or abandon. It
// reports false, fn not run, when there is one. fn holds the engine's lock, so
// it must not call the engine; a scan or tender that arrives meanwhile waits.
func (s *Service) WhileIdle(fn func() error) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.lines) > 0 || len(s.basket.AddByHand) > 0 || s.tenderInFlight || s.committing || s.tenderLock != "" ||
		len(s.pendingTender.Captured) > 0 || len(s.pendingTender.Unknown) > 0 || s.basketEdits > 0 || s.abandons > 0 {
		return false, nil
	}
	return true, fn()
}
