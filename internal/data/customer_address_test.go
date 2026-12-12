package data

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Delivery and Billing addresses with history (owner 2026-12-12): add moves the
// old current row to history, edit fixes in place, delete moves to history.

func addrOpen(t *testing.T) (*POSRepo, string) {
	t.Helper()
	_, repo := cpOpen(t)
	id, err := repo.CreateCustomer(context.Background(), CustomerInput{Name: "Ann Lee", Phone: "07700 900123",
		Address: &AddressInput{Kind: AddressKindAddress, Addr: CustomerAddress{Line1: "124 Station Road", City: "London", Postcode: "N3 2SG", Country: "gb"}, Phone: "0113 496 0000", Instructions: "Gate code 99"}}, "u1", CustomerSourceManual)
	if err != nil {
		t.Fatal(err)
	}
	return repo, id
}

func TestCustomerAddress_FirstAddressStoredAndMirrored(t *testing.T) {
	repo, id := addrOpen(t)
	det, err := repo.GetCustomerDetail(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if det.Delivery.Address.Line1 != "124 Station Road" || det.Delivery.Address.Country != "GB" || det.Delivery.Phone != "0113 496 0000" || det.Delivery.Instructions != "Gate code 99" || det.HasBilling() {
		t.Fatalf("detail = %+v", det)
	}
	var addr, pc string
	_ = repo.db.QueryRow(`SELECT address, postcode FROM customers WHERE id = ?`, id).Scan(&addr, &pc)
	if addr != "124 Station Road\nLondon" || pc != "N3 2SG" {
		t.Fatalf("mirror = %q %q", addr, pc)
	}
}

func TestCustomerAddress_AddMovesOldToHistoryAndSaleKeepsOldRow(t *testing.T) {
	ctx := context.Background()
	repo, id := addrOpen(t)
	if _, err := repo.db.ExecContext(ctx, `INSERT INTO sale_customer_address (sale_id, customer_id, address_id, created_at) SELECT 's1', ?, id, '2026-01-01T00:00:00Z' FROM customer_address WHERE customer_id = ? AND valid_to IS NULL`, id, id); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.AddCustomerAddress(ctx, id, AddressInput{Kind: AddressKindAddress, Addr: CustomerAddress{Line1: "9 New Street", City: "Leeds"}, AlsoBilling: true}, "u1"); err != nil {
		t.Fatal(err)
	}
	h, _ := repo.CustomerAddressHistory(ctx, id, "")
	var closedOrders, current int
	for _, r := range h {
		if r.ValidTo == "" {
			current++
		} else if r.Address.Line1 == "124 Station Road" {
			closedOrders = r.Orders
		}
	}
	if len(h) != 3 || current != 2 || closedOrders != 1 {
		t.Fatalf("history = %+v", h)
	}
	det, _ := repo.GetCustomerDetail(ctx, id)
	if det.Delivery.Address.Line1 != "9 New Street" || det.Billing.Address.Line1 != "9 New Street" {
		t.Fatalf("current = %+v / %+v", det.Delivery, det.Billing)
	}
	// A billing address keeps its VAT number across "also use for billing".
	if _, err := repo.AddCustomerAddress(ctx, id, AddressInput{Kind: AddressKindBilling, Addr: CustomerAddress{Company: "Lee Ltd", Line1: "1 Mill Lane"}, VATNumber: "gb123", Contact: "Accounts"}, "u1"); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.AddCustomerAddress(ctx, id, AddressInput{Kind: AddressKindAddress, Addr: CustomerAddress{Line1: "5 Elm Way"}, AlsoBilling: true}, "u1"); err != nil {
		t.Fatal(err)
	}
	det, _ = repo.GetCustomerDetail(ctx, id)
	if det.Billing.VATNumber != "GB123" || det.Billing.Contact != "Accounts" || det.Billing.Address.Line1 != "5 Elm Way" {
		t.Fatalf("billing = %+v", det.Billing)
	}
}

func TestCustomerAddress_EditInPlaceAndDeleteMovesToHistory(t *testing.T) {
	ctx := context.Background()
	repo, id := addrOpen(t)
	det, _ := repo.GetCustomerDetail(ctx, id)
	row := det.Delivery
	in := AddressInput{Kind: AddressKindAddress, Addr: row.Address, Phone: row.Phone, Instructions: row.Instructions}
	in.Addr.Line1 = "124 Station Rd"
	if err := repo.EditCustomerAddress(ctx, id, row.ID, in, "u1"); err != nil {
		t.Fatal(err)
	}
	h, _ := repo.CustomerAddressHistory(ctx, id, "")
	if len(h) != 1 || h[0].Address.Line1 != "124 Station Rd" || h[0].ValidTo != "" {
		t.Fatalf("after edit = %+v", h)
	}
	var payload string
	_ = repo.db.QueryRow(`SELECT COALESCE(data_json,'') FROM audit_log WHERE entity_id = ? AND action = 'customer_address_edited'`, id).Scan(&payload)
	if !strings.Contains(payload, "address") || strings.Contains(payload, "Station") {
		t.Fatalf("audit = %q, want field names only", payload)
	}
	if err := repo.DeleteCustomerAddress(ctx, id, row.ID, "u1"); err != nil {
		t.Fatal(err)
	}
	h, _ = repo.CustomerAddressHistory(ctx, id, "")
	det, _ = repo.GetCustomerDetail(ctx, id)
	if len(h) != 1 || h[0].ValidTo == "" || det.HasDelivery() {
		t.Fatalf("after delete = %+v / %+v", h, det.Delivery)
	}
	if err := repo.DeleteCustomerAddress(ctx, id, row.ID, "u1"); !errors.Is(err, ErrAddressNotFound) {
		t.Fatalf("second delete = %v", err)
	}
	// Erase wipes every address row and the links.
	if ok, err := repo.EraseCustomer(ctx, id, "u1", ""); err != nil || !ok {
		t.Fatalf("erase = %v %v", ok, err)
	}
	var n int
	_ = repo.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM customer_address WHERE customer_id = ?) + (SELECT COUNT(*) FROM sale_customer_address WHERE customer_id = ?)`, id, id).Scan(&n)
	if n != 0 {
		t.Fatalf("%d address rows left after erase", n)
	}
}

func TestAddressInput_Clean_Limits(t *testing.T) {
	ok := CustomerAddress{Line1: "x"}
	for name, tc := range map[string]struct {
		in    AddressInput
		field string
	}{
		"no line1":     {AddressInput{Kind: AddressKindAddress}, "line1"},
		"bad kind":     {AddressInput{Kind: "x", Addr: ok}, "kind"},
		"line break":   {AddressInput{Kind: AddressKindAddress, Addr: CustomerAddress{Line1: "a\nb"}}, "address"},
		"phone":        {AddressInput{Kind: AddressKindAddress, Addr: ok, Phone: "ring bell"}, "phone"},
		"instructions": {AddressInput{Kind: AddressKindAddress, Addr: ok, Instructions: strings.Repeat("x", 1001)}, "instructions"},
		"vat symbols":  {AddressInput{Kind: AddressKindBilling, Addr: ok, VATNumber: "GB<1>"}, "vat_number"},
		"vat long":     {AddressInput{Kind: AddressKindBilling, Addr: ok, VATNumber: strings.Repeat("1", 21)}, "vat_number"},
		"contact":      {AddressInput{Kind: AddressKindBilling, Addr: ok, Contact: "a\nb"}, "contact"},
	} {
		_, err := tc.in.Clean()
		var fe *AddressFieldError
		if !errors.As(err, &fe) || fe.Field != tc.field {
			t.Errorf("%s: err = %v, want %q", name, err, tc.field)
		}
	}
}
