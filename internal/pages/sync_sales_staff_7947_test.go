package pages

import (
	"context"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7947 (design §3.7, T0): a sale rung on an additional till reaches
// the main till with the staff member on each line, so the main till's staff
// report and Z BY STAFF count it under that person, not under Nobody.
func TestApplyJournal_CarriesStaffOnLines(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	ctx := context.Background()
	j := seedJournalSale("remote-staff", "T2-STAFF", "sale", "", "itm1", 1, 100)
	j.Sale.Lines = []data.SaleDetailLine{
		{Name: "Apple", SKU: "ABC", ItemID: "itm1", UnitPrice: 100, Qty: 1, LineTotal: 100, StaffID: "st-ali", StaffName: "Ali"},
		{Name: "Apple", SKU: "ABC", ItemID: "itm1", UnitPrice: 100, Qty: 1, LineTotal: 100},
	}
	j.Sale.Subtotal, j.Sale.Total = 200, 200
	j.Sale.Payments = []data.SaleDetailPayment{{Method: "cash", Amount: 200}}
	if applied, _, err := applyJournal(ctx, dp, "till-1", j); err != nil || !applied {
		t.Fatalf("replay: applied=%v err=%v", applied, err)
	}
	rows, err := dp.Db.QueryContext(ctx, `SELECT COALESCE(staff_id,''), COALESCE(staff_name,'') FROM sale_lines WHERE sale_id='remote-staff' ORDER BY line_no`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got [][2]string
	for rows.Next() {
		var id, name string
		_ = rows.Scan(&id, &name)
		got = append(got, [2]string{id, name})
	}
	if len(got) != 2 || got[0] != [2]string{"st-ali", "Ali"} || got[1] != [2]string{"", ""} {
		t.Fatalf("replayed staff = %v, want Ali on line 1 and nobody on line 2", got)
	}
}
