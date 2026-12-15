package data

import (
	"bytes"
	"context"
	"testing"

	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// shop.registers.v1 (ut-docs#7467): the tills of the shop and the stock
// location each belongs to, under the view:registers class, so a plugin page
// can list or pick a till. Ids, names and the location's address only —
// never a device token, a fiscal setting or a sale.
func TestShopRegistersView(t *testing.T) {
	dbo, err := db.Open(testsupport.MigratedDBFile(t, "registers-view.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbo.Close()
	ctx := context.Background()

	mustExec(t, dbo, `DELETE FROM registers`)
	mustExec(t, dbo, `INSERT INTO stock_locations(id, name, is_active, address_street, address_postcode, address_city) VALUES
		('loc1', 'Main shop', 1, '1 High Street', 'AB1 2CD', 'Exampletown'),
		('loc2', 'Pop-up', 1, NULL, NULL, NULL)`)
	mustExec(t, dbo, `INSERT INTO registers(id, name, location_id, is_active) VALUES
		('r2', 'Till B', 'loc2', 0),
		('r1', 'till a', 'loc1', 1),
		('r3', 'Till C', NULL, 1)`)

	v, ok := LookupCoreView("shop.registers.v1")
	if !ok {
		t.Fatal("shop.registers.v1 not registered")
	}
	if v.Permission != "view:registers" {
		t.Fatalf("permission = %q, want view:registers", v.Permission)
	}
	if v.DataClass != DataClassTillHealth {
		t.Fatalf("data class = %q, want %q (an ai.agent plugin needs ai.send.till_health)", v.DataClass, DataClassTillHealth)
	}
	args, err := v.ParseArgs(nil)
	if err != nil || len(args) != 0 {
		t.Fatalf("ParseArgs(nil) = %v, %v; want no arguments", args, err)
	}
	if _, err := v.ParseArgs([]byte(`{"limit":1}`)); err == nil {
		t.Fatal("shop.registers.v1 accepted an argument")
	}

	out, err := RunCoreView(ctx, dbo.DB, v, args, CoreViewMaxResult)
	if err != nil {
		t.Fatal(err)
	}
	// Order: register name, case-insensitive. A register with no location
	// has empty location fields; a location with no address has "" parts.
	want := `[` +
		`{"id":"r1","name":"till a","active":true,"location_id":"loc1","location_name":"Main shop","address_street":"1 High Street","address_postcode":"AB1 2CD","address_city":"Exampletown"},` +
		`{"id":"r2","name":"Till B","active":false,"location_id":"loc2","location_name":"Pop-up","address_street":"","address_postcode":"","address_city":""},` +
		`{"id":"r3","name":"Till C","active":true,"location_id":"","location_name":"","address_street":"","address_postcode":"","address_city":""}]`
	if string(out) != want {
		t.Fatalf("result:\n got  %s\n want %s", out, want)
	}
	for _, leak := range []string{"token", "secret", "pin", "fiscal"} {
		if bytes.Contains(out, []byte(leak)) {
			t.Errorf("shop.registers.v1 leaks %q: %s", leak, out)
		}
	}
}

func TestShopRegistersView_Empty(t *testing.T) {
	dbo, err := db.Open(testsupport.MigratedDBFile(t, "registers-view-empty.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dbo.Close()
	mustExec(t, dbo, `DELETE FROM registers`)
	v, _ := LookupCoreView("shop.registers.v1")
	out, err := RunCoreView(context.Background(), dbo.DB, v, map[string]int{}, CoreViewMaxResult)
	if err != nil || string(out) != "[]" {
		t.Fatalf("no registers = %s, %v; want []", out, err)
	}
}
