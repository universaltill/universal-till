package pages

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#7941 review: resolveLineStaff decides, per add, whether the sell
// screen asks "who did it?" and resolves a picked staff member.
func TestResolveLineStaff(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	ctx := context.Background()
	repo := data.NewStaffRepo(dp.Db)
	alex, err := repo.Create(ctx, "Alex")
	if err != nil {
		t.Fatal(err)
	}
	gone, err := repo.Create(ctx, "Jo")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.SetActive(ctx, gone.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := dp.Settings.Set(ctx, data.KeyAskStaff, "true"); err != nil {
		t.Fatal(err)
	}
	base := pos.BasketLine{ItemID: "itm1", SKU: "ABC", Name: "Apple"}

	if st, asked := resolveLineStaff(ctx, dp, base, alex.ID, false); asked || st != (pos.LineStaff{ID: alex.ID, Name: "Alex"}) {
		t.Fatalf("picked active staff: got %+v asked=%v, want Alex, no ask", st, asked)
	}
	if st, asked := resolveLineStaff(ctx, dp, base, gone.ID, false); !asked || st != (pos.LineStaff{}) {
		t.Fatalf("picked a deactivated staff member (stale popup): got %+v asked=%v, want ask again", st, asked)
	}
	if st, asked := resolveLineStaff(ctx, dp, base, "no-such-id", false); !asked || st != (pos.LineStaff{}) {
		t.Fatalf("picked an unknown id: got %+v asked=%v, want ask again", st, asked)
	}
	if st, asked := resolveLineStaff(ctx, dp, base, "", true); asked || st != (pos.LineStaff{}) {
		t.Fatalf("Skip: got %+v asked=%v, want nobody, no ask", st, asked)
	}
	if _, asked := resolveLineStaff(ctx, dp, base, "", false); !asked {
		t.Fatal("shop asks and nothing picked: want ask")
	}
	// The item's own "never ask" beats the shop switch.
	never := false
	if err := repo.SetItemAskStaff(ctx, "itm1", &never); err != nil {
		t.Fatal(err)
	}
	if _, asked := resolveLineStaff(ctx, dp, base, "", false); asked {
		t.Fatal("item set to never ask: want no ask")
	}
	// No active staff at all: never nag a sale.
	if err := repo.SetItemAskStaff(ctx, "itm1", nil); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetActive(ctx, alex.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, asked := resolveLineStaff(ctx, dp, base, "", false); asked {
		t.Fatal("no active staff: want no ask")
	}
}

// The paper receipt names the staff on each line only while the design's
// "Show who did each item" is ticked.
func TestBuildReceiptDoc_ShowStaff(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	ctx := context.Background()
	seedReceiptSale(t, dp, "sale1", "R001", "sale", "", 120, 0, 0)
	if _, err := dp.Db.Exec(`UPDATE sale_lines SET staff_id = 'st-a', staff_name = 'Alex' WHERE sale_id = 'sale1'`); err != nil {
		t.Fatal(err)
	}

	doc, err := buildReceiptDoc(ctx, dp, "R001")
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Lines) != 1 || strings.Contains(doc.Lines[0].Name, "Alex") {
		t.Fatalf("show_staff off (default): line = %+v, want no staff name", doc.Lines)
	}

	if err := dp.Settings.Set(ctx, keyReceiptShowStaff, "true"); err != nil {
		t.Fatal(err)
	}
	doc, err = buildReceiptDoc(ctx, dp, "R001")
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Lines) != 1 || doc.Lines[0].Name != "Apple (Alex)" {
		t.Fatalf("show_staff on: line = %+v, want %q", doc.Lines, "Apple (Alex)")
	}
}

// The on-screen receipt follows the same switch.
func TestRenderReceipt_ShowStaff(t *testing.T) {
	chdirRoot(t)
	initPagesI18n(t)
	lines := []pos.SaleLineInput{{Name: "Haircut", Qty: 1, UnitPrice: money.FromMinor(1500), StaffID: "st-a", StaffName: "Alex"}}
	render := func(rd receiptDesign) string {
		t.Helper()
		html, err := renderReceipt(httpx.FuncsFor("en"), "R-1", lines, nil, 1500, 0, 1500, true, 0, "", 0, nil, false, false, false, false, nil, nil, "S", rd, "", nil, "", nil, nil, "en", "en", 0)
		if err != nil {
			t.Fatal(err)
		}
		return html
	}
	if html := render(receiptDesign{}); strings.Contains(html, "receipt-line-staff") {
		t.Fatal("show_staff off: the screen receipt must not name the staff")
	}
	html := render(receiptDesign{ShowStaff: true})
	if !strings.Contains(html, `<small class="muted receipt-line-staff">Alex</small>`) {
		t.Fatalf("show_staff on: the screen receipt must name Alex on the line:\n%s", html)
	}
}

// A refund line copies who did the original line.
func TestRefundLinesFromForm_CopiesStaff(t *testing.T) {
	detail := data.SaleDetail{
		ID: "s1",
		Lines: []data.SaleDetailLine{{
			ID: "l1", Name: "Haircut", ItemID: "itm1", Qty: 1, UnitPrice: 1500, LineTotal: 1500,
			StaffID: "st-a", StaffName: "Alex",
		}},
	}
	guard := refundGuardState{
		returned: map[string]float64{}, refundedChargeByKey: map[string]int64{},
		returnedDiscount: map[string]int64{}, returnedDiscountByLine: map[string]int64{},
		returnedQtyByLine: map[string]float64{},
	}
	lines, _, _, err := refundLinesFromForm(detail, guard, "loc_main", true, url.Values{"qty_0": {"1"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 || lines[0].StaffID != "st-a" || lines[0].StaffName != "Alex" {
		t.Fatalf("refund lines = %+v, want the original line's staff (st-a, Alex)", lines)
	}
}
