package data

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// ut-docs#8120 slice 3: business info, delivery info and a note per visit.

func TestCustomer_BusinessAndDeliveryRoundTripAndAuditNamesFieldsOnly(t *testing.T) {
	_, repo := cpOpen(t)
	ctx := context.Background()
	in := CustomerInput{Name: "Brewer Ltd Contact", Company: "Brewer & Sons Ltd", VATNumber: " gb 123 4567 89 ", BillingAddress: "1 Mill Lane\nLeeds",
		DeliveryAddress: "Unit 4 Dock Road", DeliveryPhone: "0113 496 0000", DeliveryInstructions: "Door code 4821, leave by the gate"}
	id, err := repo.CreateCustomer(ctx, in, "system", CustomerSourceManual)
	if err != nil {
		t.Fatal(err)
	}
	c, err := repo.GetCustomerDetail(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if c.Company != "Brewer & Sons Ltd" || c.VATNumber != "GB 123 4567 89" || c.BillingAddress != "1 Mill Lane\nLeeds" || c.DeliveryAddress != "Unit 4 Dock Road" || c.DeliveryPhone != "0113 496 0000" || c.DeliveryInstructions != "Door code 4821, leave by the gate" {
		t.Fatalf("detail = %+v", c)
	}
	if !c.HasBusiness() || !c.HasDelivery() {
		t.Error("both cards should show")
	}
	// Edit: change only the VAT number; the audit row names the field, not the value.
	in.VATNumber = "GB987654321"
	if err := repo.UpdateCustomer(ctx, id, in, c.UpdatedAt, "system"); err != nil {
		t.Fatal(err)
	}
	var payload string
	if err := repo.db.QueryRow(`SELECT COALESCE(data_json,'') FROM audit_log WHERE entity_id = ? AND action = 'customer_updated'`, id).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload, "vat_number") || strings.Contains(payload, "GB987654321") || strings.Contains(payload, "Door code") {
		t.Fatalf("audit payload = %q, want only the field name vat_number", payload)
	}
}

func TestCustomerInput_Clean_BusinessAndDeliveryLimits(t *testing.T) {
	for name, tc := range map[string]struct {
		in    CustomerInput
		field string
	}{
		"company line break": {CustomerInput{Name: "A", Company: "X\nY"}, "company"},
		"vat symbols":        {CustomerInput{Name: "A", VATNumber: "GB<1>"}, "vat_number"},
		"vat too long":       {CustomerInput{Name: "A", VATNumber: strings.Repeat("1", 21)}, "vat_number"},
		"billing too long":   {CustomerInput{Name: "A", BillingAddress: strings.Repeat("x", 501)}, "billing_address"},
		"delivery phone":     {CustomerInput{Name: "A", DeliveryPhone: "ring bell"}, "delivery_phone"},
		"instructions long":  {CustomerInput{Name: "A", DeliveryInstructions: strings.Repeat("x", 1001)}, "delivery_instructions"},
	} {
		_, err := tc.in.Clean()
		var fe *CustomerFieldError
		if !errors.As(err, &fe) || fe.Field != tc.field {
			t.Errorf("%s: err = %v, want field %q", name, err, tc.field)
		}
	}
}

func TestVisitNotes_AddListDeleteLimitsAndSaleOwnership(t *testing.T) {
	d, repo := cpOpen(t)
	ctx := context.Background()
	mustExec(t, d, `INSERT INTO customers (id, name) VALUES ('c1','Pat'), ('c2','Lee')`)
	mustExec(t, d, `INSERT INTO sales (id, receipt_no, status, sale_type, subtotal, total, customer_id, created_at) VALUES ('s1','R1','completed','sale',100,100,'c1','2026-01-01T10:00:00Z'), ('s2','R2','completed','sale',100,100,'c2','2026-01-01T10:00:00Z')`)
	id, err := repo.AddCustomerVisitNote(ctx, "c1", "s1", "  Wanted a #2 fade\r\nbring card  ", "Sam", "system")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.AddCustomerVisitNote(ctx, "c1", "", "Phoned about a late delivery", "Sam", "system"); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.AddCustomerVisitNote(ctx, "c1", "s2", "someone else's sale", "Sam", "system"); !errors.Is(err, ErrVisitNoteSale) {
		t.Errorf("a sale of another customer = %v, want ErrVisitNoteSale", err)
	}
	if _, err := repo.AddCustomerVisitNote(ctx, "c1", "", "   ", "Sam", "system"); !errors.Is(err, ErrVisitNoteInvalid) {
		t.Errorf("empty note = %v", err)
	}
	if _, err := repo.AddCustomerVisitNote(ctx, "c1", "", strings.Repeat("x", MaxVisitNoteRunes+1), "Sam", "system"); !errors.Is(err, ErrVisitNoteTooLong) {
		t.Errorf("long note = %v", err)
	}
	if _, err := repo.AddCustomerVisitNote(ctx, "nobody", "", "x", "Sam", "system"); !errors.Is(err, ErrCustomerNotFound) {
		t.Errorf("missing customer = %v", err)
	}
	notes, err := repo.ListCustomerVisitNotes(ctx, "c1")
	if err != nil || len(notes) != 2 {
		t.Fatalf("notes = %+v err %v, want 2", notes, err)
	}
	var withSale CustomerVisitNote
	for _, n := range notes {
		if n.SaleID == "s1" {
			withSale = n
		}
	}
	if withSale.Note != "Wanted a #2 fade\nbring card" || withSale.AuthorName != "Sam" {
		t.Fatalf("note = %+v, want trimmed text with the author", withSale)
	}
	var payload string
	if err := d.QueryRow(`SELECT COALESCE(data_json,'') FROM audit_log WHERE entity_id = 'c1' AND action = 'customer_visit_note_added' ORDER BY rowid LIMIT 1`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(payload, "fade") {
		t.Fatalf("audit payload %q must not hold the note text", payload)
	}
	var rev int
	_ = d.QueryRow(`SELECT rev FROM customers WHERE id = 'c1'`).Scan(&rev)
	if rev != 3 { // 1 + two notes added
		t.Errorf("customer rev = %d, want 3 so a paid shop's cloud copy follows", rev)
	}
	if err := repo.DeleteCustomerVisitNote(ctx, "c2", id, "system"); !errors.Is(err, ErrVisitNoteNotFound) {
		t.Errorf("deleting through another customer = %v, want not found", err)
	}
	if err := repo.DeleteCustomerVisitNote(ctx, "c1", id, "system"); err != nil {
		t.Fatal(err)
	}
	if notes, _ = repo.ListCustomerVisitNotes(ctx, "c1"); len(notes) != 1 {
		t.Fatalf("after delete: %d notes, want 1", len(notes))
	}
}

func TestEraseCustomer_AlsoWipesVisitNotesAndBusinessData(t *testing.T) {
	d, repo := cpOpen(t)
	ctx := context.Background()
	id, err := repo.CreateCustomer(ctx, CustomerInput{Name: "Erase Me", VATNumber: "GB111", DeliveryInstructions: "gate code 99"}, "system", CustomerSourceManual)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.AddCustomerVisitNote(ctx, id, "", "private note", "Sam", "system"); err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.EraseCustomer(ctx, id, "system", ""); err != nil || !ok {
		t.Fatalf("erase = %v %v", ok, err)
	}
	var n int
	_ = d.QueryRow(`SELECT COUNT(*) FROM customer_visit_notes`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d visit notes left after erase", n)
	}
	_ = d.QueryRow(`SELECT COUNT(*) FROM customers WHERE id = ?`, id).Scan(&n)
	if n != 0 {
		t.Fatal("customer row left")
	}
}
