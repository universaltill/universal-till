package data

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/money"
)

// ut-docs#7946: the Customers page's repository methods.

func cpAt(daysAgo int) string {
	return time.Now().UTC().AddDate(0, 0, -daysAgo).Format("2006-01-02T15:04:05Z")
}

func cpSale(t *testing.T, d *db.DB, table, id, cust, status, typ string, total int, at string) {
	t.Helper()
	cols := `id, receipt_no, status, sale_type, tender_type, offline, sync_status, sync_attempts, currency, subtotal, discount_total, tax_total, total, rounding, created_at, completed_at, till_id, service_charge_amount, order_type, order_status, customer_id, display_no`
	if table == "sales_archive" {
		mustExec(t, d, `INSERT OR IGNORE INTO reset_batches (id, created_at) VALUES ('rb-cp', ?)`, cpAt(90))
		cols += `, reset_batch_id`
	}
	extra := ""
	if table == "sales_archive" {
		extra = `, 'rb-cp'`
	}
	var cid any
	if cust != "" {
		cid = cust
	}
	mustExec(t, d, fmt.Sprintf(`INSERT INTO %s (%s) VALUES (?, ?, ?, ?, 'cash', 0, 'queued', 0, 'GBP', ?, 0, 0, ?, 0, ?, ?, '', 0, '', '', ?, ?%s)`, table, cols, extra),
		id, "R-"+id, status, typ, total, total, at, at, cid, "D-"+id)
}

func cpLine(t *testing.T, d *db.DB, table, sale string, no int, name string, qty float64, staff string) {
	t.Helper()
	cols := `id, sale_id, line_no, item_id, name_snapshot, quantity, unit_price, line_discount, tax_rate_bp, tax_amount, total_before_tax, total_after_tax, staff_name`
	extra := ""
	if table == "sale_lines_archive" {
		cols += `, reset_batch_id`
		extra = `, 'rb-cp'`
	}
	var sn any
	if staff != "" {
		sn = staff
	}
	mustExec(t, d, fmt.Sprintf(`INSERT INTO %s (%s) VALUES (?, ?, ?, 'itm-cp', ?, ?, 100, 0, 0, 0, 100, 100, ?%s)`, table, cols, extra),
		fmt.Sprintf("%s-l%d", sale, no), sale, no, name, qty, sn)
}

func cpOpen(t *testing.T) (*db.DB, *POSRepo) {
	d := b8OpenDB(t, "customer-page.db")
	mustExec(t, d, `PRAGMA foreign_keys = OFF`)
	return d, NewPOSRepo(d.DB)
}

func TestListCustomersPage_OrdersByNameAndSkipsErasedShells(t *testing.T) {
	d, repo := cpOpen(t)
	mustExec(t, d, `INSERT INTO customers (id, name) VALUES ('c1','bravo'), ('c2','Alpha'), ('c3',''), ('c4','Charlie')`)
	rows, err := repo.ListCustomersPage(context.Background(), CustomerListFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range rows {
		names = append(names, r.Name)
	}
	if got := strings.Join(names, ","); got != "Alpha,bravo,Charlie" {
		t.Fatalf("names = %s", got)
	}
}

func TestListCustomersPage_SearchFoldsName(t *testing.T) {
	d, repo := cpOpen(t)
	mustExec(t, d, `INSERT INTO customers (id, name) VALUES ('c1','Zoë Smith'), ('c2','Other')`)
	rows, err := repo.ListCustomersPage(context.Background(), CustomerListFilter{Query: "zoë", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "c1" {
		t.Fatalf("rows = %+v", rows)
	}
	// SearchFold keeps accents (search_fold.go), so a bare "zoe" does not match.
	if rows, _ = repo.ListCustomersPage(context.Background(), CustomerListFilter{Query: "ZOË", Limit: 50}); len(rows) != 1 {
		t.Fatalf("upper-case query: %+v", rows)
	}
}

func TestListCustomersPage_SearchPhone(t *testing.T) {
	d, repo := cpOpen(t)
	mustExec(t, d, `INSERT INTO customers (id, name, phone, phone_e164) VALUES ('c1','Pat','07700 900123','+447700900123'), ('c2','Lit','100%_x', NULL), ('c3','Nope','12345678', NULL)`)
	ctx := context.Background()
	for _, q := range []string{"07700 900123", "900123"} {
		rows, err := repo.ListCustomersPage(ctx, CustomerListFilter{Query: q, Limit: 50})
		if err != nil || len(rows) != 1 || rows[0].ID != "c1" {
			t.Fatalf("%q: rows=%+v err=%v", q, rows, err)
		}
	}
	for q, want := range map[string]string{"100%_x": "c2", "0%_": "c2"} {
		rows, err := repo.ListCustomersPage(ctx, CustomerListFilter{Query: q, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if q == "0%_" {
			if len(rows) != 1 || rows[0].ID != want {
				t.Fatalf("%q: rows=%+v", q, rows)
			}
			continue
		}
		if len(rows) != 1 || rows[0].ID != want {
			t.Fatalf("%q: rows=%+v", q, rows)
		}
	}
	for _, q := range []string{"%", "_"} {
		rows, err := repo.ListCustomersPage(ctx, CustomerListFilter{Query: q, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) > 1 {
			t.Fatalf("%q matched %d, want literal only", q, len(rows))
		}
	}
}

func TestListCustomersPage_PaginatesAndLastVisitSpansArchive(t *testing.T) {
	d, repo := cpOpen(t)
	for i := 0; i < 60; i++ {
		mustExec(t, d, `INSERT INTO customers (id, name) VALUES (?, ?)`, fmt.Sprintf("c%02d", i), fmt.Sprintf("Cust %02d", i))
	}
	ctx := context.Background()
	p1, err := repo.ListCustomersPage(ctx, CustomerListFilter{Limit: 51})
	if err != nil || len(p1) != 51 {
		t.Fatalf("page1 len=%d err=%v", len(p1), err)
	}
	p2, err := repo.ListCustomersPage(ctx, CustomerListFilter{Limit: 51, Offset: 50})
	if err != nil || len(p2) != 10 || p2[0].Name != "Cust 50" {
		t.Fatalf("page2 len=%d err=%v", len(p2), err)
	}
	live, arch := cpAt(10), cpAt(2)
	cpSale(t, d, "sales", "s-live", "c00", "completed", "sale", 500, live)
	cpSale(t, d, "sales_archive", "s-arch", "c00", "completed", "sale", 500, arch)
	cpSale(t, d, "sales", "s-void", "c01", "voided", "sale", 500, cpAt(1))
	cpSale(t, d, "sales", "s-open", "c01", "open", "sale", 500, cpAt(1))
	cpSale(t, d, "sales", "s-ret", "c01", "completed", "return", 500, cpAt(1))
	rows, err := repo.ListCustomersPage(ctx, CustomerListFilter{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if rows[0].LastVisit != arch {
		t.Fatalf("c00 last visit = %q, want archive %q", rows[0].LastVisit, arch)
	}
	if rows[1].LastVisit != "" {
		t.Fatalf("c01 last visit = %q, want none", rows[1].LastVisit)
	}
}

func TestCustomerVisits_UnionsArchiveNewestFirst(t *testing.T) {
	d, repo := cpOpen(t)
	mustExec(t, d, `INSERT INTO customers (id, name) VALUES ('c1','Pat'), ('c2','Other')`)
	cpSale(t, d, "sales", "s1", "c1", "completed", "sale", 1500, cpAt(30))
	cpSale(t, d, "sales_archive", "s2", "c1", "completed", "sale", 2000, cpAt(20))
	cpSale(t, d, "sales", "s3", "c1", "voided", "sale", 700, cpAt(10))
	cpSale(t, d, "sales", "s4", "c1", "completed", "return", 300, cpAt(5))
	cpSale(t, d, "sales", "s5", "c1", "open", "sale", 300, cpAt(4))
	cpSale(t, d, "sales", "s6", "c1", "parked", "sale", 300, cpAt(3))
	cpSale(t, d, "sales", "s7", "c2", "completed", "sale", 300, cpAt(3))
	cpLine(t, d, "sale_lines", "s1", 2, "Beard trim", 1, "")
	cpLine(t, d, "sale_lines", "s1", 1, "Haircut", 2, "Sam")
	cpLine(t, d, "sale_lines_archive", "s2", 1, "Colour", 1, "Alex")
	visits, more, err := repo.CustomerVisits(context.Background(), "c1", 100)
	if err != nil || more {
		t.Fatalf("err=%v more=%v", err, more)
	}
	var ids []string
	for _, v := range visits {
		ids = append(ids, v.SaleID)
	}
	if got := strings.Join(ids, ","); got != "s4,s3,s2,s1" {
		t.Fatalf("order = %s", got)
	}
	if visits[0].SaleType != "return" || visits[1].Status != "voided" || !visits[2].Archived || visits[3].Archived {
		t.Fatalf("flags wrong: %+v", visits)
	}
	if visits[2].Total != money.FromMinor(2000) || visits[2].DisplayNo != "D-s2" {
		t.Fatalf("s2 = %+v", visits[2])
	}
	l := visits[3].Lines
	if len(l) != 2 || l[0].Name != "Haircut" || l[0].StaffName != "Sam" || l[0].Quantity != 2 || l[1].Name != "Beard trim" || l[1].StaffName != "" {
		t.Fatalf("s1 lines = %+v", l)
	}
	if len(visits[2].Lines) != 1 || visits[2].Lines[0].StaffName != "Alex" {
		t.Fatalf("s2 lines = %+v", visits[2].Lines)
	}
	v2, more, err := repo.CustomerVisits(context.Background(), "c1", 2)
	if err != nil || !more || len(v2) != 2 {
		t.Fatalf("limit: len=%d more=%v err=%v", len(v2), more, err)
	}
}

func TestGetCustomerDetail_NotFoundAndErasedShell(t *testing.T) {
	d, repo := cpOpen(t)
	mustExec(t, d, `INSERT INTO customers (id, name) VALUES ('shell','')`)
	for _, id := range []string{"nope", "shell"} {
		if _, err := repo.GetCustomerDetail(context.Background(), id); !errors.Is(err, ErrCustomerNotFound) {
			t.Fatalf("%s: err = %v", id, err)
		}
	}
	mustExec(t, d, `INSERT INTO customers (id, name, phone, email, address, postcode, notes) VALUES ('c1','Pat','1','p@example.com','1 Rd','AB1','hi')`)
	c, err := repo.GetCustomerDetail(context.Background(), "c1")
	if err != nil || c.Name != "Pat" || c.Email != "p@example.com" || c.Notes != "hi" || c.Postcode != "AB1" || c.CreatedAt == "" {
		t.Fatalf("detail = %+v err=%v", c, err)
	}
}

func TestUpdateCustomerNotes(t *testing.T) {
	d, repo := cpOpen(t)
	ctx := context.Background()
	mustExec(t, d, `INSERT INTO customers (id, name) VALUES ('c1','Pat')`)
	gen := func() int {
		var g int
		if err := d.QueryRow(`SELECT COALESCE(MAX(generation),0) FROM sync_admin_version`).Scan(&g); err != nil {
			t.Fatal(err)
		}
		return g
	}
	g0 := gen()
	if err := repo.UpdateCustomerNotes(ctx, "c1", "  likes a fade\r\nno clippers  "); err != nil {
		t.Fatal(err)
	}
	c, _ := repo.GetCustomerDetail(ctx, "c1")
	if c.Notes != "likes a fade\nno clippers" {
		t.Fatalf("notes = %q", c.Notes)
	}
	if gen() <= g0 {
		t.Fatalf("sync_admin_version not bumped (%d -> %d)", g0, gen())
	}
	if err := repo.UpdateCustomerNotes(ctx, "c1", "   "); err != nil {
		t.Fatal(err)
	}
	var isNull bool
	_ = d.QueryRow(`SELECT notes IS NULL FROM customers WHERE id='c1'`).Scan(&isNull)
	if !isNull {
		t.Fatal("empty notes must store NULL")
	}
	_ = repo.UpdateCustomerNotes(ctx, "c1", "keep")
	if err := repo.UpdateCustomerNotes(ctx, "c1", strings.Repeat("é", MaxCustomerNotesRunes+1)); !errors.Is(err, ErrCustomerNotesTooLong) {
		t.Fatalf("too long err = %v", err)
	}
	if err := repo.UpdateCustomerNotes(ctx, "c1", strings.Repeat("é", MaxCustomerNotesRunes)); err != nil {
		t.Fatalf("2000 runes: %v", err)
	}
	_ = repo.UpdateCustomerNotes(ctx, "c1", "keep")
	if err := repo.UpdateCustomerNotes(ctx, "c1", strings.Repeat("a", MaxCustomerNotesRunes+1)); !errors.Is(err, ErrCustomerNotesTooLong) {
		t.Fatal(err)
	}
	c, _ = repo.GetCustomerDetail(ctx, "c1")
	if c.Notes != "keep" {
		t.Fatalf("row changed on too-long: %q", c.Notes)
	}
	if err := repo.UpdateCustomerNotes(ctx, "c1", "bad\xff"); !errors.Is(err, ErrCustomerNotesInvalid) {
		t.Fatalf("invalid UTF-8 err = %v", err)
	}
	if err := repo.UpdateCustomerNotes(ctx, "nope", "x"); !errors.Is(err, ErrCustomerNotFound) {
		t.Fatalf("unknown id err = %v", err)
	}
}

func TestCustomerPage_AfterEraseCustomer(t *testing.T) {
	d, repo := cpOpen(t)
	ctx := context.Background()
	mustExec(t, d, `INSERT INTO customers (id, name) VALUES ('c1','Pat')`)
	cpSale(t, d, "sales", "s1", "c1", "completed", "sale", 500, cpAt(3))
	if ok, err := repo.EraseCustomer(ctx, "c1", "", ""); err != nil || !ok {
		t.Fatalf("erase ok=%v err=%v", ok, err)
	}
	if _, err := repo.GetCustomerDetail(ctx, "c1"); !errors.Is(err, ErrCustomerNotFound) {
		t.Fatalf("detail err = %v", err)
	}
	rows, _ := repo.ListCustomersPage(ctx, CustomerListFilter{Limit: 50})
	if len(rows) != 0 {
		t.Fatalf("list = %+v", rows)
	}
	var n int
	var cid any
	_ = d.QueryRow(`SELECT COUNT(*), MAX(customer_id) FROM sales WHERE id='s1'`).Scan(&n, &cid)
	if n != 1 || cid != nil {
		t.Fatalf("sale n=%d customer_id=%v", n, cid)
	}
}

// ut-docs#7946: the real refund path (refund_page.go) creates the return
// with NO customer_id and a sale_links row to the original sale, so the
// visit history reaches it through the link — live and archived.
func TestCustomerVisits_IncludesReturnsLinkedToCustomersSales(t *testing.T) {
	d, repo := cpOpen(t)
	mustExec(t, d, `INSERT INTO customers (id, name) VALUES ('c1','Pat'), ('c2','Other')`)
	cpSale(t, d, "sales", "orig-live", "c1", "completed", "sale", 4000, cpAt(30))
	cpSale(t, d, "sales", "ret-live", "", "completed", "return", 4000, cpAt(29))
	mustExec(t, d, `INSERT INTO sale_links (id, sale_id, original_sale_id, reason) VALUES ('k1','ret-live','orig-live','refund')`)
	// A return of another customer's sale must not leak in.
	cpSale(t, d, "sales", "orig-other", "c2", "completed", "sale", 900, cpAt(28))
	cpSale(t, d, "sales", "ret-other", "", "completed", "return", 900, cpAt(27))
	mustExec(t, d, `INSERT INTO sale_links (id, sale_id, original_sale_id, reason) VALUES ('k2','ret-other','orig-other','refund')`)
	// Archived original, archived return and archived link. origArchAt is read
	// once: the last-visit check below compares against this exact stored
	// value, and a second clock read can land in the next second (#8071).
	origArchAt := cpAt(20)
	cpSale(t, d, "sales_archive", "orig-arch", "c1", "completed", "sale", 2000, origArchAt)
	cpSale(t, d, "sales_archive", "ret-arch", "", "completed", "return", 2000, cpAt(19))
	mustExec(t, d, `INSERT INTO sale_links_archive (id, sale_id, original_sale_id, reason, reset_batch_id) VALUES ('k3','ret-arch','orig-arch','refund','rb-cp')`)
	// Live return of an archived original (link still live).
	cpSale(t, d, "sales", "ret-mixed", "", "completed", "return", 500, cpAt(10))
	mustExec(t, d, `INSERT INTO sale_links (id, sale_id, original_sale_id, reason) VALUES ('k4','ret-mixed','orig-arch','refund')`)
	cpLine(t, d, "sale_lines", "ret-live", 1, "Colour", 1, "")

	visits, _, err := repo.CustomerVisits(context.Background(), "c1", 100)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, v := range visits {
		ids = append(ids, v.SaleID)
	}
	if got := strings.Join(ids, ","); got != "ret-mixed,ret-arch,orig-arch,ret-live,orig-live" {
		t.Fatalf("visits = %s", got)
	}
	for _, v := range visits {
		if strings.HasPrefix(v.SaleID, "ret-") && v.SaleType != "return" {
			t.Fatalf("%s type %q", v.SaleID, v.SaleType)
		}
	}
	if len(visits[3].Lines) != 1 || visits[3].Lines[0].Name != "Colour" {
		t.Fatalf("return lines = %+v", visits[3].Lines)
	}
	// Last visit stays the customer's latest sale, never a return.
	rows, _ := repo.ListCustomersPage(context.Background(), CustomerListFilter{Query: "Pat", Limit: 5})
	if len(rows) != 1 || rows[0].LastVisit != origArchAt {
		t.Fatalf("last visit = %+v", rows)
	}
}

// The phone_e164 / trailing-key branch: the stored literal phone cannot match
// these queries through c.phone LIKE, only the normalised column can.
func TestListCustomersPage_SearchPhoneE164Only(t *testing.T) {
	d, repo := cpOpen(t)
	mustExec(t, d, `INSERT INTO customers (id, name, phone, phone_e164) VALUES ('c1','Pat','07700900123','+447700900123'), ('c2','Nope','01132000000','+441132000000')`)
	for _, q := range []string{"07700 900123", "+44 7700 900123", "7700 900"} {
		rows, err := repo.ListCustomersPage(context.Background(), CustomerListFilter{Query: q, Limit: 50})
		if err != nil || len(rows) != 1 || rows[0].ID != "c1" {
			t.Fatalf("%q: rows=%+v err=%v", q, rows, err)
		}
	}
}
