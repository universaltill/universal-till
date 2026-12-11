package data

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/internal/money"
)

// Unsigned-sales export, outage log and send outbox (owner decision
// 2026-12-11; migration 148). Everything here only READS the sale and its
// unsigned_fiscal_signing marker: nothing signs a sale afterwards or alters a
// stored sale (ADR-0056). The two tables written here are bookkeeping.

const (
	// UnsignedSalesMaxPage bounds one page of the list/export: the export walks
	// pages with a keyset cursor, so no request ever holds the whole range.
	UnsignedSalesMaxPage = 500
	// UnsignedOutboxMaxPending bounds the send queue: more unsigned sales than
	// this stay listed and exportable but are not queued until the queue drains.
	UnsignedOutboxMaxPending = 5000
	// unsignedReasonMax caps the stored reason text carried in an export row.
	unsignedReasonMax = 200
)

// UnsignedSaleRow is one sale that completed unsigned because the signer was
// unreachable or switched off. No customer data, no card data.
type UnsignedSaleRow struct {
	SaleID     string
	ReceiptNo  string
	SoldAt     string
	Total      money.Money
	Currency   string
	ReasonCode string // the declare path's outcome: backend | entry | offline
	Reason     string
	OutageID   string
	OutageAt   string // when that outage started (page only, not exported)
	ExportedAt string
	SentAt     string
}

// UnsignedSalesFilter selects a page. From/To are dates (YYYY-MM-DD, inclusive,
// either may be empty). After* is the keyset cursor: the last row of the
// previous page.
type UnsignedSalesFilter struct {
	From, To    string
	AfterSoldAt string
	AfterSaleID string
	Limit       int
}

// unsignedCols is the one column list every read of an unsigned sale uses.
const unsignedCols = `
SELECT s.id, s.receipt_no, s.created_at, s.total, s.currency,
       COALESCE(json_extract(a.data_json, '$.outcome'), ''),
       COALESCE(json_extract(a.data_json, '$.reason'), ''),
       COALESCE((SELECT o.id FROM fiscal_signing_outages o
                 WHERE datetime(o.started_at) <= datetime(a.created_at)
                   AND (o.ended_at IS NULL OR datetime(o.ended_at) >= datetime(a.created_at))
                 ORDER BY o.started_at DESC LIMIT 1), ''),
       COALESCE((SELECT o.started_at FROM fiscal_signing_outages o
                 WHERE datetime(o.started_at) <= datetime(a.created_at)
                   AND (o.ended_at IS NULL OR datetime(o.ended_at) >= datetime(a.created_at))
                 ORDER BY o.started_at DESC LIMIT 1), ''),
       COALESCE(d.exported_at, ''), COALESCE(d.sent_at, '')
`

// unsignedSalesSelect lists the sales still unsigned: completed, carrying the
// unsigned_fiscal_signing marker, not resolved by a pre-1.4.0 build and not
// confirmed signed afterwards by a reconcile (ADR-0077 D3). A voided sale is
// not listed (owner/reviewer decision 2026-12-11).
const unsignedSalesSelect = unsignedCols + `
FROM audit_log a
JOIN sales s ON s.id = a.entity_id
LEFT JOIN unsigned_sales_dispatch d ON d.sale_id = s.id
WHERE a.entity_type = 'sale' AND a.action = 'unsigned_fiscal_signing'
  AND s.status = 'completed'
  AND NOT EXISTS (SELECT 1 FROM audit_log r WHERE r.entity_type = 'sale' AND r.entity_id = s.id AND r.action IN ('fiscal_signing_resolved', 'fiscal_signing_reconciled'))
`

func clampUnsignedLimit(n int) int {
	if n <= 0 || n > UnsignedSalesMaxPage {
		return UnsignedSalesMaxPage
	}
	return n
}

func scanUnsignedRows(rows *sql.Rows) ([]UnsignedSaleRow, error) {
	defer rows.Close()
	var out []UnsignedSaleRow
	for rows.Next() {
		var u UnsignedSaleRow
		var total int64
		if err := rows.Scan(&u.SaleID, &u.ReceiptNo, &u.SoldAt, &total, &u.Currency, &u.ReasonCode, &u.Reason, &u.OutageID, &u.OutageAt, &u.ExportedAt, &u.SentAt); err != nil {
			return nil, fmt.Errorf("scan unsigned sale: %w", err)
		}
		u.Total = money.FromMinor(total)
		if r := []rune(u.Reason); len(r) > unsignedReasonMax {
			u.Reason = string(r[:unsignedReasonMax])
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// ListUnsignedSales returns one bounded page (at most UnsignedSalesMaxPage),
// ordered by sale time then id, after the cursor in f.
func (r *POSRepo) ListUnsignedSales(ctx context.Context, f UnsignedSalesFilter) ([]UnsignedSaleRow, error) {
	q := unsignedSalesSelect
	var args []any
	// From/To are the shop's local days (sales.local_date), like the reports.
	if f.From != "" {
		q += " AND s.local_date >= ?"
		args = append(args, f.From)
	}
	if f.To != "" {
		q += " AND s.local_date <= ?"
		args = append(args, f.To)
	}
	if f.AfterSoldAt != "" || f.AfterSaleID != "" {
		q += " AND (s.created_at > ? OR (s.created_at = ? AND s.id > ?))"
		args = append(args, f.AfterSoldAt, f.AfterSoldAt, f.AfterSaleID)
	}
	q += " GROUP BY s.id ORDER BY s.created_at ASC, s.id ASC LIMIT ?"
	args = append(args, clampUnsignedLimit(f.Limit))
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list unsigned sales: %w", err)
	}
	return scanUnsignedRows(rows)
}

// CountUnsignedSales counts the unsigned sales in [from, to] (dates, either empty).
func (r *POSRepo) CountUnsignedSales(ctx context.Context, from, to string) (int, error) {
	q := `SELECT COUNT(DISTINCT s.id) FROM audit_log a JOIN sales s ON s.id = a.entity_id
WHERE a.entity_type = 'sale' AND a.action = 'unsigned_fiscal_signing' AND s.status = 'completed'
  AND NOT EXISTS (SELECT 1 FROM audit_log r WHERE r.entity_type = 'sale' AND r.entity_id = s.id AND r.action IN ('fiscal_signing_resolved', 'fiscal_signing_reconciled'))`
	var args []any
	if from != "" {
		q += " AND s.local_date >= ?"
		args = append(args, from)
	}
	if to != "" {
		q += " AND s.local_date <= ?"
		args = append(args, to)
	}
	var n int
	if err := r.db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count unsigned sales: %w", err)
	}
	return n, nil
}

// MarkUnsignedSalesExported stamps exported_at on the given sales (first export
// wins; a later export does not move it).
func (r *POSRepo) MarkUnsignedSalesExported(ctx context.Context, saleIDs []string, at time.Time) error {
	if len(saleIDs) == 0 {
		return nil
	}
	ts := at.UTC().Format(time.RFC3339)
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("mark unsigned exported: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range saleIDs {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO unsigned_sales_dispatch (sale_id, exported_at) VALUES (?, ?)
ON CONFLICT(sale_id) DO UPDATE SET exported_at = COALESCE(unsigned_sales_dispatch.exported_at, excluded.exported_at)`, id, ts); err != nil {
			return fmt.Errorf("mark unsigned exported: %w", err)
		}
	}
	return tx.Commit()
}

// --- outage log -------------------------------------------------------------

// SigningOutage is one stretch where signing was skipped (breaker open, or the
// owner's switch off).
type SigningOutage struct {
	ID            string
	StartedAt     string
	EndedAt       string // "" while it lasts
	Reason        string
	UnsignedCount int
}

// OpenSigningOutage records the start of an outage unless one is already open
// (one open outage at a time; the first reason stays). Reports whether a new
// row was written.
func (r *POSRepo) OpenSigningOutage(ctx context.Context, reason string, at time.Time) (string, bool, error) {
	id := uuid.NewString()
	res, err := r.db.ExecContext(ctx, `
INSERT INTO fiscal_signing_outages (id, started_at, reason)
SELECT ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM fiscal_signing_outages WHERE ended_at IS NULL)`,
		id, at.UTC().Format(time.RFC3339), reason)
	if err != nil {
		return "", false, fmt.Errorf("open signing outage: %w", err)
	}
	n, _ := res.RowsAffected()
	return id, n > 0, nil
}

// CloseSigningOutages ends every open outage at `at` and stores how many
// unsigned sales fell inside it. Returns how many outages it closed.
func (r *POSRepo) CloseSigningOutages(ctx context.Context, at time.Time) (int, error) {
	end := at.UTC().Format(time.RFC3339)
	res, err := r.db.ExecContext(ctx, `
UPDATE fiscal_signing_outages
SET ended_at = ?,
    unsigned_count = (SELECT COUNT(DISTINCT a.entity_id) FROM audit_log a
                      WHERE a.entity_type = 'sale' AND a.action = 'unsigned_fiscal_signing'
                        AND datetime(a.created_at) >= datetime(fiscal_signing_outages.started_at)
                        AND datetime(a.created_at) <= datetime(?))
WHERE ended_at IS NULL`, end, end)
	if err != nil {
		return 0, fmt.Errorf("close signing outages: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// ListSigningOutages returns the newest outages first (at most limit, max 200).
// An open outage's count is live.
func (r *POSRepo) ListSigningOutages(ctx context.Context, limit int) ([]SigningOutage, error) {
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	rows, err := r.db.QueryContext(ctx, `
SELECT o.id, o.started_at, COALESCE(o.ended_at, ''), o.reason,
       CASE WHEN o.ended_at IS NULL THEN
         (SELECT COUNT(DISTINCT a.entity_id) FROM audit_log a
          WHERE a.entity_type = 'sale' AND a.action = 'unsigned_fiscal_signing'
            AND datetime(a.created_at) >= datetime(o.started_at))
       ELSE o.unsigned_count END
FROM fiscal_signing_outages o ORDER BY o.started_at DESC, o.id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list signing outages: %w", err)
	}
	defer rows.Close()
	var out []SigningOutage
	for rows.Next() {
		var o SigningOutage
		if err := rows.Scan(&o.ID, &o.StartedAt, &o.EndedAt, &o.Reason, &o.UnsignedCount); err != nil {
			return nil, fmt.Errorf("scan signing outage: %w", err)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// --- send outbox -----------------------------------------------------------

// QueueUnsignedSales queues every unsigned sale not yet queued or sent, oldest
// first, never letting the pending queue exceed UnsignedOutboxMaxPending.
// Returns how many it queued.
func (r *POSRepo) QueueUnsignedSales(ctx context.Context, at time.Time) (int, error) {
	ts := at.UTC().Format(time.RFC3339)
	var pending int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM unsigned_sales_dispatch WHERE queued_at IS NOT NULL AND sent_at IS NULL`).Scan(&pending); err != nil {
		return 0, fmt.Errorf("queue unsigned sales: %w", err)
	}
	room := UnsignedOutboxMaxPending - pending
	if room <= 0 {
		return 0, nil
	}
	res, err := r.db.ExecContext(ctx, `
INSERT INTO unsigned_sales_dispatch (sale_id, queued_at)
SELECT s.id, ? FROM audit_log a JOIN sales s ON s.id = a.entity_id
LEFT JOIN unsigned_sales_dispatch d ON d.sale_id = s.id
WHERE a.entity_type = 'sale' AND a.action = 'unsigned_fiscal_signing' AND s.status = 'completed'
  AND NOT EXISTS (SELECT 1 FROM audit_log r WHERE r.entity_type = 'sale' AND r.entity_id = s.id AND r.action IN ('fiscal_signing_resolved', 'fiscal_signing_reconciled'))
  AND d.queued_at IS NULL AND d.sent_at IS NULL
GROUP BY s.id ORDER BY s.created_at ASC, s.id ASC LIMIT ?
ON CONFLICT(sale_id) DO UPDATE SET queued_at = excluded.queued_at`, ts, room)
	if err != nil {
		return 0, fmt.Errorf("queue unsigned sales: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// UnsignedBatch is one send unit: the same sales on every retry (the batch id
// is the idempotency key).
type UnsignedBatch struct {
	ID       string
	Attempts int // failed attempts so far (0 for a new batch)
	Sales    []UnsignedSaleRow
}

// ClaimUnsignedBatch returns the next due batch: a batch that already has an id
// (a retry carries exactly the set it was created with) or, if none is due, a
// new batch of up to size queued sales. Rows at or past maxAttempts are not
// retried. Returns nil when nothing is due.
//
// A batch's sale ids are bound when the batch is created (batch_id on each
// row) and read back by batch_id ALONE: no status or resolved filter. A sale
// voided or reconciled after it was batched stays in its batch's payload (it
// was unsigned when batched), so the same idempotency key always carries the
// same set. A batch whose sales no longer exist at all is closed (its rows are
// deleted) and the next batch is tried, so one dead batch can never block the
// queue.
func (r *POSRepo) ClaimUnsignedBatch(ctx context.Context, now time.Time, size, maxAttempts int) (*UnsignedBatch, error) {
	for i := 0; i < 50; i++ {
		b, retry, err := r.claimOnce(ctx, now, size, maxAttempts)
		if err != nil || !retry {
			return b, err
		}
	}
	return nil, nil
}

func (r *POSRepo) claimOnce(ctx context.Context, now time.Time, size, maxAttempts int) (b *UnsignedBatch, again bool, err error) {
	nowTS := now.UTC().Format(time.RFC3339)
	if size <= 0 || size > UnsignedSalesMaxPage {
		size = UnsignedSalesMaxPage
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, fmt.Errorf("claim unsigned batch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var batchID sql.NullString
	err = tx.QueryRowContext(ctx, `
SELECT batch_id FROM unsigned_sales_dispatch
WHERE sent_at IS NULL AND batch_id IS NOT NULL AND attempts < ?
  AND (next_attempt_at IS NULL OR datetime(next_attempt_at) <= datetime(?))
ORDER BY queued_at ASC, sale_id ASC LIMIT 1`, maxAttempts, nowTS).Scan(&batchID)
	if err != nil && err != sql.ErrNoRows {
		return nil, false, fmt.Errorf("claim unsigned batch: %w", err)
	}
	if !batchID.Valid {
		id := uuid.NewString()
		res, err := tx.ExecContext(ctx, `
UPDATE unsigned_sales_dispatch SET batch_id = ?
WHERE sale_id IN (SELECT sale_id FROM unsigned_sales_dispatch
                  WHERE queued_at IS NOT NULL AND sent_at IS NULL AND batch_id IS NULL
                  ORDER BY queued_at ASC, sale_id ASC LIMIT ?)`, id, size)
		if err != nil {
			return nil, false, fmt.Errorf("claim unsigned batch: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, false, nil
		}
		batchID = sql.NullString{String: id, Valid: true}
	}
	rows, err := tx.QueryContext(ctx, unsignedCols+`
FROM unsigned_sales_dispatch d
JOIN sales s ON s.id = d.sale_id
LEFT JOIN audit_log a ON a.entity_type = 'sale' AND a.entity_id = s.id AND a.action = 'unsigned_fiscal_signing'
WHERE d.batch_id = ? AND d.sent_at IS NULL
GROUP BY s.id ORDER BY s.created_at ASC, s.id ASC`, batchID.String)
	if err != nil {
		return nil, false, fmt.Errorf("claim unsigned batch: %w", err)
	}
	sales, err := scanUnsignedRows(rows)
	if err != nil {
		return nil, false, err
	}
	if len(sales) == 0 {
		// Nothing of this batch exists any more: close it and move on.
		if _, err := tx.ExecContext(ctx, `DELETE FROM unsigned_sales_dispatch WHERE batch_id = ? AND sent_at IS NULL`, batchID.String); err != nil {
			return nil, false, fmt.Errorf("close empty unsigned batch: %w", err)
		}
		return nil, true, tx.Commit()
	}
	var attempts int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(attempts), 0) FROM unsigned_sales_dispatch WHERE batch_id = ?`, batchID.String).Scan(&attempts); err != nil {
		return nil, false, fmt.Errorf("claim unsigned batch: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, false, fmt.Errorf("claim unsigned batch: %w", err)
	}
	return &UnsignedBatch{ID: batchID.String, Attempts: attempts, Sales: sales}, false, nil
}

// CountSignedAfterwards counts sales in [from, to] (local days) that carry the
// unsigned marker but were confirmed signed afterwards by a reconcile (ADR-0077
// D3); they are not listed, exported or sent as unsigned.
func (r *POSRepo) CountSignedAfterwards(ctx context.Context, from, to string) (int, error) {
	q := `SELECT COUNT(DISTINCT s.id) FROM audit_log a JOIN sales s ON s.id = a.entity_id
WHERE a.entity_type = 'sale' AND a.action = 'unsigned_fiscal_signing' AND s.status = 'completed'
  AND EXISTS (SELECT 1 FROM audit_log r WHERE r.entity_type = 'sale' AND r.entity_id = s.id AND r.action = 'fiscal_signing_reconciled')`
	var args []any
	if from != "" {
		q += " AND s.local_date >= ?"
		args = append(args, from)
	}
	if to != "" {
		q += " AND s.local_date <= ?"
		args = append(args, to)
	}
	var n int
	if err := r.db.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count signed afterwards: %w", err)
	}
	return n, nil
}

// MarkUnsignedBatchSent records a 2xx answer: sent_at is set on the batch's sales.
func (r *POSRepo) MarkUnsignedBatchSent(ctx context.Context, batchID string, at time.Time) error {
	_, err := r.db.ExecContext(ctx, `
UPDATE unsigned_sales_dispatch SET sent_at = ?, last_error_code = NULL, next_attempt_at = NULL
WHERE batch_id = ? AND sent_at IS NULL`, at.UTC().Format(time.RFC3339), batchID)
	if err != nil {
		return fmt.Errorf("mark unsigned batch sent: %w", err)
	}
	return nil
}

// MarkUnsignedBatchFailed records one failed attempt (errCode is a short code,
// never a payload or a secret) and when the next attempt is due.
func (r *POSRepo) MarkUnsignedBatchFailed(ctx context.Context, batchID, errCode string, next time.Time) error {
	_, err := r.db.ExecContext(ctx, `
UPDATE unsigned_sales_dispatch SET attempts = attempts + 1, last_error_code = ?, next_attempt_at = ?
WHERE batch_id = ? AND sent_at IS NULL`, errCode, next.UTC().Format(time.RFC3339), batchID)
	if err != nil {
		return fmt.Errorf("mark unsigned batch failed: %w", err)
	}
	return nil
}

// UnsignedSendStats summarises the outbox for the page.
type UnsignedSendStats struct {
	Pending     int // queued, not sent, still retrying
	GivenUp     int // queued, not sent, attempts used up
	Sent        int
	LastErrCode string
}

// UnsignedSendStats counts the outbox by state; maxAttempts splits retrying
// from given-up.
func (r *POSRepo) UnsignedSendStats(ctx context.Context, maxAttempts int) (UnsignedSendStats, error) {
	var s UnsignedSendStats
	err := r.db.QueryRowContext(ctx, `
SELECT
 COALESCE(SUM(CASE WHEN queued_at IS NOT NULL AND sent_at IS NULL AND attempts < ? THEN 1 ELSE 0 END), 0),
 COALESCE(SUM(CASE WHEN queued_at IS NOT NULL AND sent_at IS NULL AND attempts >= ? THEN 1 ELSE 0 END), 0),
 COALESCE(SUM(CASE WHEN sent_at IS NOT NULL THEN 1 ELSE 0 END), 0),
 COALESCE((SELECT last_error_code FROM unsigned_sales_dispatch WHERE sent_at IS NULL AND last_error_code IS NOT NULL ORDER BY next_attempt_at DESC LIMIT 1), '')
FROM unsigned_sales_dispatch`, maxAttempts, maxAttempts).Scan(&s.Pending, &s.GivenUp, &s.Sent, &s.LastErrCode)
	if err != nil {
		return s, fmt.Errorf("unsigned send stats: %w", err)
	}
	return s, nil
}

// ResetUnsignedRetry lets a manager's "Send now" retry at once: rows waiting for
// a back-off are due now, and rows that used up their attempts get a fresh set.
func (r *POSRepo) ResetUnsignedRetry(ctx context.Context, maxAttempts int) error {
	_, err := r.db.ExecContext(ctx, `
UPDATE unsigned_sales_dispatch
SET next_attempt_at = NULL, attempts = CASE WHEN attempts >= ? THEN 0 ELSE attempts END
WHERE sent_at IS NULL AND queued_at IS NOT NULL`, maxAttempts)
	if err != nil {
		return fmt.Errorf("reset unsigned retry: %w", err)
	}
	return nil
}
