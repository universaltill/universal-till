package data

import (
	"context"
	"errors"
	"testing"
)

// Customer Address + Billing address with history (owner 2026-12-12).

func addrOpen(t *testing.T) (*POSRepo, string, CustomerAddress) {
	t.Helper()
	_, repo := cpOpen(t)
	main := CustomerAddress{Line1: "124 Station Road", Line2: "Flat 2", City: "London", Postcode: "N3 2SG", Country: "gb"}
	id, err := repo.CreateCustomer(context.Background(), CustomerInput{Name: "Ann Lee", Main: main,
		Billing: CustomerAddress{Company: "Lee Ltd", Line1: "1 Mill Lane", Postcode: "LS1 4AP"}, VATNumber: "gb123", BillingContact: "Accounts"}, "u1", CustomerSourceManual)
	if err != nil {
		t.Fatal(err)
	}
	main.Country = "GB"
	return repo, id, main
}

func TestCustomerAddress_StoredAsCurrentRowsAndLegacyTextDerived(t *testing.T) {
	repo, id, main := addrOpen(t)
	det, err := repo.GetCustomerDetail(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if det.Main != main || det.Billing.Company != "Lee Ltd" || det.BillingContact != "Accounts" || det.VATNumber != "GB123" {
		t.Fatalf("detail = %+v / %+v", det.Main, det.Billing)
	}
	if det.Address != "124 Station Road\nFlat 2\nLondon" || det.Postcode != "N3 2SG" || det.DeliveryAddress != "124 Station Road\nFlat 2\nLondon\nN3 2SG" || det.Company != "Lee Ltd" {
		t.Fatalf("legacy mirrors = %q %q %q %q", det.Address, det.Postcode, det.DeliveryAddress, det.Company)
	}
	_, err = repo.CreateCustomer(context.Background(), CustomerInput{Name: "Bo", Main: CustomerAddress{Line1: "x", Country: "GBR"}}, "u1", CustomerSourceManual)
	var fe *CustomerFieldError
	if !errors.As(err, &fe) || fe.Field != "address" {
		t.Fatalf("bad country err = %v", err)
	}
}

func TestCustomerAddress_CorrectEditsInPlaceMovedKeepsHistoryAndSalesKeepTheirAddress(t *testing.T) {
	ctx := context.Background()
	repo, id, main := addrOpen(t)
	sale := func(sid string) {
		t.Helper()
		if err := repo.InsertSale(ctx, nil, InsertSaleParams{SaleID: sid, ReceiptNo: sid, SaleType: "sale", Currency: "GBP", Subtotal: 100, Total: 100, CreatedAt: "2026-12-01T10:00:00Z", TenderType: "cash", SyncStatus: "queued", CustomerID: id}); err != nil {
			t.Fatal(err)
		}
	}
	sale("s1")
	det, _ := repo.GetCustomerDetail(ctx, id)
	in := CustomerInput{Name: "Ann Lee", Main: main, Billing: det.Billing, VATNumber: "GB123", BillingContact: "Accounts"}
	// A typo fix: same row, no history entry.
	in.Main.Line1 = "124 Station Rd"
	if err := repo.UpdateCustomer(ctx, id, in, det.UpdatedAt, "u1"); err != nil {
		t.Fatal(err)
	}
	h, _ := repo.CustomerAddressHistory(ctx, id, AddressKindAddress)
	if len(h) != 1 || h[0].Address.Line1 != "124 Station Rd" || h[0].ValidTo != "" || h[0].Orders != 1 {
		t.Fatalf("after correct = %+v", h)
	}
	// The customer moved: the old row closes, a new one opens, an old sale keeps the old row.
	det, _ = repo.GetCustomerDetail(ctx, id)
	in.Main = CustomerAddress{Line1: "9 New Street", City: "Leeds", Postcode: "LS2 7AA", Country: "GB"}
	in.MainMoved = true
	if err := repo.UpdateCustomer(ctx, id, in, det.UpdatedAt, "u1"); err != nil {
		t.Fatal(err)
	}
	sale("s2")
	h, _ = repo.CustomerAddressHistory(ctx, id, AddressKindAddress)
	if len(h) != 2 || h[0].Address.Line1 != "9 New Street" || h[0].ValidTo != "" || h[0].Orders != 1 ||
		h[1].Address.Line1 != "124 Station Rd" || h[1].ValidTo == "" || h[1].Orders != 1 {
		t.Fatalf("after move = %+v", h)
	}
	det, _ = repo.GetCustomerDetail(ctx, id)
	if det.Main.Line1 != "9 New Street" || det.Address != "9 New Street\nLeeds" {
		t.Fatalf("current = %+v / %q", det.Main, det.Address)
	}
	// Erase wipes every address row and the sale links.
	ok, err := repo.EraseCustomer(ctx, id, "u1", "")
	if err != nil || !ok {
		t.Fatalf("erase = %v %v", ok, err)
	}
	var n int
	_ = repo.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM customer_address WHERE customer_id = ?) + (SELECT COUNT(*) FROM sale_customer_address WHERE customer_id = ?)`, id, id).Scan(&n)
	if n != 0 {
		t.Fatalf("%d address rows left after erase", n)
	}
}

func TestCustomerAddress_BillingSameKeepsOnlyCompanyAndFollowsDeliveryAfterAMove(t *testing.T) {
	ctx := context.Background()
	repo, id, main := addrOpen(t)
	det, _ := repo.GetCustomerDetail(ctx, id)
	in := CustomerInput{Name: "Ann Lee", Main: main, BillingSame: true, Billing: CustomerAddress{Company: "Lee Ltd", Line1: "ignored"}, VATNumber: "GB123"}
	if err := repo.UpdateCustomer(ctx, id, in, det.UpdatedAt, "u1"); err != nil {
		t.Fatal(err)
	}
	det, _ = repo.GetCustomerDetail(ctx, id)
	if !det.BillingSame || det.Billing != (CustomerAddress{Company: "Lee Ltd"}) || det.BillingAddress != det.DeliveryAddress {
		t.Fatalf("same = %v %+v billing=%q delivery=%q", det.BillingSame, det.Billing, det.BillingAddress, det.DeliveryAddress)
	}
	in.Main = CustomerAddress{Line1: "5 Elm Way", City: "York"}
	in.MainMoved = true
	if err := repo.UpdateCustomer(ctx, id, in, det.UpdatedAt, "u1"); err != nil {
		t.Fatal(err)
	}
	det, _ = repo.GetCustomerDetail(ctx, id)
	if det.BillingAddress != "5 Elm Way\nYork" {
		t.Fatalf("billing text after the move = %q", det.BillingAddress)
	}
}
