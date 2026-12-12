package data

import (
	"context"
	"errors"
	"testing"
)

// Standard address shape (owner 2026-12-12) on customers.

func TestCustomerStandardAddress_BlocksStoredLegacyDerivedAndOldTextRead(t *testing.T) {
	d, repo := cpOpen(t)
	ctx := context.Background()
	id, err := repo.CreateCustomer(ctx, CustomerInput{Name: "Ann Lee",
		Main:     CustomerAddress{Line1: "124 Station Road", Line2: "Flat 2", Line3: "Barnet", City: "London", Postcode: "N3 2SG", Country: "gb"},
		Billing:  CustomerAddress{Company: "Lee Ltd", Line1: "1 Mill Lane", Postcode: "LS1 4AP"},
		Delivery: CustomerAddress{Line1: "Unit 4", Line4: "Dock Road"}}, "u1", CustomerSourceManual)
	if err != nil {
		t.Fatal(err)
	}
	det, err := repo.GetCustomerDetail(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if det.Main.Line3 != "Barnet" || det.Main.Country != "GB" || det.Main.Postcode != "N3 2SG" || det.Billing.Company != "Lee Ltd" || !det.Delivery.HasExtraLines() {
		t.Fatalf("blocks = %+v %+v %+v", det.Main, det.Billing, det.Delivery)
	}
	if det.Address != "124 Station Road\nFlat 2\nBarnet\nLondon" || det.Postcode != "N3 2SG" || det.Company != "Lee Ltd" || det.BillingAddress != "1 Mill Lane\nLS1 4AP" {
		t.Fatalf("legacy = %q %q %q %q", det.Address, det.Postcode, det.Company, det.BillingAddress)
	}
	// A customer saved the old way (free text only) reads as line 1 + line 2.
	if _, err := d.DB.ExecContext(ctx, "UPDATE customers SET address_line1 = NULL, address_line2 = NULL, address_line3 = NULL, address_city = NULL, address = '9 Old Street\nSecond floor' WHERE id = ?", id); err != nil {
		t.Fatal(err)
	}
	det, _ = repo.GetCustomerDetail(ctx, id)
	if det.Main.Line1 != "9 Old Street" || det.Main.Line2 != "Second floor" {
		t.Fatalf("legacy text read as %+v", det.Main)
	}
	// A bad country code is refused and names the address.
	_, err = repo.CreateCustomer(ctx, CustomerInput{Name: "Bo", Main: CustomerAddress{Line1: "x", Country: "GBR"}}, "u1", CustomerSourceManual)
	var fe *CustomerFieldError
	if !errors.As(err, &fe) || fe.Field != "address" {
		t.Fatalf("bad country err = %v", err)
	}
}

func TestCustomerStandardAddress_UnchangedEditWritesNothingAndChangeNamesFieldsOnly(t *testing.T) {
	_, repo := cpOpen(t)
	ctx := context.Background()
	in := CustomerInput{Name: "Cy", Main: CustomerAddress{Line1: "1 High St", Postcode: "M1 1AE"}, Billing: CustomerAddress{Company: "Cy Ltd", Line1: "2 Low St"}}
	id, err := repo.CreateCustomer(ctx, in, "u1", CustomerSourceManual)
	if err != nil {
		t.Fatal(err)
	}
	det, _ := repo.GetCustomerDetail(ctx, id)
	if err := repo.UpdateCustomer(ctx, id, in, det.UpdatedAt, "u1"); err != nil {
		t.Fatal(err)
	}
	after, _ := repo.GetCustomerDetail(ctx, id)
	if after.UpdatedAt != det.UpdatedAt {
		t.Fatal("an unchanged save must not touch the row")
	}
	in.Billing.Company = "Cy Holdings"
	in.Main.Line2 = "Flat 9"
	if err := repo.UpdateCustomer(ctx, id, in, det.UpdatedAt, "u1"); err != nil {
		t.Fatal(err)
	}
	got, _ := repo.GetCustomerDetail(ctx, id)
	if got.Billing.Company != "Cy Holdings" || got.Main.Line2 != "Flat 9" || got.Company != "Cy Holdings" {
		t.Fatalf("after edit = %+v %+v", got.Main, got.Billing)
	}
}
