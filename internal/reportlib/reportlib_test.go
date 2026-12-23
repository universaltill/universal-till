package reportlib

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/testsupport"
	"github.com/universaltill/universal-till/reports"
	"github.com/universaltill/universal-till/reportspec"
)

type rig struct {
	d   *db.DB
	lib *Library
	now time.Time
	day string
}

func newRig(t *testing.T) rig {
	t.Helper()
	d, err := db.Open(testsupport.MigratedDBFile(t, "reportlib.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	now := time.Now()
	return rig{d: d, now: now, day: now.Format("2006-01-02"), lib: &Library{
		Defs:     data.NewReportDefinitionsRepo(d.DB),
		Plugins:  data.NewPluginRepo(d.DB),
		POS:      data.NewPOSRepo(d.DB),
		Settings: data.NewSettingsRepo(d.DB),
		Now:      func() time.Time { return now },
		Loc:      time.Local,
	}}
}

func (r rig) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := r.d.DB.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// line adds a completed sale (or return) on local date day with one line.
func (r rig) line(t *testing.T, id, saleType, day, staffID, staffName string, qty float64, total int64) {
	t.Helper()
	r.exec(t, `INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, tax_total, total, created_at, local_date)
VALUES (?, ?, 'completed', ?, 'GBP', ?, 0, ?, ?, ?)`, id, "R-"+id, saleType, total, total, day+"T10:00:00Z", day)
	var sid, sname any
	if staffID != "" {
		sid, sname = staffID, staffName
	}
	r.exec(t, `INSERT OR IGNORE INTO tax_codes (id, name, rate_basis_points, is_active) VALUES ('tax-0', 'Zero', 0, 1)`)
	r.exec(t, `INSERT OR IGNORE INTO items (id, sku, name, base_price, tax_code_id) VALUES ('it-cut', 'CUT', 'Haircut', 1500, 'tax-0')`)
	r.exec(t, `INSERT INTO sale_lines (id, sale_id, line_no, item_id, name_snapshot, quantity, unit_price, tax_rate_bp, tax_amount, total_before_tax, total_after_tax, staff_id, staff_name)
VALUES (?, ?, 1, 'it-cut', 'Haircut', ?, ?, 0, 0, ?, ?, ?, ?)`, id+"-l1", id, qty, total, total, total, sid, sname)
}

func (r rig) seedStaffDay(t *testing.T) {
	t.Helper()
	r.exec(t, `INSERT INTO staff (id, name, sort) VALUES ('st-a', 'A', 1), ('st-b', 'B', 2)`)
	r.line(t, "a1", "sale", r.day, "st-a", "A", 1, 1500)
	r.line(t, "a2", "sale", r.day, "st-a", "A", 1, 1500)
	r.line(t, "b1", "sale", r.day, "st-b", "B", 1, 2000)
	r.line(t, "n1", "sale", r.day, "", "", 1, 500)
}

func (r rig) setPlan(t *testing.T, plan string) {
	t.Helper()
	s := data.NewSettingsRepo(r.d.DB)
	for k, v := range map[string]string{
		entitlement.KeyPlan: plan, entitlement.KeySubscriptionStatus: "active",
		entitlement.KeyLastConfirmedAt: r.now.UTC().Format(time.RFC3339),
	} {
		if err := s.Set(context.Background(), k, v); err != nil {
			t.Fatal(err)
		}
	}
}

func entry(t *testing.T, es []Entry, id string) Entry {
	t.Helper()
	for _, e := range es {
		if e.Def.ID == id {
			return e
		}
	}
	t.Fatalf("%s not listed in %+v", id, es)
	return Entry{}
}

func row(t *testing.T, res Result, staffID string) map[string]int64 {
	t.Helper()
	for _, r := range res.Rows {
		if r.Dims["staff_id"] == staffID {
			return r.Measures
		}
	}
	t.Fatalf("no row for %s in %+v", staffID, res.Rows)
	return nil
}

// AC1/AC9/AC15: on a free local till with no account and no network, Sales
// by staff is listed and runs over the till's own lines; Nobody is apart.
func TestSalesByStaff_RunsOfflineOnLocalPlan(t *testing.T) {
	r := newRig(t)
	r.seedStaffDay(t)
	es, err := r.lib.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if e := entry(t, es, "sales_by_staff"); e.Status != StatusRunnable {
		t.Fatalf("status %s, want runnable on the local plan", e.Status)
	}
	res, err := r.lib.Run(context.Background(), "builtin:sales_by_staff", RunArgs{})
	if err != nil {
		t.Fatal(err)
	}
	a, b := row(t, res, "st-a"), row(t, res, "st-b")
	if a["net_sales_minor"] != 3000 || a["line_count"] != 2 || a["units_sold"] != 2 || b["net_sales_minor"] != 2000 || b["line_count"] != 1 {
		t.Fatalf("A %v B %v", a, b)
	}
	if len(res.Rows) != 2 || res.Rows[0].Dims["staff"] != "A" {
		t.Fatalf("Nobody must not be a row, A first: %+v", res.Rows)
	}
	if res.Nobody.Net.Minor() != 500 || res.Nobody.Lines != 1 {
		t.Fatalf("nobody = %+v", res.Nobody)
	}
	if res.Totals["net_sales_minor"] != 5000 {
		t.Fatalf("totals %v", res.Totals)
	}
}

// AC2: a refund today of a line sold last week lowers A's net today.
func TestSalesByStaff_RefundCountsOnItsOwnDay(t *testing.T) {
	r := newRig(t)
	r.seedStaffDay(t)
	lastWeek := r.now.AddDate(0, 0, -7).Format("2006-01-02")
	r.line(t, "old", "sale", lastWeek, "st-a", "A", 1, 1000)
	r.line(t, "ref", "return", r.day, "st-a", "A", 1, 1000)
	res, err := r.lib.Run(context.Background(), "builtin:sales_by_staff", RunArgs{})
	if err != nil {
		t.Fatal(err)
	}
	if a := row(t, res, "st-a"); a["net_sales_minor"] != 2000 || a["refunded_minor"] != 1000 || a["line_count"] != 2 {
		t.Fatalf("A today %v", a)
	}
}

// Period, custom dates and the group-by swap.
func TestSalesByStaff_PeriodAndGroupBy(t *testing.T) {
	r := newRig(t)
	r.seedStaffDay(t)
	yesterday := r.now.AddDate(0, 0, -1).Format("2006-01-02")
	r.line(t, "y1", "sale", yesterday, "st-b", "B", 1, 700)
	res, err := r.lib.Run(context.Background(), "builtin:sales_by_staff", RunArgs{Preset: "yesterday"})
	if err != nil || len(res.Rows) != 1 || row(t, res, "st-b")["net_sales_minor"] != 700 {
		t.Fatalf("yesterday: %+v %v", res.Rows, err)
	}
	res, err = r.lib.Run(context.Background(), "builtin:sales_by_staff", RunArgs{From: yesterday, To: r.day, GroupBy: "day"})
	if err != nil || len(res.Rows) != 2 || res.Rows[0].Dims["day"] != yesterday || res.GroupBy[0] != "day" {
		t.Fatalf("by day: %+v %v", res, err)
	}
	if _, err := r.lib.Run(context.Background(), "builtin:sales_by_staff", RunArgs{GroupBy: "hour"}); err == nil {
		t.Fatal("a group-by not offered by the report must be refused")
	}
}

// AC15 and the catalogue-version rule (AC7): a feed definition above the
// shop's plan is listed as needing that plan and does not run; one written
// for a newer catalogue is listed as needing a till update and does not run.
func TestList_PlanGateAndNewerCatalogue(t *testing.T) {
	r := newRig(t)
	r.seedStaffDay(t)
	ctx := context.Background()
	spec := `{"dataset":"sales_staff","measures":["net_sales_minor"],"group_by":["staff"],"window":{"preset":"today"},"sort":{"by":"net_sales_minor","desc":true},"limit":10,"chart":"bar"}`
	if err := r.lib.Defs.ReplaceShop(ctx, []data.ReportDefinition{
		{ID: "free_shop", Source: "shop", Version: 1, Title: "Shop all", SpecJSON: spec, Plans: "all", CatalogueVersion: 1},
		{ID: "paid_staff", Source: "shop", Version: 1, Title: "Paid", SpecJSON: spec, Plans: "local_plus", CatalogueVersion: 1},
		{ID: "future", Source: "shop", Version: 1, Title: "Future", SpecJSON: `{"dataset":"sales_staff_hours"}`, Plans: "all", CatalogueVersion: 99},
		{ID: "broken", Source: "shop", Version: 1, Title: "Broken", SpecJSON: `{"dataset":"sales","limit":0}`, Plans: "all", CatalogueVersion: 1},
		{ID: "cafe_only", Source: "shop", Version: 1, Title: "Cafe", SpecJSON: spec, Plans: "all", ShopTypes: `["cafe"]`, CatalogueVersion: 1},
		{ID: "no_loader", Source: "shop", Version: 1, Title: "VAT", Plans: "all", CatalogueVersion: 1,
			SpecJSON: `{"dataset":"sales_vat","measures":["vat_minor"],"group_by":["tax_rate"],"window":{"preset":"today"},"sort":{"by":"vat_minor","desc":true},"limit":10,"chart":"bar"}`},
	}); err != nil {
		t.Fatal(err)
	}
	_ = data.NewSettingsRepo(r.d.DB).Set(ctx, "shop.type", "barber")
	es, err := r.lib.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if e := entry(t, es, "paid_staff"); e.Status != StatusNeedsPlan || e.NeedPlan != "local_plus" {
		t.Fatalf("paid on local: %+v", e)
	}
	// Design §3.1: a shop's own report needs a paid plan even when it says
	// "all"; the built-in "all" runs on the free plan.
	if e := entry(t, es, "free_shop"); e.Status != StatusNeedsPlan || e.NeedPlan != "local_plus" {
		t.Fatalf("shop report on local: %+v", e)
	}
	if e := entry(t, es, "sales_by_staff"); e.Status != StatusRunnable || e.Key() != "builtin:sales_by_staff" {
		t.Fatalf("built-in on local: %+v", e)
	}
	if _, err := r.lib.Run(ctx, "shop:paid_staff", RunArgs{}); !errors.Is(err, ErrNotRunnable) {
		t.Fatalf("paid run on local: %v", err)
	}
	if e := entry(t, es, "future"); e.Status != StatusNeedsUpdate {
		t.Fatalf("future: %+v", e)
	}
	if _, err := r.lib.Run(ctx, "shop:future", RunArgs{}); !errors.Is(err, ErrNotRunnable) {
		t.Fatalf("future run: %v", err)
	}
	// Every catalogue dataset has a loader since T3 (TestLoaders_EveryCatalogueDatasetHasOne),
	// so a shop report on sales_vat is gated by the plan alone.
	if e := entry(t, es, "no_loader"); e.Status != StatusNeedsPlan {
		t.Fatalf("a shop report on sales_vat on the local plan: %+v", e)
	}
	for _, e := range es {
		if e.Def.ID == "broken" || e.Def.ID == "cafe_only" {
			t.Fatalf("%s must not be listed (invalid / other shop type)", e.Def.ID)
		}
	}
	r.setPlan(t, "local_plus")
	es, _ = r.lib.List(ctx)
	if e := entry(t, es, "paid_staff"); e.Status != StatusRunnable {
		t.Fatalf("paid on local_plus: %+v", e)
	}
	if _, err := r.lib.Run(ctx, "shop:paid_staff", RunArgs{}); err != nil {
		t.Fatalf("paid run on local_plus: %v", err)
	}
}

// Owner 2026-12-22: Sales by staff shows only on a till that uses the staff
// ("who did it") list.
func TestList_StaffReportHiddenWithoutStaffList(t *testing.T) {
	r := newRig(t)
	es, err := r.lib.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		if e.Def.ID == "sales_by_staff" {
			t.Fatal("no staff list and no staff on any line: the staff report must not be offered")
		}
	}
	r.exec(t, `INSERT INTO staff (id, name) VALUES ('st-a', 'A')`)
	es, _ = r.lib.List(context.Background())
	entry(t, es, "sales_by_staff")
}

func TestStaffLines_DrillDown(t *testing.T) {
	r := newRig(t)
	r.seedStaffDay(t)
	r.line(t, "ref", "return", r.day, "st-a", "A", 1, 1500)
	lines, w, err := r.lib.StaffLines(context.Background(), "st-a", RunArgs{})
	if err != nil || len(lines) != 3 || w.From != r.day {
		t.Fatalf("lines %+v window %+v err %v", lines, w, err)
	}
}

// Design §7.3: plugin definitions are read from plugin_entries, never stored
// in report_definitions; Ingest refuses any source but builtin and shop.
func TestIngest_RefusesPluginSource(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	defs, _ := reports.Templates()
	d := defs[0]
	d.ID = "from_plugin"
	for _, src := range []string{"plugin", "staff", "public", ""} {
		if err := Ingest(ctx, r.lib.Defs, src, []reportspec.Definition{d}); err == nil {
			t.Fatalf("Ingest(%q) must refuse", src)
		}
	}
	rows, _ := r.lib.Defs.List(ctx)
	for _, row := range rows {
		if row.ID == "from_plugin" {
			t.Fatalf("stored %+v", row)
		}
	}
}

// Design §7.5: the templates are seeded at start, and by List only when the
// table holds no built-in; opening the tab is not a write per visit.
func TestList_SeedsOnlyWhenNoBuiltin(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.lib.List(ctx); err != nil {
		t.Fatal(err)
	}
	if has, _ := r.lib.Defs.HasBuiltin(ctx); !has {
		t.Fatal("List on an empty table seeds the templates")
	}
	r.exec(t, `UPDATE report_definitions SET title = 'Marked', version = 0 WHERE source = 'builtin'`)
	_, _ = r.lib.List(ctx)
	if b, _, _ := storedDef(ctx, r.lib.Defs, "builtin", "sales_by_staff"); b.Title != "Marked" {
		t.Fatalf("List re-seeded with a built-in present: %+v", b)
	}
	if err := SeedTemplates(ctx, r.lib.Defs); err != nil {
		t.Fatal(err)
	}
	if b, _, _ := storedDef(ctx, r.lib.Defs, "builtin", "sales_by_staff"); b.Title == "Marked" {
		t.Fatal("the start-up seed upgrades a lower stored version")
	}
}
