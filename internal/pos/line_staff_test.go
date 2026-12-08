package pos

import (
	"context"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/money"
)

// ut-docs#7941 review: who did a line (staff) on the sell screen.

var (
	alex = LineStaff{ID: "st-a", Name: "Alex"}
	sam  = LineStaff{ID: "st-s", Name: "Sam"}
)

// The staff belongs to one add: the scan cache keeps the line without it, so
// the next plain scan of the same code is nobody's, and a rescan by someone
// else is its own line.
func TestScanQtyStaff_StaffDoesNotLeakThroughScanCache(t *testing.T) {
	res := &countingResolver{lines: map[string]BasketLine{"CUT": {SKU: "CUT", ItemID: "cut", Name: "Haircut", PriceCents: money.FromMinor(1500)}}}
	s := NewServiceWithResolver(Config{TaxRateBasisPoints: 2000}, res)

	if _, found, _ := s.ScanQtyStaff("CUT", 1, alex); !found {
		t.Fatal("premise: CUT resolves")
	}
	if got := s.scanCache["CUT"]; got.StaffID != "" || got.StaffName != "" {
		t.Fatalf("scan cache carries staff %q/%q, want none", got.StaffID, got.StaffName)
	}
	s.ScanQty("CUT", 1)                      // cache hit, nobody
	b, _, _ := s.ScanQtyStaff("CUT", 1, sam) // cache hit, Sam
	if res.calls != 1 {
		t.Fatalf("resolver calls = %d, want 1 (the later scans hit the cache)", res.calls)
	}
	if len(b.Lines) != 3 {
		t.Fatalf("lines = %+v, want 3 (Alex, nobody, Sam)", b.Lines)
	}
	want := []string{"Alex", "", "Sam"}
	for i, l := range b.Lines {
		if l.StaffName != want[i] || l.Qty != 1 {
			t.Errorf("line %d = %q x%v, want %q x1", i, l.StaffName, l.Qty, want[i])
		}
	}
	// The same staff again merges into their own line.
	b, _, _ = s.ScanQtyStaff("CUT", 1, alex)
	if len(b.Lines) != 3 || b.Lines[0].Qty != 2 {
		t.Fatalf("Alex again: lines = %+v, want Alex's line at qty 2", b.Lines)
	}
}

// The last-resort fallback (the resolver no longer answers for a code already
// in the basket) bumps only a line done by the same staff.
func TestScanQtyStaff_FallbackBumpKeepsStaffApart(t *testing.T) {
	s := NewServiceWithResolver(Config{TaxRateBasisPoints: 2000}, mapResolver{})
	// Added straight (never cached), so a later scan reaches the fallback.
	s.AddLineWithModifiersStaff(BasketLine{SKU: "CUT", Name: "Haircut", PriceCents: money.FromMinor(1500)}, 1, nil, alex)

	b, found, _ := s.ScanQtyStaff("CUT", 1, sam)
	if found || len(b.Lines) != 1 || b.Lines[0].Qty != 1 {
		t.Fatalf("Sam's rescan bumped Alex's line: found=%v lines=%+v", found, b.Lines)
	}
	b, found, _ = s.ScanQtyWithResult("CUT", 1)
	if found || b.Lines[0].Qty != 1 {
		t.Fatalf("a nobody rescan bumped Alex's line: found=%v lines=%+v", found, b.Lines)
	}
	b, found, _ = s.ScanQtyStaff("CUT", 1, alex)
	if !found || len(b.Lines) != 1 || b.Lines[0].Qty != 2 {
		t.Fatalf("Alex's own rescan: found=%v lines=%+v, want Alex's line at qty 2", found, b.Lines)
	}
}

func TestSetLineStaff(t *testing.T) {
	s := NewServiceWithResolver(Config{TaxRateBasisPoints: 2000}, mapResolver{
		"CUT": {SKU: "CUT", Name: "Haircut", PriceCents: money.FromMinor(1500)},
	})
	b, _, _ := s.ScanQtyStaff("CUT", 1, alex)
	key := b.Lines[0].LineKey

	b, ok := s.SetLineStaff(key, sam)
	if !ok || b.Lines[0].StaffID != "st-s" || b.Lines[0].StaffName != "Sam" {
		t.Fatalf("change to Sam: ok=%v line=%+v", ok, b.Lines[0])
	}
	b, ok = s.SetLineStaff(key, LineStaff{})
	if !ok || b.Lines[0].StaffID != "" || b.Lines[0].StaffName != "" {
		t.Fatalf("clear: ok=%v line=%+v", ok, b.Lines[0])
	}
	if _, ok := s.SetLineStaff("no-such-key", alex); ok {
		t.Fatal("an unknown line key must report false")
	}
}

// A held basket keeps who did each line.
func TestHoldRestoreKeepsStaff(t *testing.T) {
	s := NewServiceWithResolver(Config{TaxRateBasisPoints: 2000}, mapResolver{
		"CUT": {SKU: "CUT", Name: "Haircut", PriceCents: money.FromMinor(1500)},
	})
	s.ScanQtyStaff("CUT", 1, alex)
	snap := s.Snapshot()
	if len(snap.Lines) != 1 || snap.Lines[0].StaffID != "st-a" || snap.Lines[0].StaffName != "Alex" {
		t.Fatalf("snapshot line = %+v, want Alex", snap.Lines)
	}
}

// CompleteSale stores the staff (id + name snapshot) on the sale line.
func TestCompleteSale_StoresLineStaff(t *testing.T) {
	ctx := context.Background()
	db := setupSaleDB(t)
	defer db.Close()
	_, _ = db.Exec(`INSERT INTO stock_locations(id,name) VALUES('loc1','Main')`)
	_, _ = db.Exec(`INSERT INTO items(id, sku, name, base_price, is_active) VALUES('itm1','CUT','Haircut', 1500, 1)`)
	_, _ = db.Exec(`INSERT INTO inventory(id, item_id, variant_id, location_id, quantity, updated_at) VALUES('inv1','itm1',NULL,'loc1',5,datetime('now'))`)
	_, _ = db.Exec(`INSERT INTO payment_methods(id,name,type,is_active) VALUES('cash','Cash','cash',1)`)

	saleID, err := CompleteSale(ctx, db, SaleInput{
		SaleType: "sale",
		Currency: "GBP",
		Lines: []SaleLineInput{
			{ItemID: "itm1", SKU: "CUT", Name: "Haircut", Qty: 1, UnitPrice: 1500, LocationID: "loc1", StaffID: "st-a", StaffName: "Alex"},
			{ItemID: "itm1", SKU: "CUT", Name: "Haircut", Qty: 1, UnitPrice: 1500, LocationID: "loc1"},
		},
		Payments: []PaymentInput{{MethodID: "cash", Amount: 3000}},
	})
	if err != nil {
		t.Fatal(err)
	}
	detail, ok, err := data.NewPOSRepo(db).GetSaleDetailByID(ctx, saleID)
	if err != nil || !ok {
		t.Fatalf("GetSaleDetailByID: ok=%v err=%v", ok, err)
	}
	if len(detail.Lines) != 2 {
		t.Fatalf("lines = %+v, want 2", detail.Lines)
	}
	if l := detail.Lines[0]; l.StaffID != "st-a" || l.StaffName != "Alex" {
		t.Fatalf("line 1 staff = %q/%q, want st-a/Alex", l.StaffID, l.StaffName)
	}
	if l := detail.Lines[1]; l.StaffID != "" || l.StaffName != "" {
		t.Fatalf("line 2 staff = %q/%q, want none", l.StaffID, l.StaffName)
	}
	var nulls int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sale_lines WHERE sale_id = ? AND staff_id IS NULL AND staff_name IS NULL`, saleID).Scan(&nulls); err != nil {
		t.Fatal(err)
	}
	if nulls != 1 {
		t.Fatalf("a staffless line must store NULLs, got %d such rows", nulls)
	}
}
