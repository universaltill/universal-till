package db

import (
	"path/filepath"
	"testing"
)

// ut-docs#8722 (pos-lan-sales-mirror 1.3.0): 179 adds a nullable
// receipt_text to mirror_payments, the copy's twin of payments.receipt_text
// (162). Rows copied before it read NULL (no slip).
func TestMigration179_MirrorPaymentsReceiptTextNullable(t *testing.T) {
	const ver = 179
	d := openMigratedTo(t, filepath.Join(t.TempDir(), "pre179.db"), ver-1)
	if n := columnCount(t, d, "mirror_payments", "receipt_text"); n != 0 {
		t.Fatal("mirror_payments already has receipt_text before 179")
	}
	if _, err := d.DB.Exec(`INSERT INTO mirror_sales (id, src_seq, epoch, origin_till_id, receipt_no, status, sale_type, tender_type, currency,
  subtotal, discount_total, tax_total, total, rounding, service_charge_amount, service_charge_tax_basis_bp, voucher_issue_total,
  offline, created_at, local_date, received_at)
VALUES ('s-old', 1, 'e1', 'till-a', 'R-old', 'completed', 'sale', 'card', 'GBP', 1, 0, 0, 1, 0, 0, 0, 0, 0,
  '2026-10-26T10:00:00Z', '2026-10-26', '2026-10-26T10:00:01Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`INSERT INTO mirror_payments (id, sale_id, method_id, amount, currency, change_given, tip_amount, paid_at, local_date)
VALUES ('p-old', 's-old', 'card', 1, 'GBP', 0, 0, '2026-10-26T10:00:00Z', '2026-10-26')`); err != nil {
		t.Fatal(err)
	}
	if err := d.migrateUpTo(ver); err != nil {
		t.Fatalf("migrateUpTo(%d): %v", ver, err)
	}
	if n := columnCount(t, d, "mirror_payments", "receipt_text"); n != 1 {
		t.Fatal("mirror_payments lacks receipt_text after 179")
	}
	var isNull int
	if err := d.DB.QueryRow(`SELECT receipt_text IS NULL FROM mirror_payments WHERE id = 'p-old'`).Scan(&isNull); err != nil || isNull != 1 {
		t.Fatalf("p-old receipt_text IS NULL = %d, %v; want NULL", isNull, err)
	}
}
