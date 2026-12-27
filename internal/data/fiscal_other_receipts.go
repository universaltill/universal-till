package data

import (
	"context"
	"fmt"
)

// FiscalOtherReceipt is a signed receipt that is not a sale (ut-docs#8927).
type FiscalOtherReceipt struct {
	Ref, Kind, Provider, Environment, ReceiptNo, QueueID, SignedAt string
	// Signatures is the provider's list, a JSON array.
	Signatures string
}

// KeepFiscalOtherReceipt stores r once; a second copy of the same receipt
// changes nothing.
func (r *POSRepo) KeepFiscalOtherReceipt(ctx context.Context, o FiscalOtherReceipt) error {
	if _, err := r.db.ExecContext(ctx, `
INSERT INTO fiscal_other_receipts(receipt_ref, kind, provider, environment, receipt_no, queue_id, signed_at, signatures_json)
VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(provider, environment, receipt_ref) DO NOTHING`,
		o.Ref, o.Kind, o.Provider, o.Environment, o.ReceiptNo, o.QueueID, o.SignedAt, o.Signatures); err != nil {
		return fmt.Errorf("keep signed receipt %s: %w", o.Ref, err)
	}
	return nil
}
