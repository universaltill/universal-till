package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/universaltill/universal-till/internal/money"
)

// Per-(business date, till) sales rollup reads for the cloud sales-aggregate
// upload (ut-docs#2535; ADR-0111 §1). internal/cloudsync turns
// these into the wire DTO; the SQL lives here (repository pattern).
//
// Conventions shared by every method below:
//   - business date = sales.local_date, the same local-calendar-day column
//     EndOfDay/dateRangeSummary windows on (ut-docs#869/#1342), so a day's
//     rollup covers exactly the Z-report's sales. A voided sale belongs to
//     the day it was VOIDED (COALESCE(voided_local_date, local_date)), the
//     same rule as EODReport.CancelCount.
//   - till key = sales.till_id when non-empty (a replica's journaled sale,
//     ADR-0011 D3), else register_id, else selfTill — the caller's own
//     identity for sales that carry neither (tillKeyExpr).
//   - "net sales" = SUM(sales.total) over completed sale-type sales — the
//     same figure busyBuckets (Sales-trend hour/weekday charts) and
//     EODReport.Gross sum. Returns are NOT subtracted inside a bucket; they
//     travel as refund counts (and net out in by_payment_method, which
//     mirrors EODMethod In − Out).
//   - no-sale drawer opens (ut-docs#2558) come from no_sale_events, keyed
//     by the same business-date and till rules (noSaleTillKeyExpr).
//   - baskets cleared before payment (ut-docs#4721) come from cleared_baskets
//     under the same rules (clearedBasketTillKeyExpr); they are never part
//     of net sales.

// CloudStaffBreakdownKey is the shop-wide setting (ADR-0111 §4, ut-docs#2557)
// that adds the per-staff-ID by_cashier breakdown to the sales aggregates a
// till uploads. Default off: only the exact value "true" enables it.
const CloudStaffBreakdownKey = "reports.cloud_staff_breakdown"

// tillKeyExpr resolves a sale's rollup till key; its one '?' is selfTill.
const tillKeyExpr = `COALESCE(NULLIF(s.till_id, ''), NULLIF(s.register_id, ''), ?)`

// SalesAggregateKey is one (business date, till) that has sales (or no-sale
// drawer opens, or cleared baskets) to roll up.
type SalesAggregateKey struct {
	BusinessDate string
	TillID       string
}

// SalesAggregateHour is one local-hour bucket of completed sale-type sales.
type SalesAggregateHour struct {
	Hour  int
	Net   money.Money
	Count int
}

// SalesAggregatePayment is one payment method's net takings for the day,
// mirroring EODMethod (In − Out: amount − change_given, sales minus
// returns — so it INCLUDES tips, exactly like EODMethod.In) plus the
// method's tips (EODTip). ExpectedCash is a cash-type method's (payment_methods.type
// = 'cash', ut-docs#5804) takings net of
// change and refunds, MINUS cash tips — the Z-report's CashSales, not
// expected drawer cash (no float, no adjustments, no tips); the wire name
// expected_cash_minor is a shipped contract. Zero for any non-cash method.
type SalesAggregatePayment struct {
	Method       string
	Amount       money.Money
	Tips         money.Money
	ExpectedCash money.Money
}

// SalesAggregateItem is one item's sold quantity for the day (completed
// sale-type sales only, like ArticleSalesForDay). A variant line rolls up
// under its parent item. TopModifierID is the most frequently selected
// modifier option on that item's lines ("" when none; ties break on the
// lower option id so the payload is deterministic).
type SalesAggregateItem struct {
	ItemID        string
	Qty           float64
	TopModifierID string
	// Net is the VAT-inclusive value of the item's sale lines minus its refund
	// lines (ut-docs#7947), after line discounts only, the rule of
	// SalesAggregateStaff.Net. An item only refunded that day has a bucket
	// with Qty 0 and a negative Net.
	Net money.Money
}

// SalesAggregateCashier is one cashier's (sales.cashier_id — an id, never a
// name) figures for the day. Net/Count/ItemQty cover completed sale-type
// sales; Refunds counts completed returns, Voids voided sales (on their
// void day), Discounts discounted sales, NoSaleOpens the cashier's no-sale
// drawer opens (no_sale_events.actor_id, ut-docs#2558) — a cashier whose
// only activity was opening the drawer still gets a bucket.
type SalesAggregateCashier struct {
	StaffID     string
	Net         money.Money
	Count       int
	ItemQty     float64
	Refunds     int
	Voids       int
	Discounts   int
	NoSaleOpens int
}

// SalesAggregate is one (business date, till) rollup. Cashiers is nil
// unless the caller asked for it (the per-shop reports.cloud_staff_breakdown
// toggle, ADR-0111 §4).
type SalesAggregate struct {
	Hourly   []SalesAggregateHour
	Payments []SalesAggregatePayment
	Items    []SalesAggregateItem
	Cashiers []SalesAggregateCashier
	// Staff is the by_staff breakdown (ut-docs#7954, ADR-0249): who did the
	// lines, by name; independent of the by_cashier switch.
	Staff         []SalesAggregateStaff
	RefundCount   int
	VoidCount     int
	DiscountCount int
	NoSaleCount   int
	// ClearedBasketCount / ClearedBasketTotal: baskets cleared with New sale
	// before payment on this (day, till), and their summed totals.
	ClearedBasketCount int
	ClearedBasketTotal money.Money
}

// discountedSaleExpr is true for a sale carrying any discount: a whole-sale
// discount (sales.discount_total) or any sale_discounts row (the canonical
// ledger, which also records every per-line discount).
const discountedSaleExpr = `(s.discount_total > 0 OR EXISTS (SELECT 1 FROM sale_discounts sd WHERE sd.sale_id = s.id AND sd.amount > 0))`

// voidDayExpr is the day a voided sale is counted on (EODReport.CancelCount).
const voidDayExpr = `COALESCE(s.voided_local_date, s.local_date)`

// SalesAggregateKeys lists every (business date, till) in [from, to]
// (YYYY-MM-DD, inclusive) that has a completed sale, a void, a no-sale
// drawer open or a cleared basket, ordered by date then till.
func (r *POSRepo) SalesAggregateKeys(ctx context.Context, from, to, selfTill string) ([]SalesAggregateKey, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT d, t FROM (
  SELECT s.local_date AS d, `+tillKeyExpr+` AS t
  FROM sales s
  WHERE s.status = 'completed' AND s.local_date BETWEEN date(?) AND date(?)
  UNION
  SELECT `+voidDayExpr+` AS d, `+tillKeyExpr+` AS t
  FROM sales s
  WHERE s.status = 'voided' AND `+voidDayExpr+` BETWEEN date(?) AND date(?)
  UNION
  SELECT e.local_date AS d, `+noSaleTillKeyExpr+` AS t
  FROM no_sale_events e
  WHERE e.local_date BETWEEN date(?) AND date(?)
  UNION
  SELECT c.local_date AS d, `+clearedBasketTillKeyExpr+` AS t
  FROM cleared_baskets c
  WHERE c.local_date BETWEEN date(?) AND date(?)
)
ORDER BY d, t`, selfTill, from, to, selfTill, from, to, selfTill, from, to, selfTill, from, to)
	if err != nil {
		return nil, fmt.Errorf("sales aggregate keys: %w", err)
	}
	defer rows.Close()
	var out []SalesAggregateKey
	for rows.Next() {
		var k SalesAggregateKey
		if err := rows.Scan(&k.BusinessDate, &k.TillID); err != nil {
			return nil, fmt.Errorf("scan sales aggregate key: %w", err)
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// SalesAggregateFingerprint is one SalesAggregateKeys key with a digest of
// the source rows its rollup reads (ut-docs#2559).
type SalesAggregateFingerprint struct {
	SalesAggregateKey
	Fingerprint string
}

// SalesAggregateFingerprints lists the same (business date, till) keys as
// SalesAggregateKeys, in the same order, each with a fingerprint of its
// source rows, in one query: completed sales (count, Σ total, latest
// created_at, returns), voids on their void day (count, latest voided_at),
// no-sale drawer opens (count, latest created_at) and cleared baskets (count,
// Σ total, latest created_at; ut-docs#4721). A late-journaled sale, a void,
// a late no-sale open, a late cleared basket or a deleted sale moves it. Payments,
// lines, modifiers and discounts are written only together with their sale,
// so the sale count covers them; the uploader's once-a-day salt bounds
// anything this misses to a day.
func (r *POSRepo) SalesAggregateFingerprints(ctx context.Context, from, to, selfTill string) ([]SalesAggregateFingerprint, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT d, t, kind, n, amount, latest, returns FROM (
  SELECT s.local_date AS d, `+tillKeyExpr+` AS t, 'c' AS kind, COUNT(*) AS n,
    COALESCE(SUM(s.total), 0) AS amount, COALESCE(MAX(s.created_at), '') AS latest,
    COALESCE(SUM(CASE WHEN s.sale_type = 'return' THEN 1 ELSE 0 END), 0) AS returns
  FROM sales s
  WHERE s.status = 'completed' AND s.local_date BETWEEN date(?) AND date(?)
  GROUP BY d, t
  UNION ALL
  SELECT `+voidDayExpr+` AS d, `+tillKeyExpr+` AS t, 'v', COUNT(*), 0, COALESCE(MAX(s.voided_at), ''), 0
  FROM sales s
  WHERE s.status = 'voided' AND `+voidDayExpr+` BETWEEN date(?) AND date(?)
  GROUP BY d, t
  UNION ALL
  SELECT e.local_date AS d, `+noSaleTillKeyExpr+` AS t, 'n', COUNT(*), 0, COALESCE(MAX(e.created_at), ''), 0
  FROM no_sale_events e
  WHERE e.local_date BETWEEN date(?) AND date(?)
  GROUP BY d, t
  UNION ALL
  SELECT c.local_date AS d, `+clearedBasketTillKeyExpr+` AS t, 'k', COUNT(*), COALESCE(SUM(c.total_minor), 0), COALESCE(MAX(c.created_at), ''), 0
  FROM cleared_baskets c
  WHERE c.local_date BETWEEN date(?) AND date(?)
  GROUP BY d, t
)
ORDER BY d, t, kind`, selfTill, from, to, selfTill, from, to, selfTill, from, to, selfTill, from, to)
	if err != nil {
		return nil, fmt.Errorf("sales aggregate fingerprints: %w", err)
	}
	defer rows.Close()
	var out []SalesAggregateFingerprint
	for rows.Next() {
		var k SalesAggregateKey
		var kind, latest string
		var n, amount, returns int64
		if err := rows.Scan(&k.BusinessDate, &k.TillID, &kind, &n, &amount, &latest, &returns); err != nil {
			return nil, fmt.Errorf("scan sales aggregate fingerprint: %w", err)
		}
		part := fmt.Sprintf("%s:%d:%d:%s:%d;", kind, n, amount, latest, returns)
		if last := len(out) - 1; last >= 0 && out[last].SalesAggregateKey == k {
			out[last].Fingerprint += part
			continue
		}
		out = append(out, SalesAggregateFingerprint{SalesAggregateKey: k, Fingerprint: part})
	}
	return out, rows.Err()
}

// SalesAggregateForTill reads one (business date, till) rollup. Every slice
// is ordered deterministically (hour; method; item id; staff id) so the
// caller's content hash only moves when the figures do.
func (r *POSRepo) SalesAggregateForTill(ctx context.Context, day, tillID, selfTill string, withCashiers bool) (SalesAggregate, error) {
	var agg SalesAggregate
	// Completed sales on this (day, till): the scope every figure but voids uses.
	scope := `s.status = 'completed' AND s.local_date = date(?) AND ` + tillKeyExpr + ` = ?`
	args := []any{day, selfTill, tillID}

	// Hourly: local hour of created_at (no business-day-start shift — the
	// rollup's day is the calendar local_date, so its hours are too).
	rows, err := r.db.QueryContext(ctx, `
SELECT CAST(strftime('%H', s.created_at, 'localtime') AS INTEGER) AS h, COALESCE(SUM(s.total), 0), COUNT(*)
FROM sales s
WHERE s.sale_type = 'sale' AND `+scope+`
GROUP BY h ORDER BY h`, args...)
	if err != nil {
		return agg, fmt.Errorf("sales aggregate hourly: %w", err)
	}
	for rows.Next() {
		var h SalesAggregateHour
		var net int64
		if err := rows.Scan(&h.Hour, &net, &h.Count); err != nil {
			rows.Close()
			return agg, fmt.Errorf("scan sales aggregate hour: %w", err)
		}
		h.Net = money.FromMinor(net)
		agg.Hourly = append(agg.Hourly, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return agg, err
	}

	cash, err := r.CashMethodIDs(ctx)
	if err != nil {
		return agg, fmt.Errorf("sales aggregate cash methods: %w", err)
	}
	// Payment methods: EODMethod's In − Out and EODTip's tip sum, one pass.
	rows, err = r.db.QueryContext(ctx, `
SELECT p.method_id,
  `+tenderInSQL+`
  - `+tenderOutSQL+`,
  COALESCE(SUM(CASE WHEN s.sale_type = 'return' THEN -p.tip_amount ELSE p.tip_amount END), 0)
FROM payments p
JOIN sales s ON s.id = p.sale_id
WHERE `+scope+`
GROUP BY p.method_id ORDER BY p.method_id`, args...)
	if err != nil {
		return agg, fmt.Errorf("sales aggregate payments: %w", err)
	}
	for rows.Next() {
		var p SalesAggregatePayment
		var amount, tips int64
		if err := rows.Scan(&p.Method, &amount, &tips); err != nil {
			rows.Close()
			return agg, fmt.Errorf("scan sales aggregate payment: %w", err)
		}
		p.Amount, p.Tips = money.FromMinor(amount), money.FromMinor(tips)
		if cash[p.Method] {
			// The Z-report's drawer figure (CashReconciliation.CashSales,
			// ut-docs#1046): cash tips held out — they travel in Tips.
			// Opening float and pay-ins/outs are shift data, not included.
			p.ExpectedCash = p.Amount.Sub(p.Tips)
		}
		agg.Payments = append(agg.Payments, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return agg, err
	}

	// Items: sold quantity per parent item (variant lines roll up; refunded
	// units are not subtracted), and the value of its sale lines minus its
	// refund lines.
	rows, err = r.db.QueryContext(ctx, `
SELECT COALESCE(sl.item_id, iv.item_id, '') AS item,
  COALESCE(SUM(CASE WHEN s.sale_type = 'sale' THEN sl.quantity ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN s.sale_type = 'sale' THEN sl.total_after_tax ELSE -sl.total_after_tax END), 0)
FROM sale_lines sl
JOIN sales s ON s.id = sl.sale_id
LEFT JOIN item_variants iv ON iv.id = sl.variant_id
WHERE s.sale_type IN ('sale', 'return') AND `+scope+`
GROUP BY item ORDER BY item`, args...)
	if err != nil {
		return agg, fmt.Errorf("sales aggregate items: %w", err)
	}
	idx := map[string]int{}
	for rows.Next() {
		var it SalesAggregateItem
		var net int64
		if err := rows.Scan(&it.ItemID, &it.Qty, &net); err != nil {
			rows.Close()
			return agg, fmt.Errorf("scan sales aggregate item: %w", err)
		}
		it.Net = money.FromMinor(net)
		idx[it.ItemID] = len(agg.Items)
		agg.Items = append(agg.Items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return agg, err
	}

	// Top modifier option per item: ordered so the first row seen per item
	// is its most-selected option (lowest option id on a tie).
	rows, err = r.db.QueryContext(ctx, `
SELECT COALESCE(sl.item_id, iv.item_id, '') AS item, m.option_id, COUNT(*) AS n
FROM sale_line_modifiers m
JOIN sale_lines sl ON sl.id = m.sale_line_id
JOIN sales s ON s.id = sl.sale_id
LEFT JOIN item_variants iv ON iv.id = sl.variant_id
WHERE m.option_id IS NOT NULL AND m.option_id != '' AND s.sale_type = 'sale' AND `+scope+`
GROUP BY item, m.option_id
ORDER BY item, n DESC, m.option_id`, args...)
	if err != nil {
		return agg, fmt.Errorf("sales aggregate modifiers: %w", err)
	}
	for rows.Next() {
		var item, option string
		var n int
		if err := rows.Scan(&item, &option, &n); err != nil {
			rows.Close()
			return agg, fmt.Errorf("scan sales aggregate modifier: %w", err)
		}
		if i, ok := idx[item]; ok && agg.Items[i].TopModifierID == "" {
			agg.Items[i].TopModifierID = option
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return agg, err
	}

	// Top-level counts: refunds and discounted sales over the completed
	// scope; voids on their void day (EODReport.CancelCount's rule).
	err = r.db.QueryRowContext(ctx, `
SELECT
  COALESCE(SUM(CASE WHEN s.sale_type = 'return' THEN 1 END), 0),
  COALESCE(SUM(CASE WHEN s.sale_type = 'sale' AND `+discountedSaleExpr+` THEN 1 END), 0)
FROM sales s
WHERE `+scope, args...).Scan(&agg.RefundCount, &agg.DiscountCount)
	if err != nil {
		return agg, fmt.Errorf("sales aggregate counts: %w", err)
	}
	err = r.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM sales s
WHERE s.status = 'voided' AND `+voidDayExpr+` = date(?) AND `+tillKeyExpr+` = ?`,
		day, selfTill, tillID).Scan(&agg.VoidCount)
	if err != nil {
		return agg, fmt.Errorf("sales aggregate voids: %w", err)
	}
	noSale, err := r.NoSaleOpensForTill(ctx, day, tillID, selfTill)
	if err != nil {
		return agg, err
	}
	agg.NoSaleCount = noSale.Total
	agg.ClearedBasketCount, agg.ClearedBasketTotal, err = r.ClearedBasketsForTill(ctx, day, tillID, selfTill)
	if err != nil {
		return agg, err
	}

	if agg.Staff, err = r.salesAggregateStaff(ctx, day, tillID, selfTill); err != nil {
		return agg, err
	}
	if withCashiers {
		cashiers, err := r.salesAggregateCashiers(ctx, day, tillID, selfTill)
		if err != nil {
			return agg, err
		}
		agg.Cashiers = mergeNoSaleOpens(cashiers, noSale.ByActor)
	}
	return agg, nil
}

// SalesAggregateStaff is one staff member's lines for the day (ADR-0249): the
// person the sale line says did the work, not the login that rang it up.
type SalesAggregateStaff struct {
	StaffID string
	Name    string
	// Net is the VAT-inclusive total of the person's sale lines minus their
	// refund lines, after line discounts only: a whole-basket (sale-level)
	// discount is not apportioned to lines, so it is NOT deducted here and
	// the staff nets can add up to more than the day's net sales.
	Net      money.Money
	Qty      float64 // quantity sold minus quantity refunded
	Lines    int     // sale lines (refund lines are not counted)
	Refunded money.Money
}

// salesAggregateStaff rolls the day's completed sale and refund lines up by
// the staff each line carries. Lines with nobody are left out (they are in the
// hourly and payment totals). The name is the one on the lines, so a renamed
// person shows under one of their names (the alphabetically last).
func (r *POSRepo) salesAggregateStaff(ctx context.Context, day, tillID, selfTill string) ([]SalesAggregateStaff, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT sl.staff_id, MAX(sl.staff_name),
  COALESCE(SUM(CASE WHEN s.sale_type = 'sale' THEN sl.total_after_tax ELSE -sl.total_after_tax END), 0),
  COALESCE(SUM(CASE WHEN s.sale_type = 'sale' THEN sl.quantity ELSE -sl.quantity END), 0),
  COALESCE(SUM(CASE WHEN s.sale_type = 'sale' THEN 1 ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN s.sale_type = 'return' THEN sl.total_after_tax ELSE 0 END), 0)
FROM sale_lines sl
JOIN sales s ON s.id = sl.sale_id
WHERE s.status = 'completed' AND s.local_date = date(?) AND `+tillKeyExpr+` = ?
  AND s.sale_type IN ('sale', 'return') AND COALESCE(sl.staff_id, '') != ''
GROUP BY sl.staff_id ORDER BY sl.staff_id`, day, selfTill, tillID)
	if err != nil {
		return nil, fmt.Errorf("sales aggregate staff: %w", err)
	}
	defer rows.Close()
	out := []SalesAggregateStaff{}
	for rows.Next() {
		var st SalesAggregateStaff
		var net, refunded int64
		if err := rows.Scan(&st.StaffID, &st.Name, &net, &st.Qty, &st.Lines, &refunded); err != nil {
			return nil, fmt.Errorf("scan sales aggregate staff: %w", err)
		}
		st.Net, st.Refunded = money.FromMinor(net), money.FromMinor(refunded)
		out = append(out, st)
	}
	return out, rows.Err()
}

// mergeNoSaleOpens sets each cashier's NoSaleOpens and appends a bucket for
// every actor who only opened the drawer, keeping the staff-id order.
func mergeNoSaleOpens(cashiers []SalesAggregateCashier, byActor map[string]int) []SalesAggregateCashier {
	seen := make(map[string]bool, len(cashiers))
	for i := range cashiers {
		cashiers[i].NoSaleOpens = byActor[cashiers[i].StaffID]
		seen[cashiers[i].StaffID] = true
	}
	added := false
	for actor, n := range byActor {
		if !seen[actor] {
			cashiers = append(cashiers, SalesAggregateCashier{StaffID: actor, NoSaleOpens: n})
			added = true
		}
	}
	if added {
		sort.Slice(cashiers, func(i, j int) bool { return cashiers[i].StaffID < cashiers[j].StaffID })
	}
	return cashiers
}

// salesAggregateCashiers is the by_cashier breakdown: ids only — the users
// table is never joined, so no name can leak into the upload.
func (r *POSRepo) salesAggregateCashiers(ctx context.Context, day, tillID, selfTill string) ([]SalesAggregateCashier, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT COALESCE(s.cashier_id, '') AS staff,
  COALESCE(SUM(CASE WHEN s.status = 'completed' AND s.local_date = date(?) AND s.sale_type = 'sale' THEN s.total END), 0),
  COALESCE(SUM(CASE WHEN s.status = 'completed' AND s.local_date = date(?) AND s.sale_type = 'sale' THEN 1 END), 0),
  COALESCE(SUM(CASE WHEN s.status = 'completed' AND s.local_date = date(?) AND s.sale_type = 'sale'
                    THEN (SELECT COALESCE(SUM(sl.quantity), 0) FROM sale_lines sl WHERE sl.sale_id = s.id) END), 0),
  COALESCE(SUM(CASE WHEN s.status = 'completed' AND s.local_date = date(?) AND s.sale_type = 'return' THEN 1 END), 0),
  COALESCE(SUM(CASE WHEN s.status = 'voided' AND `+voidDayExpr+` = date(?) THEN 1 END), 0),
  COALESCE(SUM(CASE WHEN s.status = 'completed' AND s.local_date = date(?) AND s.sale_type = 'sale' AND `+discountedSaleExpr+` THEN 1 END), 0)
FROM sales s
WHERE `+tillKeyExpr+` = ?
  AND ((s.status = 'completed' AND s.local_date = date(?)) OR (s.status = 'voided' AND `+voidDayExpr+` = date(?)))
GROUP BY staff ORDER BY staff`,
		day, day, day, day, day, day, selfTill, tillID, day, day)
	if err != nil {
		return nil, fmt.Errorf("sales aggregate cashiers: %w", err)
	}
	defer rows.Close()
	out := []SalesAggregateCashier{}
	for rows.Next() {
		var c SalesAggregateCashier
		var net int64
		if err := rows.Scan(&c.StaffID, &net, &c.Count, &c.ItemQty, &c.Refunds, &c.Voids, &c.Discounts); err != nil {
			return nil, fmt.Errorf("scan sales aggregate cashier: %w", err)
		}
		c.Net = money.FromMinor(net)
		out = append(out, c)
	}
	return out, rows.Err()
}

// SalesForTaxBandsForTill is SalesForTaxBands scoped to one (business date,
// till) — the same header/lines/voucher-issue/payment reads, so the caller
// bands a till's day with exactly the Z-report's per-sale math
// (pos.EODTaxBandsFromSales). With a single till the result equals
// SalesForTaxBands(day, day).
func (r *POSRepo) SalesForTaxBandsForTill(ctx context.Context, day, tillID, selfTill string) ([]EODTaxBandSale, error) {
	return r.salesForTaxBandsWhere(ctx,
		`s.local_date = date(?) AND `+tillKeyExpr+` = ?`, day, selfTill, tillID)
}

// SalesAggregateUploadHash returns the content hash of the last rollup the
// cloud accepted for (businessDate, tillID); ok is false when none was.
func (r *POSRepo) SalesAggregateUploadHash(ctx context.Context, businessDate, tillID string) (string, bool, error) {
	var h string
	err := r.db.QueryRowContext(ctx,
		`SELECT content_hash FROM sales_aggregate_uploads WHERE business_date = ? AND till_id = ?`,
		businessDate, tillID).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("sales aggregate upload hash: %w", err)
	}
	return h, true, nil
}

// SalesAggregateLedgerRow is what the ledger holds for one accepted rollup:
// the sent body's hash and the source fingerprint it was built from (""
// when unknown).
type SalesAggregateLedgerRow struct {
	Hash        string
	Fingerprint string
}

// SalesAggregateUploads reads every ledger row in [from, to] (YYYY-MM-DD,
// inclusive), in one query.
func (r *POSRepo) SalesAggregateUploads(ctx context.Context, from, to string) (map[SalesAggregateKey]SalesAggregateLedgerRow, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT business_date, till_id, content_hash, source_fingerprint FROM sales_aggregate_uploads WHERE business_date BETWEEN ? AND ?`, from, to)
	if err != nil {
		return nil, fmt.Errorf("sales aggregate uploads: %w", err)
	}
	defer rows.Close()
	out := map[SalesAggregateKey]SalesAggregateLedgerRow{}
	for rows.Next() {
		var k SalesAggregateKey
		var row SalesAggregateLedgerRow
		if err := rows.Scan(&k.BusinessDate, &k.TillID, &row.Hash, &row.Fingerprint); err != nil {
			return nil, fmt.Errorf("scan sales aggregate upload: %w", err)
		}
		out[k] = row
	}
	return out, rows.Err()
}

// RecordSalesAggregateUpload upserts the ledger row for a rollup the cloud
// accepted (HTTP 200) — call it only after a successful upload.
// fingerprint is the source fingerprint read before the rollup was built.
func (r *POSRepo) RecordSalesAggregateUpload(ctx context.Context, businessDate, tillID, hash, fingerprint string, at time.Time) error {
	_, err := r.db.ExecContext(ctx, `
INSERT INTO sales_aggregate_uploads (business_date, till_id, content_hash, source_fingerprint, uploaded_at)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT (business_date, till_id) DO UPDATE SET content_hash = excluded.content_hash,
  source_fingerprint = excluded.source_fingerprint, uploaded_at = excluded.uploaded_at`,
		businessDate, tillID, hash, fingerprint, at.UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("record sales aggregate upload: %w", err)
	}
	return nil
}

// SetSalesAggregateFingerprint stamps the source fingerprint on an existing
// ledger row whose rebuilt rollup matched the hash the cloud already holds —
// nothing was sent, so content_hash and uploaded_at stay as they are.
func (r *POSRepo) SetSalesAggregateFingerprint(ctx context.Context, businessDate, tillID, fingerprint string) error {
	_, err := r.db.ExecContext(ctx,
		`UPDATE sales_aggregate_uploads SET source_fingerprint = ? WHERE business_date = ? AND till_id = ?`,
		fingerprint, businessDate, tillID)
	if err != nil {
		return fmt.Errorf("set sales aggregate fingerprint: %w", err)
	}
	return nil
}

// PruneSalesAggregateUploads deletes ledger rows for business dates before
// `before` (YYYY-MM-DD, exclusive) and returns how many went.
func (r *POSRepo) PruneSalesAggregateUploads(ctx context.Context, before string) (int64, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM sales_aggregate_uploads WHERE business_date < ?`, before)
	if err != nil {
		return 0, fmt.Errorf("prune sales aggregate uploads: %w", err)
	}
	return res.RowsAffected()
}

// ResetSalesAggregateUploads forgets every daily rollup this till uploaded
// (ut-docs#5127): after the till moves into another shop, the days are owed
// to the new shop, so they upload again under it. The cloud replaces a day
// rather than adding to it, so a re-send never double-counts.
func (r *POSRepo) ResetSalesAggregateUploads(ctx context.Context) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM sales_aggregate_uploads`); err != nil {
		return fmt.Errorf("reset sales aggregate uploads: %w", err)
	}
	return nil
}

// HasTradingHistory reports whether this till has any sale (live or
// archived) or any archived close report (ut-docs#5127): such a till must
// never silently re-pair as a new device, which would leave that history
// behind in its old shop.
func (r *POSRepo) HasTradingHistory(ctx context.Context) (bool, error) {
	var has bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sales)
		OR EXISTS (SELECT 1 FROM sales_archive)
		OR EXISTS (SELECT 1 FROM report_archive)`).Scan(&has)
	if err != nil {
		return false, fmt.Errorf("check trading history: %w", err)
	}
	return has, nil
}
