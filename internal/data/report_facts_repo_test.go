package data

import (
	"context"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/money"
)

// ut-docs#7947: the till's sales_staff facts follow salesAggregateStaff's rules
// (completed sale lines minus return lines, line discounts in, Nobody apart,
// voids out), per local day and staff member, named from the roster.
func staffFixture(t *testing.T) saFixture {
	t.Helper()
	f := seedSalesAggregateFixture(t)
	mustExec(t, f.d, `INSERT INTO staff (id, name, sort) VALUES ('st-alex', 'Alex', 1), ('st-sam', 'Sam', 2)`)
	for _, q := range []string{
		// s1 (2x 1190 total) + s3 (1071 after a 100 line discount) by Alex.
		`UPDATE sale_lines SET staff_id = 'st-alex', staff_name = 'Alex' WHERE sale_id IN ('s1', 's3', 's4')`,
		// s2 (535) by Sam, and its refund r1 (535) credited to Sam.
		`UPDATE sale_lines SET staff_id = 'st-sam', staff_name = 'Sam' WHERE sale_id IN ('s2', 'r1')`,
		// yesterday: s5 by Sam; s6 by nobody.
		`UPDATE sale_lines SET staff_id = 'st-sam', staff_name = 'Sam' WHERE sale_id = 's5'`,
	} {
		mustExec(t, f.d, q)
	}
	return f
}

func findStaff(rows []StaffSales, day, id string) *StaffSales {
	for i := range rows {
		if rows[i].Day == day && rows[i].StaffID == id {
			return &rows[i]
		}
	}
	return nil
}

func TestStaffSalesByDay_SaleMinusRefundAndNobodyApart(t *testing.T) {
	f := staffFixture(t)
	repo := NewPOSRepo(f.d.DB)
	rows, err := repo.StaffSalesByDay(context.Background(), f.prevDay, f.day)
	if err != nil {
		t.Fatal(err)
	}
	// Alex today: s1 1190 + s3 1071 + s4 1190 (a replica's sale is still a
	// sale of this shop's till data) = 3451, qty 4, 3 lines.
	alex := findStaff(rows, f.day, "st-alex")
	if alex == nil || alex.Net != money.FromMinor(1190+1071+1190) || alex.Qty != 4 || alex.Lines != 3 || alex.Refunded != money.FromMinor(0) || alex.Name != "Alex" {
		t.Fatalf("alex today = %+v", alex)
	}
	// Sam today: 535 sold, 535 refunded -> net 0, 1 line, refunded 535.
	sam := findStaff(rows, f.day, "st-sam")
	if sam == nil || !sam.Net.IsZero() || sam.Lines != 1 || sam.Refunded != money.FromMinor(535) || sam.Qty != 0 {
		t.Fatalf("sam today = %+v", sam)
	}
	// Yesterday: Sam 535; the untagged line is a Nobody row of its own.
	if s := findStaff(rows, f.prevDay, "st-sam"); s == nil || s.Net != money.FromMinor(535) {
		t.Fatalf("sam yesterday = %+v", s)
	}
	if n := findStaff(rows, f.prevDay, ""); n == nil || n.Net != money.FromMinor(100) || n.Lines != 1 {
		t.Fatalf("nobody yesterday = %+v", n)
	}
	// The voided sale v1 has no lines; nothing else on any row.
	if len(rows) != 4 {
		t.Fatalf("rows = %+v, want 4", rows)
	}
}

func TestStaffSalesByDay_RenamedShowsRosterNameOnce(t *testing.T) {
	f := staffFixture(t)
	// The roster now says "Ali"; old lines keep the "Alex" snapshot.
	mustExec(t, f.d, `UPDATE staff SET name = 'Ali' WHERE id = 'st-alex'`)
	mustExec(t, f.d, `UPDATE sale_lines SET staff_name = 'Alexander' WHERE sale_id = 's3'`)
	rows, err := NewPOSRepo(f.d.DB).StaffSalesByDay(context.Background(), f.day, f.day)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range rows {
		if r.StaffID == "st-alex" {
			n++
			if r.Name != "Ali" {
				t.Fatalf("name = %q, want the roster's Ali", r.Name)
			}
		}
	}
	if n != 1 {
		t.Fatalf("one row per id, got %d: %+v", n, rows)
	}
	// A removed roster entry falls back to the line's own name.
	mustExec(t, f.d, `DELETE FROM staff WHERE id = 'st-sam'`)
	rows, _ = NewPOSRepo(f.d.DB).StaffSalesByDay(context.Background(), f.day, f.day)
	if s := findStaff(rows, f.day, "st-sam"); s == nil || s.Name != "Sam" {
		t.Fatalf("removed staff = %+v", s)
	}
}

func TestStaffSalesByDay_PennyLinesAddUpExactly(t *testing.T) {
	f := staffFixture(t)
	for i := 0; i < 7; i++ {
		id := "p" + string(rune('a'+i))
		saSale(t, f.d, id, f.today, "completed", "sale", "", "reg-A", "u1", 1, 0, 0, 1)
		b8Line(t, f.d, id, 1, "item-2", "", "Penny", 1, 0, 0, 1, 1)
		mustExec(t, f.d, `UPDATE sale_lines SET staff_id = 'st-sam', staff_name = 'Sam' WHERE sale_id = ?`, id)
	}
	rows, _ := NewPOSRepo(f.d.DB).StaffSalesByDay(context.Background(), f.day, f.day)
	if s := findStaff(rows, f.day, "st-sam"); s == nil || s.Net != money.FromMinor(7) || s.Lines != 8 {
		t.Fatalf("sam = %+v, want net 0.07 (535-535+7) and 8 lines", s)
	}
}

func TestStaffSalesForInstantWindow_OmittedWithoutStaff(t *testing.T) {
	f := seedSalesAggregateFixture(t)
	repo := NewPOSRepo(f.d.DB)
	from, to := f.today.Add(-12*time.Hour), f.today.Add(12*time.Hour)
	rows, err := repo.StaffSalesForInstantWindow(context.Background(), from, to)
	if err != nil || rows != nil {
		t.Fatalf("no staff on any line: rows %+v err %v, want none", rows, err)
	}
	mustExec(t, f.d, `INSERT INTO staff (id, name) VALUES ('st-alex', 'Alex')`)
	mustExec(t, f.d, `UPDATE sale_lines SET staff_id = 'st-alex', staff_name = 'Alex' WHERE sale_id = 's1'`)
	rows, err = repo.StaffSalesForInstantWindow(context.Background(), from, to)
	if err != nil {
		t.Fatal(err)
	}
	// Alex first, Nobody (everything else in the window) last.
	if len(rows) != 2 || rows[0].StaffID != "st-alex" || rows[0].Net != money.FromMinor(1190) || rows[0].Qty != 2 || rows[1].StaffID != "" {
		t.Fatalf("rows = %+v", rows)
	}
	// Nobody: s2 535 + s3 1071 + s4 1190 - r1 535.
	if rows[1].Net != money.FromMinor(535+1071+1190-535) {
		t.Fatalf("nobody = %+v", rows[1])
	}
}

func TestStaffLines_OnePersonsLinesWithRefundMark(t *testing.T) {
	f := staffFixture(t)
	lines, err := NewPOSRepo(f.d.DB).StaffLines(context.Background(), "st-sam", f.prevDay, f.day, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 3 {
		t.Fatalf("lines = %+v, want s2, r1, s5", lines)
	}
	refunds := 0
	for _, l := range lines {
		if l.Refund {
			refunds++
			if l.SaleID != "r1" || l.Receipt != "R-r1" || l.Total != money.FromMinor(535) {
				t.Fatalf("refund line = %+v", l)
			}
		}
	}
	if refunds != 1 || lines[0].At < lines[len(lines)-1].At {
		t.Fatalf("one refund, newest first: %+v", lines)
	}
	// Nobody's lines are reachable too (staff id "").
	if nb, _ := NewPOSRepo(f.d.DB).StaffLines(context.Background(), "", f.prevDay, f.prevDay, 50); len(nb) != 1 || nb[0].SaleID != "s6" {
		t.Fatalf("nobody lines = %+v", nb)
	}
}

func TestStaffInUse(t *testing.T) {
	f := seedSalesAggregateFixture(t)
	repo := NewPOSRepo(f.d.DB)
	if in, err := repo.StaffInUse(context.Background()); err != nil || in {
		t.Fatalf("fresh till: %v %v", in, err)
	}
	mustExec(t, f.d, `UPDATE sale_lines SET staff_id = 'st-x' WHERE sale_id = 's1'`)
	if in, _ := repo.StaffInUse(context.Background()); !in {
		t.Fatal("a line with staff means in use")
	}
}

// R7 (ut-docs#7947): the live close (close-to-close window) and the single-day
// Z both carry BY STAFF, with the same figures as the report; none without
// staff lines.
func TestEndOfDay_StaffSection(t *testing.T) {
	f := staffFixture(t)
	repo := NewPOSRepo(f.d.DB)
	ctx := context.Background()
	rep, err := repo.EndOfDayInstant(ctx, f.today.Add(-12*time.Hour), f.today.Add(12*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Staff) != 2 || rep.Staff[0].StaffID != "st-alex" || rep.Staff[0].Net != money.FromMinor(1190+1071+1190) || rep.Staff[1].StaffID != "st-sam" {
		t.Fatalf("instant staff = %+v", rep.Staff)
	}
	day, err := repo.EndOfDay(ctx, f.prevDay)
	if err != nil {
		t.Fatal(err)
	}
	// yesterday: Sam 535 and a Nobody line (s6, 100).
	if len(day.Staff) != 2 || day.Staff[0].StaffID != "st-sam" || day.Staff[1].StaffID != "" || day.Staff[1].Net != money.FromMinor(100) {
		t.Fatalf("day staff = %+v", day.Staff)
	}
	mustExec(t, f.d, `UPDATE sale_lines SET staff_id = NULL, staff_name = NULL`)
	rep, _ = repo.EndOfDayInstant(ctx, f.today.Add(-12*time.Hour), f.today.Add(12*time.Hour))
	if rep.Staff != nil {
		t.Fatalf("no staff lines: section must be absent, got %+v", rep.Staff)
	}
}
