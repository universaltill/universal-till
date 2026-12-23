package reportlib

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/universaltill/universal-till/reports"
	"github.com/universaltill/universal-till/reportspec"
)

// sale adds a completed sale (or return) on local date day: one line of item
// at 20% VAT (total is VAT-inclusive), paid by method.
func (r rig) sale(t *testing.T, id, saleType, day, item, method string, qty float64, total int64) {
	t.Helper()
	tax := total / 6
	r.exec(t, `INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at, local_date, register_id)
VALUES (?, ?, 'completed', ?, 'GBP', ?, 0, ?, ?, ?, ?, 'reg-A')`, id, "R-"+id, saleType, total-tax, tax, total, day+"T12:00:00Z", day)
	r.exec(t, `INSERT INTO sale_lines (id, sale_id, line_no, item_id, name_snapshot, quantity, unit_price, line_discount, tax_rate_bp, tax_amount, total_before_tax, total_after_tax)
VALUES (?, ?, 1, ?, 'x', ?, ?, 0, 2000, ?, ?, ?)`, id+"-l1", id, item, qty, total, tax, total-tax, total)
	r.exec(t, `INSERT INTO payments (id, sale_id, method_id, amount, currency, change_given, tip_amount) VALUES (?, ?, ?, ?, 'GBP', 0, 0)`, "p-"+id, id, method, total)
}

// seedShop adds a small catalogue with stock and two days of sales.
func (r rig) seedShop(t *testing.T) (yesterday string) {
	t.Helper()
	yesterday = r.now.AddDate(0, 0, -1).Format("2006-01-02")
	r.exec(t, `INSERT INTO registers (id, name) VALUES ('reg-A', 'Front')`)
	r.exec(t, `INSERT INTO categories (id, name) VALUES ('c-hot', 'Hot drinks')`)
	r.exec(t, `INSERT INTO items (id, sku, name, base_price, category_id) VALUES
 ('it-fw', 'FW', 'Flat white', 300, 'c-hot'), ('it-tea', 'TEA', 'Tea', 200, 'c-hot'), ('it-bag', 'BAG', 'Bag', 50, NULL)`)
	r.exec(t, `INSERT INTO stock_locations (id, name) VALUES ('loc-1', 'Shop floor')`)
	r.exec(t, `INSERT INTO inventory (id, item_id, location_id, quantity) VALUES
 ('inv-fw', 'it-fw', 'loc-1', 10), ('inv-tea', 'it-tea', 'loc-1', 2.5), ('inv-bag', 'it-bag', 'loc-1', 40)`)
	r.sale(t, "s1", "sale", r.day, "it-fw", "cash", 2, 600)
	r.sale(t, "s2", "sale", r.day, "it-tea", "card", 1, 200)
	r.sale(t, "s3", "sale", yesterday, "it-fw", "card", 3, 900)
	r.sale(t, "s4", "return", r.day, "it-tea", "card", 1, 200)
	return yesterday
}

func TestLoaders_EveryCatalogueDatasetHasOne(t *testing.T) {
	for _, ds := range reportspec.Datasets {
		if !HasLoader(ds.ID) {
			t.Errorf("dataset %s has no loader on the till: its reports would show Needs a till update", ds.ID)
		}
	}
	if HasLoader("not_a_dataset") {
		t.Error("an unknown dataset has no loader")
	}
}

func rowBy(t *testing.T, res Result, dim, v string) map[string]int64 {
	t.Helper()
	for _, r := range res.Rows {
		if r.Dims[dim] == v {
			return r.Measures
		}
	}
	t.Fatalf("no row %s=%s in %+v", dim, v, res.Rows)
	return nil
}

// Every packed template is listed as runnable on a free, offline till and
// runs over the till's own data, with the figures the day's sales give.
func TestBuiltinTemplates_RunOfflineOnLocalPlan(t *testing.T) {
	r := newRig(t)
	r.seedShop(t)
	r.exec(t, `INSERT INTO staff (id, name) VALUES ('st-a', 'A')`)
	ctx := context.Background()
	es, err := r.lib.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defs, _ := reports.Templates()
	for _, d := range defs {
		if e := entry(t, es, d.ID); e.Status != StatusRunnable {
			t.Errorf("%s: status %s, want runnable", d.ID, e.Status)
		}
		if _, err := r.lib.Run(ctx, "builtin:"+d.ID, RunArgs{}); err != nil {
			t.Errorf("%s: run: %v", d.ID, err)
		}
	}
	run := func(id string, a RunArgs) Result {
		t.Helper()
		res, err := r.lib.Run(ctx, "builtin:"+id, a)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		return res
	}
	// Sales: completed sales only, returns counted and not netted.
	sum := run("sales_summary", RunArgs{Preset: "today"})
	if m := sum.Rows[0].Measures; m["net_sales_minor"] != 800 || m["sales_count"] != 2 || m["avg_sale_minor"] != 400 || m["refund_count"] != 1 {
		t.Errorf("sales_summary today = %v", m)
	}
	if m := run("sales_summary", RunArgs{}).Rows[0].Measures; m["net_sales_minor"] != 1700 || m["sales_count"] != 3 {
		t.Errorf("sales_summary last 7 days = %v", m)
	}
	// A ratio's total is the ratio of the totals (1700 / 3), never the sum of
	// each day's average.
	if over := run("sales_over_time", RunArgs{}); over.Totals["avg_sale_minor"] != 566 || over.Totals["net_sales_minor"] != 1700 {
		t.Errorf("sales_over_time totals = %v", over.Totals)
	}
	if res := run("sales_by_hour", RunArgs{Preset: "today"}); len(res.Rows) != 24 || res.Totals["net_sales_minor"] != 800 {
		t.Errorf("sales_by_hour: %d rows, totals %v", len(res.Rows), res.Totals)
	}
	// Payments: returns netted.
	pay := run("sales_by_payment_method", RunArgs{})
	if rowBy(t, pay, "payment_method", "cash")["amount_minor"] != 600 || rowBy(t, pay, "payment_method", "card")["amount_minor"] != 900 {
		t.Errorf("payments = %+v", pay.Rows)
	}
	// Items: names and categories from the till's own catalogue.
	top := run("top_items", RunArgs{})
	if rowBy(t, top, "item", "Flat white")["units_sold"] != 5 || rowBy(t, top, "item_id", "it-tea")["units_sold"] != 1 {
		t.Errorf("top_items = %+v", top.Rows)
	}
	if cat := run("sales_by_category", RunArgs{}); rowBy(t, cat, "category", "Hot drinks")["units_sold"] != 6 {
		t.Errorf("sales_by_category = %+v", cat.Rows)
	}
	// Stock has no period: on hand now, valued at the selling price.
	low := run("stock_low", RunArgs{})
	if len(low.Rows) != 1 || rowBy(t, low, "item", "Tea")["on_hand_milli"] != 2500 {
		t.Errorf("stock_low = %+v", low.Rows)
	}
	val := run("stock_value_by_category", RunArgs{})
	if m := rowBy(t, val, "category", "Hot drinks"); m["retail_value_minor"] != 3500 || m["on_hand_milli"] != 12500 {
		t.Errorf("stock value hot drinks = %v", m)
	}
	if m := rowBy(t, val, "category", Uncategorised); m["retail_value_minor"] != 2000 {
		t.Errorf("stock value uncategorised = %v", m)
	}
}

// sales_vat has no packed template; it is read through the same loader, with
// the Z report's banding (a return subtracts).
func TestSalesVATFacts_UseTheZReportBanding(t *testing.T) {
	r := newRig(t)
	r.seedShop(t)
	spec := reportspec.Spec{Dataset: "sales_vat", Measures: []string{"net_ex_vat_minor", "vat_minor"}, GroupBy: []string{"tax_rate"}}
	facts, _, err := r.lib.factsFor(context.Background(), spec, nil, reportspec.Window{From: r.day, To: r.day})
	if err != nil {
		t.Fatal(err)
	}
	var net, vat int64
	for _, f := range facts {
		if f.Dims["tax_rate"] != "2000" || f.Dims["day"] != r.day || f.Dims["till"] != "reg-A" {
			t.Fatalf("fact %+v", f)
		}
		net += f.Measures["net_ex_vat_minor"]
		vat += f.Measures["vat_minor"]
	}
	// 600 + 200 sold, 200 returned: 600 gross at 20% = 500 + 100.
	if net != 500 || vat != 100 {
		t.Fatalf("net %d vat %d", net, vat)
	}
}

// Over a bound the run is refused: no rows, never a partial table.
func TestRun_OverBudgetRefusedNotPartial(t *testing.T) {
	ctx := context.Background()
	for name, set := range map[string]func(*Library){
		"facts": func(l *Library) { l.Load.MaxFacts = 1 },
		"time":  func(l *Library) { l.Load.Budget = time.Nanosecond },
	} {
		for _, id := range []string{"sales_over_time", "top_items", "sales_by_payment_method", "stock_value_by_category"} {
			t.Run(name+"/"+id, func(t *testing.T) {
				r := newRig(t)
				r.seedShop(t)
				if _, err := r.lib.Run(ctx, "builtin:"+id, RunArgs{}); err != nil {
					t.Fatalf("within budget: %v", err)
				}
				set(r.lib)
				res, err := r.lib.Run(ctx, "builtin:"+id, RunArgs{})
				if !errors.Is(err, ErrOverBudget) {
					t.Fatalf("err = %v, want ErrOverBudget", err)
				}
				if len(res.Rows) != 0 || len(res.Totals) != 0 {
					t.Fatalf("a refused run must carry no figures: %+v", res)
				}
			})
		}
	}
}

// A (day, till) rollup is built once and reused until its source rows change.
func TestAggregateCache_RecomputesOnFingerprintChange(t *testing.T) {
	r := newRig(t)
	yesterday := r.seedShop(t)
	cache := NewAggregateCache()
	r.lib.Load.Cache = cache
	ctx := context.Background()
	run := func() int64 {
		t.Helper()
		res, err := r.lib.Run(ctx, "builtin:sales_summary", RunArgs{})
		if err != nil {
			t.Fatal(err)
		}
		return res.Rows[0].Measures["net_sales_minor"]
	}
	if got := run(); got != 1700 {
		t.Fatalf("first run = %d", got)
	}
	first := cache.Builds()
	if first != 2 {
		t.Fatalf("builds after the first run = %d, want one per (day, till)", first)
	}
	if got := run(); got != 1700 || cache.Builds() != first {
		t.Fatalf("an unchanged period must be served from the cache: %d, builds %d", got, cache.Builds())
	}
	// A late sale on yesterday moves only yesterday's fingerprint.
	r.sale(t, "late", "sale", yesterday, "it-tea", "cash", 1, 200)
	if got := run(); got != 1900 {
		t.Fatalf("after a late sale = %d, want 1900 (a stale cache would say 1700)", got)
	}
	if cache.Builds() != first+1 {
		t.Fatalf("builds = %d, want %d: only the changed day is rebuilt", cache.Builds(), first+1)
	}
	// A new local day rebuilds every entry once (what the fingerprint misses
	// is stale for a day at most).
	next := r.now.AddDate(0, 0, 1)
	r.lib.Now = func() time.Time { return next }
	if got := run(); got != 1900 || cache.Builds() != first+3 {
		t.Fatalf("next day: %d, builds %d want %d", got, cache.Builds(), first+3)
	}
}
