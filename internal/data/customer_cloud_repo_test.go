package data

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

// ADR-0276: what the main till owes the cloud for customers.

func custActor(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`INSERT OR IGNORE INTO users (id, username, display_name) VALUES ('u1', 'alice', 'Alice')`); err != nil {
		t.Fatal(err)
	}
}

func TestCustomersCloudPending_WholeCustomerThenQuietThenPendingAgain(t *testing.T) {
	d := b8OpenDB(t, "cust-cloud-pending.db")
	custActor(t, d.DB)
	repo := NewPOSRepo(d.DB)
	ctx := context.Background()
	id, err := repo.CreateCustomer(ctx, CustomerInput{Name: "Ada Example", Phone: "+441632960001", Email: "ada@example.test", MarketingConsent: true,
		Address: &AddressInput{Kind: AddressKindAddress, Addr: CustomerAddress{Line1: "1 Test Street", City: "Testville", Postcode: "TE1 1ST", Country: "GB"}}}, "u1", CustomerSourceManual)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.AddCustomerVisitNote(ctx, id, "", "likes oat milk", "Alice", "u1"); err != nil {
		t.Fatal(err)
	}

	got, err := repo.CustomersCloudPending(ctx, 100)
	if err != nil || len(got) != 1 {
		t.Fatalf("pending = %v, %v", got, err)
	}
	c := got[0]
	if c.CustomerID != id || c.Rev < 1 {
		t.Fatalf("row = %+v", c)
	}
	if c.Fields["name"] != "Ada Example" || c.Fields["email"] != "ada@example.test" {
		t.Fatalf("fields = %v", c.Fields)
	}
	for _, tech := range []string{"id", "rev", "sync_state"} {
		if _, has := c.Fields[tech]; has {
			t.Fatalf("technical column %q travels", tech)
		}
	}
	if as, _ := c.Fields["addresses"].([]map[string]any); len(as) != 1 || as[0]["line1"] != "1 Test Street" {
		t.Fatalf("addresses = %v", c.Fields["addresses"])
	}
	if ns, _ := c.Fields["visit_notes"].([]map[string]any); len(ns) != 1 || ns[0]["note"] != "likes oat milk" {
		t.Fatalf("notes = %v", c.Fields["visit_notes"])
	}

	if err := repo.MarkCustomersCloudSent(ctx, []CustomerCloudMark{{CustomerID: id, Rev: c.Rev}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.CustomersCloudPending(ctx, 100); len(got) != 0 {
		t.Fatalf("sent customer still pending: %v", got)
	}

	// An edit makes it pending again at a higher rev.
	var upd string
	_ = d.DB.QueryRow(`SELECT COALESCE(updated_at,'') FROM customers WHERE id = ?`, id).Scan(&upd)
	if err := repo.UpdateCustomer(ctx, id, CustomerInput{Name: "Ada Example-Smith", Phone: "+441632960001", Email: "ada@example.test"}, upd, "u1"); err != nil {
		t.Fatal(err)
	}
	got, _ = repo.CustomersCloudPending(ctx, 100)
	if len(got) != 1 || got[0].Rev <= c.Rev || got[0].Fields["name"] != "Ada Example-Smith" {
		t.Fatalf("after edit pending = %v", got)
	}
	// A stale mark (an older rev) must not clear a row edited in flight.
	if err := repo.MarkCustomersCloudSent(ctx, []CustomerCloudMark{{CustomerID: id, Rev: c.Rev}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.CustomersCloudPending(ctx, 100); len(got) != 1 {
		t.Fatalf("a stale mark cleared the row")
	}
}

func TestEraseCustomer_LeavesATombstoneWithoutPersonalData(t *testing.T) {
	d := b8OpenDB(t, "cust-cloud-erase.db")
	custActor(t, d.DB)
	repo := NewPOSRepo(d.DB)
	ctx := context.Background()
	id, err := repo.CreateCustomer(ctx, CustomerInput{Name: "Bob Erased", Phone: "+441632960002", Email: "bob@example.test"}, "u1", CustomerSourceManual)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := repo.EraseCustomer(ctx, id, "u1", ""); err != nil || !ok {
		t.Fatalf("erase = %v, %v", ok, err)
	}
	ids, err := repo.CustomerTombstonesPending(ctx, 10)
	if err != nil || len(ids) != 1 || ids[0] != id {
		t.Fatalf("tombstones = %v, %v", ids, err)
	}
	var dump string
	rows, _ := d.DB.Query(`SELECT customer_id || '|' || erased_at || '|' || COALESCE(sent_at,'') FROM customer_cloud_tombstones`)
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		dump += s
	}
	rows.Close()
	if strings.Contains(dump, "Bob") || strings.Contains(dump, "bob@") || strings.Contains(dump, "0002") {
		t.Fatalf("tombstone holds personal data: %q", dump)
	}
	if got, _ := repo.CustomersCloudPending(ctx, 10); len(got) != 0 {
		t.Fatalf("an erased customer is still pending: %v", got)
	}
	if err := repo.MarkCustomerTombstonesSent(ctx, ids, time.Now()); err != nil {
		t.Fatal(err)
	}
	if ids, _ := repo.CustomerTombstonesPending(ctx, 10); len(ids) != 0 {
		t.Fatalf("sent tombstone still pending: %v", ids)
	}
}

func TestImportEditOfASentCustomerMakesItPendingAgain(t *testing.T) {
	d := b8OpenDB(t, "cust-cloud-import.db")
	custActor(t, d.DB)
	repo := NewPOSRepo(d.DB)
	ctx := context.Background()
	id, _ := repo.CreateCustomer(ctx, CustomerInput{Name: "Cy Import"}, "u1", CustomerSourceManual)
	got, _ := repo.CustomersCloudPending(ctx, 10)
	if err := repo.MarkCustomersCloudSent(ctx, []CustomerCloudMark{{CustomerID: id, Rev: got[0].Rev}}); err != nil {
		t.Fatal(err)
	}
	imp := &CustomerImportRepo{}
	if err := imp.SetFields(ctx, d.DB, id, map[string]string{"email": "cy@example.test"}, "GB"); err != nil {
		t.Fatal(err)
	}
	got, _ = repo.CustomersCloudPending(ctx, 10)
	if len(got) != 1 || got[0].Fields["email"] != "cy@example.test" {
		t.Fatalf("after import edit pending = %v", got)
	}
}

func TestResetCustomersCloud_SendsEverythingAgain(t *testing.T) {
	d := b8OpenDB(t, "cust-cloud-reset.db")
	custActor(t, d.DB)
	repo := NewPOSRepo(d.DB)
	ctx := context.Background()
	id, _ := repo.CreateCustomer(ctx, CustomerInput{Name: "Di Reset"}, "u1", CustomerSourceManual)
	got, _ := repo.CustomersCloudPending(ctx, 10)
	_ = repo.MarkCustomersCloudSent(ctx, []CustomerCloudMark{{CustomerID: id, Rev: got[0].Rev}})
	if err := repo.ResetCustomersCloud(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.CustomersCloudPending(ctx, 10); len(got) != 1 {
		t.Fatalf("after reset pending = %v", got)
	}
}

// Every column of customers, customer_address and customer_visit_notes is
// classified as sent to the cloud or kept on the till: a column added later
// (a token, a hash) fails here until someone decides, and an unclassified
// column never leaves the till.
func TestCustomerCloudColumnsAreAllClassified(t *testing.T) {
	d := b8OpenDB(t, "cust-cloud-cols.db")
	for table, sent := range customerCloudColumns {
		rows, err := d.DB.Query(`SELECT name FROM pragma_table_info(?)`, table)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var c string
			if err := rows.Scan(&c); err != nil {
				t.Fatal(err)
			}
			if !sent[c] && !customerCloudSkip[c] {
				t.Errorf("%s.%s is not classified for the cloud: add it to customerCloudColumns (sent) or customerCloudSkip (kept)", table, c)
			}
		}
		_ = rows.Close()
	}
}
