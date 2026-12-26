package pages

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
)

// ut-docs#8722 (ADR-0276 Amendment 2026-12-24 item 7, pos-lan-sales-mirror
// 1.3.0): the sales copy carries a payment's card slip, so after a promote a
// reprint on the promoted till shows it; a slip holding a card number is
// withheld by the main till and never reaches the copy.
func TestSalesMirrorPromotedReprintShowsSlip(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	shop := newMirrorShop(t, "B")
	shop.enable()
	b := shop.tills["B"]
	const slip = "CARDHOLDER COPY\nVISA ************1111\nAUTH CODE 123456"
	withSlip := shop.sell(shop.main, 500)
	withPAN := shop.sell(shop.main, 600)
	for id, text := range map[string]string{withSlip: slip, withPAN: "VISA 4111 1111 1111 1111"} {
		if _, err := shop.main.d.Db.Exec(`UPDATE payments SET receipt_text = ? WHERE sale_id = ?`, text, id); err != nil {
			t.Fatal(err)
		}
	}
	shop.pull(b)
	shop.pull(b)
	var copied, withheld sql.NullString
	_ = b.d.Db.QueryRow(`SELECT receipt_text FROM mirror_payments WHERE sale_id = ?`, withSlip).Scan(&copied)
	_ = b.d.Db.QueryRow(`SELECT receipt_text FROM mirror_payments WHERE sale_id = ?`, withPAN).Scan(&withheld)
	if copied.String != slip {
		t.Fatalf("copy slip = %+v, want the main till's slip", copied)
	}
	if withheld.Valid {
		t.Fatal("a slip with a card number reached the copy")
	}

	promote(t, b)

	for id, want := range map[string][]string{withSlip: strings.Split(slip, "\n"), withPAN: nil} {
		var receiptNo string
		if err := b.d.Db.QueryRow(`SELECT receipt_no FROM sales WHERE id = ?`, id).Scan(&receiptNo); err != nil {
			t.Fatalf("sale %s not adopted: %v", id, err)
		}
		doc, err := customerReceiptDoc(t.Context(), b.d, receiptNo, "")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(doc.PaymentSlip, "\n") != strings.Join(want, "\n") {
			t.Fatalf("sale %s reprint PaymentSlip = %q, want %q", id, doc.PaymentSlip, want)
		}
	}
}

// A receiver older than 1.3.0 decodes a 1.3.0 payment with a plain decoder
// (no DisallowUnknownFields) and ignores receipt_text.
func TestSalesMirrorFeedOldReceiverIgnoresSlip(t *testing.T) {
	var old struct {
		ID        string  `json:"id"`
		MaskedPAN *string `json:"masked_pan"`
	}
	if err := json.Unmarshal([]byte(`{"id":"p1","masked_pan":null,"receipt_text":"CARDHOLDER COPY"}`), &old); err != nil || old.ID != "p1" {
		t.Fatalf("old receiver decode: %+v %v", old, err)
	}
}
