package data

import (
	"context"
	"testing"
)

// Owner 2026-12-13: the journal shows who a sale was for and can be narrowed
// to one customer.
func TestListSalesJournal_CustomerNameAndFilter(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO customers (id, name) VALUES ('c1', 'Zoe Smith'), ('c2', 'Other')`,
		`INSERT INTO sales (id, receipt_no, customer_id, subtotal, total, created_at) VALUES ('s1','r1','c1',1,1,'2026-12-13T10:00:00Z')`, // fixed-date:ok no real-clock comparison reads it
		`INSERT INTO sales (id, receipt_no, customer_id, subtotal, total, created_at) VALUES ('s2','r2','c2',1,1,'2026-12-13T11:00:00Z')`, // fixed-date:ok no real-clock comparison reads it
		`INSERT INTO sales (id, receipt_no, subtotal, total, created_at) VALUES ('s3','r3',1,1,'2026-12-13T12:00:00Z')`,                   // fixed-date:ok no real-clock comparison reads it
	} {
		if _, err := dbx.d.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	all, _, err := dbx.repo.ListSalesJournal(ctx, SalesJournalFilter{AllTills: true, Limit: 10})
	if err != nil || len(all) != 3 {
		t.Fatalf("all: %d %v", len(all), err)
	}
	byReceipt := map[string]SaleJournalEntry{}
	for _, e := range all {
		byReceipt[e.ReceiptNo] = e
	}
	if byReceipt["r1"].CustomerName != "Zoe Smith" || byReceipt["r1"].CustomerID != "c1" || byReceipt["r3"].CustomerName != "" {
		t.Fatalf("customer names wrong: %+v", byReceipt)
	}
	one, _, err := dbx.repo.ListSalesJournal(ctx, SalesJournalFilter{AllTills: true, Limit: 10, CustomerID: "c1"})
	if err != nil || len(one) != 1 || one[0].ReceiptNo != "r1" {
		t.Fatalf("filtered: %+v %v", one, err)
	}
	// Typing a name in the search box finds the customer's sales too.
	byName, _, _ := dbx.repo.ListSalesJournal(ctx, SalesJournalFilter{AllTills: true, Limit: 10, Search: "zoe"})
	if len(byName) != 1 || byName[0].ReceiptNo != "r1" {
		t.Fatalf("name search: %+v", byName)
	}
	id, name, err := dbx.repo.SaleCustomer(ctx, "s1")
	if err != nil || id != "c1" || name != "Zoe Smith" {
		t.Fatalf("SaleCustomer = %q %q %v", id, name, err)
	}
}
