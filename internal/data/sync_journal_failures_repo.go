package data

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// JournalFailureRetention is how long a failure row outlives its last failure
// before the next RecordJournalFailure prunes it (ut-docs#7597).
const JournalFailureRetention = 30 * 24 * time.Hour

// RecordJournalFailure counts one more failed apply of a journaled sale on
// this main till (ut-docs#7597, ADR-0065 amendment) and returns the new
// attempt count and the time of the first failure. It runs in its own
// transaction, never inside the failed apply's. Rows whose last failure is
// older than JournalFailureRetention are pruned in the same transaction.
func (r *POSRepo) RecordJournalFailure(ctx context.Context, saleID, tillID string, now time.Time, lastErr string) (attempts int, firstFailedAt time.Time, err error) {
	ts := now.UTC().Format(time.RFC3339)
	cutoff := now.UTC().Add(-JournalFailureRetention).Format(time.RFC3339)
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("record journal failure: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM sync_journal_failures WHERE last_failed_at < ?`, cutoff); err != nil {
		return 0, time.Time{}, fmt.Errorf("prune sync_journal_failures: %w", err)
	}
	var first string
	if err := tx.QueryRowContext(ctx, `
INSERT INTO sync_journal_failures (sale_id, till_id, first_failed_at, last_failed_at, attempts, last_error)
VALUES (?, ?, ?, ?, 1, ?)
ON CONFLICT (sale_id) DO UPDATE SET
    attempts = attempts + 1,
    last_failed_at = excluded.last_failed_at,
    last_error = excluded.last_error,
    till_id = excluded.till_id
RETURNING attempts, first_failed_at`, saleID, tillID, ts, ts, lastErr).Scan(&attempts, &first); err != nil {
		return 0, time.Time{}, fmt.Errorf("record sync_journal_failures: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, time.Time{}, fmt.Errorf("record journal failure: %w", err)
	}
	firstFailedAt, err = time.Parse(time.RFC3339, first)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("parse first_failed_at: %w", err)
	}
	return attempts, firstFailedAt, nil
}

// DeleteJournalFailure forgets a sale's failure count (it applied or was
// quarantined). Deleting nothing is not an error.
func (r *POSRepo) DeleteJournalFailure(ctx context.Context, saleID string) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM sync_journal_failures WHERE sale_id = ?`, saleID); err != nil {
		return fmt.Errorf("delete sync_journal_failures: %w", err)
	}
	return nil
}

// CountJournalFailures reports how many sales currently have a failure row.
func (r *POSRepo) CountJournalFailures(ctx context.Context) (int, error) {
	var n int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_journal_failures`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count sync_journal_failures: %w", err)
	}
	return n, nil
}

// JournalQuarantined reports whether a sale is already in the quarantine.
func (r *POSRepo) JournalQuarantined(ctx context.Context, saleID string) (bool, error) {
	var one int
	err := r.db.QueryRowContext(ctx, `SELECT 1 FROM sync_journal_quarantine WHERE sale_id = ?`, saleID).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check sync_journal_quarantine: %w", err)
	}
	return true, nil
}
