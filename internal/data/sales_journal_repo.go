package data

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// The sales journal's upload ledger (ADR-0276, migration 165): which sales
// the cloud holds, at which revision. The sales rows are the queue; this
// only records what the cloud accepted. Reads here never write a sale.

// SalesJournalPending is one sale the cloud does not hold yet (Rev 0) or
// holds in an older form (Rev > 0, the ledger's revision).
type SalesJournalPending struct {
	SaleID string
	// Rev is the ledger revision the cloud last accepted, 0 = never sent.
	Rev int
	// Hash is the ledger's content hash ("" = never sent).
	Hash string
	// SourceFP is the sale's current source fingerprint, to be stored with
	// the next ledger row.
	SourceFP string
}

// salesJournalFPExpr fingerprints the mutable columns of a sales row (alias
// s): anything the cloud copy shows that can change after the sale
// completed (void, a customer attached later, provenance, receipt number).
const salesJournalFPExpr = `s.status || '|' || s.total || '|' || COALESCE(s.voided_at, '') || '|' || COALESCE(s.customer_id, '') || '|' || COALESCE(s.till_id, '') || '|' || COALESCE(s.receipt_no, '') || '|' || COALESCE(s.display_no, '')`

// salesJournalPendingWhere selects the sales to upload (args: cutoff twice):
// never sent, changed since the cloud accepted them, or refused by the cloud
// and either changed since or refused before cutoff (the back-off).
const salesJournalPendingWhere = `u.sale_id IS NULL
 OR (u.refused_at IS NULL AND u.source_fp <> (` + salesJournalFPExpr + `))
 OR (u.refused_at IS NOT NULL AND (u.refused_at < ? OR u.source_fp <> (` + salesJournalFPExpr + `)))`

// SalesJournalHasPending reports whether any sale is owed to the cloud, so a
// round with nothing to send costs no request and no batch read.
func (r *POSRepo) SalesJournalHasPending(ctx context.Context, refusedBefore time.Time) (bool, error) {
	var one int
	err := r.db.QueryRowContext(ctx, `SELECT 1 FROM sales s LEFT JOIN sales_journal_uploads u ON u.sale_id = s.id WHERE `+salesJournalPendingWhere+` LIMIT 1`,
		refusedBefore.UTC().Format(time.RFC3339)).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("sales journal has pending: %w", err)
	}
	return true, nil
}

// SalesJournalPendingList returns up to limit sales to upload, oldest first:
// those with no ledger row, those whose source fingerprint moved, and those
// the cloud refused before refusedBefore. The order is by created_at so a
// back-fill of a long offline stretch goes chronologically in chunks.
func (r *POSRepo) SalesJournalPendingList(ctx context.Context, limit int, refusedBefore time.Time) ([]SalesJournalPending, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := r.db.QueryContext(ctx, `
SELECT s.id, COALESCE(u.rev, 0), COALESCE(u.content_hash, ''), `+salesJournalFPExpr+`
FROM sales s LEFT JOIN sales_journal_uploads u ON u.sale_id = s.id
WHERE `+salesJournalPendingWhere+`
ORDER BY s.created_at, s.id LIMIT ?`, refusedBefore.UTC().Format(time.RFC3339), limit)
	if err != nil {
		return nil, fmt.Errorf("sales journal pending: %w", err)
	}
	defer rows.Close()
	var out []SalesJournalPending
	for rows.Next() {
		var p SalesJournalPending
		if err := rows.Scan(&p.SaleID, &p.Rev, &p.Hash, &p.SourceFP); err != nil {
			return nil, fmt.Errorf("scan sales journal pending: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SalesJournalExtras is what the journal row needs beside SaleDetail.
type SalesJournalExtras struct {
	// OriginalSaleID is the sale a return refunds ("" for a sale or an
	// unlinked return).
	OriginalSaleID string
	// CustomerID is the customer attached to the sale ("" = none).
	CustomerID string
}

// SalesJournalExtrasFor reads the return link and the customer of a sale.
func (r *POSRepo) SalesJournalExtrasFor(ctx context.Context, saleID string) (SalesJournalExtras, error) {
	var x SalesJournalExtras
	err := r.db.QueryRowContext(ctx, `SELECT COALESCE(customer_id, '') FROM sales WHERE id = ?`, saleID).Scan(&x.CustomerID)
	if err != nil {
		return x, fmt.Errorf("sales journal customer: %w", err)
	}
	err = r.db.QueryRowContext(ctx, `SELECT original_sale_id FROM sale_links WHERE sale_id = ? ORDER BY id LIMIT 1`, saleID).Scan(&x.OriginalSaleID)
	if err != nil && err != sql.ErrNoRows {
		return x, fmt.Errorf("sales journal link: %w", err)
	}
	return x, nil
}

// RecordSalesJournalUpload upserts the ledger row for a sale the cloud
// accepted; call it only after the cloud answered.
func (r *POSRepo) RecordSalesJournalUpload(ctx context.Context, saleID string, rev int, hash, fp string, at time.Time) error {
	_, err := r.db.ExecContext(ctx, `
INSERT INTO sales_journal_uploads (sale_id, rev, content_hash, source_fp, uploaded_at) VALUES (?, ?, ?, ?, ?)
ON CONFLICT (sale_id) DO UPDATE SET rev = excluded.rev, content_hash = excluded.content_hash,
  source_fp = excluded.source_fp, uploaded_at = excluded.uploaded_at, refused_at = NULL`,
		saleID, rev, hash, fp, at.UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("record sales journal upload: %w", err)
	}
	return nil
}

// RecordSalesJournalRefused marks a sale the cloud refused: not held. A sale
// the cloud never accepted keeps rev 0; one it held keeps the accepted rev and
// hash. It is offered again after the back-off or when it changes.
func (r *POSRepo) RecordSalesJournalRefused(ctx context.Context, saleID, fp string, at time.Time) error {
	ts := at.UTC().Format(time.RFC3339)
	_, err := r.db.ExecContext(ctx, `
INSERT INTO sales_journal_uploads (sale_id, rev, content_hash, source_fp, uploaded_at, refused_at) VALUES (?, 0, '', ?, ?, ?)
ON CONFLICT (sale_id) DO UPDATE SET source_fp = excluded.source_fp, refused_at = excluded.refused_at`,
		saleID, fp, ts, ts)
	if err != nil {
		return fmt.Errorf("record sales journal refused: %w", err)
	}
	return nil
}

// SalesJournalUploadCounts reports how many sales exist and how many the
// cloud holds (accepted, not refused).
func (r *POSRepo) SalesJournalUploadCounts(ctx context.Context) (total, held int, err error) {
	err = r.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM sales), (SELECT COUNT(*) FROM sales_journal_uploads WHERE refused_at IS NULL)`).Scan(&total, &held)
	return total, held, err
}

// ResetSalesJournalUploads forgets the ledger: after the till moves into
// another shop the whole journal is owed to the new shop. A re-send is
// idempotent in the cloud (same rev = duplicate).
func (r *POSRepo) ResetSalesJournalUploads(ctx context.Context) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM sales_journal_uploads`); err != nil {
		return fmt.Errorf("reset sales journal uploads: %w", err)
	}
	return nil
}
