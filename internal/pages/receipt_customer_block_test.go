package pages

import (
	"context"
	"strings"
	"testing"
)

// Owner 2026-12-13: the receipt designer's "Print the customer" block: name,
// and address lines only when the customer has one; only when a customer is
// attached and the shop ticked it.
func TestBuildReceiptDoc_CustomerBlock(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	ctx := context.Background()
	seedReceiptSale(t, dp, "sale1", "R001", "sale", "", 120, 0, 0)
	seedReceiptSale(t, dp, "sale2", "R002", "sale", "", 120, 0, 0)
	if _, err := dp.Db.Exec(`INSERT INTO customers (id, name) VALUES ('c1', 'Zoe Smith'), ('c2', 'No Address')`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO customer_address (id, customer_id, kind, line1, city, postcode, country, valid_from, created_at, updated_at) VALUES ('a1','c1','address','1 High Street','Leeds','LS1 1AA','GB','2026-12-01T00:00:00Z','2026-12-01T00:00:00Z','2026-12-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`UPDATE sales SET customer_id = 'c1' WHERE id = 'sale1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`UPDATE sales SET customer_id = 'c2' WHERE id = 'sale2'`); err != nil {
		t.Fatal(err)
	}
	joined := func(receipt string) string {
		doc, err := buildReceiptDoc(ctx, dp, receipt)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(doc.Meta, "|")
	}
	if m := joined("R001"); strings.Contains(m, "Zoe") {
		t.Fatalf("off by default: Meta = %q", m)
	}
	if err := dp.Settings.Set(ctx, keyReceiptShowCustomer, "true"); err != nil {
		t.Fatal(err)
	}
	m := joined("R001")
	for _, want := range []string{"Zoe Smith", "1 High Street", "Leeds", "LS1 1AA"} {
		if !strings.Contains(m, want) {
			t.Fatalf("customer block lacks %q: Meta = %q", want, m)
		}
	}
	m2 := joined("R002")
	if !strings.Contains(m2, "No Address") || strings.Contains(m2, "High Street") {
		t.Fatalf("a customer with no address prints the name only: Meta = %q", m2)
	}
	// A sale with no customer prints no block.
	if _, err := dp.Db.Exec(`UPDATE sales SET customer_id = NULL WHERE id = 'sale2'`); err != nil {
		t.Fatal(err)
	}
	if m3 := joined("R002"); strings.Contains(m3, "No Address") {
		t.Fatalf("no customer attached: Meta = %q", m3)
	}
}

func TestSampleReceipt_CustomerBlockFollowsTheBox(t *testing.T) {
	on := sampleReceiptDoc("Shop", receiptDesign{ShowCustomer: true}, "en")
	off := sampleReceiptDoc("Shop", receiptDesign{}, "en")
	if len(on.Meta) <= len(off.Meta) {
		t.Fatalf("the sample must show the block when ticked: on %v off %v", on.Meta, off.Meta)
	}
}
