package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// ut-docs#8255: a return belongs to the original sale's customer, so its
// receipt shows them; an erased or absent customer never fails the refund.
func refund8255(t *testing.T, customerSQL string) (retCustomer string, paper string) {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	mux, dp, _ := newRefundTestDeps(t)
	saleID, receiptNo := seedCompletedSaleForRefund(t, dp)
	if customerSQL != "" {
		if _, err := dp.Db.Exec(`INSERT INTO customers (id, name) VALUES ('c1', 'Zoe Smith')`); err != nil {
			t.Fatal(err)
		}
		if _, err := dp.Db.Exec(`UPDATE sales SET customer_id = 'c1' WHERE id = ?`, saleID); err != nil {
			t.Fatal(err)
		}
		if customerSQL == "erased" {
			if _, err := dp.Db.Exec(`UPDATE sales SET customer_id = NULL WHERE id = ?`, saleID); err != nil {
				t.Fatal(err)
			}
			if _, err := dp.Db.Exec(`DELETE FROM customers WHERE id = 'c1'`); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := dp.Settings.Set(context.Background(), keyReceiptShowCustomer, "true"); err != nil {
		t.Fatal(err)
	}
	if customerSQL == "erased-mid-refund" {
		// The customer is erased after the handler read it and before the
		// return is saved (review M1: the PSP round trip window).
		refundBeforeFiscalSignHook = func() {
			_, _ = dp.Db.Exec(`UPDATE sales SET customer_id = NULL WHERE id = ?`, saleID)
			_, _ = dp.Db.Exec(`DELETE FROM customers WHERE id = 'c1'`)
		}
		t.Cleanup(func() { refundBeforeFiscalSignHook = nil })
	}
	req := httptest.NewRequest(http.MethodPost, "/api/refund", strings.NewReader("receipt="+receiptNo+"&qty_0=2"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("refund failed: %d %s", rec.Code, rec.Body.String())
	}
	var retNo string
	var cid *string
	if err := dp.Db.QueryRow(`SELECT receipt_no, customer_id FROM sales WHERE sale_type='return'`).Scan(&retNo, &cid); err != nil {
		t.Fatal(err)
	}
	if cid != nil {
		retCustomer = *cid
	}
	doc, err := buildReceiptDoc(context.Background(), dp, retNo)
	if err != nil {
		t.Fatal(err)
	}
	return retCustomer, strings.Join(doc.Meta, "|")
}

func TestRefund_ReturnCarriesOriginalCustomer8255(t *testing.T) {
	cid, meta := refund8255(t, "customer")
	if cid != "c1" || !strings.Contains(meta, "Zoe Smith") {
		t.Fatalf("return customer = %q, Meta = %q", cid, meta)
	}
}

func TestRefund_NoCustomerStaysNone8255(t *testing.T) {
	cid, meta := refund8255(t, "")
	if cid != "" || strings.Contains(meta, "Zoe") {
		t.Fatalf("return customer = %q, Meta = %q", cid, meta)
	}
}

func TestRefund_ErasedCustomerStillRefunds8255(t *testing.T) {
	cid, _ := refund8255(t, "erased")
	if cid != "" {
		t.Fatalf("return customer = %q", cid)
	}
}

// Review M1: a customer erased between the lookup and the save must not fail
// the refund (the sales.customer_id FK would, after the money has moved).
func TestRefund_CustomerErasedMidRefundStillRecorded8255(t *testing.T) {
	cid, _ := refund8255(t, "erased-mid-refund")
	if cid != "" {
		t.Fatalf("return customer = %q", cid)
	}
}
