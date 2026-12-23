package data

import (
	"context"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/money"
)

// ut-docs#7947 AC3/AC4 (Tester): a voided sale or one still open carries staff
// lines too, and must change no row, not in the report facts, the drill-down
// or the Z report's BY STAFF. A whole-basket discount is not split onto the
// staff line: the line keeps its own total. The shared fixture's voided sale
// has no lines, so it could not show either rule.
func TestStaffSales_VoidedAndOpenSalesCountNothingBasketDiscountNotSplit(t *testing.T) {
	f := staffFixture(t)
	repo := NewPOSRepo(f.d.DB)
	ctx := context.Background()
	before, err := repo.StaffSalesByDay(ctx, f.day, f.day)
	if err != nil {
		t.Fatal(err)
	}
	alexBefore := findStaff(before, f.day, "st-alex")
	if alexBefore == nil {
		t.Fatalf("fixture has no Alex row: %+v", before)
	}

	// A voided sale and an open (not yet paid) sale, each with an Alex line.
	for _, st := range []string{"voided", "open"} {
		id := "x-" + st
		saSale(t, f.d, id, f.today.Add(5*time.Hour), st, "sale", "", "reg-A", "u1", 1000, 0, 190, 1190)
		b8Line(t, f.d, id, 1, "item-1", "", "Item 1", 1, 1900, 190, 1000, 1190)
		mustExec(t, f.d, `UPDATE sale_lines SET staff_id = 'st-alex', staff_name = 'Alex' WHERE sale_id = ?`, id)
	}
	after, err := repo.StaffSalesByDay(ctx, f.day, f.day)
	if err != nil {
		t.Fatal(err)
	}
	if a := findStaff(after, f.day, "st-alex"); a == nil || *a != *alexBefore {
		t.Fatalf("voided/open sales changed Alex: before %+v after %+v", alexBefore, a)
	}
	lines, err := repo.StaffLines(ctx, "st-alex", f.day, f.day, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if l.SaleID == "x-voided" || l.SaleID == "x-open" {
			t.Fatalf("drill-down lists a %s sale's line: %+v", l.SaleID, l)
		}
	}
	z, err := repo.StaffSalesForInstantWindow(ctx, f.today.Add(-12*time.Hour), f.today.Add(12*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(z) == 0 || z[0].StaffID != "st-alex" || z[0].Net != alexBefore.Net {
		t.Fatalf("Z BY STAFF counts a voided/open sale: %+v (want Alex net %v)", z, alexBefore.Net)
	}

	// A completed sale with a 500 basket discount: the sale total drops, the
	// staff line keeps its 1190, so Alex goes up by 1190, not 690.
	saSale(t, f.d, "x-basket", f.today.Add(6*time.Hour), "completed", "sale", "", "reg-A", "u1", 1000, 500, 190, 690)
	b8Line(t, f.d, "x-basket", 1, "item-1", "", "Item 1", 1, 1900, 190, 1000, 1190)
	mustExec(t, f.d, `UPDATE sale_lines SET staff_id = 'st-alex', staff_name = 'Alex' WHERE sale_id = 'x-basket'`)
	after, _ = repo.StaffSalesByDay(ctx, f.day, f.day)
	if a := findStaff(after, f.day, "st-alex"); a == nil || a.Net != alexBefore.Net.Add(money.FromMinor(1190)) || a.Lines != alexBefore.Lines+1 {
		t.Fatalf("basket discount: Alex %+v, want net %v + 11.90 and one more line", a, alexBefore.Net)
	}
}
