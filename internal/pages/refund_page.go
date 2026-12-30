package pages

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
)

// refundLineView is one refundable line on the /refund page.
type refundLineView struct {
	Index     int
	Name      string
	SKU       string
	UnitPrice int64
	Sold      float64
	Remaining float64
	// Prefill is the quantity the box starts with: Remaining, or 0 on the
	// other lines when the sale page sent ?line=N ("Refund this line").
	Prefill float64
	// OrderType (ut-docs#1181, ADR-0073): the line's own mode, so two rows
	// of the same product at the same price but different modes/tax rates
	// are distinguishable on the refund screen.
	OrderType string
	// Modifiers: the chosen options' names. An option can change the tax of
	// the line (ADR-0294), so it tells two rows apart as OrderType does.
	Modifiers []string
}

// saleIsTaxInclusive infers the original sale's pricing mode from its own
// header arithmetic (settings may have changed since the sale happened):
// inclusive keeps total = subtotal − discount; exclusive adds tax on top.
// The inference itself is pos.InferTaxInclusive (extracted with the shared
// VAT banding, ut-docs#1003) so the day-close band computation — which
// reads raw sale rows, not data.SaleDetail — can never drift from it; see
// its doc comment for why the service charge and the voucher issue total
// (ut-docs#1008 review F1) participate.
func saleIsTaxInclusive(d data.SaleDetail) bool {
	return pos.SaleTaxInclusive(d.TaxInclusive, d.Subtotal, d.DiscountTotal, d.TaxTotal, d.Total, d.ServiceCharge, d.VoucherIssueTotal)
}

// refundLinePool computes, per refund-line key, the TRUE quantity still
// refundable: everything originally sold under that key (summed across
// every original sale line sharing it — e.g. the same item scanned twice
// as separate lines) minus what real returns have already taken.
func refundLinePool(lines []data.SaleDetailLine, returned map[string]float64) map[string]float64 {
	pool := map[string]float64{}
	for _, l := range lines {
		pool[data.RefundLineKey(l.ItemID, l.VariantID, l.UnitPrice, l.OrderType)] += l.Qty
	}
	for key, r := range returned {
		pool[key] -= r
	}
	for key, v := range pool {
		if v < 0 {
			pool[key] = 0
		}
	}
	return pool
}

// refundableLines computes what's left to give back per line. returnedByLine
// (keyed by original sale_lines.ID, ut-docs#1583) nets each line's OWN
// already-returned quantity out of its own sold Qty before the shared-pool
// cap runs -- using l.Qty alone (unadjusted for a return already recorded
// against THAT specific line) let the POST handler's own per-request guard
// disagree with this display once it was fixed to close a sequential
// double-dip: the page offered a quantity the POST then refused, because
// the display hadn't been netted the same way. Both must use the identical
// basis so they can never disagree (the whole point of this card).
func refundableLines(detail data.SaleDetail, returned map[string]float64, returnedByLine map[string]float64) []refundLineView {
	pool := refundLinePool(detail.Lines, returned)
	var out []refundLineView
	for i, l := range detail.Lines {
		key := data.RefundLineKey(l.ItemID, l.VariantID, l.UnitPrice, l.OrderType)
		remaining := l.Qty - returnedByLine[l.ID]
		if remaining < 0 {
			remaining = 0
		}
		if remaining > pool[key] {
			remaining = pool[key]
		}
		out = append(out, refundLineView{
			Index: i, Name: l.Name, SKU: l.SKU, UnitPrice: l.UnitPrice,
			Sold: l.Qty, Remaining: remaining, Prefill: remaining, OrderType: l.OrderType, Modifiers: l.Modifiers,
		})
		// Multiple original lines sharing a key split the same remaining
		// pool; charge this line's view against it so the page never
		// offers more than is truly refundable overall — but starting
		// from the TRUE pool (total sold under the key minus real
		// returns), not from each line's own quantity naively subtracted,
		// which under-counted whenever a prior partial return already
		// existed (confirmed live via a hand-traced case: two lines of
		// qty 2 sharing a key, 1 already returned, displayed only 1 unit
		// remaining total instead of the true 3).
		pool[key] -= remaining
	}
	return out
}

// refundGuardState bundles the double-refund-guard state loaded fresh from
// the repo for one sale (ut-docs#1531/#1560/#1583's various clamps) --
// shared by the real POST /api/refund and the read-only
// POST /api/refund/preview (ut-docs#1217) so both compute from IDENTICAL
// guard state and can never disagree about what's already been refunded.
type refundGuardState struct {
	returned               map[string]float64
	alreadyRefundedCharge  int64
	refundedChargeByKey    map[string]int64
	returnedDiscount       map[string]int64
	returnedDiscountByLine map[string]int64
	returnedQtyByLine      map[string]float64
}

// loadRefundGuardState loads refundGuardState for one sale. Extracted
// verbatim (ut-docs#1217) from what used to be five separate inline calls
// in the POST handler -- same calls, same order, same failure class on
// each (a generic internal-DB-failure a caller reports as
// "refund.error.server"), no behavior change.
func loadRefundGuardState(ctx context.Context, repo *data.POSRepo, saleID string) (refundGuardState, error) {
	var g refundGuardState
	var err error
	if g.returned, err = repo.ReturnedQuantities(ctx, saleID); err != nil {
		return refundGuardState{}, err
	}
	// Double-refund guard for the service charge itself (ut-docs#1215
	// review finding B1): how much of the ORIGINAL charge prior completed
	// returns already paid back.
	if g.alreadyRefundedCharge, err = repo.RefundedServiceChargeTotal(ctx, saleID); err != nil {
		return refundGuardState{}, err
	}
	// The same guard per itemized charge key (ADR-0062, ut-docs#1216).
	if g.refundedChargeByKey, err = repo.RefundedChargeTotalsByKey(ctx, saleID); err != nil {
		return refundGuardState{}, err
	}
	// Double-refund guard for each line's OWN discount (ut-docs#1531): how
	// much line_discount prior completed returns already gave back, per
	// refund-line key.
	if g.returnedDiscount, err = repo.ReturnedLineDiscounts(ctx, saleID); err != nil {
		return refundGuardState{}, err
	}
	// Same guard scoped per ORIGINAL LINE instead of per key (ut-docs#1560)
	// -- the non-uniform-discount branch below needs its own exact
	// cumulative-target clamp.
	if g.returnedDiscountByLine, err = repo.ReturnedLineDiscountsByOriginalLine(ctx, saleID); err != nil {
		return refundGuardState{}, err
	}
	if g.returnedQtyByLine, err = repo.ReturnedQuantitiesByOriginalLine(ctx, saleID); err != nil {
		return refundGuardState{}, err
	}
	return g, nil
}

// refundInvalidQuantityError/refundQuantityExceedsRemainingError are the
// two rejectable-input outcomes refundLinesFromForm can return, so a
// caller (the real POST, which must answer 400/409 respectively) can tell
// them apart via errors.As without refundLinesFromForm needing to know
// about http.ResponseWriter at all -- the read-only preview endpoint
// deliberately does NOT map these to an error response (see its handler).
type refundInvalidQuantityError struct{ lineIndex int }

func (e *refundInvalidQuantityError) Error() string {
	return fmt.Sprintf("invalid quantity for line %d", e.lineIndex+1)
}

type refundQuantityExceedsRemainingError struct {
	lineName  string
	remaining float64
}

func (e *refundQuantityExceedsRemainingError) Error() string {
	return fmt.Sprintf("line %q: only %.3g left to refund", e.lineName, e.remaining)
}

// refundLinesFromForm computes, from the requested per-line quantities in
// the submitted form, exactly which return lines this refund would create
// plus the prorated whole-sale discount and the prorated charge list --
// the same math whether this is a real POST /api/refund (which then
// completes the sale) or a read-only POST /api/refund/preview (which only
// ever displays the total, ut-docs#1217). Extracted verbatim from the POST
// handler's own former inline computation so the two paths can never
// drift from each other -- no behavior change to the real refund path.
//
// guard must be loaded fresh (loadRefundGuardState) for the SAME sale
// immediately before calling this -- returnedDiscount/returnedDiscountByLine
// are MUTATED in place as lines are processed (the running-cumulative
// clamp needs each line's own contribution visible to the next line
// sharing its key/original-line within THIS SAME request), matching the
// original inline loop's behavior exactly. Never reuse a guard value
// across two calls/requests.
//
// locationID is only ever read into the returned pos.SaleLineInput rows
// for the real POST's downstream pos.CompleteSale call -- computeRefundTotal
// never looks at it, so the preview endpoint passes "" rather than paying
// for repo.EnsureStockLocation on every debounced keystroke.
func refundLinesFromForm(detail data.SaleDetail, guard refundGuardState, locationID string, inclusive bool, form url.Values) (lines []pos.SaleLineInput, saleDiscount int64, charges []pos.ChargeInput, err error) {
	var refundGross, origGross int64
	var refundNetWeight int64
	// origNetWeight is the SAME true (tax-exclusive), net-after-line-
	// discount basis ApportionServiceChargeTax itself weighs bands by
	// (pos.TrueNetWeight) -- summed across every ORIGINAL line, not just
	// the ones this request refunds. Used below to prorate the service
	// charge by net share instead of gross share (ut-docs#1215).
	var origNetWeight int64
	for _, l := range detail.Lines {
		origGross += int64(float64(l.UnitPrice) * l.Qty)
		net := pos.AmountForQuantity(money.FromMinor(l.UnitPrice), l.Qty).Sub(money.FromMinor(l.LineDiscount))
		origNetWeight += pos.TrueNetWeight(net, l.TaxRateBP, inclusive).Minor()
	}
	// Same TRUE-pool accounting as refundableLines (the page's display
	// computation) — using each line's own l.Qty - returned[key] here
	// under-counted whenever multiple original lines shared a key AND
	// a prior partial return already existed, wrongly rejecting a
	// legitimate combined request (e.g. lines of qty 2+2, 1 already
	// returned, true pool 3: requesting 2 on line 0 and 1 on line 1 is
	// exactly correct but the old check rejected line 0 alone as
	// "only 1 left").
	pool := refundLinePool(detail.Lines, guard.returned)
	// keyQty/keyDiscount: the ORIGINAL totals aggregated per refund-line
	// key (summed across every original line sharing it, same fungible-
	// pool basis refundLinePool itself uses) — the denominator/basis for
	// the running discount clamp below (ut-docs#1531).
	//
	// keyUniform tracks whether every original line sharing a key
	// applies the SAME discount rate (discount per unit). Aggregating
	// discount by key is only exact when it does: two lines of the same
	// item/price/mode can carry DIFFERENT LineDiscount (e.g. one scanned
	// line manually discounted, its identical sibling not) — pooling
	// their discounts by key in that case would let one line's discount
	// be given back against the OTHER line's refund (review finding F1
	// on this card: a driven repro over-refunded one line by 25 minor
	// units while shorting its sibling by the same amount). The uniform
	// case (by far the common one — includes every key with only ONE
	// original line, which is what every existing fixture in this file
	// covers) gets the exact per-key clamp below; a non-uniform key
	// falls back to the SAME running-cumulative-target clamp, scoped per
	// ORIGINAL LINE instead of per key (ut-docs#1560, below) — #1531
	// shipped the per-line branch as a plain one-shot floor (today's
	// then-existing, bounded, previously-accepted behavior), which
	// under-refunded by a minor unit whenever the SAME original line was
	// refunded across more than one sequential partial request, exactly
	// the flooring-accumulation defect class #1531 fixed for the
	// per-key case (confirmed via a 400-case fuzz sweep: ~17% of
	// non-uniform-key cases).
	keyQty := map[string]float64{}
	keyDiscount := map[string]int64{}
	keyUniform := map[string]bool{}
	keyRefRate := map[string]struct {
		discount int64
		qty      float64
	}{}
	for _, l := range detail.Lines {
		key := data.RefundLineKey(l.ItemID, l.VariantID, l.UnitPrice, l.OrderType)
		keyQty[key] += l.Qty
		keyDiscount[key] += l.LineDiscount
		ref, seen := keyRefRate[key]
		if !seen {
			keyRefRate[key] = struct {
				discount int64
				qty      float64
			}{l.LineDiscount, l.Qty}
			keyUniform[key] = true
			continue
		}
		// Cross-multiply instead of dividing, so a zero-qty line (should
		// never happen for a real sold line, but costs nothing to guard)
		// can't divide-by-zero: l.LineDiscount/l.Qty == ref.discount/ref.qty
		// iff l.LineDiscount*ref.qty == ref.discount*l.Qty.
		if float64(l.LineDiscount)*ref.qty != float64(ref.discount)*l.Qty {
			keyUniform[key] = false
		}
	}
	for i, l := range detail.Lines {
		raw := strings.TrimSpace(form.Get("qty_" + strconv.Itoa(i)))
		if raw == "" || raw == "0" {
			continue
		}
		qty, perr := strconv.ParseFloat(raw, 64)
		// ut-docs#1711: strconv.ParseFloat successfully parses "NaN"/"Inf"
		// variants, and every ordered comparison against NaN is false --
		// so `qty <= 0` alone lets a NaN quantity sail through, and a +Inf
		// quantity sails past this check (Inf > 0) only to be caught by
		// the exceeds-remaining check further down with the wrong error
		// (409, not this function's own 400). Reject both explicitly,
		// here, the same way a negative or non-numeric qty already is.
		if perr != nil || qty <= 0 || math.IsNaN(qty) || math.IsInf(qty, 0) {
			return nil, 0, nil, &refundInvalidQuantityError{lineIndex: i}
		}
		key := data.RefundLineKey(l.ItemID, l.VariantID, l.UnitPrice, l.OrderType)
		// ut-docs#1583: cap at min(lineRemaining, pool[key]), not
		// pool[key] alone -- matching refundableLines' own display cap
		// above, so a hand-crafted POST can't request more against this
		// specific original line than it ever sold, even when the
		// shared fungible-pool total (sibling lines with the same key)
		// would otherwise allow it. lineRemaining nets l.Qty against
		// returnedQtyByLine[l.ID] (already loaded above for the
		// non-uniform discount branch below) -- l.Qty alone is the
		// line's ORIGINAL total sold quantity, unadjusted for any
		// return already recorded against this specific line in a
		// prior request, so capping at l.Qty alone still let the same
		// line be double-dipped across two sequential requests
		// (independent review finding on this card).
		lineRemaining := l.Qty - guard.returnedQtyByLine[l.ID]
		if lineRemaining < 0 {
			lineRemaining = 0
		}
		remaining := pool[key]
		if remaining > lineRemaining {
			remaining = lineRemaining
		}
		if qty > remaining+1e-9 {
			return nil, 0, nil, &refundQuantityExceedsRemainingError{lineName: l.Name, remaining: remaining}
		}
		pool[key] -= qty
		// Running per-key discount clamp (ut-docs#1531), replacing a
		// per-request-only floor proration: flooring `LineDiscount *
		// share` independently on EVERY partial-refund request
		// under-discounts each one, so the cumulative net given back
		// across several sequential partials of the same line can
		// exceed the line's own true net (driven repro: 3 @ 100, a 10
		// discount that doesn't divide by 3, refunded 1 unit at a time
		// — three independent floors each round down instead of one
		// rounding down and the rest making it up).
		//
		// Fix: target the CUMULATIVE discount that should have been
		// given back by the end of THIS request —
		// floor(keyDiscount * cumulativeQtyRefunded / keyQty), exact
		// once the full quantity is refunded — and hand back only the
		// remainder over what prior completed returns already paid.
		// keyQty[key]-pool[key] is the cumulative quantity refunded for
		// this key so far, including this line's own `qty` just
		// subtracted above; same clamp shape as
		// RefundedServiceChargeTotal's guard, applied per line-key
		// instead of once for the whole sale. Only valid when the key's
		// lines share one discount rate (keyUniform) — see the comment
		// on keyUniform's declaration above for the non-uniform case.
		var lineDiscount int64
		if kq := keyQty[key]; kq > 0 && keyUniform[key] {
			cumulativeQty := kq - pool[key]
			var targetDiscount int64
			if cumulativeQty >= kq-1e-9 {
				// Review finding F4: cumulativeQty is a float and need
				// not land exactly on kq even when every unit under this
				// key has genuinely been refunded (e.g. a fractional
				// original Qty like 0.30000000000000004) — floor()
				// against a cumulativeQty that's a hair short of kq
				// under-shoots the target by one minor unit, reviving
				// the exact over-refund this card exists to eliminate.
				// Snap to the exact total once within the same 1e-9
				// epsilon `remaining+1e-9` above already uses.
				targetDiscount = keyDiscount[key]
			} else {
				targetDiscount = int64(float64(keyDiscount[key]) * cumulativeQty / kq)
			}
			lineDiscount = targetDiscount - guard.returnedDiscount[key]
		} else if l.Qty > 0 {
			// Non-uniform-discount key (rare — see keyUniform's
			// declaration above): the shared per-key pool can't be used
			// for discount (that's exactly what makes the key
			// non-uniform), so this scopes the SAME running-cumulative-
			// target clamp the uniform branch uses above down to just
			// THIS original line (ut-docs#1560) — flooring
			// l.LineDiscount*share fresh on every independent request,
			// as the old fallback did, under-refunds a line that's
			// refunded across more than one sequential partial request
			// the identical way #1531 already fixed for the per-key
			// case (measured: ~17% of non-uniform-key cases in a 400-case
			// fuzz sweep). alreadyReturnedQtyForLine + qty is this
			// line's own cumulative quantity refunded so far, including
			// this request; l.ID is this original line's own db id
			// (refund_of_line_id on the return row records it below).
			alreadyReturnedQtyForLine := guard.returnedQtyByLine[l.ID]
			cumulativeQtyForLine := alreadyReturnedQtyForLine + qty
			var targetDiscount int64
			if cumulativeQtyForLine >= l.Qty-1e-9 {
				// Same epsilon-snap as the uniform branch's F4 fix above
				// — a fractional l.Qty need not land exactly on itself
				// even once every unit is genuinely refunded.
				targetDiscount = l.LineDiscount
			} else {
				targetDiscount = int64(float64(l.LineDiscount) * cumulativeQtyForLine / l.Qty)
			}
			lineDiscount = targetDiscount - guard.returnedDiscountByLine[l.ID]
		}
		// l.Qty <= 0 (degenerate; shouldn't occur for a real sold line)
		// falls through with lineDiscount left at its zero value.
		//
		// Review finding N3: clamp negative here, ONCE, so it covers
		// every branch above uniformly (not just the per-key one).
		if lineDiscount < 0 {
			lineDiscount = 0
		}
		// Review finding F3 (round 2 fix, B1): never let a single
		// request's own discount exceed its own gross, whichever branch
		// above computed it — guards against a negative (nonsensical)
		// line net, including against pre-#1531 return rows already on
		// disk whose recorded discounts don't reconcile with this
		// clamp's own bookkeeping. Gross MUST use the same rounding
		// basis as refundNet below (pos.AmountForQuantity, i.e.
		// money.MulQty's math.Round) and pos.CompleteSale's own line
		// base (pos/sales.go's lineBase check) — a plain
		// int64(float64(UnitPrice)*qty) truncates where those round,
		// so on a fractional qty whose gross has a .5+ fraction the cap
		// could land ONE BELOW the real gross: a fully-discounted
		// (comped) line then can't recover its full discount, leaving 1
		// minor unit of net the shop pays out despite never having
		// collected it, AND (since that leaves this request's own
		// refundNetWeight at 1 instead of 0) silently disengaging
		// ut-docs#1215 finding B3's zero-net-weight service-charge
		// fallback -- a regression of an already-fixed, already-tested
		// behaviour class with no fractional-quantity test to catch it.
		if gross := pos.AmountForQuantity(money.FromMinor(l.UnitPrice), qty).Minor(); lineDiscount > gross {
			lineDiscount = gross
		}
		// Track by the ACTUAL amount given back this request, not the
		// theoretical target -- so a request capped by the gross guard
		// just above doesn't lose the difference; the next request's own
		// target still accounts for what was really persisted. Tracked
		// both by key (the uniform branch's own guard) and by original
		// line (ut-docs#1560, the non-uniform branch's guard) --
		// harmless to update both regardless of which branch ran.
		guard.returnedDiscount[key] += lineDiscount
		guard.returnedDiscountByLine[l.ID] += lineDiscount
		lines = append(lines, pos.SaleLineInput{
			ItemID: l.ItemID, VariantID: l.VariantID, SKU: l.SKU, Name: l.Name,
			Qty: qty, UnitPrice: money.FromMinor(l.UnitPrice),
			TaxRateBasisPoints: l.TaxRateBP,
			LineDiscount:       money.FromMinor(lineDiscount),
			LocationID:         locationID,
			// ADR-0073 Decision 6: the return line keeps the original
			// line's mode; TaxRateBP above stays the money authority.
			OrderType: l.OrderType,
			// RefundOfLineID (ut-docs#1560): record which specific
			// original line this return line came from, unconditionally
			// (uniform key or not) -- this is what lets
			// ReturnedLineDiscountsByOriginalLine/ReturnedQuantitiesByOriginalLine
			// answer "how much has THIS line already given back" on a
			// future request, instead of only the shared key pool.
			RefundOfLineID: l.ID,
			// ut-docs#7941: the return line keeps who did the original
			// line, so whatever reads the staff on lines (a plugin's log, a
			// per-staff report) can take back exactly that person's line.
			StaffID:   l.StaffID,
			StaffName: l.StaffName,
		})
		refundGross += int64(float64(l.UnitPrice) * qty)
		// Same true-net basis as origNetWeight above, this time over just
		// the lines THIS request refunds (ut-docs#1215).
		refundNet := pos.AmountForQuantity(money.FromMinor(l.UnitPrice), qty).Sub(money.FromMinor(lineDiscount))
		refundNetWeight += pos.TrueNetWeight(refundNet, l.TaxRateBP, inclusive).Minor()
	}
	if len(lines) == 0 {
		return nil, 0, nil, nil
	}

	// Whole-sale discount prorated by the refunded share of the sale.
	if detail.DiscountTotal > 0 && origGross > 0 {
		saleDiscount = detail.DiscountTotal * refundGross / origGross
	}
	// Service charge (ut-docs#243, refined ut-docs#1215): prorated by
	// NET-AFTER-DISCOUNT -- the same true, tax-exclusive weighting basis
	// ApportionServiceChargeTax itself uses (ADR-0061 Decision 2), NOT
	// by gross. Gross-basis proration (the original #243 fix, matching
	// SaleDiscount's own gross proration one line up -- a deliberately
	// different basis, see N4 in
	// docs/code-reviews/2026-08-28-service-charge-refund-proration-243.md)
	// is exact for a single full refund but drifts on a SPLIT/partial
	// refund of a sale that mixes per-line discounts and different tax
	// rates alongside a charge apportioned across bands (not a flat
	// basis): the tax this amount feeds below (pos.ChargesTax,
	// and pos.CompleteSale's own computeSaleTotals for the persisted
	// return) weighs by NET, so a gross-derived amount mixes two
	// different bases. Net-after-discount throughout matches that
	// downstream weighting for the common case (see ut-docs#1215's own
	// derivation for exactly which split-refund shapes it fixes and
	// which it doesn't -- it is NOT a general exactness guarantee, only
	// a closer approximation than gross was); a per-line-discounted,
	// multi-request split can still drift by a minor unit in EITHER
	// direction, which is exactly why refundCharges' clamps exist.
	var num, den int64
	switch {
	case origNetWeight > 0 && refundNetWeight > 0:
		num, den = refundNetWeight, origNetWeight
	case origGross > 0:
		// Review findings B2 (round 1) + B3 (round 2): the net
		// basis can't apportion anything either when the WHOLE
		// sale's net-after-discount is zero (origNetWeight == 0,
		// B2's shape: every line fully line-discounted) OR when
		// only THIS REQUEST's own refunded lines have zero net
		// while other, unrefunded lines in the sale carry the
		// sale's net (refundNetWeight == 0, B3's shape: refunding
		// a comped/BOGO/staff-freebie line on its own, gross > 0
		// but net == 0, while a different line elsewhere in the
		// same sale is what makes origNetWeight positive). Either
		// way, fall back to the gross fraction (this card's
		// pre-fix basis, and the same edge
		// ApportionServiceChargeTax's own zero-weight rule exists
		// to handle on the sale side) so the sale stays refundable
		// instead of computing a $0 charge refund that then fails
		// CompleteSale's payment-must-be-positive check. Safe
		// against B1 either way: refundCharges' clamps apply
		// regardless of which branch produced the fraction.
		num, den = refundGross, origGross
	}
	return lines, saleDiscount, refundCharges(detail, guard, num, den), nil
}

// refundTipForWholeSale returns the tip only for the first refund that
// returns every item. Where sales are signed the tip stays, see tipReturnUnsigned.
func refundTipForWholeSale(ctx context.Context, d *common.Deps, detail data.SaleDetail, guard refundGuardState, lines []pos.SaleLineInput, method string) (int64, string, error) {
	unsigned, err := tipReturnUnsigned(ctx, d)
	if err != nil || !unsigned {
		return 0, "", err
	}
	tip, recipient := wholeSaleTip(detail, guard, lines, method)
	return tip, recipient, nil
}

// wholeSaleTip is the tip of a whole-sale refund, whatever signs the sales.
func wholeSaleTip(detail data.SaleDetail, guard refundGuardState, lines []pos.SaleLineInput, method string) (int64, string) {
	if !allRemainingChosen(detail, guard, lines) {
		return 0, ""
	}
	for _, before := range []map[string]float64{guard.returned, guard.returnedQtyByLine} {
		for _, qty := range before {
			if qty > 0 {
				return 0, ""
			}
		}
	}
	var tip int64
	recipient := ""
	for _, p := range detail.Payments {
		if method != "cash" && p.Method != method {
			continue
		}
		tip += p.TipAmount
		if p.TipAmount > 0 && recipient == "" {
			recipient = p.TipRecipient
		}
	}
	return tip, recipient
}

// tipReturnUnsigned: nothing signs this shop's sales, neither by law nor because
// a signer is installed. How a returned tip has to be signed is not settled yet.
func tipReturnUnsigned(ctx context.Context, d *common.Deps) (bool, error) {
	if plugins.SharedBus(d.Db).HasSubscribers(fiscalSignAskEvent) {
		return false, nil
	}
	country := d.CurrentState().Country
	if !fiscal.RequiresHardGate(country) && !fiscal.RequiresPerSaleDeviceReceipt(country) {
		return true, nil
	}
	record, err := fiscal.IsSystemOfRecord(ctx, fiscalSettingsReader(d))
	return !record, err
}

// refundCharges is a refund's charge list: every charge of the original
// sale prorated by the refunded fraction num/den (computed above).
//
// A sale with itemized charges (sale_charges rows, ADR-0062 — every sale
// completed since ut-docs#985) refunds EACH charge on its own, keeping its
// key, label and tax basis, so a levy at a flat basis is refunded at that
// basis rather than folded into one service charge taxed at the sale's
// scalar basis (0 for any 2+-charge sale) — ut-docs#1216. An older sale
// with no rows keeps the pre-ADR-0062 path: one service_charge item from
// the scalar sales.service_charge_amount / service_charge_tax_basis_bp.
//
// Review finding B1 (ut-docs#1215): each figure is clamped against what's
// ACTUALLY left to refund, not just this request's own fraction of the
// whole. Flooring the per-request prorated line discount makes each
// request's own weight slightly larger than its true proportional share, so
// the SUM of independently-computed per-request figures across several
// sequential partial refunds could otherwise exceed the original charge --
// a real money over-refund, verified via a driven repro during review.
// TestPostRefund_UnevenSequentialRefundsNeverExceedTheOriginalServiceCharge
// pins "never more". Itemized charges are clamped per key (what that key
// still has unrefunded) AND against the summed remainder, so a return that
// was recorded without rows still counts against the total.
func refundCharges(detail data.SaleDetail, guard refundGuardState, num, den int64) []pos.ChargeInput {
	if den <= 0 || detail.ServiceCharge <= 0 {
		return nil
	}
	remainingTotal := detail.ServiceCharge - guard.alreadyRefundedCharge
	if remainingTotal <= 0 {
		return nil
	}
	if len(detail.Charges) == 0 {
		return refundServiceCharges(min(detail.ServiceCharge*num/den, remainingTotal), detail.ServiceChargeTaxBasisBP)
	}
	origByKey := map[string]int64{}
	for _, c := range detail.Charges {
		origByKey[c.Key] += c.Amount
	}
	takenByKey := map[string]int64{}
	var out []pos.ChargeInput
	for _, c := range detail.Charges {
		amount := c.Amount * num / den
		amount = min(amount, origByKey[c.Key]-guard.refundedChargeByKey[c.Key]-takenByKey[c.Key], remainingTotal)
		if amount <= 0 {
			continue // a zero charge is not a charge (pos.BuildCharges)
		}
		takenByKey[c.Key] += amount
		remainingTotal -= amount
		out = append(out, pos.ChargeInput{
			Key:        c.Key,
			Label:      c.Label,
			Amount:     money.FromMinor(amount),
			TaxBasisBP: c.TaxBasisBP,
			Base:       c.Base,
		})
	}
	return out
}

// refundLegView / refundLegGroup feed the refund screen's payment picker
// (ut-docs#6648). Card is the stored masked PAN (scheme + last4, ADR-0127).
type refundLegView struct {
	ID        string
	Amount    money.Money
	Remaining money.Money
	Time      string
	Card      string
}

type refundLegGroup struct {
	Method string
	Legs   []refundLegView
}

// refundLegTime renders a stored paid_at as local HH:MM, "" if unparsable.
func refundLegTime(paidAt string) string {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, paidAt); err == nil {
			return t.Local().Format("15:04")
		}
	}
	return ""
}

// refuseRefundAlreadyRecorded answers 409 already_refunded (ut-docs#7846). The
// header tells the refund page to reload and show the committed return; the
// header is set before the status is written.
func refuseRefundAlreadyRecorded(w http.ResponseWriter, r *http.Request, saleID, attemptID string) {
	w.Header().Set("X-UT-Refund-Refresh", "already_refunded")
	common.LogAndLocalizedError(w, r, http.StatusConflict, "refund.error.already_refunded", "refund",
		fmt.Errorf("refund attempt %s on sale %s already recorded", attemptID, saleID))
}

// refundAttemptIDFromForm is the client's per-render refund token, or "" when
// missing, oversized or in the reversal id space (ut-docs#2415, #6601).
//
// The token is bounded because it's unauthenticated form input used verbatim
// as (part of) the device-facing request_id, and a genuine one is always a
// UUID (36 chars). An oversized/malformed value can't do more than lose this
// attempt's retry-safety (the guard-state fold already confines any collision
// to same-sale/same-line/same-amount), but there's no reason to let
// arbitrary-length operator input reach the bridge/device's own `seen` map.
func refundAttemptIDFromForm(form url.Values) string {
	id := strings.TrimSpace(form.Get("refund_attempt_id"))
	if len(id) > 128 || strings.HasPrefix(id, reversalRequestIDPrefix) {
		return "" // too long, or in the reversal id space (ut-docs#6601)
	}
	return id
}

// registerRefund mounts the refund screen + API (docs: refunds.md, G27/G28).
// The refund gate reads d.AuthSvc via checkOrElevate (ut-docs#3134).
func registerRefund(mux *http.ServeMux, d *common.Deps) {
	repo := data.NewPOSRepo(d.Db)
	authOff := auth.Disabled(os.Getenv("UT_AUTH"))
	registerRefundByHand(mux, d)

	mux.HandleFunc("GET /refund/{receipt}", func(w http.ResponseWriter, r *http.Request) {
		receipt := r.PathValue("receipt")
		detail, found, err := repo.GetSaleDetail(r.Context(), receipt)
		if err != nil || !found {
			http.Redirect(w, r, "/journal", http.StatusSeeOther)
			return
		}
		if detail.SaleType != "sale" || detail.Status != "completed" {
			http.Redirect(w, r, "/journal/"+receipt, http.StatusSeeOther)
			return
		}
		returned, err := repo.ReturnedQuantities(r.Context(), detail.ID)
		if err != nil {
			// ut-docs#944 (ut-docs#924 increment 2 of 4): a genuine DB-layer
			// failure, not a reachable business rejection -- same defect class
			// as #921/#923/#929/#316 elsewhere in this package.
			httpx.RenderError(w, r, http.StatusInternalServerError, "refund.error.server", err)
			return
		}
		// ut-docs#1583: loaded here (not just in the POST handler below) so
		// the displayed/pre-filled max uses the identical per-line-netted
		// basis the POST validation now enforces -- otherwise the page can
		// offer a quantity the POST then refuses.
		returnedByLine, err := repo.ReturnedQuantitiesByOriginalLine(r.Context(), detail.ID)
		if err != nil {
			httpx.RenderError(w, r, http.StatusInternalServerError, "refund.error.server", err)
			return
		}
		methods := []string{"cash"}
		var legGroups []refundLegGroup
		for _, p := range detail.Payments {
			if p.Method == "cash" || slices.Contains(methods, p.Method) {
				continue
			}
			methods = append(methods, p.Method)
			// ut-docs#6648: a method paid in two or more traced legs asks which
			// one the refund goes back to. Read-only and fail-soft: no picker
			// on a read error, the POST still fails closed.
			legs, lerr := refundLegsFor(r.Context(), repo, detail, p.Method)
			if lerr != nil || len(legs) < 2 {
				continue
			}
			g := refundLegGroup{Method: p.Method}
			for _, l := range legs {
				g.Legs = append(g.Legs, refundLegView{
					ID: l.PaymentID, Amount: money.FromMinor(l.Amount), Remaining: money.FromMinor(l.Remaining),
					Time: refundLegTime(l.PaidAt), Card: l.MaskedPAN,
				})
			}
			legGroups = append(legGroups, g)
		}
		// DE+TR fiscal-signing-device hard gate (ADR-0048, ut-docs#1001, fiscal.RequiresHardGate): the refund path is
		// gated the same way the sale path is (enforceFiscalGate in the POST
		// handler below), but until now only the sale screen carried the
		// persistent override-active banner -- a cashier processing a refund
		// under an active override got no warning until they submitted the
		// form. Same read-only pattern as index_page.go: a gate read error
		// just renders no banner, the real gate still runs on submit.
		fiscalOverrideActive := false
		fiscalOverrideUntil := ""
		if g, gErr := evaluateFiscalGate(r.Context(), d); gErr == nil && g.Decision == fiscal.AllowedWithOverride {
			fiscalOverrideActive = true
			fiscalOverrideUntil = g.OverrideUntil.Local().Format("2006-01-02 15:04")
		}
		// ut-docs#7104 (ADR-0136 D9.8): a sale with an open refund keeps that
		// refund's attempt id, so repeating the same refund on a reloaded screen
		// is the same journal key (re-asked), not a "different refund" the open
		// leg refuses. Oldest open leg wins. Fail soft: a read error mints a
		// fresh id and the POST fails closed.
		attemptID := uuid.NewString()
		lines := refundableLines(detail, returned, returnedByLine)
		var openLeg *data.LegEntry
		openBanner := ""
		var openRows []refundOpenRow // what the banner is about (ut-docs#8587)
		if open, oerr := data.NewPaymentLegJournalRepo(d.Db).OpenRefundLegs(r.Context(), detail.ID); oerr == nil {
			openBanner = refundOpenBanner(open) // ut-docs#7047
			if openBanner != "" {
				openRows = refundOpenRows(r.Context(), d, httpx.RequestLocale(r), open)
			}
			for i, o := range open {
				if o.State == data.LegResolved {
					continue // closed: its form is refused, also after a decision
				}
				if id, ok := data.RefundLegAttemptID(o.RequestID, detail.ID, o.MethodID); ok {
					attemptID = id
					openLeg = &open[i]
					break
				}
			}
		}
		// ut-docs#7692: fill the form with that open refund so submitting it
		// unchanged is the same journal key. No usable record -> the normal form
		// plus a notice naming the open refund. Local reads only.
		locale := httpx.RequestLocale(r)
		var prefill refundPrefill
		// Only an asked or unknown leg can be re-asked; a captured or warned one is
		// refused on resubmit (already_sent / restart_unconfirmed), so it gets no
		// pre-fill and no notice (review M1/M2). The attempt id above is kept.
		// A banner (a more severe leg of the sale) hides the pre-fill too (L1).
		if openBanner == "" && openLeg != nil && (openLeg.State == data.LegAsked || openLeg.State == data.LegUnknown) {
			prefill = openRefundPrefill(r.Context(), d, detail, lines, legGroups, methods, *openLeg, locale)
		}
		if prefill.Notice != "prefilled" {
			lines = refundLinesForQuery(r, lines)
		}
		// Owner report 2026-12-23: the form starts on the sale's own method, so a
		// card sale is never refunded in cash by default. An open refund's
		// pre-fill wins; a sale paid by several methods asks (no default).
		methodLabels := paymentMethodLabels(r.Context(), d, locale)
		prefillMethod, prefillLeg := prefill.MethodID, prefill.Leg
		if prefill.Notice != "prefilled" {
			prefillMethod = refundDefaultMethod(detail)
			prefillLeg = refundOnlyOpenLeg(legGroups, prefillMethod)
		}
		httpx.Render("ui/pages/refund.html", map[string]any{
			"title":     httpx.T(httpx.RequestLocale(r), "page.title.refund"),
			"theme":     d.ResolvedTheme(r),
			"menuItems": d.MenuSnapshot(),
			"Sale":      detail,
			"Lines":     lines,
			// ut-docs#7692: the open refund's pre-fill / notice (zero when none).
			"OpenNotice":    prefill.Notice,
			"OpenBanner":    openBanner, // ut-docs#7047
			"OpenRows":      openRows,
			"OpenText":      prefill.Text,
			"PrefillMethod": prefillMethod,
			"PrefillLeg":    prefillLeg,
			// Names the sale's own method(s) in the line shown when cash is
			// picked for a sale that was not paid in cash ("" = no such line).
			"CashWarnMethod": refundCashWarnMethods(detail, locale, methodLabels),
			// Methods on the list that only record the refund (no provider is
			// asked) although the sale was paid through one; the screen says so
			// when one is picked.
			"RecordOnly": refundRecordOnlyMethods(r.Context(), d, detail),
			// ut-docs#8978: this sale's payments through a connected card terminal
			// can have been paid back there by hand.
			"ByHand":       offerRefundByHand(r.Context(), d, repo, detail, len(openRows) > 0),
			"HandDecimals": saleCurrencyDecimals(detail.Currency), "HandCurrency": currencyLabel(detail.Currency),
			// ut-docs#7846: exact-match whitelist; any other value is ignored.
			"Notice":  refundNoticeFromQuery(r),
			"Methods": methods,
			// The method list names each method as the tender screen does
			// (plugin test 2026-12-20: raw "cash"/"zvt").
			"MethodLabels":         refundChoiceLabels(r.Context(), d, methodLabels, locale),
			"LegGroups":            legGroups,
			"AuthOff":              authOff,
			"fiscalOverrideActive": fiscalOverrideActive,
			"fiscalOverrideUntil":  fiscalOverrideUntil,
			// RefundAttemptID (ut-docs#2415): a stable id for this ONE
			// rendered form, minted fresh per page load and carried by the
			// hidden refund_attempt_id field -- POST /api/refund folds it
			// into the payment.<key>.refund event id so a retried submit of
			// THIS SAME form (the operator re-tapping Refund after a
			// timeout) asks the plugin the same question, mirroring
			// completeTender's own TenderAttemptID (pos_api.go, ut-docs#1762).
			// A fresh page load mints a new one, but that alone is NOT what
			// invalidates it after a completed refund -- this page carries
			// no Cache-Control: no-store, so a bfcache'd back-navigation can
			// resubmit this exact stale form (independent review finding).
			// The real invalidation is server-side: the POST handler folds
			// guard.returnedQtyByLine into the requestID's hash, which
			// changes the instant ANY refund against this sale commits --
			// see that handler's own comment for the full reasoning.
			// Exception (ut-docs#7104): a reload of a sale with an open refund
			// keeps that refund's id (see attemptID above).
			"RefundAttemptID": attemptID,
		})(w, r)
	})

	// POST /api/refund/preview (ut-docs#1217): a read-only, live-updating
	// total for the refund screen -- the cashier's only chance to sanity-
	// check the amount before committing to it. Reuses the EXACT SAME
	// computation the real POST /api/refund uses (refundLinesFromForm +
	// computeRefundTotal) via loadRefundGuardState, so it can never show a
	// figure the real refund then contradicts. Deliberately NOT behind the
	// manager-PIN gate below (no persisted mutation, no audit row -- same
	// "ephemeral" class as receipt_designer.go's own preview endpoint) and
	// deliberately never surfaces an error page into what's a live-total
	// swap target: an unknown receipt, a stale/malformed quantity, or a
	// zero-line selection all just render the zero/empty state rather than
	// erroring -- the real POST stays the sole authority on validation.
	mux.HandleFunc("POST /api/refund/preview", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")

		// ut-docs#1217 review N2: an unknown-receipt/guard-load/malformed-
		// input case is genuinely "I don't know", never a real zero -- on a
		// screen whose whole purpose is confirming a money figure before
		// committing to it, showing a confident £0.00 there is the wrong
		// failure mode. "—" (no i18n key needed -- same bare-punctuation
		// convention settings_page.go's own placeholder label uses) marks
		// "no figure available"; a real, computed zero (deliberately
		// nothing selected yet, refundLinesFromForm's own len(lines)==0
		// case) still renders as an actual `money 0`, since that IS the
		// true answer in that case.
		const unknown = "—"

		receipt := strings.TrimSpace(r.Form.Get("receipt"))
		detail, found, err := repo.GetSaleDetail(r.Context(), receipt)
		if err != nil || !found || detail.SaleType != "sale" {
			_, _ = w.Write([]byte(unknown))
			return
		}

		guard, err := loadRefundGuardState(r.Context(), repo, detail.ID)
		if err != nil {
			_, _ = w.Write([]byte(unknown))
			return
		}
		inclusive := saleIsTaxInclusive(detail)
		lines, saleDiscount, charges, err := refundLinesFromForm(detail, guard, "", inclusive, r.Form)
		if err != nil {
			// A malformed or over-the-remaining-limit in-flight edit: the
			// real POST is what actually rejects an invalid submission, but
			// the figure shown here would be misleading, not just stale.
			_, _ = w.Write([]byte(unknown))
			return
		}
		if len(lines) == 0 {
			// Deliberately nothing selected (yet) -- a genuine, correct zero.
			_, _ = w.Write([]byte(httpx.FormatMoneyDisplay(0, locale)))
			return
		}
		total := computeRefundTotal(lines, money.FromMinor(saleDiscount), charges, inclusive)
		method := strings.ToLower(strings.TrimSpace(r.Form.Get("method")))
		if method == "" {
			method = refundDefaultMethod(detail)
		}
		if tip, _, terr := refundTipForWholeSale(r.Context(), d, detail, guard, lines, method); terr == nil && tip > 0 {
			total = total.Add(money.FromMinor(tip))
			_, _ = fmt.Fprintf(w, "%s <small>%s</small>", httpx.FormatMoneyDisplay(total.Minor(), locale),
				template.HTMLEscapeString(fmt.Sprintf(httpx.T(locale, "refund.tip_included"), httpx.FormatMoneyDisplay(tip, locale))))
			return
		}
		_, _ = w.Write([]byte(httpx.FormatMoneyDisplay(total.Minor(), locale)))
	})

	mux.HandleFunc("POST /api/refund", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		receipt := strings.TrimSpace(r.Form.Get("receipt"))
		detail, found, err := repo.GetSaleDetail(r.Context(), receipt)
		if err != nil || !found || detail.SaleType != "sale" {
			http.Error(w, "sale not found", http.StatusNotFound)
			return
		}

		// The refund permission (ut-docs#3134): a role granted "refund" on
		// /users/permissions refunds with no PIN (actor = session user); any
		// other session needs a manager's approval, whose owner becomes the
		// actor (pos-auth) and the blocked session user is recorded alongside
		// it on the refund audit row (blockedActorID, ut-docs#557). The
		// approval is the prompt's single-use, bound one (ut-docs#7134,
		// #7085): checked below, after every refusable input error, because
		// it covers values only known by then. A non-HTMX client has no
		// prompt to show, so it is refused here, before any PIN look-up.
		confirmed := managerRefundFrom(r.Context()) // a manager's "Refunded": see refund_decision.go
		if confirmed == nil && !authOff && r.Header.Get("HX-Request") == "" && !canPerform(d, r, "refund") {
			http.Error(w, "manager PIN required", http.StatusForbidden)
			return
		}

		// DE+TR fiscal-signing-device hard gate (ADR-0048, ut-docs#731, fiscal.RequiresHardGate): a refund moves real
		// money and is aufzeichnungspflichtig under KassenSichV the same as
		// a sale, so it's blocked the same way — checked before any
		// state-changing work (including the payment-provider refund
		// webhook below, which can itself move real money at the
		// provider). gate.Decision is inspected again after the return
		// completes, to write the same AllowedWithOverride audit marker
		// completeTender writes for a sale.
		gate, err := enforceFiscalGate(r.Context(), d)
		hand, herr := handRefundOf(r.Context(), repo, confirmed)
		if herr != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "refund.error.server", "refund", herr)
			return
		}
		// ADR-0136 9.10: a refund already made by hand on the terminal is recorded
		// although the signing device fails, and marked as not signed. A till that was
		// never set up for signing still refuses it.
		handUnsigned := hand != nil && errors.As(err, new(*fiscalTSEFailingError))
		if err != nil && !handUnsigned {
			// Only the two gate sentinels are a 409 "the till refuses this
			// refund" — enforceFiscalGate also surfaces a settings-store
			// READ failure from EvaluateGate, which is an internal fault,
			// not a fiscal posture. Reporting that as
			// "no TSE is configured" would send the operator off to buy a
			// TSE they may already have. Still fails closed (no refund),
			// just with the honest status and copy.
			var fiscalNC *fiscalNeverConfiguredError
			var fiscalTF *fiscalTSEFailingError
			switch {
			case errors.As(err, &fiscalTF):
				common.LogAndLocalizedError(w, r, http.StatusConflict, "refund.error.fiscal_tse_failing", "refund", err)
			case errors.As(err, &fiscalNC):
				common.LogAndLocalizedError(w, r, http.StatusConflict, fiscalNC.refundKey(), "refund", err)
			default:
				common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "refund.error.server", "refund", err)
			}
			return
		}

		refundAttemptID := refundAttemptIDFromForm(r.Form)
		// ut-docs#7045: one run per refund attempt. A second submit of the same form
		// while the first is still running is refused here, before it waits for the
		// sale lock below: once the first commits, the second's leg key changes
		// (returnedQtyByLine folds in) and a partial refund would fit and be sent
		// twice. No attempt id (old form, bad token) -> sale lock only, as before.
		if refundAttemptID != "" {
			inFlightKey := detail.ID + "\x00" + refundAttemptID
			if !refundAttemptInFlight.acquire(inFlightKey) {
				common.LogAndLocalizedError(w, r, http.StatusConflict, "refund.error.in_progress", "refund",
					fmt.Errorf("refund attempt %s on sale %s already running", refundAttemptID, detail.ID))
				return
			}
			defer refundAttemptInFlight.release(inFlightKey)
		}

		// ut-docs#6742: one refund per original sale at a time on this till.
		// Everything below (guard state, leg caps, provider call, the
		// recorded return and its leg rows) is a read-then-write; without
		// this two concurrent requests both pass every cap and over-refund.
		// A waiter re-reads state after acquiring, so it either fits what is
		// left or gets the existing 409s. Cross-till races stay ADR-0011's
		// flag. Preview and GET take no lock.
		unlock, lockErr := refundSaleLocks.lock(r.Context(), detail.ID)
		if lockErr != nil { // client gone / shutdown while waiting: nothing recorded
			common.LogAndLocalizedError(w, r, http.StatusServiceUnavailable, "refund.error.server", "refund", lockErr)
			return
		}
		defer unlock()

		// ut-docs#7846: this exact form already became a recorded return (a
		// bfcache Back + resubmit, a re-tap after the first committed). Checked
		// under the sale lock, so a first submit of the same attempt has
		// finished. Nothing else runs: no leg key, no provider, no fiscal
		// start. Fail closed on a lookup error: nothing has moved yet.
		if refundAttemptID != "" {
			_, done, cerr := repo.RefundAttemptCommitted(r.Context(), detail.ID, refundAttemptID)
			if cerr != nil {
				common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "refund.error.server", "refund", cerr)
				return
			}
			if done {
				refuseRefundAlreadyRecorded(w, r, detail.ID, refundAttemptID)
				return
			}
		}

		// loadRefundGuardState/EnsureStockLocation extracted (ut-docs#1217)
		// so POST /api/refund/preview below can compute from IDENTICAL
		// guard state without duplicating these repo reads -- no behavior
		// change to this handler.
		guard, err := loadRefundGuardState(r.Context(), repo, detail.ID)
		if err != nil {
			// Same underlying calls and failure class as the GET handler above.
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "refund.error.server", "refund", err)
			return
		}
		// ut-docs#2067: the returned stock goes back onto the shelf of the
		// location THIS till's register is assigned to (Settings →
		// Registers), falling back to Main when none is assigned.
		locID, err := pos.ResolveStockLocationID(r.Context(), d.Db, tillRegisterIDBestEffort(r.Context(), d))
		if err != nil {
			// Same generic internal-DB-failure class as the guard-state loads
			// above, so it gets the same refund-flow key. Deliberately NOT
			// pos_api.go's pos.toast.tender_failed ("SALE could not be
			// completed..."): the identical repo method is being called, but
			// the operator here pressed Refund, not Tender -- "sale" is the
			// wrong noun for what they did, and it would contradict the
			// neutral copy this same handler shows two calls earlier.
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "refund.error.server", "refund", err)
			return
		}

		// Needed below for the service-charge proration basis (net, not
		// gross -- ut-docs#1215) as well as computeRefundTotal further
		// down; hoisted here since it only depends on detail, not on which
		// lines end up refunded.
		inclusive := saleIsTaxInclusive(detail)

		lines, saleDiscount, charges, err := refundLinesFromForm(detail, guard, locID, inclusive, r.Form)
		if err != nil {
			var invalidQty *refundInvalidQuantityError
			var exceedsRemaining *refundQuantityExceedsRemainingError
			switch {
			case errors.As(err, &invalidQty):
				http.Error(w, err.Error(), http.StatusBadRequest)
			case errors.As(err, &exceedsRemaining):
				http.Error(w, err.Error(), http.StatusConflict)
			default:
				common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "refund.error.server", "refund", err)
			}
			return
		}
		if len(lines) == 0 {
			http.Error(w, "select at least one item to refund", http.StatusBadRequest)
			return
		}
		// ut-docs#1795: canonicalize case here, once, at the boundary --
		// every downstream use (EnsurePaymentMethod, the persisted
		// PaymentInput.MethodID, the plugin-entry lookup in
		// blockingPaymentEventDispatch, and the fiscal.MethodKeyOKC
		// fail-closed check below) then agrees on one form. Lowercasing
		// here rather than making each comparison site case-insensitive
		// avoids a differently-cased request minting a second, orphaned
		// payment_methods row via EnsurePaymentMethod (e.g. "OKC" alongside
		// the real "okc") while the routing/gate checks still matched.
		method := strings.ToLower(strings.TrimSpace(r.Form.Get("method")))
		if method == "" {
			// Owner report 2026-12-23: a missing method is cash only for a sale
			// paid in cash (or with nothing to pay). Any other sale is refused:
			// guessing cash recorded a card refund the card never got.
			if refundDefaultMethod(detail) != "cash" {
				common.LogAndLocalizedError(w, r, http.StatusBadRequest, "refund.error.method_required", "refund",
					fmt.Errorf("refund of sale %s refused: no method given and the sale was not paid in cash", detail.ID))
				return
			}
			method = "cash"
		}
		// Engine computes the refund total from the same inputs as the
		// original sale; the payment must cover it exactly. (`inclusive`
		// was already resolved above, before the service-charge proration.)
		refundTotal := computeRefundTotal(lines, money.FromMinor(saleDiscount), charges, inclusive)
		tipAmount, tipRecipient, err := refundTipForWholeSale(r.Context(), d, detail, guard, lines, method)
		if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "refund.error.server", "refund", err)
			return
		}
		if confirmed != nil {
			// The money already went back: what was sent decides about the tip,
			// not whether this shop signs its sales today.
			tipAmount, tipRecipient = wholeSaleTip(detail, guard, lines, method)
			if confirmed.leg.AmountMinor == refundTotal.Minor() {
				tipAmount = 0
			}
		}
		refundTotal = refundTotal.Add(money.FromMinor(tipAmount))

		// ut-docs#6438: hand the plugin the original sale's own provider
		// reference(s) for this method, in payment order, so the refund never
		// depends on per-sale plugin storage. ut-docs#6603/#6649: with several
		// legs, say how much goes back to each, capped at what each has LEFT.
		// ut-docs#6648: the cashier may pick ONE leg (refund_leg=<payment id>)
		// or "all" (payment order); absent = payment order. A chosen leg that
		// has less left is refused, never spilled onto another (ADR-0196 D4:
		// never guess). Both refusals sit before fiscal.sign.start: they are
		// checks that can refuse the refund outright. Fail closed on read errors.
		legs, lerr := refundLegsFor(r.Context(), repo, detail, method)
		if lerr != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "refund.error.server", "refund", lerr)
			return
		}
		var originalPayments []map[string]any
		var legRefunds []data.RefundLegRefund
		var booked []*int64 // per entry of originalPayments
		if len(legs) < 2 {
			// 0 or 1 legs: no choice to make, refund_leg is ignored. ut-docs#7591:
			// the one leg can only take back what it has left.
			for _, l := range legs {
				if refundTotal.Minor() > l.Remaining {
					common.LogAndLocalizedError(w, r, http.StatusConflict, "refund.error.payment_exhausted", "refund",
						fmt.Errorf("refund %d exceeds what is left on payment %s (%d)", refundTotal.Minor(), l.PaymentID, l.Remaining))
					return
				}
				originalPayments = append(originalPayments, refundLegEntry(l))
				booked = append(booked, l.Booked)
			}
		} else {
			caps := make([]int64, len(legs))
			for i, l := range legs {
				caps[i] = l.Remaining
			}
			var alloc []int64
			choice := strings.TrimSpace(r.Form.Get("refund_leg"))
			if choice == "" || choice == "all" {
				alloc = allocateRefundAcrossLegs(refundTotal.Minor(), caps)
				var allocated int64
				for _, a := range alloc {
					allocated += a
				}
				if allocated < refundTotal.Minor() {
					common.LogAndLocalizedError(w, r, http.StatusConflict, "refund.error.method_exhausted", "refund",
						fmt.Errorf("refund %d exceeds what is left on the %q payments (%d)", refundTotal.Minor(), method, allocated))
					return
				}
			} else {
				idx := -1
				for i, l := range legs {
					if l.PaymentID == choice {
						idx = i
						break
					}
				}
				if idx < 0 {
					common.LogAndLocalizedError(w, r, http.StatusBadRequest, "refund.error.leg_unknown", "refund",
						fmt.Errorf("refund_leg is not a %q payment of sale %s", method, detail.ID))
					return
				}
				var fits bool
				alloc, fits = allocateRefundToLeg(refundTotal.Minor(), caps, idx)
				if !fits {
					common.LogAndLocalizedError(w, r, http.StatusConflict, "refund.error.leg_exhausted", "refund",
						fmt.Errorf("refund %d exceeds what is left on payment %s (%d)", refundTotal.Minor(), legs[idx].PaymentID, caps[idx]))
					return
				}
			}
			for i, l := range legs {
				if alloc[i] > 0 {
					e := refundLegEntry(l)
					e["refund_amount"] = alloc[i]
					originalPayments = append(originalPayments, e)
					booked = append(booked, l.Booked)
					legRefunds = append(legRefunds, data.RefundLegRefund{OriginalPaymentID: l.PaymentID, Amount: alloc[i]})
				}
			}
		}

		// Payment-provider refund (payment-provider contract): if the refund
		// method belongs to a payment plugin that hooks `payment.<key>.refund`,
		// it gets a BLOCKING call BEFORE the return is recorded — the provider
		// must actually send the money back (e.g. refund the card charge),
		// and a failed provider refund must stop the return. No subscriber =
		// no gate (cash and hook-less methods behave as before).
		//
		// ut-docs#2415: requestID anchors this refund's idempotency identity
		// the same way completeTender's attemptID does for a tender
		// (pos_api.go, ut-docs#1762) — refundAttemptID (the hidden field the
		// GET handler minted for THIS rendered form, above) is stable across
		// the operator re-tapping Refund on the SAME form, and a hash of the
		// actual refund payload is folded in too so a changed amount/line
		// still mints a distinct key even on that same attempt (mirrors
		// ut-docs#1762's own basket-edit-invalidation review finding). A
		// missing refundAttemptID (an old cached page, or a non-browser
		// caller) falls back to requestID="", i.e. the pre-fix fresh-id-
		// per-call behaviour — no regression, just no retry-safety.
		//
		// ut-docs#8141: the quantities picked per original line are part of
		// the key too (refundRequestID). Without them, another line choice at
		// an equal total shared the open leg's key and was silently treated as
		// a re-ask of it; now it is a changed choice, i.e. a new key, and is
		// refused while the first leg is open (ADR-0136 D9.8).
		//
		// Independent review finding (blocker): unlike the tender side,
		// where engine.Reset() clears attemptID the instant a sale commits,
		// refundAttemptID lives entirely in a client-held hidden field —
		// nothing server-side invalidates it once THIS refund completes.
		// The page carries no Cache-Control: no-store, so a bfcache'd back-
		// navigation can resubmit the exact same (stale) form: two
		// SEPARATE, sequentially COMMITTED refunds of the same sale/method/
		// amount would then share one requestID, and the device would
		// replay the FIRST refund's iade fişi evidence for the second — a
		// real double-refund/single-receipt fiscal bug, reproduced against
		// this handler in review. guard.returnedQtyByLine (loaded above,
		// per original sale line) changes the instant ANY refund against
		// this sale commits, so folding it into the hash restores exactly
		// the invalidation Reset() gives the tender side: a genuine retry
		// (nothing committed in between) keeps the same guard snapshot and
		// so the same key; any refund that has since committed shifts the
		// snapshot and mints a fresh key, forcing the device to print its
		// own receipt instead of replaying a stale one.
		refundPayload := map[string]any{
			"method":           method,
			"amount":           refundTotal.Minor(),
			"currency":         detail.Currency,
			"original_sale_id": detail.ID,
			"original_receipt": detail.ReceiptNo,
		}
		// ut-docs#6438 / #6603 / #6648: original_payments, built before the
		// fiscal start above (originalPayments, legRefunds).
		if len(originalPayments) > 0 {
			refundPayload["original_payments"] = originalPayments
		}
		// ut-docs#8141: parsed once; it feeds the key below and the choices kept
		// for the refund screen, so the two cannot diverge. The leg key is not
		// known yet; it is set when the leg is asked.
		choices := refundChoicesFromForm("", detail, method, r.Form)
		var requestID string
		if refundAttemptID != "" {
			// json.Marshal sorts map keys, so this hash is stable regardless
			// of map iteration/insertion order, same as completeTender's own.
			// guard.returnedQtyByLine is included alongside the payload
			// (not merged into it) so it never reaches the plugin/device —
			// it's purely a key-invalidation input, same shape as
			// completeTender's own attemptID+payload split.
			var err error
			if requestID, err = refundRequestID(refundAttemptID, refundPayload, guard.returnedQtyByLine, choices.QtyByLine); err != nil {
				common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "refund.error.server", "refund", err)
				return
			}
		}
		// ut-docs#8965: a full refund on the day of the sale cancels the card
		// payment instead, when the plugin can do that.
		legRepo := data.NewPaymentLegJournalRepo(d.Db)
		asVoid := false
		if confirmed != nil {
			asVoid = strings.HasSuffix(confirmed.leg.RequestID, data.RefundVoidSuffix)
		} else if requestID != "" {
			var verr error
			if asVoid, verr = refundAsVoid(context.WithoutCancel(r.Context()), d, legRepo, detail.ID, method, requestID, legs, legRefunds,
				refundTotal.Minor(), r.Form.Get("refund_way")); verr != nil {
				common.LogAndLocalizedError(w, r, http.StatusServiceUnavailable, "refund.error.journal_unavailable", "refund", verr)
				return
			}
		}
		if asVoid {
			requestID += data.RefundVoidSuffix
			refundPayload["void"] = true
		}
		// ut-docs#8595: what is already booked on each payment. Added after the key
		// above, so a repeat of an open refund keeps its id, also one an older
		// till version asked.
		for i, b := range booked {
			if b != nil {
				originalPayments[i]["refunded_amount"] = *b
			}
		}
		if confirmed != nil && data.RefundLegKey(detail.ID, method, requestID) != confirmed.leg.RequestID &&
			!confirmed.sameRefund(refundTotal.Minor(), detail.Currency, len(legs), strings.TrimSpace(r.Form.Get("refund_leg"))) {
			// Another amount, or no longer clear which payment it was for.
			common.LogAndLocalizedError(w, r, http.StatusConflict, "refund.error.confirmed_changed", "refund", errConfirmedRefundChanged)
			return
		}
		refundCtx := context.WithoutCancel(r.Context())
		// ut-docs#7041 (ADR-0136 Decision 9.8): a provider refund is a journaled
		// leg under refund:<original sale>:<method>:<request id>. A refund with no
		// attempt id gets a minted request id, so it is still recorded, and the
		// plugin is asked under the id closed_refunds names later (ut-docs#8587).
		requestID = cmp.Or(requestID, uuid.NewString())
		legKey := data.RefundLegKey(detail.ID, method, requestID)
		if confirmed != nil {
			legKey = confirmed.leg.RequestID // the sale may have another return since
		}
		wasUnknown := false // this is a repeat of a refund the provider never confirmed
		if cur, ok, lerr := legRepo.Latest(refundCtx, legKey); lerr != nil {
			common.LogAndLocalizedError(w, r, http.StatusServiceUnavailable, "refund.error.journal_unavailable", "refund", lerr)
			return
		} else if confirmed != nil {
			if !data.RefundDecisionOpen(cur) {
				common.LogAndLocalizedError(w, r, http.StatusConflict, "pay.attention.not_resolvable", "refund",
					fmt.Errorf("refund %s is %q, not open any more", legKey, cur.State))
				return
			}
			// Weighed again under the sale's lock: another till's return may have
			// arrived since the manager answered.
			if confirmed.total != nil {
				pic, perr := refundPictureOf(refundCtx, d, cur)
				if perr != nil {
					common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "refund.error.server", "refund", perr)
					return
				}
				if pic.seen(confirmed.total.Minor) != confirmed.total.Seen {
					confirmed.changed = true
					common.LogAndLocalizedError(w, r, http.StatusConflict, "pay.attention.total.changed", "refund", errRefundTotalChanged)
					return
				}
			}
		} else if ok && (cur.State == data.LegWarned || cur.State == data.LegResolved || cur.State == data.LegCaptured) {
			// The provider already refunded this exact refund: never ask it again.
			// captured too (review, ut-docs#7041): AskLeg would let a captured key
			// through, so a re-submit while the first is still recording, or after
			// its warned write failed, would re-send it (9.8: never re-sent).
			key := "refund.error.refunded_not_recorded"
			if cur.State != data.LegWarned {
				key = "refund.error.already_sent" // still recording, or a manager already handled it
				if cur.State == data.LegResolved {
					// Closed after a check at the provider, whose answer the till
					// does not know: never claim that the money went back.
					key = "refund.error.closed_by_manager"
				}
			} else if cur.Reason == data.LegReasonRestart {
				// ut-docs#7398: boot warned a leg it could not settle: the outcome is
				// unknown, so never say the money was refunded.
				key = "refund.error.restart_unconfirmed"
			}
			logMsg := "was already sent back by the provider"
			if key == "refund.error.restart_unconfirmed" {
				logMsg = "has an unknown outcome after a restart"
			}
			common.LogAndLocalizedError(w, r, http.StatusConflict, key, "refund",
				fmt.Errorf("refund %s %s (journal %s): not asked again", legKey, logMsg, cur.State))
			return
		} else if ok {
			wasUnknown = cur.State == data.LegUnknown || cur.State == data.LegAsked
		}
		// ut-docs#7104 (ADR-0136 D9.8): while another refund of this sale is still
		// open (asked, captured, unknown or warned under a different key), refuse
		// this one: the customer may already have been paid back by the open one.
		// Same key = the same refund being repeated, handled above. Runs under
		// refundSaleLocks.lock(detail.ID) (held to the end of this handler), and a
		// till process is the only writer, so check and AskLeg cannot interleave
		// for one sale. Above any method branch: cash and hookless methods are
		// refused too (they write no journal row, so only provider legs block).
		// Placed before the fiscal start so no TSE transaction opens for it.
		open, oerr := legRepo.OpenRefundLegs(refundCtx, detail.ID)
		if oerr != nil {
			common.LogAndLocalizedError(w, r, http.StatusServiceUnavailable, "refund.error.journal_unavailable", "refund", oerr)
			return
		}
		// ut-docs#7047: a captured or warned leg was already sent / is unconfirmed
		// for good: repeating the refund is refused too, so do not suggest it. With
		// several other open legs the most severe one names the text (same pick as
		// the banner, L1).
		// A confirmed refund only records what already happened, whatever else is open.
		if kind, found := refundSevereOpenKind(open, legKey, true); found && confirmed == nil {
			key := "refund.error.other_refund_open"
			switch kind {
			case refundKindSent:
				key = "refund.error.other_refund_sent"
			case refundKindUnconfirmed:
				key = "refund.error.other_refund_unconfirmed"
			}
			common.LogAndLocalizedError(w, r, http.StatusConflict, key, "refund",
				fmt.Errorf("refund of sale %s refused: another refund is still open (%s) (ADR-0136 D9.8, ut-docs#7104)", detail.ID, kind))
			return
		}
		// closed_refunds is added to the payload after the key above, so it never
		// changes a repeat's id. Not readable: not sent.
		closed, cerr := closedRefunds(refundCtx, legRepo, detail.ID, method)
		if cerr != nil {
			common.LogAndLocalizedError(w, r, http.StatusServiceUnavailable, "refund.error.journal_unavailable", "refund", cerr)
			return
		}
		if len(closed) > 0 {
			refundPayload["closed_refunds"] = closed
		}
		// The bound manager approval (ut-docs#7134). Everything that can
		// refuse the refund has run, nothing state-changing has. PIN checked
		// under refundSaleLocks on purpose: the binding covers state only
		// stable under the lock; the lock is already held across the provider
		// call. A cashier without the permission gets the prompt (HTTP 200,
		// also for a lockout, so htmx swaps it); the retry is only honoured
		// if every bound value is unchanged.
		actorID := getSessionUserID(r)
		blockedActorID := ""
		if confirmed != nil { // approved by PIN at the manager's list
			actorID, blockedActorID = confirmed.managerID, confirmed.blockedID
		} else if !authOff {
			locale := httpx.ResolveLocale(w, r)
			hidden := refundApprovalFields(detail, method, r.Form)
			// The summary names the method as the screen does (UX M1); the
			// hidden field and the binding keep the raw id.
			methodName := httpx.MethodLabel(locale, paymentMethodLabels(r.Context(), d, locale), method)
			extras := refundApprovalExtras(detail, guard, refundTotal, legs, legRefunds)
			if asVoid { // a PIN for the cancellation is none for a refund to the card
				extras = append(extras, "void")
			}
			elev, tok := checkOrElevateBound(d, r, approvalBinding("/api/refund", actorID,
				[]string{"refund"}, hidden, extras...), "refund")
			switch elev.Outcome {
			case needsElevation:
				hidden = append(hidden, elevationHiddenField{Name: "approval", Value: tok})
				w.Header().Set("HX-Retarget", "#refund-msg")
				w.Header().Set("HX-Reswap", "innerHTML")
				renderElevationPrompt(w, r, "/api/refund", "#refund-msg",
					fmt.Sprintf(httpx.T(locale, "elevation.summary.refund"),
						httpx.FormatMoneyDisplay(refundTotal.Minor(), locale), detail.ReceiptNo, methodName),
					hidden, elev)
				return // deferred unlock releases the sale lock
			case elevated:
				actorID = elev.ApproverID
				blockedActorID = elev.ActorID
			}
		}

		if err := repo.EnsurePaymentMethod(r.Context(), method); err != nil {
			// Same reasoning as EnsureStockLocation above: generic internal DB
			// failure on the refund path, so the refund-flow key, not
			// pos_api.go's sale-worded pos.toast.tender_failed.
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "refund.error.server", "refund", err)
			return
		}

		// A sale in a three-decimal currency is never refunded through a
		// payment plugin (pluginRefundRefusedForDecimals): refused here,
		// before the fiscal start and before any plugin is asked. Nothing
		// was refunded. A confirmed refund asks no plugin.
		if refused, gateErr := pluginRefundRefusedForDecimals(r.Context(), d, detail.Currency, method); gateErr != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "refund.error.server", "refund", gateErr)
			return
		} else if refused && confirmed == nil {
			common.LogAndLocalizedError(w, r, http.StatusConflict, pluginRefundDecimalsKey, "refund", fmt.Errorf("refund of a %s sale through payment plugin method %q refused: three decimals", detail.Currency, method))
			return
		}

		// fiscal.sign.start (ADR-0077 Decision 1, ut-docs#1519): fires HERE,
		// immediately before the payment.<key>.refund webhook below —
		// mirroring completeTender's ordering (pos_api.go): after every
		// earlier check capable of refusing the refund outright (quantity/
		// discount/service-charge validation above), before the provider
		// webhook. A later cannot-sign refusal (ADR-0146) leaves this start
		// unfinished, the same accepted outcome as a provider decline.
		// Firing any earlier (e.g. right after the ADR-0048 gate, before
		// this request's own line/quantity/discount validation) would start
		// a TSE-side transaction for a refund a plain input mistake was
		// always going to refuse — review finding, ut-docs#1519. The real
		// saleInput isn't built until after the webhook resolves (below), so
		// this carries only what the point actually needs (sale_type,
		// offline) plus whatever SaleID gets minted here, threaded into the
		// real saleInput once it exists so the two dispatches share an id.
		fiscalStartCarrier := &pos.SaleInput{
			SaleType: "return",
			Offline:  formFlagTruthy(r.Form.Get("offline")),
		}
		dispatchFiscalSignStart(r.Context(), d, fiscalStartCarrier)

		// refundDelivered (ADR-0146, ut-docs#3408): whether a
		// payment.<key>.refund subscriber really ran, i.e. whether money has
		// already moved electronically by the time fiscal.sign.ask answers
		// below. Only then can a cannot-sign answer not be refused.
		// ut-docs#6455: a tap entry's refund is bound to the original payment's
		// own PaymentIntent and to the amount core is refunding; with several
		// payments of the method there is no single PaymentIntent, so it is
		// left unbound (the host function then refuses).
		// ut-docs#6784: the dispatch itself runs detached from the client. A real
		// WASM provider call is bound to its ctx (wasm_runtime.go WithTimeout +
		// WithCloseOnContextDone), so a tab closed after the provider has
		// refunded would kill the guest, return "declined" and leave money out
		// with no record. It stays bounded by the plugin's own call timeout
		// (wasm_runtime.go: timeout, paymentGateTimeout floor for refunds).
		if confirmed == nil && tapRefundMainOnly(r.Context(), d, method) {
			// ADR-0198 Amendment 2026-11-23: an additional till never sends a
			// card-tap refund; nothing is sent, nothing was refunded.
			common.LogAndLocalizedError(w, r, http.StatusConflict, "tap.refund.main_only", "refund", errors.New("tap refund refused on an additional till"))
			return
		}
		legEntry := legBase(legKey, method, refundTotal, detail.Currency, "")
		if len(originalPayments) == 1 {
			legEntry.TransactionRef, _ = originalPayments[0]["transaction_ref"].(string)
		}
		tracker := newLegJournalTracker(d)
		// ut-docs#7692: keep what the form asked for once the leg is asked, so
		// reopening the screen can show it. A separate best-effort statement:
		// the AskLeg write stays fail-closed, this one never fails a refund.
		choices.RequestID = legKey
		ask := tracker.hook(legEntry)
		refundCtx = withLegJournal(refundCtx, func(ctx context.Context) error {
			if err := ask(ctx); err != nil {
				return err
			}
			if err := data.NewRefundLegChoicesRepo(d.Db).Save(ctx, choices); err != nil {
				logging.L().Warnf("refund %s: choices not kept for the refund screen: %v (ut-docs#7692)", legKey, err)
			}
			return nil
		})
		if len(originalPayments) == 1 && refundAttemptID != "" {
			pi, _ := originalPayments[0]["transaction_ref"].(string)
			refundCtx = tapRefundContext(refundCtx, d, method, pi, refundTotal.Minor(), detail.Currency, legKey)
		}
		var refundResp json.RawMessage
		var refundDelivered bool
		var blocked error
		if confirmed != nil {
			refundDelivered = true // the money went back already: never ask again
		} else {
			refundResp, refundDelivered, blocked = blockingPaymentEventDispatch(refundCtx, d, method, "refund", requestID, refundPayload)
		}
		if blocked == nil && !refundDelivered && wasUnknown {
			blocked = errRepeatNotAsked // never record a refund nobody confirmed
		}
		if blocked != nil {
			var jerr *paymentJournalError
			if errors.As(blocked, &jerr) {
				// Not recorded, so not asked: nothing was refunded.
				common.LogAndLocalizedError(w, r, http.StatusServiceUnavailable, "refund.error.journal_unavailable", "refund", blocked)
				return
			}
			var refundExit *plugins.HandlerExitError
			if errors.As(blocked, &refundExit) {
				noteHostCredentialDecline(refundCtx, d, method, refundExit.DeclineCode())
			}
			declineKey := refundDeclineKey(blocked, refundDelivered, wasUnknown)
			if declineKey == "refund.error.partial" {
				legEntry.Reason = data.LegReasonRefundPartial
			}
			if declineKey == "refund.error.outcome_unknown" || declineKey == "refund.error.partial" {
				tracker.note(refundCtx, legEntry, data.LegUnknown)
			} else {
				tracker.note(refundCtx, legEntry, data.LegDeclined)
			}
			if declineKey == "refund.error.provider_declined" || declineKey == refundRefusedText || declineKey == "refund.error.currency" || declineKey == refundNotSentText || declineKey == refundVoidNotPossibleText {
				// "Choose another method" and "Refund another way" would pay twice if an earlier refund of
				// this sale did go through. Not known counts as yes.
				if had, herr := legRepo.HadUnconfirmedRefund(refundCtx, detail.ID); had || herr != nil {
					declineKey = "refund.error.declined_earlier_unconfirmed"
				}
			}
			// The refund to the card is offered as a step of its own, never sent
			// from here (ut-docs#8965).
			if asVoid && declineKey == refundVoidNotPossibleText {
				w.Header().Set("X-UT-Refund-Offer", refundWayCard)
			}
			// After the check above: no paper says "not made" when an earlier
			// refund of this sale may have gone through.
			if slip, ok := failedRefundSlip(refundExit, declineKey); ok {
				printFailedRefundAsync(d, failedRefund{ReceiptNo: detail.ReceiptNo, Slip: slip, Amount: refundTotal, TestMode: detail.TestMode,
					Method: httpx.MethodLabel(httpx.DefaultLocale(), paymentMethodLabels(refundCtx, d, httpx.DefaultLocale()), method)})
			}
			// ut-docs#950: `blocked` is a plugin-originated error -- whatever
			// text a third-party payment plugin's payment.<key>.refund hook
			// returned -- so it must never reach the operator verbatim, same
			// policy ut-docs#921 (F2) already established for the sibling
			// payment.<key>.authorize gate in pos_api.go's completeTender
			// (paymentDeclinedError / pos.toast.payment_declined): log the
			// real detail server-side, show a generic localized decline
			// message instead.
			common.LogAndLocalizedError(w, r, http.StatusPaymentRequired, declineKey, "refund", blocked)
			return
		}
		if refundDelivered && confirmed == nil {
			if ref, ok := pluginReportedTransactionRef(refundResp); ok {
				legEntry.TransactionRef = ref
			}
			tracker.captured(refundCtx, legEntry)
		}
		// ut-docs#1788: independent, core-side backstop for Turkey's
		// fiscal-device (ÖKC) refund path — mirrors pos_api.go's
		// completeTender fail-closed check (ut-docs#1779). fiscal.MethodKeyOKC's
		// own doc comment claims "fail-closed by construction, no override
		// path", but that only holds as long as the OKC plugin polices
		// itself: a plugin that exits 0 (approved) above with no
		// `fiscal_device` object -- or an invalid one -- would otherwise let
		// the return complete with zero device evidence (the *iade fişi*).
		// Gates on refundResp's OWN parsed evidence, never on the
		// pickDeviceEvidence accumulator used below to persist it: that
		// accumulator's first-wins rule exists to survive a SECOND payment
		// leg blank-filling, not to certify THIS leg produced anything (the
		// same distinction ut-docs#1779's independent review required on the
		// sale/tender path). A refund only ever has one payment leg (`method`
		// above), so there is no split-refund accumulator-laundering case to
		// reproduce here, but gating on the leg's own response rather than
		// the accumulator keeps this check's reasoning identical to its
		// sale-side sibling rather than accidentally-correct by omission.
		// pickDeviceEvidence also carries its own MethodID check now
		// (ut-docs#1794): a non-OKC `method` can no longer have its response
		// parsed as device evidence at all, closing the fabrication gap this
		// handler's single call below (pickDeviceEvidence(nil, method, ...))
		// used to be exposed to.
		if _, valid := fiscal.ParseDeviceEvidence(refundResp); method == fiscal.MethodKeyOKC && !valid {
			log.Printf("refund rejected: fiscal device %q approved refund with no receipt evidence (ut-docs#1788 fail-closed)", method)
			common.LogAndLocalizedError(w, r, http.StatusPaymentRequired, "refund.error.fiscal_device_no_receipt", "refund", errors.New("fiscal device approved refund with no receipt evidence"))
			return
		}
		// ut-docs#6784: recordCtx keeps the request's values (session, locale)
		// but may drop its cancellation. When a refund hook really moved money
		// (refundDelivered) the whole recording runs detached: a client that
		// disconnects (tab closed, LAN blip) must not leave money out with no
		// return sale and no per-leg row. Cash / hookless methods moved nothing
		// yet, so until fiscal.sign.ask is dispatched a gone client still
		// records nothing (ADR-0146 D1: the cashier hands cash over only after
		// this request succeeds); once a signer has been asked the return is
		// recorded detached too (ut-docs#6910, ADR-0044 D1). pos.CompleteSale
		// is the irreversible step: once it has committed, everything after it
		// runs detached for every method.
		recordCtx := r.Context()
		if refundDelivered {
			recordCtx = context.WithoutCancel(recordCtx)
		}
		// ut-docs#5803: record THIS till's register on the return exactly as the
		// sale path does (pos_api.go completeTender: this till's identity, then
		// EnsureRegister for the ambiguous case; "" stays NULL), otherwise the
		// shift's expected-cash window (sales.register_id = shift register)
		// never sees the cash refund.
		refundRegisterID := tillRegisterIDBestEffort(recordCtx, d)
		if refundRegisterID == "" {
			if regID, rerr := repo.EnsureRegister(recordCtx); rerr == nil {
				refundRegisterID = regID
			}
		}
		// ut-docs#8255: the return belongs to the original sale's customer, so
		// its receipt (and the customer's history) shows them. Best-effort: an
		// error or an erased customer leaves it empty, never fails the refund.
		refundCustomerID := ""
		if cid, cname, cerr := repo.SaleCustomer(recordCtx, detail.ID); cerr == nil && cname != "" {
			refundCustomerID = cid
		}
		saleInput := pos.SaleInput{
			// SaleID carries forward whatever fiscalStartCarrier minted
			// above (empty if fiscal.sign.start has no subscriber) — ADR-0077
			// D1's shared-id requirement between the start and finish
			// dispatches for the same refund.
			SaleID:                 fiscalStartCarrier.SaleID,
			SaleType:               "return",
			CashierID:              actorID,
			RegisterID:             refundRegisterID,
			ActorID:                actorID,
			Currency:               detail.Currency,
			TaxInclusive:           inclusive,
			SaleDiscount:           money.FromMinor(saleDiscount),
			Charges:                charges,
			Lines:                  lines,
			Payments:               refundPayments(method, refundTotal, detail.Currency),
			OriginalSaleID:         detail.ID,
			CustomerID:             refundCustomerID,
			RefundAttemptID:        refundAttemptID,
			Note:                   "refund of " + detail.ReceiptNo,
			AllowNegativeInventory: true, // returns only add stock back
			// ut-docs#1493: mirrors completeTender's (pos_api.go) own
			// offline-flag handling — the till's navigator.onLine-derived
			// offline state, threaded from #offline-flag via the "offline"
			// form field (review finding: unlike index.html, this page
			// carries no #offline-override manual-toggle checkbox, so —
			// deliberately, per this card's non-goals — that toggle does
			// NOT reach this signal; navigator.onLine alone drives it
			// here), so a known-offline refund also gets ADR-0044 D1's
			// known-offline short-circuit instead of burning the full 3s
			// fiscalSignAskBudget on a cloud call already known to fail.
			Offline: formFlagTruthy(r.Form.Get("offline")),
		}
		if len(saleInput.Payments) > 0 && tipAmount > 0 {
			saleInput.Payments[0].TipAmount = money.FromMinor(tipAmount)
			saleInput.Payments[0].TipRecipient = tipRecipient
		}
		if refundDelivered {
			// ut-docs#8596: the provider's own refund slip, kept with the
			// return's payment and printed under its tender line, exactly as
			// a sale's is (same sanitising and cap). Never logged.
			if slip, ok := pluginReportedReceiptText(refundResp); ok && len(saleInput.Payments) == 1 {
				saleInput.Payments[0].ReceiptText = slip
			}
			// Closed atomically with the return (settled row inside CompleteSale's
			// transaction); a key with no row is skipped (ut-docs#7041).
			saleInput.LegRequestIDs = []string{legKey}
			if confirmed != nil {
				saleInput.LegReason = data.LegReasonManagerRefunded
			}
			if hand != nil {
				saleInput.ReturnAudit = handReturnAudit(hand, confirmed, handUnsigned)
				if len(saleInput.Payments) == 1 {
					saleInput.Payments[0].ReceiptText = fmt.Sprintf(httpx.T(httpx.ResolveLocale(w, r), "refund.by_hand.receipt_note"), hand.SlipNo)
				}
			}
		}

		// fiscal.sign.ask (ADR-0044 Decision 1, ut-docs#999/#1405): a refund
		// moves real money and is aufzeichnungspflichtig under KassenSichV
		// exactly like a sale (the same reasoning the ADR-0048 gate above
		// already applies), so it gets a real signing attempt too — not just
		// the gate check. Dispatched here, after the payment-provider refund
		// webhook above has resolved and saleInput is final, mirroring
		// completeTender's own ordering (pos_api.go) exactly: after any
		// payment-provider interaction, before CompleteSale persists. A
		// cannot-sign answer is refused just below when no money has moved
		// yet (ADR-0146); every other failure lands on the
		// proceed-and-declare surface further down, same as a sale's.
		// saleInput.SaleType is already "return" (set above), so
		// buildFiscalSignPayload's SaleType field (contract 1.6.0,
		// ut-docs#1203) lets a signer tell this apart from a sale of the
		// same amount — the exact gap that blocked the first attempt at
		// this dispatch (universal-till PR #594, closed unmerged; see
		// docs/code-reviews/2026-09-03-fiscal-sign-refund-return-dispatch-1405.md).
		if refundBeforeFiscalSignHook != nil {
			refundBeforeFiscalSignHook()
		}
		if err := recordCtx.Err(); err != nil { // ut-docs#6910; no-op when refundDelivered (detached)
			common.LogAndLocalizedError(w, r, http.StatusBadRequest, "refund.error.server", "refund",
				fmt.Errorf("refund refused: client disconnected before fiscal signing: %w", err))
			return
		}
		// A refund the provider paid out already did happen: it is signed in any
		// case, and never cancelled.
		var trial error
		if !refundDelivered {
			trial = checkBeforeSigning(recordCtx, d, saleInput)
		}
		if err := trial; err != nil {
			if errors.Is(err, data.ErrRefundAttemptCommitted) {
				refuseRefundAlreadyRecorded(w, r, detail.ID, refundAttemptID)
				return
			}
			common.LogAndLocalizedError(w, r, http.StatusBadRequest, classifyTenderError(err), "refund", err)
			return
		}
		signRes := dispatchFiscalSignAsk(recordCtx, d, &saleInput, actorID, !refundDelivered)
		if signRes.Asked {
			recordCtx = context.WithoutCancel(recordCtx) // a signer may have signed: record it (ADR-0044 D1)
		}

		// ADR-0146 Decision 1 (ut-docs#3408, amends ADR-0136 Decision 0): a
		// cannot-sign answer is a property of this refund's own data, not an
		// outage, so it is refused like a sale's (ADR-0136) — but only
		// while no money has moved electronically: cash or a method with no
		// payment.<key>.refund subscriber. The cashier hands cash over only
		// after this request succeeds, so a refusal re-collects nothing. A
		// refund a provider already sent back keeps proceed-and-declare
		// below (ADR-0146 Decision 3, ut-docs#3556).
		// A refund made by hand is refused too (ADR-0136 9.10): the claim keeps the sale
		// closed, and the manager records it once the data is corrected.
		if signRes.Outcome == fiscalSignCannotSign && (!refundDelivered || hand != nil) {
			closeFiscalSignJournal(context.WithoutCancel(recordCtx), d, saleInput.SaleID) // nothing signed (ut-docs#7021)
			if hand != nil {
				confirmed.cannotSign = true
			}
			common.LogAndLocalizedError(w, r, http.StatusConflict, "refund.error.fiscal_cannot_sign", "refund",
				errors.New("fiscal signer answered cannot-sign for a refund with no money moved yet (ADR-0146)"))
			return
		}

		if hand != nil {
			// Signing was set up and nothing here can sign any more: refused like a
			// till that was never set up (ADR-0136 9.10). A device reported as
			// failing is the case the manager's override is for.
			gone := signRes.Outcome == fiscalSignNoSigner || signRes.Outcome == fiscalSignNoOpinion
			if gone && !handUnsigned {
				must, err := saleMustBeSigned(recordCtx, d)
				if err != nil || must { // nothing was signed: no open question stays behind
					closeFiscalSignJournal(context.WithoutCancel(recordCtx), d, saleInput.SaleID)
				}
				if err != nil {
					common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "refund.error.server", "refund", err)
					return
				}
				if must {
					confirmed.noSigner = true
					common.LogAndLocalizedError(w, r, http.StatusConflict, "refund.error.fiscal_never_configured", "refund",
						fmt.Errorf("return of a refund made by hand refused: %w", errHandNoSigner))
					return
				}
			}
			saleInput.ReturnAudit.Payload["recorded_unsigned"] = signRes.Outcome.isFailure() || signRes.Outcome == fiscalSignSkippedOffline ||
				(handUnsigned && signRes.Outcome != fiscalSignApproved)
		}

		// ut-docs#7021: the till could not journal the ask, so nothing was
		// asked and no money has moved (a provider refund asks anyway).
		if signRes.Outcome == fiscalSignJournalFailed {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "refund.error.server", "refund",
				fmt.Errorf("refund refused: fiscal sign journal unavailable: %s", signRes.Reason))
			return
		}

		saleID, err := pos.CompleteSale(recordCtx, d.Db, saleInput)
		if err != nil && refundDelivered {
			// The provider already sent the money back: durable, listed record,
			// and a message that says so (never the generic tender toast, which
			// reads like nothing happened and invites a second refund).
			if confirmed == nil { // a confirmed one stays listed as it was
				warnRefundNoReturn(context.WithoutCancel(recordCtx), d, legEntry, err)
			}
			recordFiscalSignedNoSale(context.WithoutCancel(recordCtx), d, saleInput, signRes, actorID, err) // ut-docs#7021
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "refund.error.refunded_not_recorded", "refund", err)
			return
		}
		if errors.Is(err, data.ErrRefundAttemptCommitted) {
			// Last line of defence (the pre-check above makes it unreachable
			// within one till process: it runs under the per-sale lock, so
			// only a second process on the same DB could land here). The
			// return tx rolled back, and no money moved (a hooked method took
			// the refundDelivered path above). This branch runs AFTER the
			// fiscal sign, so a signature can exist for a return that rolled
			// back: keep the signer's answer as "signed, no sale" (ut-docs#7021).
			recordFiscalSignedNoSale(context.WithoutCancel(recordCtx), d, saleInput, signRes, actorID, err)
			refuseRefundAlreadyRecorded(w, r, detail.ID, refundAttemptID)
			return
		}
		if err != nil {
			recordFiscalSignedNoSale(context.WithoutCancel(recordCtx), d, saleInput, signRes, actorID, err) // ut-docs#7021
			// Same underlying call pos_api.go's completeTender wraps --
			// classifyTenderError already maps its failure modes (insufficient
			// stock, underpayment, generic) to a localized key; reuse it
			// rather than reinventing the classification for a refund-created
			// "return" sale going through the identical CompleteSale path.
			common.LogAndLocalizedError(w, r, http.StatusBadRequest, classifyTenderError(err), "refund", err)
			return
		}
		// The return is committed: nothing after this may be lost to a gone
		// client, cash included (ut-docs#6784).
		recordCtx = context.WithoutCancel(recordCtx)
		if signRes.Asked {
			closeFiscalSignJournal(recordCtx, d, saleID) // ut-docs#7021
		}
		// ut-docs#6649: remember what each original leg just got back, so the
		// next refund of this sale nets it. The provider already approved and
		// the return is committed, so a failed write is logged, never unwinds
		// the refund (the method-level fallback still nets it).
		if err := repo.InsertRefundLegRefunds(recordCtx, detail.ID, saleID, legRefunds); err != nil {
			log.Printf("refund %s: recording per-leg refund amounts failed: %v", saleID, err)
		}
		// Same per-completion audit marker completeTender writes for a sale
		// taken during an active TSE-override window (ADR-0048 Decision 3)
		// — the journal must show exactly which money-moving completions
		// (sale AND refund alike) were taken unsigned. Best-effort after
		// the fact, same as completeTender's own: the return is already
		// committed, so a failed marker write is logged, never unwinds it.
		if gate.Decision == fiscal.AllowedWithOverride {
			if auditErr := repo.InsertAudit(recordCtx, nil, actorID, "sale", saleID, "unsigned_override", map[string]any{
				"override_actor":  gate.OverrideActor,
				"override_reason": gate.OverrideReason,
				"override_until":  gate.OverrideUntil.UTC().Format(time.RFC3339),
			}, time.Now().UTC().Format(time.RFC3339), ""); auditErr != nil {
				log.Printf("fiscal gate: unsigned_override audit marker for refund %s failed: %v", saleID, auditErr)
			}
		}
		// The device was failing and no signer said anything else: say so, as for any
		// other gap (receipt, journal, list of unsigned sales). ADR-0136 9.10.
		if handUnsigned && signRes.Outcome != fiscalSignApproved && !signRes.Outcome.isFailure() && signRes.Outcome != fiscalSignSkippedOffline {
			signRes = fiscalSignResult{Outcome: fiscalSignFailedEntry, Reason: "signing device reported as failing; refund made by hand on the card terminal"}
		}
		// fiscal.sign.ask proceed-and-declare (ADR-0044/ADR-0041 Decision E,
		// ut-docs#999/#1405): the refund is already committed — a failed (or
		// known-offline-skipped) signing dispatch is now DECLARED, never
		// unwound, exactly the way completeTender declares a sale's own
		// signing gap. Never re-attempted for a completed refund (ADR-0056,
		// ut-docs#839). Best-effort, log-only on failure, same as the
		// unsigned_override block above.
		if gap, unsigned := unsignedGap(recordCtx, d, signRes); unsigned {
			declareUnsignedFiscalSale(recordCtx, repo, saleID, actorID, gap)
			// A cannot-sign answer is a property of the refund's own data, not a
			// connection fault: no outage banner, no Recover prompt.
			if signRes.Outcome != fiscalSignCannotSign {
				noteFiscalSigningFailed(recordCtx, d)
			}
		}
		// ut-docs#585 (contract v1.1.0): an approved answer that carried the
		// §6 KassenSichV evidence gets it persisted against the refund's own
		// sale row, same as completeTender does for a sale. Evidence is only
		// ever non-nil on approved.
		if signRes.Outcome == fiscalSignApproved {
			recordFiscalTSEEvidence(recordCtx, repo, saleID, actorID, signRes.Evidence)
			recordFiscalReceiptEvidence(recordCtx, repo, saleID, actorID, signRes.Receipt)
		}
		// A fiscal DEVICE's refund slip (Turkey's ÖKC iade fişi), when the
		// refund's payment leg went through a device plugin: persisted
		// against the return's own sale row, same as completeTender does
		// for a sale (fiscal_device_hook.go).
		recordFiscalDeviceEvidence(recordCtx, d, repo, saleID, actorID, pickDeviceEvidence(nil, method, refundResp))
		// Mirror the restock to inventory connectors (best-effort, non-blocking).
		publishStockAdjustedForSale(recordCtx, d, saleInput)
		// The cloud link's live view (ADR-0117 §4/§8, ut-docs#2894): a
		// refund is a completed "return" sale like any other, so it gets
		// the same summary frame the tender path sends — refund:true and a
		// negative total_minor (cloudLinkSaleOf's own sign flip). Best-
		// effort: a failed re-read of the just-committed return only skips
		// the frame, never the refund itself.
		if refundDetail, ok, err := repo.GetSaleDetailByID(recordCtx, saleID); err == nil && ok {
			publishCloudLinkSale(d, refundDetail, "")
		}
		// A replica's refund is a journaled sale like any other (ADR-0011
		// D3) — nudge the push loop the same way a tender does (ut-docs#404,
		// ADR-0036) so the primary hears about the restock in seconds, not
		// the next 30s tick. On a main till it is the `stock` nudge to its
		// linked tills instead (ADR-0114 §2), so it is never gated.
		d.RequestSyncPush()
		newReceipt, _, _, _, _ := repo.SaleTotals(recordCtx, saleID)
		refundAuditPayload := map[string]any{"original": detail.ReceiptNo, "amount": refundTotal.Minor(), "method": method}
		if confirmed != nil {
			refundAuditPayload["confirmed_by_manager"] = true // the provider was not asked again
		}
		refundAuditAt := time.Now().UTC().Format(time.RFC3339)
		if blockedActorID != "" {
			_ = repo.InsertAuditElevated(recordCtx, nil, actorID, blockedActorID, "sale", newReceipt, "refund",
				refundAuditPayload, refundAuditAt, "")
		} else {
			_ = repo.InsertAudit(recordCtx, nil, actorID, "sale", newReceipt, "refund",
				refundAuditPayload, refundAuditAt, "")
		}
		printReceiptAsync(d, newReceipt, actorID, "")
		// Invoiced sale? A credit note follows automatically (G31).
		maybeIssueCreditNote(recordCtx, d, newReceipt, detail.ID, actorID)
		w.Header().Set("HX-Redirect", "/journal/"+newReceipt)
		w.WriteHeader(http.StatusOK)
	})
}

// blockingPaymentEventDispatch publishes `payment.<key>.<suffix>`
// for the method's owning payment plugin and BLOCKS on the result: (nil,
// nil) when the method has no payment entry, or its plugin never declared
// the hook (cash stays cash), the plugin's raw response when it approves,
// and a non-nil error when it declines, when it declares the hook but has
// no live subscriber (not loaded — ut-docs#3633), OR the payment-entries
// lookup itself failed (ut-docs#2278) — the caller must treat any of these
// as a decline and stop
// the sale/refund (fail closed), never as "nothing to report", since on a
// lookup failure this gate can no longer tell whether the method WOULD have
// been vetoed. The response is what lets a gate read back plugin-reported
// data (e.g. a reader-captured tip amount) alongside the approve/decline
// verdict.
//
// requestID, when non-empty, is used as the published event's id instead of
// a freshly minted one (ut-docs#1762). The tender authorize gate
// (pos_api.go's completeTender) passes a stable per-tender-attempt id so a
// retried tender (the operator re-tapping Pay after a decline/timeout on
// the SAME basket) asks the plugin the SAME question — letting a
// fiscal-device or payment-gateway plugin recognise the repeat and answer
// once, instead of charging/printing again. The refund gate (POST
// /api/refund above) does the same (ut-docs#2415) with a per-refund-attempt
// id, invalidated by any refund of the same sale that has since committed.
// An empty requestID (the refund gate's own fallback when the request
// carries no usable refund_attempt_id) mints a fresh id per call — the
// original behaviour, and the shape every non-attempt-scoped caller (e.g.
// this file's own tests) still wants.
//
// ut-docs#1566: the former err-only wrapper blockingPaymentEvent was
// deleted here — both gates had already moved to the response-returning
// forms, leaving it with zero production callers. ut-docs#2415 later
// deleted its own thin requestID="" wrapper, blockingPaymentEventWithResponse,
// for the identical reason once the refund gate started calling this
// function directly; payment_event_test.go now calls this function
// directly too, passing requestID="".
//
// ut-docs#6653: its last thin wrapper, blockingPaymentEventWithResponseAndID,
// was deleted once the reversal send moved to sendLegReversal, which calls
// this function directly; the tests call it directly too.
//
// It also returns whether the event was actually delivered to a
// subscriber. The tender path needs that distinction (ADR-0136 Decision 2, ut-docs#3309):
// only a leg whose payment.<key>.authorize really reached a plugin can
// have captured money that a refused cannot-sign tender must reverse — a
// hookless/cash leg, or a post-settle-only plugin with no authorize hook,
// took nothing at tender, so firing a reversal refund for it would send
// back money that was never taken.
func blockingPaymentEventDispatch(ctx context.Context, d *common.Deps, method, suffix, requestID string, payload map[string]any) (json.RawMessage, bool, error) {
	entries, err := data.NewPluginRepo(d.Db).ListPaymentEntries(ctx)
	if err != nil {
		// ut-docs#2278: fail closed. Both callers already treat a non-nil
		// error here as a decline (the refund gate's `blocked != nil` check,
		// the tender-authorize gate's `if err != nil`) — before this fix,
		// a genuine DB error was folded into the same (nil, nil) return as
		// "no entry configured," silently skipping the plugin veto entirely.
		// ListPaymentEntries already wraps its own error with "list payment
		// entries: ..." — naming the method and this gate here instead of
		// re-wrapping the identical phrase avoids a doubled-up message.
		return nil, false, fmt.Errorf("payment gate: payment-entries lookup for %q: %w", method, err)
	}
	if len(entries) == 0 {
		return nil, false, nil
	}
	for _, e := range entries {
		if e.EntryKey != method || e.TriggerEvent == "" {
			continue
		}
		event := strings.TrimSuffix(e.TriggerEvent, ".requested") + "." + suffix
		bus := plugins.SharedBus(d.Db)
		if !bus.HasSubscribers(event) {
			// ut-docs#3633: "no subscriber" means "nothing to check" only
			// for a genuinely hook-less method (a post-settle-only plugin
			// such as qrpay, which never declared payment.<key>.<suffix>).
			// A plugin that DECLARES the hook but has no live subscription
			// — its module failed to load (install_state='broken', #368),
			// the wasm runtime isn't running, or a Sync is mid-resubscribe
			// — expects to be asked and cannot be: proceeding would
			// complete the sale (and print the receipt) on a card tender
			// that never authorized. Fail closed, and treat a failed
			// lookup the same way (#2278's rule for this gate).
			declared, err := data.NewPluginRepo(d.Db).HasActiveHook(ctx, e.PluginID, event)
			if err != nil {
				return nil, false, fmt.Errorf("payment gate: hook lookup for %q: %w", event, err)
			}
			if declared {
				return nil, false, fmt.Errorf("payment gate: plugin %s declares %s but is not loaded", e.PluginID, event)
			}
			return nil, false, nil
		}
		// ut-docs#6653 (ADR-0136 Decision 8): an authorize leg is journaled
		// before the plugin hears of it, and a leg that cannot be recorded is
		// never asked (fail closed). Here, past the subscriber lookup, so a
		// cash or hookless leg writes nothing.
		// ut-docs#7041: a refund leg is journaled the same way.
		if suffix == "authorize" || suffix == "refund" {
			if err := askLegJournal(ctx, method); err != nil {
				return nil, false, err
			}
		}
		payload["plugin_id"] = e.PluginID
		if suffix == "authorize" && requestID != "" {
			// The cashier's Cancel needs to know which authorize is running
			// (card_cancel.go); removed when this dispatch returns.
			active := activeCardAuth{Method: method}
			active.ReaderRef, _ = payload["reader_id"].(string)
			active.Currency, _ = payload["currency"].(string)
			active.Amount, _ = payload["amount"].(int64)
			active.Tip, _ = payload["tip"].(int64)
			defer noteAuthorizeActive(requestID, active)()
		}
		// ADR-0260: an app-connected shop's short-lived token rides on this one
		// call only, added to a copy at the last moment (never journaled).
		// An app shop without a token is declined here, never sent to the
		// plugin (which would use an old stored key).
		var credErr error
		if payload, credErr = withHostCredential(ctx, d, method, suffix, payload); credErr != nil {
			return nil, true, credErr
		}
		if requestID == "" {
			resp, err := bus.PublishAuthorize(ctx, event, payload)
			if err != nil {
				return nil, true, err
			}
			return resp, true, nil
		}
		resp, err := bus.PublishAuthorizeWithID(ctx, requestID, event, payload)
		if err != nil {
			return nil, true, err
		}
		return resp, true, nil
	}
	return nil, false, nil
}

// computeRefundTotal mirrors the engine's total math so the refund payment
// covers the return exactly (CompleteSale enforces coverage). charges is
// the (already-prorated, ut-docs#243/#1216) share of each of the original
// sale's charges this refund is returning, each at its own tax basis
// (refundCharges) — the same list the return's pos.SaleInput carries, so
// the demanded payment and CompleteSale's own ChargesTax cannot disagree.
// Ordering mirrors pos.CompleteSale's own computeSaleTotals exactly (internal/pos/sales.go): the discount reduces
// subtotal BEFORE the charge is added (a sale discount never eats into the
// service charge), and the charge's own tax is folded into `tax` the same
// way a line's tax is -- exclusive adds it on top, inclusive keeps it
// embedded in the charge amount already counted in `total`.
func computeRefundTotal(lines []pos.SaleLineInput, saleDiscount money.Money, charges []pos.ChargeInput, inclusive bool) money.Money {
	var subtotal, tax money.Money
	for _, l := range lines {
		net := pos.AmountForQuantity(l.UnitPrice, l.Qty).Sub(l.LineDiscount)
		t, _ := pos.ComputeTaxBasisPoints(net, l.TaxRateBasisPoints, inclusive)
		subtotal = subtotal.Add(net)
		tax = tax.Add(t)
	}
	tax = tax.Add(pos.ChargesTax(charges, pos.ChargeTaxLinesFromSale(lines), inclusive))
	total := subtotal.Sub(saleDiscount).Add(pos.SumCharges(charges))
	if !inclusive {
		total = total.Add(tax)
	}
	if total.IsNegative() {
		return 0
	}
	return total
}

// refundPayments builds the refund's payment row. ut-docs#1561: the
// fungible-pool discount clamp above (ut-docs#1531) can land a partial
// request's own refundTotal at EXACTLY zero even though the refund itself is
// legitimate (e.g. a heavily-discounted line's later installments, once
// earlier requests already gave back the bulk of the discount) — that case
// is a stock-only return with nothing to tender, so it gets no payment row
// at all, matching pos.netPayments' own zero-total/zero-payments allowance.
// Every nonzero refundTotal still gets exactly one payment row, unchanged
// from before this card.
func refundPayments(method string, refundTotal money.Money, currency string) []pos.PaymentInput {
	if refundTotal.IsZero() {
		return nil
	}
	return []pos.PaymentInput{{MethodID: method, Amount: refundTotal, Currency: currency}}
}

// refundServiceCharges is the refund charge list for a sale with no
// itemized charge rows (pre-ADR-0062): one prorated service_charge item,
// taxed at the original sale's persisted basis, or none when nothing of the
// charge is refunded (a zero charge is not a charge — same rule as
// pos.BuildCharges).
func refundServiceCharges(amount int64, taxBasisBP int) []pos.ChargeInput {
	if amount <= 0 {
		return nil
	}
	return []pos.ChargeInput{{
		Key:        pos.ServiceChargeKey,
		Amount:     money.FromMinor(amount),
		TaxBasisBP: taxBasisBP,
		Base:       pos.ChargeBaseNetLines,
	}}
}

// refundLeg is one payment of the original sale that a refund of `method` can
// go back to: same method, has a provider reference (ut-docs#6648).
type refundLeg struct {
	PaymentID  string
	TraceID    string
	TerminalID string
	MaskedPAN  string
	PaidAt     string // as stored
	Amount     int64  // minor units (DB boundary; netRefundLegCaps works in int64)
	TipAmount  int64
	Remaining  int64
	Booked     *int64 // refunded on this payment so far; nil: not known per payment
}

// refundLegsFor returns the sale's legs of method in payment order with what
// each has left. GET and POST both use it so the screen never offers what the
// POST refuses (ut-docs#6648). With no legs it does no reads; a single leg is
// netted like several (ut-docs#7591), so its Remaining is what it has left.
func refundLegsFor(ctx context.Context, repo *data.POSRepo, detail data.SaleDetail, method string) ([]refundLeg, error) {
	var legs []refundLeg
	ofMethod := 0 // payments of method, with a provider reference or not
	for _, op := range detail.Payments {
		if op.Method == method {
			ofMethod++
		}
		if op.Method == method && op.TraceID != "" {
			legs = append(legs, refundLeg{
				PaymentID: op.ID, TraceID: op.TraceID, TerminalID: op.TerminalID,
				MaskedPAN: op.MaskedPAN, PaidAt: op.PaidAt,
				Amount: op.Amount, TipAmount: op.TipAmount, Remaining: op.Amount,
			})
		}
	}
	if len(legs) == 0 {
		return legs, nil
	}
	recordedByLeg, lerr := repo.RefundedByLeg(ctx, detail.ID)
	methodRefunded, merr := repo.RefundedByMethod(ctx, detail.ID, method)
	if lerr != nil || merr != nil {
		return nil, errors.Join(lerr, merr)
	}
	amounts := make([]int64, len(legs))
	recorded := make([]int64, len(legs))
	var recordedSum int64
	for i, l := range legs {
		amounts[i] = l.Amount
		recorded[i] = recordedByLeg[l.PaymentID]
		recordedSum += recorded[i]
	}
	for i := range legs {
		switch {
		case methodRefunded == 0 || ofMethod == 1:
			legs[i].Booked = &methodRefunded
		case methodRefunded == recordedSum:
			legs[i].Booked = &recorded[i]
		}
	}
	unrecorded := methodRefunded - recordedSum
	if unrecorded < 0 {
		unrecorded = 0
	}
	for i, c := range netRefundLegCaps(amounts, recorded, unrecorded) {
		legs[i].Remaining = c
	}
	return legs, nil
}

// refundLegEntry is the original_payments map the plugin gets for one leg.
func refundLegEntry(l refundLeg) map[string]any {
	entry := map[string]any{
		"transaction_ref": l.TraceID,
		"amount":          l.Amount,
		"tip_amount":      l.TipAmount,
	}
	// ut-docs#6566: the reader this leg was paid on, straight from the payment
	// row: a reader removed or offline since never blocks a refund.
	if l.TerminalID != "" {
		entry["reader_id"] = l.TerminalID
	}
	return entry
}

// allocateRefundToLeg puts the whole refund on leg i, or reports it does not fit.
func allocateRefundToLeg(total int64, caps []int64, i int) ([]int64, bool) {
	out := make([]int64, len(caps))
	out[i] = total
	return out, total <= caps[i]
}

// allocateRefundAcrossLegs splits a refund total over the original legs in
// payment order, each capped at its own amount (ut-docs#6603). Any remainder
// beyond the legs' sum is left unallocated rather than guessed onto a leg.
func allocateRefundAcrossLegs(total int64, caps []int64) []int64 {
	out := make([]int64, len(caps))
	for i, c := range caps {
		a := total
		if a > c {
			a = c
		}
		if a < 0 {
			a = 0
		}
		out[i] = a
		total -= a
	}
	return out
}

// netRefundLegCaps is each leg's amount minus what earlier refunds already
// sent back to it (recorded per leg), then minus `unrecorded`: refunds made
// before per-leg records existed, taken from the legs in payment order
// (ut-docs#6649). Never negative.
func netRefundLegCaps(amounts, recorded []int64, unrecorded int64) []int64 {
	out := make([]int64, len(amounts))
	for i, a := range amounts {
		rem := a
		if i < len(recorded) {
			rem -= recorded[i]
		}
		if rem < 0 {
			rem = 0
		}
		out[i] = rem
	}
	for i := range out {
		if unrecorded <= 0 {
			break
		}
		take := unrecorded
		if take > out[i] {
			take = out[i]
		}
		out[i] -= take
		unrecorded -= take
	}
	return out
}

// Decline codes a payment plugin may print on a refund answer (ut-docs#6647).
const (
	declineCodeRefundPartial        = "refund_partial"
	declineCodeRefundOutcomeUnknown = "refund_outcome_unknown"
)

// refundBeforeFiscalSignHook (tests only, ut-docs#6910) runs immediately
// before the pre-ask recordCtx.Err() check, so a test can make the client
// leave at exactly that instant.
var refundBeforeFiscalSignHook func()

// refundPrefill is what the refund screen shows for a sale's open refund
// (ut-docs#7692). Notice: "" (none), "prefilled" or "unmatched" (the open refund
// could not be reconstructed; Amount/Method name it).
type refundPrefill struct {
	Notice, MethodID, Leg string
	// Text is the unmatched notice, amount and method each isolated in <bdi>
	// so they cannot reorder inside RTL text (printfBDI takes one argument).
	Text template.HTML
}

// openRefundPrefill reads the choices kept for the open refund leg and, when
// they still fit this sale's form, sets each line's Prefill in place. It
// changes nothing and answers "unmatched" when the row is missing or unreadable,
// the method or a line id is unknown, a quantity exceeds what is left, or the
// chosen payment is not on the form (ut-docs#7692).
func openRefundPrefill(ctx context.Context, d *common.Deps, detail data.SaleDetail, lines []refundLineView, groups []refundLegGroup, methods []string, o data.LegEntry, locale string) refundPrefill {
	unmatched := func() refundPrefill {
		label := httpx.MethodLabel(locale, paymentMethodLabels(ctx, d, locale), o.MethodID)
		bdi := func(v string) any { return "<bdi>" + template.HTMLEscapeString(v) + "</bdi>" }
		return refundPrefill{Notice: "unmatched", Text: template.HTML(fmt.Sprintf(
			template.HTMLEscapeString(httpx.T(locale, "refund.notice.open_refund_unmatched")),
			bdi(httpx.FormatMoneyDisplay(o.AmountMinor, locale)), bdi(label)))}
	}
	c, ok, err := data.NewRefundLegChoicesRepo(d.Db).Get(ctx, o.RequestID)
	if err != nil || !ok || !slices.Contains(methods, c.MethodID) {
		if err != nil {
			logging.L().Warnf("refund screen: choices of %s unreadable: %v (ut-docs#7692)", o.RequestID, err)
		}
		return unmatched()
	}
	ids := map[string]bool{}
	for _, l := range detail.Lines {
		ids[l.ID] = true
	}
	for id := range c.QtyByLine {
		if !ids[id] {
			return unmatched()
		}
	}
	qty := make([]float64, len(lines))
	for i, l := range lines {
		if l.Index < 0 || l.Index >= len(detail.Lines) {
			return unmatched()
		}
		qty[i] = c.QtyByLine[detail.Lines[l.Index].ID]
		if qty[i] > l.Remaining+1e-9 {
			return unmatched()
		}
	}
	leg := ""
	for _, g := range groups {
		if g.Method != c.MethodID {
			continue
		}
		// "" and "all" allocate the same (same key); the radio group has "all".
		leg = cmp.Or(c.RefundLeg, "all")
		if leg != "all" && !slices.ContainsFunc(g.Legs, func(l refundLegView) bool { return l.ID == leg }) {
			return unmatched()
		}
	}
	for i := range lines {
		lines[i].Prefill = qty[i]
	}
	return refundPrefill{Notice: "prefilled", MethodID: c.MethodID, Leg: leg}
}

// saleMethods lists the distinct payment methods of a sale, in payment order.
func saleMethods(detail data.SaleDetail) []string {
	var out []string
	for _, p := range detail.Payments {
		if !slices.Contains(out, p.Method) {
			out = append(out, p.Method)
		}
	}
	return out
}

// refundDefaultMethod is the method a refund of the sale starts on: the
// sale's one method, cash when nothing was paid, and "" when it was paid by
// several methods (the till cannot know which part comes back, so it asks).
func refundDefaultMethod(detail data.SaleDetail) string {
	switch m := saleMethods(detail); len(m) {
	case 0:
		return "cash"
	case 1:
		return m[0]
	}
	return ""
}

// refundOnlyOpenLeg is the one payment of method that still has money left,
// "" when there is no payment choice or more than one such payment.
func refundOnlyOpenLeg(groups []refundLegGroup, method string) string {
	id := ""
	for _, g := range groups {
		if g.Method != method {
			continue
		}
		for _, l := range g.Legs {
			if l.Remaining.Minor() <= 0 {
				continue
			}
			if id != "" {
				return ""
			}
			id = l.ID
		}
	}
	return id
}

// refundCashWarnMethods names the sale's methods for the cash warning line,
// "" when cash is one of them (or nothing was paid): cash is then not a
// change of method.
func refundCashWarnMethods(detail data.SaleDetail, locale string, labels map[string]string) string {
	m := saleMethods(detail)
	if len(m) == 0 || slices.Contains(m, "cash") {
		return ""
	}
	names := make([]string, len(m))
	for i, id := range m {
		names[i] = httpx.MethodLabel(locale, labels, id)
	}
	return strings.Join(names, ", ")
}

// refundChoiceLabels are the names in the refund's method list: the tender
// screen's, so the plain Card is named for another card machine beside a
// connected terminal. Returns a copy; the sale's own texts keep labels.
func refundChoiceLabels(ctx context.Context, d *common.Deps, labels map[string]string, locale string) map[string]string {
	key := plainCardChoiceName(ctx, d)
	if key != plainCardOtherDeviceName {
		return labels
	}
	out := maps.Clone(labels)
	out[data.PaymentMethodCard] = httpx.T(locale, key)
	return out
}

// refundRecordOnlyMethods lists the sale's non-cash methods whose refund asks
// no provider (the built-in record-only methods, or an entry whose plugin is
// gone or declares no refund hook), for a sale that was paid through a
// provider: one of its payments carries a provider reference, or one of its
// methods does ask a provider. nil when the sale has no such method, and on a
// read error (the screen then shows no warning; the refund itself is unchanged).
func refundRecordOnlyMethods(ctx context.Context, d *common.Deps, detail data.SaleDetail) map[string]bool {
	pr := data.NewPluginRepo(d.Db)
	entries, err := pr.ListPaymentEntries(ctx)
	if err != nil {
		logging.L().Warnf("refund screen: payment entries unreadable: %v", err)
		return nil
	}
	asksProvider := func(method string) bool {
		for _, e := range entries {
			if e.EntryKey != method || e.TriggerEvent == "" {
				continue
			}
			// Same event name the refund dispatch builds (blockingPaymentEventDispatch).
			event := strings.TrimSuffix(e.TriggerEvent, ".requested") + ".refund"
			if plugins.SharedBus(d.Db).HasSubscribers(event) {
				return true
			}
			declared, herr := pr.HasActiveHook(ctx, e.PluginID, event)
			return herr == nil && declared
		}
		return false
	}
	providerPaid := false
	out := map[string]bool{}
	for _, p := range detail.Payments {
		if p.TraceID != "" {
			providerPaid = true
		}
		if p.Method == "cash" || out[p.Method] {
			continue
		}
		if asksProvider(p.Method) {
			providerPaid = true
		} else {
			out[p.Method] = true
		}
	}
	if !providerPaid || len(out) == 0 {
		return nil
	}
	return out
}

// refundRequestID is the refund's idempotency identity: the client's attempt
// id plus a digest of the payload, the sale's already-returned quantities and
// the picked quantity per original line (ut-docs#8141). Both maps are only
// key-invalidation inputs, so they stay out of payload and never reach the
// plugin or device. json.Marshal sorts map keys and renders floats in their
// shortest form, so "1", "1.0" and " 1 " (parsed upstream) key alike.
func refundRequestID(attemptID string, payload map[string]any, returned, lines map[string]float64) (string, error) {
	if lines == nil {
		lines = map[string]float64{}
	}
	digestInput := struct {
		Payload  map[string]any     `json:"payload"`
		Returned map[string]float64 `json:"returned_qty_by_line"`
		Lines    map[string]float64 `json:"refund_qty_by_line"`
	}{payload, returned, lines}
	digestBytes, err := json.Marshal(digestInput)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(digestBytes)
	return fmt.Sprintf("%s:%x", attemptID, digest[:8]), nil
}

// refundChoicesFromForm is what the submitted refund form asked for, keyed by
// original sale line id (ut-docs#7692). Only quantities already accepted by
// refundLinesFromForm reach it; anything unparsable or <= 0 is skipped.
func refundChoicesFromForm(legKey string, detail data.SaleDetail, method string, form url.Values) data.RefundLegChoices {
	c := data.RefundLegChoices{RequestID: legKey, SaleID: detail.ID, MethodID: method,
		RefundLeg: strings.TrimSpace(form.Get("refund_leg")), QtyByLine: map[string]float64{}}
	for i, l := range detail.Lines {
		q, err := strconv.ParseFloat(strings.TrimSpace(form.Get("qty_"+strconv.Itoa(i))), 64)
		if err == nil && q > 0 && !math.IsNaN(q) && !math.IsInf(q, 0) {
			c.QtyByLine[l.ID] = q
		}
	}
	return c
}

// refundNoticeFromQuery returns the one notice the refund page may show after
// a refused resubmit (ut-docs#7846); anything else is "" and never reflected.
func refundNoticeFromQuery(r *http.Request) string {
	if r.URL.Query().Get("notice") == "already_refunded" {
		return "already_refunded"
	}
	return ""
}

// refundLinesForQuery narrows the starting quantities to one line when the
// sale page's "Refund this line" button sent ?line=N: that line keeps its full
// remaining quantity, every other line starts at 0. A missing or bad value
// changes nothing (every line starts at its remaining quantity).
func refundLinesForQuery(r *http.Request, lines []refundLineView) []refundLineView {
	n, err := strconv.Atoi(r.URL.Query().Get("line"))
	if err != nil || n < 0 || n >= len(lines) {
		return lines
	}
	for i := range lines {
		if i != n {
			lines[i].Prefill = 0
		}
	}
	return lines
}

// refundSevereOpenKind returns the most severe kind ("sent" > "unconfirmed" >
// "") over the open legs whose request id is not skip (when hasSkip), and whether any such
// leg exists. Both the banner and the 409 text use it, so with several open
// legs (legacy rows) they name the same leg whatever its age (ut-docs#7047 L1).
func refundSevereOpenKind(open []data.LegEntry, skip string, hasSkip bool) (kind string, found bool) {
	rank := map[string]int{"": 0, refundKindUnconfirmed: 1, refundKindSent: 2}
	for _, o := range open {
		if hasSkip && o.RequestID == skip {
			continue
		}
		found = true
		if k := refundOpenLegKind(o); rank[k] > rank[kind] {
			kind = k
		}
	}
	return kind, found
}

// refundOpenBanner picks the banner for the most severe open refund leg
// (ut-docs#7047, ADR-0136 D9.8). "" = none: asked/unknown keep the 7692 prefill
// notice, settled/resolved legs are not open.
func refundOpenBanner(open []data.LegEntry) string {
	k, _ := refundSevereOpenKind(open, "", false)
	return k
}

// refundOpenRow is one earlier refund that blocks this sale, for a cashier who
// has to call a manager.
type refundOpenRow struct {
	Text, NoteKey string
}

func refundOpenRows(ctx context.Context, d *common.Deps, locale string, open []data.LegEntry) []refundOpenRow {
	labels := paymentMethodLabels(ctx, d, locale)
	rows := make([]refundOpenRow, 0, len(open))
	for _, e := range open {
		row := refundOpenRow{Text: fmt.Sprintf(httpx.T(locale, "refund.notice.open_row"), legAmount(e, locale), httpx.MethodLabel(locale, labels, e.MethodID), httpx.FormatDateTime(e.At.Local(), locale))}
		switch {
		case e.Facts.Partial:
			row.NoteKey = "refund.notice.open_row_partial"
		case data.IsUndecidedRefund(e) && e.Facts.Confirmed:
			row.NoteKey = "refund.notice.open_row_confirmed"
		case data.IsUndecidedRefund(e):
			row.NoteKey = "refund.notice.open_row_undecided"
		case refundDecisionOf(e) == refundDecisionNotRefunded:
			row.NoteKey = "refund.notice.open_row_elsewhere"
		case e.State == data.LegResolved:
			row.NoteKey = "refund.notice.open_row_unrecorded"
		}
		rows = append(rows, row)
	}
	return rows
}

const (
	refundKindSent        = "sent"
	refundKindUnconfirmed = "unconfirmed"
)

// refundOpenLegKind classifies one open leg, shared by the banner and the 409
// text so they cannot drift: "sent" (captured, or warned refund_no_return),
// "unconfirmed" (warned for any other reason, or closed by an older till without
// saying what happened), "" (asked/unknown/other). Any other closed one that is
// still open here went back to the customer, so it is "sent".
func refundOpenLegKind(o data.LegEntry) string {
	switch {
	case o.State == data.LegCaptured, o.State == data.LegWarned && o.Reason == data.LegReasonRefundNoReturn:
		return refundKindSent
	case o.State == data.LegResolved && (o.Facts.Confirmed || !data.IsUndecidedRefund(o)):
		return refundKindSent
	case o.State == data.LegWarned, data.IsUndecidedRefund(o):
		return refundKindUnconfirmed
	}
	return ""
}
