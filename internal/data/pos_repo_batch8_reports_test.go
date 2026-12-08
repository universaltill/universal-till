package data

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// Coverage batch 8: the owner-intelligence/report group in POSRepo —
// SalesByDay, SlowItems, DeadStock, SalesForTaxWindow, MarginByItem,
// DayTotal, SeasonalUpcoming, SalesByWeekday/SalesByHour (busyBuckets), and
// ItemDailySellRates. Real DB, real migrations, exact minor-unit assertions.

// b8OpenDB opens a fresh migrated DB in a temp dir.
func b8OpenDB(t *testing.T, name string) *db.DB {
	t.Helper()
	d, err := db.Open(testsupport.MigratedDBFile(t, name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

// b8At renders a time in the RFC3339 format production writes to created_at.
func b8At(tm time.Time) string { return tm.UTC().Format("2006-01-02T15:04:05Z") }

// b8ExpectedDay computes the SalesByDay grouping key for tm directly via
// SQLite's own date(...,'localtime',hh,mm) modifiers — the same
// production query uses (pos_repo.go's SalesByDay) — rather than a Go
// .UTC().Format(...) literal, so the assertion holds in every host
// timezone, not just the one the test happened to be written under
// (independent review finding, ut-docs#559: a hardcoded expected date
// only holds for host UTC offsets in roughly [-19:30, +2:30), and one
// pre-existing test in this file computed its expectation via .UTC()
// even though the query it exercises now groups by local time). Mirrors
// the ctrlSlot control-query idiom TestPOSRepo_SalesByWeekdayAndHour_
// BucketsLocalTime already uses below.
func b8ExpectedDay(t *testing.T, d *db.DB, tm time.Time, hh, mm int) string {
	t.Helper()
	var day string
	if err := d.DB.QueryRow(`SELECT date(?, 'localtime', ?, ?)`,
		b8At(tm), fmt.Sprintf("%d hours", -hh), fmt.Sprintf("%d minutes", -mm)).Scan(&day); err != nil {
		t.Fatalf("control day query: %v", err)
	}
	return day
}

// b8Sale inserts a sale row. subtotal mirrors total (discounts irrelevant
// here). local_date is set via date(?, 'localtime') on the same createdAt
// literal, exactly as InsertSale does in production (ut-docs#1342) — this
// helper bypasses that method, so any caller whose query now filters on
// local_date (dateRangeSummary/EndOfDay, via eod_zreport_local_day_869_test.go)
// needs it populated; every other caller ignores the column, so setting it
// unconditionally here is neutral for them.
func b8Sale(t *testing.T, d *db.DB, id, createdAt, status, saleType string, taxTotal, total int64) {
	t.Helper()
	mustExec(t, d, `INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at, local_date)
VALUES (?, ?, ?, ?, 'GBP', ?, 0, ?, ?, ?, date(?, 'localtime'))`, id, "R-"+id, status, saleType, total, taxTotal, total, createdAt, createdAt)
}

// b8Discount inserts a sale_discounts row — the canonical discount ledger
// (both the whole-sale discount, reason "sale_discount", lineID "", and a
// per-line discount, reason "line_discount", lineID set — InsertSaleDiscountsBatch,
// internal/pos/sales.go). type/value are irrelevant to DiscountsByWindow
// (which sums amount only) so both are fixed at a representative "fixed".
func b8Discount(t *testing.T, d *db.DB, id, saleID, lineID, reason string, amount int64) {
	t.Helper()
	var lid any
	if lineID != "" {
		lid = lineID
	}
	mustExec(t, d, `INSERT INTO sale_discounts (id, sale_id, line_id, type, value, amount, reason) VALUES (?, ?, ?, 'fixed', ?, ?, ?)`,
		id, saleID, lid, amount, amount, reason)
}

// b8Line inserts a sale line. Exactly one of itemID/variantID must be
// non-empty (schema CHECK); the empty one persists as NULL.
func b8Line(t *testing.T, d *db.DB, saleID string, lineNo int, itemID, variantID, name string, qty float64, rateBP, taxAmt, before, after int64) {
	t.Helper()
	var iid, vid any
	if itemID != "" {
		iid = itemID
	}
	if variantID != "" {
		vid = variantID
	}
	mustExec(t, d, `INSERT INTO sale_lines (id, sale_id, line_no, item_id, variant_id, name_snapshot, quantity, unit_price, line_discount, tax_rate_bp, tax_amount, total_before_tax, total_after_tax)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?)`,
		fmt.Sprintf("%s-l%d", saleID, lineNo), saleID, lineNo, iid, vid, name, qty, after, rateBP, taxAmt, before, after)
}

func b8Item(t *testing.T, d *db.DB, id string, basePrice int64, costPrice any, active int) {
	t.Helper()
	mustExec(t, d, `INSERT INTO items (id, sku, name, base_price, cost_price, is_active) VALUES (?, ?, ?, ?, ?, ?)`,
		id, "SKU-"+id, "Name "+id, basePrice, costPrice, active)
}

func b8Stock(t *testing.T, d *db.DB, invID, itemID, locID string, qty float64) {
	t.Helper()
	mustExec(t, d, `INSERT INTO inventory (id, item_id, location_id, quantity) VALUES (?, ?, ?, ?)`,
		invID, itemID, locID, qty)
}

func TestPOSRepo_SalesByDay_AggregatesFiltersOrders(t *testing.T) {
	d := b8OpenDB(t, "salesbyday.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	tNew := time.Now().Add(-2 * time.Hour)
	tOld := time.Now().Add(-72 * time.Hour)
	dayNew := b8ExpectedDay(t, d, tNew, 0, 0) // hh=mm=0: query groups by local-midnight date
	dayOld := b8ExpectedDay(t, d, tOld, 0, 0)

	// Two completed sales on the recent day: totals 1000+250, tax 100+25.
	b8Sale(t, d, "s1", b8At(tNew), "completed", "sale", 100, 1000)
	b8Sale(t, d, "s2", b8At(tNew), "completed", "sale", 25, 250)
	// One on the older day.
	b8Sale(t, d, "s3", b8At(tOld), "completed", "sale", 70, 700)
	// Voided same day: must not count.
	b8Sale(t, d, "s4", b8At(tNew), "voided", "sale", 999, 9999)
	// Outside the 7-day window: must not appear.
	b8Sale(t, d, "s5", b8At(time.Now().Add(-9*24*time.Hour)), "completed", "sale", 0, 55555)

	rows, err := repo.SalesByDay(ctx, winFrom(7), winTo(), 0, 0)
	if err != nil {
		t.Fatalf("SalesByDay: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 day buckets, got %d: %+v", len(rows), rows)
	}
	// Ordered day DESC: newest first.
	if rows[0].Day != dayNew || rows[1].Day != dayOld {
		t.Fatalf("wrong day order: got [%s, %s], want [%s, %s]", rows[0].Day, rows[1].Day, dayNew, dayOld)
	}
	if rows[0].Count != 2 || rows[0].Total != 1250 || rows[0].TaxTotal != 125 {
		t.Fatalf("new day = %+v, want count 2 total 1250 tax 125", rows[0])
	}
	if rows[1].Count != 1 || rows[1].Total != 700 || rows[1].TaxTotal != 70 {
		t.Fatalf("old day = %+v, want count 1 total 700 tax 70", rows[1])
	}
}

// TestPOSRepo_DiscountsByWindow_SumsSaleAndLineDiscountsFiltersOthers
// (ut-docs#1975) — the whole-sale discount alone (sales.discount_total)
// under-reports: a shop that discounts individual basket lines instead of
// the whole sale never writes discount_total at all (internal/pos/sales.go).
// sale_discounts is the complete ledger — a "sale_discount" row for the
// whole-sale case, a "line_discount" row per discounted line — so
// DiscountsByWindow must sum both kinds together, filtered by the sale's own
// status/type/window exactly like RefundsByWindow filters sales directly.
func TestPOSRepo_DiscountsByWindow_SumsSaleAndLineDiscountsFiltersOthers(t *testing.T) {
	d := b8OpenDB(t, "discountsbywindow.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	now := b8At(time.Now().Add(-2 * time.Hour))
	old := b8At(time.Now().Add(-9 * 24 * time.Hour))

	// s1: a whole-sale discount only.
	b8Sale(t, d, "s1", now, "completed", "sale", 0, 1000)
	b8Discount(t, d, "d1", "s1", "", "sale_discount", 150)

	// s2: two line-level discounts, no whole-sale discount — the case
	// sales.discount_total alone would silently miss entirely.
	b8Item(t, d, "itm", 100, nil, 1)
	b8Sale(t, d, "s2", now, "completed", "sale", 0, 250)
	b8Line(t, d, "s2", 1, "itm", "", "Widget", 1, 0, 0, 100, 100)
	b8Line(t, d, "s2", 2, "itm", "", "Gadget", 1, 0, 0, 150, 150)
	b8Discount(t, d, "d2", "s2", "s2-l1", "line_discount", 30)
	b8Discount(t, d, "d3", "s2", "s2-l2", "line_discount", 20)

	// s3: voided — its discount must not count, matching RefundsByWindow's
	// own status filter.
	b8Sale(t, d, "s3", now, "voided", "sale", 0, 9999)
	b8Discount(t, d, "d4", "s3", "", "sale_discount", 8888)

	// s4: a completed return, not a sale — must not count.
	b8Sale(t, d, "s4", now, "completed", "return", 0, 7777)
	b8Discount(t, d, "d5", "s4", "", "sale_discount", 6666)

	// s5: a completed sale outside the 7-day window — must not count.
	b8Sale(t, d, "s5", old, "completed", "sale", 0, 5555)
	b8Discount(t, d, "d6", "s5", "", "sale_discount", 4444)

	total, err := repo.DiscountsByWindow(ctx, winFrom(7), winTo())
	if err != nil {
		t.Fatalf("DiscountsByWindow: %v", err)
	}
	if total != 200 {
		t.Fatalf("DiscountsByWindow = %d, want 200 (150 sale-level + 30 + 20 line-level)", total)
	}
}

// TestPOSRepo_SalesByDay_BusinessDayBoundary_MergesTradingNight is the exact
// reproduction from ut-docs#559: a trading night spanning a 04:00
// business-day boundary must be ONE row, not split across two raw UTC
// calendar dates. Pre-fix, date(created_at) truncated the raw stored UTC
// string with no boundary shift at all, so 23:30 and 01:30 landed on two
// different calendar dates and produced two rows (confirmed by running this
// exact scenario against the unfixed 2-arg query: got 2 rows, one per UTC
// calendar date — see the code review for the pasted failure output).
func TestPOSRepo_SalesByDay_BusinessDayBoundary_MergesTradingNight(t *testing.T) {
	d := b8OpenDB(t, "salesbyday-boundary.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	// Anchored in LOCAL time, not fixed UTC clock hours (ut-docs#1869): the
	// "same trading night" scenario needs t1/t2 to straddle the host's own
	// local midnight and both stay before the local 04:00 cutoff, on any TZ
	// this suite runs under. A fixed 23:30Z/01:30Z pair only did that by
	// luck for hosts near UTC — at TZ=Asia/Tehran (+3:30), 01:30Z becomes
	// 05:00 local, past the 04:00 boundary, landing t2 on the FOLLOWING
	// business day instead of merging with t1's.
	localMidnight := time.Date(2026, 8, 13, 0, 0, 0, 0, time.Local)
	t1 := localMidnight.Add(-30 * time.Minute) // Aug12 23:30 local
	t2 := localMidnight.Add(90 * time.Minute)  // Aug13 01:30 local
	b8Sale(t, d, "n1", b8At(t1), "completed", "sale", 100, 1000)
	b8Sale(t, d, "n2", b8At(t2), "completed", "sale", 50, 500)

	from := localMidnight.AddDate(0, 0, -1)
	to := localMidnight.AddDate(0, 0, 1)

	rows, err := repo.SalesByDay(ctx, from, to, 4, 0)
	if err != nil {
		t.Fatalf("SalesByDay: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("one trading night spanning the business-day boundary must be ONE row, got %d: %+v", len(rows), rows)
	}
	got := rows[0]
	if got.Count != 2 || got.Total != 1500 || got.TaxTotal != 150 {
		t.Fatalf("merged night = %+v, want count 2 total 1500 tax 150", got)
	}
	wantDay := b8ExpectedDay(t, d, t1, 4, 0) // both sales belong to the business day t1 started
	if got.Day != wantDay {
		t.Fatalf("merged night's business day = %q, want %q (both sales belong to the business day that started at 04:00)", got.Day, wantDay)
	}
}

// TestPOSRepo_SalesByDay_DefaultBoundary_NoRegressionInUTC pins hh=mm=0 (the
// default, unset business_day_start) as a no-op vs. the pre-#559 query when
// the host timezone is UTC: two sales on two different UTC calendar dates
// must still land in two separate rows, exactly as before this fix.
func TestPOSRepo_SalesByDay_DefaultBoundary_NoRegressionInUTC(t *testing.T) {
	d := b8OpenDB(t, "salesbyday-default-noregression.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	t1 := time.Date(2026, 8, 12, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 8, 13, 10, 0, 0, 0, time.UTC)
	b8Sale(t, d, "u1", b8At(t1), "completed", "sale", 100, 1000)
	b8Sale(t, d, "u2", b8At(t2), "completed", "sale", 50, 500)

	from := time.Date(2026, 8, 12, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 8, 14, 0, 0, 0, 0, time.UTC)

	rows, err := repo.SalesByDay(ctx, from, to, 0, 0)
	if err != nil {
		t.Fatalf("SalesByDay: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("default hh=mm=0 in a UTC host must keep splitting on calendar-local-midnight: got %d rows: %+v", len(rows), rows)
	}
	want1, want2 := b8ExpectedDay(t, d, t2, 0, 0), b8ExpectedDay(t, d, t1, 0, 0) // DESC: newest first
	if rows[0].Day != want1 || rows[1].Day != want2 {
		t.Fatalf("wrong day order/values: got [%s, %s], want [%s, %s]", rows[0].Day, rows[1].Day, want1, want2)
	}
}

func TestPOSRepo_RefundsByWindow_SumsReturnsFiltersOthers(t *testing.T) {
	d := b8OpenDB(t, "refundsbywindow.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	now := b8At(time.Now().Add(-2 * time.Hour))
	old := b8At(time.Now().Add(-9 * 24 * time.Hour))

	// Two completed returns inside the 7-day window: count 2, total 300+150.
	// tax (#7774) 50+25 = 75; the excluded rows' tax must not leak in.
	b8Sale(t, d, "r1", now, "completed", "return", 50, 300)
	b8Sale(t, d, "r2", now, "completed", "return", 25, 150)
	// A completed sale (not a return): must not count.
	b8Sale(t, d, "s1", now, "completed", "sale", 1111, 9999)
	// A voided return: excluded by status.
	b8Sale(t, d, "r3", now, "voided", "return", 2222, 8888)
	// A completed return outside the 7-day window: must not count.
	b8Sale(t, d, "r4", old, "completed", "return", 3333, 7777)

	total, tax, count, err := repo.RefundsByWindow(ctx, winFrom(7), winTo())
	if err != nil {
		t.Fatalf("RefundsByWindow: %v", err)
	}
	if total != 450 || tax != 75 || count != 2 {
		t.Fatalf("RefundsByWindow = (total=%d, tax=%d, count=%d), want (450, 75, 2)", total, tax, count)
	}
}

func TestPOSRepo_SlowItems_AscendingWithFiltersAndLimit(t *testing.T) {
	d := b8OpenDB(t, "slowitems.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	b8Item(t, d, "itm", 100, nil, 1) // shared FK target; grouping is by name_snapshot
	now := b8At(time.Now().Add(-2 * time.Hour))

	b8Sale(t, d, "s1", now, "completed", "sale", 0, 5400)
	b8Line(t, d, "s1", 1, "itm", "", "Widget", 1, 0, 0, 100, 100)
	b8Line(t, d, "s1", 2, "itm", "", "Gadget", 2, 0, 0, 5000, 5000)
	b8Line(t, d, "s1", 3, "itm", "", "Gizmo", 1, 0, 0, 300, 300)
	// Return-type completed sale: SlowItems is sale-only, must not appear.
	b8Sale(t, d, "s2", now, "completed", "return", 0, 40)
	b8Line(t, d, "s2", 1, "itm", "", "ReturnOnly", 1, 0, 0, 40, 40)
	// Voided: excluded by status.
	b8Sale(t, d, "s3", now, "voided", "sale", 0, 10)
	b8Line(t, d, "s3", 1, "itm", "", "VoidOnly", 1, 0, 0, 10, 10)
	// Outside the 30-day window.
	b8Sale(t, d, "s4", b8At(time.Now().Add(-40*24*time.Hour)), "completed", "sale", 0, 5)
	b8Line(t, d, "s4", 1, "itm", "", "OldOnly", 1, 0, 0, 5, 5)

	rows, err := repo.SlowItems(ctx, winFrom(30), winTo(), 2)
	if err != nil {
		t.Fatalf("SlowItems: %v", err)
	}
	// Ascending by revenue, LIMIT 2 drops the best seller (Gadget).
	if len(rows) != 2 {
		t.Fatalf("expected 2 rows (limit), got %d: %+v", len(rows), rows)
	}
	if rows[0].Name != "Widget" || rows[0].Qty != 1 || rows[0].Revenue != 100 {
		t.Fatalf("worst seller = %+v, want Widget qty 1 revenue 100", rows[0])
	}
	if rows[1].Name != "Gizmo" || rows[1].Qty != 1 || rows[1].Revenue != 300 {
		t.Fatalf("second slowest = %+v, want Gizmo qty 1 revenue 300", rows[1])
	}
}

func TestPOSRepo_DeadStock_ValueMathAndExclusions(t *testing.T) {
	d := b8OpenDB(t, "deadstock.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	// 001_init.sql seeds a demo catalog with stock; clear inventory so only
	// this test's holdings count (same convention as batch 7's settings test).
	mustExec(t, d, `DELETE FROM inventory`)
	mustExec(t, d, `INSERT INTO stock_locations (id, name) VALUES ('loc1', 'Shop'), ('loc2', 'Back room')`)

	// Dead across two locations: qty 3+2=5 × 500 = 2500.
	b8Item(t, d, "dead1", 500, nil, 1)
	b8Stock(t, d, "inv1", "dead1", "loc1", 3)
	b8Stock(t, d, "inv2", "dead1", "loc2", 2)
	// Dead, highest value: 1 × 10000.
	b8Item(t, d, "dead2", 10000, nil, 1)
	b8Stock(t, d, "inv3", "dead2", "loc1", 1)
	// Sold directly in the window: not dead.
	b8Item(t, d, "sold", 200, nil, 1)
	b8Stock(t, d, "inv4", "sold", "loc1", 4)
	// Sold via a VARIANT line in the window: must resolve to the parent item.
	b8Item(t, d, "variantsold", 300, nil, 1)
	mustExec(t, d, `INSERT INTO item_variants (id, item_id, name, price) VALUES ('v1', 'variantsold', 'Large', 350)`)
	b8Stock(t, d, "inv5", "variantsold", "loc1", 2)
	// Inactive item with stock: excluded.
	b8Item(t, d, "inactive", 400, nil, 0)
	b8Stock(t, d, "inv6", "inactive", "loc1", 5)
	// Active but zero stock: excluded.
	b8Item(t, d, "nostock", 600, nil, 1)
	b8Stock(t, d, "inv7", "nostock", "loc1", 0)
	// Only sale is OUTSIDE the window: still dead. 1 × 100.
	b8Item(t, d, "oldsale", 100, nil, 1)
	b8Stock(t, d, "inv8", "oldsale", "loc1", 1)
	// Only sale in-window is VOIDED: still dead. 1 × 700.
	b8Item(t, d, "voidsold", 700, nil, 1)
	b8Stock(t, d, "inv9", "voidsold", "loc1", 1)

	now := b8At(time.Now().Add(-2 * time.Hour))
	b8Sale(t, d, "s1", now, "completed", "sale", 0, 200)
	b8Line(t, d, "s1", 1, "sold", "", "Sold thing", 1, 0, 0, 200, 200)
	b8Sale(t, d, "s2", now, "completed", "sale", 0, 350)
	b8Line(t, d, "s2", 1, "", "v1", "Variant thing L", 1, 0, 0, 350, 350)
	b8Sale(t, d, "s3", b8At(time.Now().Add(-40*24*time.Hour)), "completed", "sale", 0, 100)
	b8Line(t, d, "s3", 1, "oldsale", "", "Old thing", 1, 0, 0, 100, 100)
	b8Sale(t, d, "s4", now, "voided", "sale", 0, 700)
	b8Line(t, d, "s4", 1, "voidsold", "", "Void thing", 1, 0, 0, 700, 700)

	rows, err := repo.DeadStock(ctx, winFrom(30), winTo(), 10)
	if err != nil {
		t.Fatalf("DeadStock: %v", err)
	}
	if len(rows) != 4 {
		t.Fatalf("expected 4 dead items, got %d: %+v", len(rows), rows)
	}
	// Ordered by tied-up value DESC.
	wantOrder := []struct {
		name  string
		sku   string
		qty   float64
		value int64
	}{
		{"Name dead2", "SKU-dead2", 1, 10000},
		{"Name dead1", "SKU-dead1", 5, 2500},
		{"Name voidsold", "SKU-voidsold", 1, 700},
		{"Name oldsale", "SKU-oldsale", 1, 100},
	}
	for i, w := range wantOrder {
		got := rows[i]
		if got.Name != w.name || got.SKU != w.sku || got.Qty != w.qty || got.StockValue != w.value {
			t.Fatalf("row %d = %+v, want %+v", i, got, w)
		}
	}

	// LIMIT applies after the value ordering.
	top, err := repo.DeadStock(ctx, winFrom(30), winTo(), 1)
	if err != nil {
		t.Fatalf("DeadStock(limit 1): %v", err)
	}
	if len(top) != 1 || top[0].Name != "Name dead2" {
		t.Fatalf("limit 1 must return only the most tied-up item, got %+v", top)
	}
}

// TestPOSRepo_SalesForTaxWindow_FiltersAndAttachesLines is the raw-fetch
// half of the ut-docs#1115 fix: SalesForTaxWindow (replacing the old
// TaxSummary, which both fetched AND netted/banded in one raw-SQL query)
// now does ONLY the fetch — status/window filtering and line attachment.
// The netting (returns subtract) and banding (pos.VATBandsForSale, whole-
// sale-discount/service-charge-aware) moved to internal/pages'
// computeTaxSummary, which reuses computeEODTaxBandsFromSales and is
// covered by TestTaxSummary_AgreesWithEODTaxBands_WholeSaleDiscountInclusive
// there — this test only pins down what THIS layer owes that one: the
// right sales, unmodified (a return sale comes back as-is, not
// sign-flipped — that's the pages layer's job), each with its lines
// attached, completed-only, in-window-only.
func TestPOSRepo_SalesForTaxWindow_FiltersAndAttachesLines(t *testing.T) {
	d := b8OpenDB(t, "taxwindow.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	b8Item(t, d, "itm", 100, nil, 1)
	now := b8At(time.Now().Add(-2 * time.Hour))

	b8Sale(t, d, "s1", now, "completed", "sale", 200, 1700)
	b8Line(t, d, "s1", 1, "itm", "", "Taxed", 1, 2000, 200, 1000, 1200)
	b8Line(t, d, "s1", 2, "itm", "", "ZeroRated", 1, 0, 0, 500, 500)
	// A return sale: must come back UNCHANGED (sign untouched) — netting is
	// not this layer's job anymore.
	b8Sale(t, d, "s2", now, "completed", "return", 60, 360)
	b8Line(t, d, "s2", 1, "itm", "", "Taxed", 1, 2000, 60, 300, 360)
	// Voided: excluded.
	b8Sale(t, d, "s3", now, "voided", "sale", 999, 999)
	b8Line(t, d, "s3", 1, "itm", "", "Voided", 1, 2000, 999, 999, 999)
	// Outside the 30-day window: excluded.
	b8Sale(t, d, "s4", b8At(time.Now().Add(-40*24*time.Hour)), "completed", "sale", 111, 666)
	b8Line(t, d, "s4", 1, "itm", "", "Ancient", 1, 2000, 111, 555, 666)

	sales, err := repo.SalesForTaxWindow(ctx, winFrom(30), winTo())
	if err != nil {
		t.Fatalf("SalesForTaxWindow: %v", err)
	}
	if len(sales) != 2 {
		t.Fatalf("expected 2 sales (voided + out-of-window excluded), got %d: %+v", len(sales), sales)
	}
	byID := map[string]EODTaxBandSale{}
	for _, s := range sales {
		byID[s.ID] = s
	}
	s1, ok := byID["s1"]
	if !ok {
		t.Fatalf("s1 missing, got %+v", sales)
	}
	if s1.SaleType != "sale" || len(s1.Lines) != 2 {
		t.Fatalf("s1 = %+v, want sale_type=sale with 2 lines", s1)
	}
	var s1Net, s1Tax int64
	for _, l := range s1.Lines {
		s1Net += l.LineTotal - l.TaxAmount
		s1Tax += l.TaxAmount
	}
	if s1Net != 1500 || s1Tax != 200 {
		t.Fatalf("s1 line totals = net %d tax %d, want 1500/200 ((1200-200)+(500-0))", s1Net, s1Tax)
	}
	s2, ok := byID["s2"]
	if !ok {
		t.Fatalf("s2 missing, got %+v", sales)
	}
	// s2 is a return: the fetch must not sign-flip anything -- it comes
	// back as positive 300/60, exactly as stored.
	if s2.SaleType != "return" || len(s2.Lines) != 1 || s2.Lines[0].LineTotal != 360 || s2.Lines[0].TaxAmount != 60 {
		t.Fatalf("s2 = %+v, want sale_type=return, 1 line, LineTotal 360 TaxAmount 60 (unsigned)", s2)
	}
}

func TestPOSRepo_MarginByItem_CostSourcesOrderingLimit(t *testing.T) {
	d := b8OpenDB(t, "margins.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	b8Item(t, d, "coffee", 300, int64(100), 1) // item-level cost
	b8Item(t, d, "nocost", 300, nil, 1)        // no cost anywhere: excluded
	b8Item(t, d, "shirt", 900, int64(200), 1)
	// Variant with its OWN cost — must win over the parent item's.
	mustExec(t, d, `INSERT INTO item_variants (id, item_id, name, price, cost_price) VALUES ('v-shirt', 'shirt', 'L', 1000, 250)`)

	now := b8At(time.Now().Add(-2 * time.Hour))
	b8Sale(t, d, "s1", now, "completed", "sale", 0, 1900)
	// Coffee: qty 3, revenue 900, cost 3×100=300, margin 600.
	b8Line(t, d, "s1", 1, "coffee", "", "Coffee", 3, 0, 0, 900, 900)
	// Shirt via variant: qty 2, revenue 1000, cost 2×250=500, margin 500.
	b8Line(t, d, "s1", 2, "", "v-shirt", "Shirt L", 2, 0, 0, 1000, 1000)
	// No cost price: excluded even though revenue is the highest.
	b8Line(t, d, "s1", 3, "nocost", "", "Mystery", 1, 0, 0, 99999, 99999)
	// Return-type completed sale of coffee: MarginByItem is sale-only, ignored.
	b8Sale(t, d, "s2", now, "completed", "return", 0, 300)
	b8Line(t, d, "s2", 1, "coffee", "", "Coffee", 1, 0, 0, 300, 300)
	// Outside the window.
	b8Sale(t, d, "s3", b8At(time.Now().Add(-40*24*time.Hour)), "completed", "sale", 0, 300)
	b8Line(t, d, "s3", 1, "coffee", "", "Coffee", 1, 0, 0, 300, 300)

	rows, err := repo.MarginByItem(ctx, winFrom(30), winTo(), 10)
	if err != nil {
		t.Fatalf("MarginByItem: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 margin rows, got %d: %+v", len(rows), rows)
	}
	// Ordered by margin DESC.
	if rows[0].Name != "Coffee" || rows[0].Revenue != 900 || rows[0].Cost != 300 || rows[0].Margin != 600 {
		t.Fatalf("coffee = %+v, want revenue 900 cost 300 margin 600", rows[0])
	}
	if rows[1].Name != "Shirt L" || rows[1].Revenue != 1000 || rows[1].Cost != 500 || rows[1].Margin != 500 {
		t.Fatalf("shirt = %+v, want revenue 1000 cost 500 (variant cost) margin 500", rows[1])
	}

	top, err := repo.MarginByItem(ctx, winFrom(30), winTo(), 1)
	if err != nil {
		t.Fatalf("MarginByItem(limit 1): %v", err)
	}
	if len(top) != 1 || top[0].Name != "Coffee" {
		t.Fatalf("limit 1 must keep the best margin only, got %+v", top)
	}
}

func TestPOSRepo_DayTotal_LocalCalendarDays(t *testing.T) {
	d := b8OpenDB(t, "daytotal.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	// One shared ref for both the seeded data and every DayTotal call below —
	// two independent time.Now() reads a moment apart can straddle a day
	// boundary and silently shift every daysAgo offset by one (ut-docs#969).
	ref := time.Now()
	today := b8At(ref)
	yesterday := b8At(ref.AddDate(0, 0, -1))

	b8Sale(t, d, "t1", today, "completed", "sale", 0, 300)
	b8Sale(t, d, "t2", today, "completed", "sale", 0, 200)
	b8Sale(t, d, "y1", yesterday, "completed", "sale", 0, 700)
	// Yesterday's return and voided sale: both excluded.
	b8Sale(t, d, "y2", yesterday, "completed", "return", 0, 400)
	b8Sale(t, d, "y3", yesterday, "voided", "sale", 0, 999)

	total, count, err := repo.DayTotal(ctx, 0, ref)
	if err != nil {
		t.Fatalf("DayTotal(0): %v", err)
	}
	if total != 500 || count != 2 {
		t.Fatalf("today = (%d, %d), want (500, 2)", total, count)
	}
	total, count, err = repo.DayTotal(ctx, 1, ref)
	if err != nil {
		t.Fatalf("DayTotal(1): %v", err)
	}
	if total != 700 || count != 1 {
		t.Fatalf("yesterday = (%d, %d), want (700, 1)", total, count)
	}
	// A day with no sales reports zeros, not an error.
	total, count, err = repo.DayTotal(ctx, 5, ref)
	if err != nil || total != 0 || count != 0 {
		t.Fatalf("empty day = (%d, %d, %v), want (0, 0, nil)", total, count, err)
	}
}

// DayTotal must resolve the same calendar day regardless of which weekday
// ref falls on — this is the actual regression test for ut-docs#969: the
// old signature read SQLite's own 'now' at query time, independently of
// whatever instant a caller (or a test) used to decide what "today" meant,
// so two calls a moment apart could disagree about which day "today" was.
// Sweeping every weekday here proves the fix is calendar-day-agnostic, not
// just "happens to pass today".
func TestPOSRepo_DayTotal_EveryWeekdayIsDeterministic(t *testing.T) {
	d := b8OpenDB(t, "daytotal_weekdays.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	// A fixed instant per weekday (2026-08-24 is a Monday), each just after
	// UTC midnight — the exact window ut-docs#969 was observed in.
	for i := 0; i < 7; i++ {
		ref := time.Date(2026, 8, 24+i, 0, 0, 30, 0, time.UTC)
		today := b8At(ref)
		yesterday := b8At(ref.AddDate(0, 0, -1))
		mustExec(t, d, `DELETE FROM sales`)
		b8Sale(t, d, "wt", today, "completed", "sale", 0, 111)
		b8Sale(t, d, "wy", yesterday, "completed", "sale", 0, 222)

		total, count, err := repo.DayTotal(ctx, 0, ref)
		if err != nil || total != 111 || count != 1 {
			t.Fatalf("%s: today = (%d, %d, %v), want (111, 1, nil)", ref.Weekday(), total, count, err)
		}
		total, count, err = repo.DayTotal(ctx, 1, ref)
		if err != nil || total != 222 || count != 1 {
			t.Fatalf("%s: yesterday = (%d, %d, %v), want (222, 1, nil)", ref.Weekday(), total, count, err)
		}
	}
}

// Single-year parity: with exactly one year of history, solar-window items
// keep the old SeasonalUpcoming numbers (Expected == last year's units).
// One deliberate semantic change: sales in the lunar k=1 window [-354,-326)
// are now caught too ("tooRecent" below) — that's the ut-docs#84 lunar fix.
func TestPOSRepo_SeasonalForecast_YearAgoWindowAndSuggestions(t *testing.T) {
	d := b8OpenDB(t, "seasonal.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	mustExec(t, d, `INSERT INTO stock_locations (id, name) VALUES ('loc1', 'Shop')`)
	b8Item(t, d, "pumpkin", 250, nil, 1)
	b8Stock(t, d, "inv1", "pumpkin", "loc1", 2)
	b8Item(t, d, "covered", 250, nil, 1)
	b8Stock(t, d, "inv2", "covered", "loc1", 10)
	b8Item(t, d, "scarf", 800, nil, 1) // sold via variant, no stock on hand
	mustExec(t, d, `INSERT INTO item_variants (id, item_id, name, price) VALUES ('v2', 'scarf', 'Red', 800)`)
	b8Item(t, d, "berry", 300, nil, 1) // fractional (weighed) quantities
	b8Stock(t, d, "inv3", "berry", "loc1", 1)
	b8Item(t, d, "middle", 100, nil, 1)  // pins the days<=0 default at 28, not less
	b8Item(t, d, "retired", 100, nil, 0) // inactive: excluded
	b8Item(t, d, "tooOld", 100, nil, 1)
	b8Item(t, d, "tooRecent", 100, nil, 1)

	// Solar window with days=28 is [now-365d, now-337d). -364d and -360d are
	// inside; -366d is before BOTH windows (lunar starts -354d) and stays
	// out. -330d is outside solar but inside lunar [-354d, -326d) → now in.
	at := func(daysAgo int) string { return b8At(time.Now().AddDate(0, 0, -daysAgo)) }
	seed := func(saleID, itemID, variantID, name string, qty float64, when string) {
		b8Sale(t, d, saleID, when, "completed", "sale", 0, 100)
		b8Line(t, d, saleID, 1, itemID, variantID, name, qty, 0, 0, 100, 100)
	}
	seed("s1", "pumpkin", "", "Pumpkin", 5, at(364))
	seed("s2", "covered", "", "Covered", 2, at(360))
	seed("s3", "", "v2", "Scarf Red", 4, at(364))
	seed("s4", "retired", "", "Retired", 9, at(364))
	seed("s5", "tooOld", "", "Too old", 9, at(366))
	seed("s6", "tooRecent", "", "Too recent", 9, at(330))
	// Weighed stock: 2.5 sold last year, 1 on hand -> need 1.5, and only
	// Ceil (per the doc comment) suggests 2; Floor would say 1.
	seed("s7", "berry", "", "Berry", 2.5, at(362))
	// Inside the default 28-day window [-365d,-337d) but OUTSIDE a 14-day
	// one [-365d,-351d): only visible when days<=0 really defaults to 28.
	seed("s8", "middle", "", "Middle", 1, at(340))

	rows, _, err := repo.SeasonalForecast(ctx, 28, 10)
	if err != nil {
		t.Fatalf("SeasonalForecast: %v", err)
	}
	if len(rows) != 6 {
		t.Fatalf("expected 6 seasonal items, got %d: %+v", len(rows), rows)
	}
	// Ordered by expected units DESC. tooRecent (-330d, lunar-only window)
	// leads: the old code missed it entirely.
	if rows[0].Name != "Name tooRecent" || rows[0].Expected != 9 || !rows[0].Lunar || rows[0].SuggestQty != 9 {
		t.Fatalf("tooRecent = %+v, want expected 9 Lunar=true suggest 9", rows[0])
	}
	if rows[1].Name != "Name pumpkin" || rows[1].Expected != 5 || rows[1].OnHand != 2 || rows[1].SuggestQty != 3 || rows[1].Lunar {
		t.Fatalf("pumpkin = %+v, want expected 5 onHand 2 suggest 3", rows[1])
	}
	if rows[2].Name != "Name scarf" || rows[2].Expected != 4 || rows[2].OnHand != 0 || rows[2].SuggestQty != 4 {
		t.Fatalf("scarf (variant path) = %+v, want expected 4 onHand 0 suggest 4", rows[2])
	}
	// Fractional need rounds UP: ceil(2.5 - 1) = 2 (Floor would give 1).
	if rows[3].Name != "Name berry" || rows[3].Expected != 2.5 || rows[3].OnHand != 1 || rows[3].SuggestQty != 2 {
		t.Fatalf("berry = %+v, want expected 2.5 onHand 1 suggest 2", rows[3])
	}
	// Fully covered: suggestion clamps to 0, never negative.
	if rows[4].Name != "Name covered" || rows[4].Expected != 2 || rows[4].OnHand != 10 || rows[4].SuggestQty != 0 {
		t.Fatalf("covered = %+v, want expected 2 onHand 10 suggest 0", rows[4])
	}
	// middle (-340d) sits in BOTH windows: max(), not sum — still 1.
	if rows[5].Name != "Name middle" || rows[5].Expected != 1 || rows[5].SuggestQty != 1 {
		t.Fatalf("middle = %+v, want expected 1 suggest 1", rows[5])
	}

	// days <= 0 falls back to the 28-day default: identical result,
	// INCLUDING "middle" (sold -340d), which a shorter default would drop.
	def, _, err := repo.SeasonalForecast(ctx, 0, 10)
	if err != nil {
		t.Fatalf("SeasonalForecast(0): %v", err)
	}
	if len(def) != 6 || def[0].Name != rows[0].Name || def[0].SuggestQty != rows[0].SuggestQty || def[5].Name != "Name middle" {
		t.Fatalf("days<=0 must default to 28 (incl. the -340d sale): got %+v", def)
	}

	// LIMIT trims from the bottom of the expected ordering.
	top, _, err := repo.SeasonalForecast(ctx, 28, 1)
	if err != nil {
		t.Fatalf("SeasonalForecast(limit 1): %v", err)
	}
	if len(top) != 1 || top[0].Name != "Name tooRecent" {
		t.Fatalf("limit 1 must keep the biggest seasonal seller, got %+v", top)
	}
}

func TestPOSRepo_SalesByWeekdayAndHour_BucketsLocalTime(t *testing.T) {
	d := b8OpenDB(t, "busy.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	// Two sales a couple of hours ago, one ~27h ago (guaranteed different
	// local hour AND different local weekday from t1).
	t1 := time.Now().Add(-2 * time.Hour)
	t2 := time.Now().Add(-27 * time.Hour)
	b8Sale(t, d, "s1", b8At(t1), "completed", "sale", 0, 400)
	b8Sale(t, d, "s2", b8At(t1), "completed", "sale", 0, 600)
	b8Sale(t, d, "s3", b8At(t2), "completed", "sale", 0, 500)
	// Excluded: return-type, voided, and out-of-window rows.
	b8Sale(t, d, "s4", b8At(t1), "completed", "return", 0, 77777)
	b8Sale(t, d, "s5", b8At(t1), "voided", "sale", 0, 88888)
	b8Sale(t, d, "s6", b8At(time.Now().Add(-40*24*time.Hour)), "completed", "sale", 0, 99999)

	type agg struct {
		count int
		total int64
	}
	// Expected buckets computed by SQLite itself from the same stored
	// strings, through the same strftime(...,'localtime') conversion the
	// production query uses — this pins the %w weekday numbering (0=Sun,
	// not ISO %u) and SQLite-vs-Go local-clock agreement in EVERY
	// timezone, including CI's UTC. Honest residual (independent review,
	// batch 8): under TZ=UTC a production query that dropped 'localtime'
	// is behaviorally invisible — local time IS UTC there — so that one
	// regression is only catchable on non-UTC machines.
	ctrlSlot := func(format string, tm time.Time, goSlot int) int {
		var slot int
		if err := d.DB.QueryRow(`SELECT CAST(strftime(?, ?, 'localtime', '0 hours', '0 minutes') AS INTEGER)`,
			format, b8At(tm)).Scan(&slot); err != nil {
			t.Fatalf("control slot query: %v", err)
		}
		if slot != goSlot {
			t.Fatalf("sqlite localtime %s=%d disagrees with Go local %d for %s — driver drift", format, slot, goSlot, b8At(tm))
		}
		return slot
	}
	expect := func(format string, goSlotOf func(time.Time) int) map[int]agg {
		exp := map[int]agg{}
		add := func(tm time.Time, total int64) {
			s := ctrlSlot(format, tm, goSlotOf(tm))
			a := exp[s]
			a.count++
			a.total += total
			exp[s] = a
		}
		add(t1, 400)
		add(t1, 600)
		add(t2, 500)
		return exp
	}
	check := func(name string, got []BusySlot, exp map[int]agg) {
		t.Helper()
		if len(got) != len(exp) {
			t.Fatalf("%s: expected %d buckets, got %d: %+v", name, len(exp), len(got), got)
		}
		for i, b := range got {
			w, ok := exp[b.Slot]
			if !ok || b.Count != w.count || b.Total != w.total {
				t.Fatalf("%s bucket %d = %+v, want %+v (known slot %v)", name, i, b, w, ok)
			}
			if i > 0 && got[i-1].Slot >= b.Slot {
				t.Fatalf("%s buckets must be ordered by slot ascending: %+v", name, got)
			}
		}
	}

	byHour, err := repo.SalesByHour(ctx, winFrom(7), winTo(), 0, 0)
	if err != nil {
		t.Fatalf("SalesByHour: %v", err)
	}
	check("SalesByHour", byHour, expect("%H", func(tm time.Time) int { return tm.Local().Hour() }))

	byWeekday, err := repo.SalesByWeekday(ctx, winFrom(7), winTo(), 0, 0)
	if err != nil {
		t.Fatalf("SalesByWeekday: %v", err)
	}
	check("SalesByWeekday", byWeekday, expect("%w", func(tm time.Time) int { return int(tm.Local().Weekday()) }))
}

// b8ExpectedSlot computes the SalesByWeekday/SalesByHour bucket key for tm
// directly via SQLite's own strftime(...,'localtime',hh,mm) modifiers — the
// same production query busyBuckets now uses (ut-docs#653, mirroring
// SalesByDay's ut-docs#559 fix) — rather than a Go time.Time computation, so
// the assertion holds regardless of host timezone (same rationale as
// b8ExpectedDay above).
func b8ExpectedSlot(t *testing.T, d *db.DB, format string, tm time.Time, hh, mm int) int {
	t.Helper()
	var slot int
	if err := d.DB.QueryRow(`SELECT CAST(strftime(?, ?, 'localtime', ?, ?) AS INTEGER)`,
		format, b8At(tm), fmt.Sprintf("%d hours", -hh), fmt.Sprintf("%d minutes", -mm)).Scan(&slot); err != nil {
		t.Fatalf("control slot query: %v", err)
	}
	return slot
}

// TestPOSRepo_SalesByWeekday_BusinessDayBoundary_ShiftsWeekday is
// ut-docs#653's reproduction, mirroring ut-docs#559's
// TestPOSRepo_SalesByDay_BusinessDayBoundary_MergesTradingNight: a sale at
// 02:00 with a 04:00 business-day-start boundary belongs to the PREVIOUS
// business day, so it must bucket into that previous day's weekday — not
// the raw calendar weekday of the timestamp it's stored under.
func TestPOSRepo_SalesByWeekday_BusinessDayBoundary_ShiftsWeekday(t *testing.T) {
	d := b8OpenDB(t, "salesbyweekday-boundary.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	// 02:00 UTC — before the 04:00 boundary, so it belongs to the PREVIOUS
	// business day's weekday, not this calendar day's.
	t1 := time.Date(2026, 8, 13, 2, 0, 0, 0, time.UTC)
	b8Sale(t, d, "n1", b8At(t1), "completed", "sale", 100, 1000)

	from := time.Date(2026, 8, 12, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 8, 14, 0, 0, 0, 0, time.UTC)

	rows, err := repo.SalesByWeekday(ctx, from, to, 4, 0)
	if err != nil {
		t.Fatalf("SalesByWeekday: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected exactly 1 weekday bucket, got %d: %+v", len(rows), rows)
	}
	wantSlot := b8ExpectedSlot(t, d, "%w", t1, 4, 0)
	if rows[0].Slot != wantSlot {
		t.Fatalf("weekday slot = %d, want %d (business day the 02:00 sale belongs to, not its raw calendar weekday)", rows[0].Slot, wantSlot)
	}
	if rows[0].Count != 1 || rows[0].Total != 1000 {
		t.Fatalf("bucket = %+v, want count 1 total 1000", rows[0])
	}
}

// TestPOSRepo_SalesByHour_BusinessDayBoundary_Shifted mirrors the above for
// SalesByHour: the same 04:00-boundary shift busyBuckets applies to every
// bucket expression (ut-docs#653's own text: "mirroring #559's
// date(created_at, 'localtime', ?, ?) approach") shifts the hour bucket too.
func TestPOSRepo_SalesByHour_BusinessDayBoundary_Shifted(t *testing.T) {
	d := b8OpenDB(t, "salesbyhour-boundary.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	t1 := time.Date(2026, 8, 13, 2, 0, 0, 0, time.UTC)
	b8Sale(t, d, "n1", b8At(t1), "completed", "sale", 100, 1000)

	from := time.Date(2026, 8, 12, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 8, 14, 0, 0, 0, 0, time.UTC)

	rows, err := repo.SalesByHour(ctx, from, to, 4, 0)
	if err != nil {
		t.Fatalf("SalesByHour: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected exactly 1 hour bucket, got %d: %+v", len(rows), rows)
	}
	wantSlot := b8ExpectedSlot(t, d, "%H", t1, 4, 0)
	if rows[0].Slot != wantSlot {
		t.Fatalf("hour slot = %d, want %d (shifted by the same business-day-start boundary as SalesByDay/SalesByWeekday)", rows[0].Slot, wantSlot)
	}
}

// TestPOSRepo_SalesByWeekdayAndHour_DefaultBoundary_NoRegression pins
// hh=mm=0 (the default, unset business_day_start) as a no-op vs. the
// pre-#653 2-arg query — same guarantee ut-docs#559 pinned for SalesByDay.
func TestPOSRepo_SalesByWeekdayAndHour_DefaultBoundary_NoRegression(t *testing.T) {
	d := b8OpenDB(t, "busy-default-noregression.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	t1 := time.Date(2026, 8, 13, 2, 0, 0, 0, time.UTC)
	b8Sale(t, d, "n1", b8At(t1), "completed", "sale", 100, 1000)

	from := time.Date(2026, 8, 12, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 8, 14, 0, 0, 0, 0, time.UTC)

	wd, err := repo.SalesByWeekday(ctx, from, to, 0, 0)
	if err != nil {
		t.Fatalf("SalesByWeekday: %v", err)
	}
	if len(wd) != 1 || wd[0].Slot != int(t1.Local().Weekday()) {
		t.Fatalf("hh=mm=0 weekday = %+v, want slot %d (unshifted local weekday)", wd, int(t1.Local().Weekday()))
	}

	hr, err := repo.SalesByHour(ctx, from, to, 0, 0)
	if err != nil {
		t.Fatalf("SalesByHour: %v", err)
	}
	if len(hr) != 1 || hr[0].Slot != t1.Local().Hour() {
		t.Fatalf("hh=mm=0 hour = %+v, want slot %d (unshifted local hour)", hr, t1.Local().Hour())
	}
}

func TestPOSRepo_ItemDailySellRates_NetOfReturnsPerDay(t *testing.T) {
	d := b8OpenDB(t, "sellrates.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	b8Item(t, d, "apple", 50, nil, 1)
	b8Item(t, d, "banana", 30, nil, 1)
	b8Item(t, d, "cherry", 20, nil, 1)
	b8Item(t, d, "pear", 80, nil, 1)
	b8Item(t, d, "melon", 200, nil, 1)
	mustExec(t, d, `INSERT INTO item_variants (id, item_id, name, price) VALUES ('v-pear', 'pear', 'Conference', 80)`)

	now := b8At(time.Now().Add(-2 * time.Hour))
	seed := func(saleID, status, saleType, itemID, variantID string, qty float64, when string) {
		b8Sale(t, d, saleID, when, status, saleType, 0, 100)
		b8Line(t, d, saleID, 1, itemID, variantID, "n-"+saleID, qty, 0, 0, 100, 100)
	}
	// Apple: 10 + 4 sold in-window → 14 / 7 days = 2.0.
	seed("s1", "completed", "sale", "apple", "", 10, now)
	seed("s2", "completed", "sale", "apple", "", 4, now)
	// Banana: 7 sold, 7 returned → net 0 → absent.
	seed("s3", "completed", "sale", "banana", "", 7, now)
	seed("s4", "completed", "return", "banana", "", 7, now)
	// Cherry: 3 sold, 1 returned → net 2 → 2/7.
	seed("s5", "completed", "sale", "cherry", "", 3, now)
	seed("s6", "completed", "return", "cherry", "", 1, now)
	// Pear: sold via variant → resolves to the parent item id. 7/7 = 1.0.
	seed("s7", "completed", "sale", "", "v-pear", 7, now)
	// Melon: only outside the window → absent.
	seed("s8", "completed", "sale", "melon", "", 9, b8At(time.Now().Add(-10*24*time.Hour)))
	// Voided apple sale: never counted.
	seed("s9", "voided", "sale", "apple", "", 100, now)

	// A single shared "to" (not two independent winTo() calls) keeps the
	// window's span exactly 7.0*24h — ItemDailySellRates now divides by the
	// window's own real span rather than a passed-in int, so two
	// independently-timed "now" instants would drift the divisor by a few
	// microseconds and turn the exact-value assertions below flaky.
	sevenDayTo := winTo()
	sevenDayFrom := sevenDayTo.Add(-7 * 24 * time.Hour)
	rates, err := repo.ItemDailySellRates(ctx, sevenDayFrom, sevenDayTo)
	if err != nil {
		t.Fatalf("ItemDailySellRates: %v", err)
	}
	if len(rates) != 3 {
		t.Fatalf("expected 3 items with movement, got %#v", rates)
	}
	if rates["apple"] != 2.0 {
		t.Fatalf("apple rate = %v, want 2.0", rates["apple"])
	}
	if rates["cherry"] != 2.0/7.0 {
		t.Fatalf("cherry rate = %v, want %v", rates["cherry"], 2.0/7.0)
	}
	if rates["pear"] != 1.0 {
		t.Fatalf("pear (variant path) rate = %v, want 1.0", rates["pear"])
	}
	if _, ok := rates["banana"]; ok {
		t.Fatalf("banana netted to zero and must be absent: %#v", rates)
	}
	if _, ok := rates["melon"]; ok {
		t.Fatalf("melon sold outside the window and must be absent: %#v", rates)
	}

	// The divisor is the window's own span, not a hardcoded count: an
	// explicit 28-day window (apple's 14 units sold ARE all inside it, same
	// "now" seed) divides by 28, not 7. A single shared "to" (see the
	// sevenDayTo comment above) keeps the span exactly 28.0*24h.
	twentyEightDayTo := winTo()
	twentyEightDayFrom := twentyEightDayTo.Add(-28 * 24 * time.Hour)
	def, err := repo.ItemDailySellRates(ctx, twentyEightDayFrom, twentyEightDayTo)
	if err != nil {
		t.Fatalf("ItemDailySellRates(28-day window): %v", err)
	}
	if def["apple"] != 14.0/28.0 {
		t.Fatalf("apple rate with a 28-day window = %v, want 0.5", def["apple"])
	}

	// A non-positive span (to <= from) has no meaningful daily rate: empty
	// map, no error, no divide-by-zero.
	sameInstant := winTo()
	zero, err := repo.ItemDailySellRates(ctx, sameInstant, sameInstant)
	if err != nil {
		t.Fatalf("ItemDailySellRates(zero-width window): %v", err)
	}
	if len(zero) != 0 {
		t.Fatalf("zero-width window must return an empty map, got %#v", zero)
	}
}

// TestPOSRepo_VariantDailySellRates_KeyedByVariantNotFolded is ut-docs#2089's
// regression test at the data layer: VariantDailySellRates must key by the
// variant that actually sold, never fold multiple variants of the same item
// together, and must NOT appear under ItemDailySellRates' own item-keyed map
// (that map's existing item-level fold-in behavior — see
// TestPOSRepo_ItemDailySellRates_NetOfReturnsPerDay's "pear" case — is relied
// on elsewhere, e.g. product/dead-stock reporting, so it must stay exactly as
// it was; this is a genuinely separate, additive map, not a replacement).
func TestPOSRepo_VariantDailySellRates_KeyedByVariantNotFolded(t *testing.T) {
	d := b8OpenDB(t, "variantsellrates.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	b8Item(t, d, "tshirt", 2000, nil, 1)
	mustExec(t, d, `INSERT INTO item_variants (id, item_id, name, price) VALUES ('v-s', 'tshirt', 'Small', 2000)`)
	mustExec(t, d, `INSERT INTO item_variants (id, item_id, name, price) VALUES ('v-m', 'tshirt', 'Medium', 2000)`)
	mustExec(t, d, `INSERT INTO item_variants (id, item_id, name, price) VALUES ('v-l', 'tshirt', 'Large', 2000)`)
	b8Item(t, d, "mug", 500, nil, 1) // an item-direct sale must never leak into the variant map.

	now := b8At(time.Now().Add(-2 * time.Hour))
	seed := func(saleID, saleType, itemID, variantID string, qty float64) {
		b8Sale(t, d, saleID, now, "completed", saleType, 0, 100)
		b8Line(t, d, saleID, 1, itemID, variantID, "n-"+saleID, qty, 0, 0, 100, 100)
	}
	// Small: 14 sold in-window → 14/7 = 2.0.
	seed("s1", "sale", "", "v-s", 14)
	// Medium: 7 sold, 7 returned → net 0 → absent.
	seed("s2", "sale", "", "v-m", 7)
	seed("s3", "return", "", "v-m", 7)
	// Large: no sales at all → absent.
	// Mug: item-direct sale (no variant) → must never appear in this map.
	seed("s4", "sale", "mug", "", 10)

	sevenDayTo := winTo()
	sevenDayFrom := sevenDayTo.Add(-7 * 24 * time.Hour)
	rates, err := repo.VariantDailySellRates(ctx, sevenDayFrom, sevenDayTo)
	if err != nil {
		t.Fatalf("VariantDailySellRates: %v", err)
	}
	if len(rates) != 1 {
		t.Fatalf("expected exactly 1 variant with net movement, got %#v", rates)
	}
	if rates["v-s"] != 2.0 {
		t.Fatalf("v-s rate = %v, want 2.0", rates["v-s"])
	}
	if _, ok := rates["v-m"]; ok {
		t.Fatalf("v-m netted to zero and must be absent: %#v", rates)
	}
	if _, ok := rates["v-l"]; ok {
		t.Fatalf("v-l never sold and must be absent: %#v", rates)
	}
	if _, ok := rates["mug"]; ok {
		t.Fatalf("an item-direct sale must never appear in the variant-keyed map: %#v", rates)
	}
	if _, ok := rates["tshirt"]; ok {
		t.Fatalf("variant sales must never be folded/rolled up into the parent item id: %#v", rates)
	}

	// ItemDailySellRates itself is untouched by this change — it still folds
	// every variant's sales into the parent item (relied on elsewhere).
	itemRates, err := repo.ItemDailySellRates(ctx, sevenDayFrom, sevenDayTo)
	if err != nil {
		t.Fatalf("ItemDailySellRates: %v", err)
	}
	if itemRates["tshirt"] != 2.0 { // only v-s's net 14/7 survives Medium's netted-to-zero
		t.Fatalf("tshirt (item-level fold) rate = %v, want 2.0", itemRates["tshirt"])
	}

	// SellRate: a variant-scoped row reads its own rate from variantRates,
	// never the item's combined ItemDailySellRates rate. An item-scoped row
	// reads ItemDirectDailySellRates (item-direct sales only), NEVER
	// ItemDailySellRates — see TestPOSRepo_ItemScopedRowWithVariants_
	// UsesItemDirectRateNotFoldedRate below for why the distinction matters
	// in practice (an item that has both its own stock AND variants).
	variantRow := LowStockItem{ItemID: "tshirt", VariantID: "v-s"}
	if got := variantRow.SellRate(itemRates, rates); got != 2.0 {
		t.Fatalf("variant row SellRate = %v, want its own 2.0 (not the item's combined rate)", got)
	}
	itemDirectRates, err := repo.ItemDirectDailySellRates(ctx, sevenDayFrom, sevenDayTo)
	if err != nil {
		t.Fatalf("ItemDirectDailySellRates: %v", err)
	}
	itemRow := LowStockItem{ItemID: "mug"}
	if got := itemRow.SellRate(itemDirectRates, rates); got != itemDirectRates["mug"] {
		t.Fatalf("item row SellRate = %v, want itemDirectRates[\"mug\"]=%v", got, itemDirectRates["mug"])
	}
}

// TestPOSRepo_ItemScopedRowWithVariants_UsesItemDirectRateNotFoldedRate is
// the mirror-image half of ut-docs#2089, found by independent review of the
// variant-row fix above: an item that has BOTH its own item-scoped
// inventory row AND variants (e.g. it kept item-level stock from before
// variants were added — GetLowStockItems' own doc comment names this case)
// must have its item-scoped row's prediction use ONLY its own item-direct
// sales, never ItemDailySellRates' variant-inclusive folded total. An
// item-scoped row's quantity never moves from a variant sale (variant sales
// decrement a variant-keyed inventory row, not this item-keyed one), so
// applying the folded rate against it reproduces the exact same bug shape
// the variant-row fix above exists to prevent, just on the other side: an
// item with healthy item-level stock and zero item-direct sales, but with a
// busy variant, would get misreported as running out purely from sales it
// never actually supplied.
func TestPOSRepo_ItemScopedRowWithVariants_UsesItemDirectRateNotFoldedRate(t *testing.T) {
	d := b8OpenDB(t, "itemwithvariants.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	b8Item(t, d, "hybrid", 1000, nil, 1)
	mustExec(t, d, `INSERT INTO item_variants (id, item_id, name, price) VALUES ('v-hybrid', 'hybrid', 'Only Variant', 1000)`)

	now := b8At(time.Now().Add(-2 * time.Hour))
	seed := func(saleID, itemID, variantID string, qty float64) {
		b8Sale(t, d, saleID, now, "completed", "sale", 0, 100)
		b8Line(t, d, saleID, 1, itemID, variantID, "n-"+saleID, qty, 0, 0, 100, 100)
	}
	// The item itself never sold directly — only its variant did, briskly
	// (14/7 = 2.0/day). ItemDailySellRates folds this into "hybrid" too.
	seed("s1", "", "v-hybrid", 14)

	sevenDayTo := winTo()
	sevenDayFrom := sevenDayTo.Add(-7 * 24 * time.Hour)

	itemDirectRates, err := repo.ItemDirectDailySellRates(ctx, sevenDayFrom, sevenDayTo)
	if err != nil {
		t.Fatalf("ItemDirectDailySellRates: %v", err)
	}
	if _, ok := itemDirectRates["hybrid"]; ok {
		t.Fatalf("item never sold directly — must be absent from ItemDirectDailySellRates, got %#v", itemDirectRates)
	}

	// Sanity: ItemDailySellRates (the OLD, still-folded map used elsewhere)
	// really does fold the variant's sale into the item, confirming this
	// test would have caught the bug had SellRate still read that map.
	foldedRates, err := repo.ItemDailySellRates(ctx, sevenDayFrom, sevenDayTo)
	if err != nil {
		t.Fatalf("ItemDailySellRates: %v", err)
	}
	if foldedRates["hybrid"] != 2.0 {
		t.Fatalf("foldedRates[\"hybrid\"] = %v, want 2.0 (sanity: ItemDailySellRates still folds variant sales)", foldedRates["hybrid"])
	}

	// The item-scoped row itself: healthy 40 units on hand, its own
	// item-direct rate is absent (never sold directly) → no prediction, not
	// a false running-out flag from the variant's busy rate.
	itemRow := LowStockItem{ItemID: "hybrid", CurrentQty: 40}
	if got := itemRow.SellRate(itemDirectRates, map[string]float64{}); got != 0 {
		t.Fatalf("item-scoped row SellRate = %v, want 0 (absent — never sold directly, not the variant's 2.0)", got)
	}
	if itemRow.IsRunningOut(itemRow.SellRate(itemDirectRates, map[string]float64{})) {
		t.Fatal("item-scoped row must not be flagged running out from a variant's sales it never supplied")
	}
}

func TestPOSRepo_Reports_EmptyDB(t *testing.T) {
	d := b8OpenDB(t, "empty.db")
	ctx := context.Background()
	repo := NewPOSRepo(d.DB)

	// A fresh DB is NOT empty: 001_init.sql seeds a demo catalog with stock
	// (but no sales). Clear inventory so DeadStock's empty path is real.
	mustExec(t, d, `DELETE FROM inventory`)

	if rows, err := repo.SalesByDay(ctx, winFrom(7), winTo(), 0, 0); err != nil || len(rows) != 0 {
		t.Fatalf("SalesByDay empty = (%v, %v)", rows, err)
	}
	if rows, err := repo.SlowItems(ctx, winFrom(7), winTo(), 5); err != nil || len(rows) != 0 {
		t.Fatalf("SlowItems empty = (%v, %v)", rows, err)
	}
	if rows, err := repo.DeadStock(ctx, winFrom(7), winTo(), 5); err != nil || len(rows) != 0 {
		t.Fatalf("DeadStock empty = (%v, %v)", rows, err)
	}
	if rows, err := repo.SalesForTaxWindow(ctx, winFrom(7), winTo()); err != nil || len(rows) != 0 {
		t.Fatalf("SalesForTaxWindow empty = (%v, %v)", rows, err)
	}
	if rows, err := repo.MarginByItem(ctx, winFrom(7), winTo(), 5); err != nil || len(rows) != 0 {
		t.Fatalf("MarginByItem empty = (%v, %v)", rows, err)
	}
	if total, count, err := repo.DayTotal(ctx, 0, time.Now()); err != nil || total != 0 || count != 0 {
		t.Fatalf("DayTotal empty = (%d, %d, %v)", total, count, err)
	}
	if rows, cats, err := repo.SeasonalForecast(ctx, 28, 5); err != nil || len(rows) != 0 || len(cats) != 0 {
		t.Fatalf("SeasonalForecast empty = (%v, %v, %v)", rows, cats, err)
	}
	if rows, err := repo.SalesByWeekday(ctx, winFrom(7), winTo(), 0, 0); err != nil || len(rows) != 0 {
		t.Fatalf("SalesByWeekday empty = (%v, %v)", rows, err)
	}
	if rows, err := repo.SalesByHour(ctx, winFrom(7), winTo(), 0, 0); err != nil || len(rows) != 0 {
		t.Fatalf("SalesByHour empty = (%v, %v)", rows, err)
	}
	if rates, err := repo.ItemDailySellRates(ctx, winFrom(7), winTo()); err != nil || len(rates) != 0 {
		t.Fatalf("ItemDailySellRates empty = (%#v, %v)", rates, err)
	}
	if total, tax, count, err := repo.RefundsByWindow(ctx, winFrom(7), winTo()); err != nil || total != 0 || tax != 0 || count != 0 {
		t.Fatalf("RefundsByWindow empty = (%d, %d, %d, %v)", total, tax, count, err)
	}

	// A closed DB must surface an error from every report, never a silent
	// empty result (batch-7 convention; also exercises the query-error wraps).
	_ = d.Close()
	if _, err := repo.SalesByDay(ctx, winFrom(7), winTo(), 0, 0); err == nil {
		t.Fatal("SalesByDay on a closed DB must error")
	}
	if _, err := repo.SlowItems(ctx, winFrom(7), winTo(), 5); err == nil {
		t.Fatal("SlowItems on a closed DB must error")
	}
	if _, err := repo.DeadStock(ctx, winFrom(7), winTo(), 5); err == nil {
		t.Fatal("DeadStock on a closed DB must error")
	}
	if _, err := repo.SalesForTaxWindow(ctx, winFrom(7), winTo()); err == nil {
		t.Fatal("SalesForTaxWindow on a closed DB must error")
	}
	if _, err := repo.MarginByItem(ctx, winFrom(7), winTo(), 5); err == nil {
		t.Fatal("MarginByItem on a closed DB must error")
	}
	if _, _, err := repo.DayTotal(ctx, 0, time.Now()); err == nil {
		t.Fatal("DayTotal on a closed DB must error")
	}
	if _, _, err := repo.SeasonalForecast(ctx, 28, 5); err == nil {
		t.Fatal("SeasonalForecast on a closed DB must error")
	}
	if _, err := repo.SalesByWeekday(ctx, winFrom(7), winTo(), 0, 0); err == nil {
		t.Fatal("SalesByWeekday on a closed DB must error")
	}
	if _, err := repo.SalesByHour(ctx, winFrom(7), winTo(), 0, 0); err == nil {
		t.Fatal("SalesByHour on a closed DB must error")
	}
	if _, err := repo.ItemDailySellRates(ctx, winFrom(7), winTo()); err == nil {
		t.Fatal("ItemDailySellRates on a closed DB must error")
	}
	if _, _, _, err := repo.RefundsByWindow(ctx, winFrom(7), winTo()); err == nil {
		t.Fatal("RefundsByWindow on a closed DB must error")
	}
}
