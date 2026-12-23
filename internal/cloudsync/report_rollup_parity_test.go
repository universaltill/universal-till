package cloudsync

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/reportlib"
)

// ut-docs#7947 (ADR-0280 §3.5): the till's report library derives its sales
// facts from a rollup it builds itself (reportlib.BuildRollupPart). That rollup
// must be the body this package uploads, field for field, or a report would
// show one figure on the till and another in my.
func TestReportRollup_SameAsUploadBody(t *testing.T) {
	f := seedAggFixture(t, "rollup_parity.db")
	// A refund, a second item with a fractional quantity, a card payment with
	// a tip and a staff member on a line: every bucket has something in it.
	aggExec(t, f.db, `INSERT INTO items (id, sku, name, base_price, is_active) VALUES ('item-2', 'SKU-2', 'Item 2', 500, 1)`)
	ts := aggAt(f.todayT)
	aggExec(t, f.db, `INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at, local_date, register_id, cashier_id)
VALUES ('s-ret', 'R-ret', 'completed', 'return', 'GBP', 1000, 0, 190, 1190, ?, date(?, 'localtime'), 'reg-A', 'u1'),
       ('s-two', 'R-two', 'completed', 'sale', 'GBP', 750, 50, 0, 700, ?, date(?, 'localtime'), 'reg-A', 'u1')`, ts, ts, ts, ts)
	aggExec(t, f.db, `INSERT INTO sale_lines (id, sale_id, line_no, item_id, name_snapshot, quantity, unit_price, line_discount, tax_rate_bp, tax_amount, total_before_tax, total_after_tax, staff_id, staff_name)
VALUES ('s-ret-l1', 's-ret', 1, 'item-1', 'Item 1', 1, 1190, 0, 1900, 190, 1000, 1190, NULL, NULL),
       ('s-two-l1', 's-two', 1, 'item-2', 'Item 2', 1.5, 500, 0, 0, 0, 750, 750, 'st-a', 'Ali')`)
	aggExec(t, f.db, `INSERT INTO payments (id, sale_id, method_id, amount, currency, change_given, tip_amount)
VALUES ('p-s-ret', 's-ret', 'cash', 1190, 'GBP', 0, 0), ('p-s-two', 's-two', 'card', 800, 'GBP', 0, 100)`)
	ctx := context.Background()
	repo := data.NewPOSRepo(f.db)
	keys, err := repo.SalesAggregateKeys(ctx, f.prevDay, f.today, "self-till")
	if err != nil || len(keys) != 2 {
		t.Fatalf("keys %+v err %v", keys, err)
	}
	for _, k := range keys {
		body, err := buildSalesAggregate(ctx, repo, "store-1", k, "self-till", false)
		if err != nil {
			t.Fatal(err)
		}
		var want reportlib.Rollup
		if err := json.Unmarshal(body, &want); err != nil {
			t.Fatal(err)
		}
		// The report library reads a rollup in two parts (the VAT bands, and
		// everything else); together they are the upload body.
		got, err := reportlib.BuildRollupPart(ctx, repo, k, "self-till", false)
		if err != nil {
			t.Fatal(err)
		}
		vat, err := reportlib.BuildRollupPart(ctx, repo, k, "self-till", true)
		if err != nil {
			t.Fatal(err)
		}
		got.ByVATRate = vat.ByVATRate
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s/%s:\n report library: %+v\n upload body:    %+v", k.BusinessDate, k.TillID, got, want)
		}
		// ut-docs#7947: the upload carries each item's sales value, always
		// (a nil would read as "this till does not report it").
		for _, it := range want.ByItemCategory {
			if it.SalesMinor == nil {
				t.Errorf("%s/%s: by_item_category %s has no sales_minor in the upload body: %s", k.BusinessDate, k.TillID, it.ItemOrCategoryID, body)
			}
		}
		if k.BusinessDate == f.today {
			for _, it := range want.ByItemCategory {
				if it.ItemOrCategoryID == "item-2" && *it.SalesMinor != 750 {
					t.Errorf("item-2 sales_minor = %d, want 750", *it.SalesMinor)
				}
			}
		}
		if k.BusinessDate == f.today && (len(want.ByStaff) != 1 || len(want.ByItemCategory) != 2 || len(want.ByPaymentMethod) != 2 || len(want.ByVATRate) == 0 || want.RefundCount != 1) {
			t.Fatalf("the fixture must fill every bucket: %+v", want)
		}
	}
}
