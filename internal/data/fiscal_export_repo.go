package data

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"
)

// DayClosing is one signed day closing and what the archive holds of it.
type DayClosing struct {
	Ref, No, QueueID string
	At               time.Time
	Previous         time.Time // the closing before it; zero = none known
	Closing, Device  bool      // that export is in the archive
}

// DeviceLogState is how far the archive holds the device's log.
type DeviceLogState struct {
	Newest    int64     // Unix time of the newest stored entry; 0 = none
	LastWhole time.Time // when the whole log was last stored; zero = never
}

// FiscalExportRepo keeps which export files the cloud archive accepted.
type FiscalExportRepo struct{ db *sql.DB }

func NewFiscalExportRepo(db *sql.DB) *FiscalExportRepo { return &FiscalExportRepo{db: db} }

// DayClosings lists the signed day closings of the account in use, oldest
// first. The account is the queue of the newest closing: the service answers
// for no other one.
func (r *FiscalExportRepo) DayClosings(ctx context.Context, provider, env string) ([]DayClosing, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT o.receipt_ref, o.receipt_no, o.queue_id, o.signed_at, o.created_at,
       EXISTS (SELECT 1 FROM fiscal_export_uploads u WHERE u.kind = 'closing_export' AND u.provider = o.provider AND u.environment = o.environment AND u.receipt_ref = o.receipt_ref),
       EXISTS (SELECT 1 FROM fiscal_export_uploads u WHERE u.kind = 'device_export' AND u.provider = o.provider AND u.environment = o.environment AND u.receipt_ref = o.receipt_ref)
FROM fiscal_other_receipts o
WHERE o.kind = 'day_close' AND o.provider = ? AND o.environment = ?`, provider, env)
	if err != nil {
		return nil, fmt.Errorf("list day closings: %w", err)
	}
	defer rows.Close()
	var all []DayClosing
	for rows.Next() {
		var c DayClosing
		var signed, created string
		if err := rows.Scan(&c.Ref, &c.No, &c.QueueID, &signed, &created, &c.Closing, &c.Device); err != nil {
			return nil, fmt.Errorf("list day closings: %w", err)
		}
		if c.At, err = time.Parse(time.RFC3339, signed); err != nil {
			// Without the service's own time, when the till stored the receipt.
			if c.At, err = time.Parse(time.DateTime, created); err != nil {
				return nil, fmt.Errorf("day closing %s: %w", c.Ref, err)
			}
		}
		all = append(all, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list day closings: %w", err)
	}
	slices.SortStableFunc(all, func(a, b DayClosing) int { return a.At.Compare(b.At) })
	var out []DayClosing
	for _, c := range all {
		if c.QueueID != all[len(all)-1].QueueID {
			continue
		}
		if len(out) > 0 {
			c.Previous = out[len(out)-1].At
		}
		out = append(out, c)
	}
	return out, nil
}

// DeviceLog says how far the archive holds the log of queueID's device.
func (r *FiscalExportRepo) DeviceLog(ctx context.Context, provider, env, queueID string) (DeviceLogState, error) {
	var s DeviceLogState
	var whole string
	err := r.db.QueryRowContext(ctx, `
SELECT COALESCE(MAX(newest_entry), 0), COALESCE(MAX(CASE WHEN whole_log = 1 THEN uploaded_at END), '')
FROM fiscal_export_uploads WHERE kind = 'device_export' AND provider = ? AND environment = ? AND queue_id = ?`, provider, env, queueID).Scan(&s.Newest, &whole)
	if err != nil {
		return s, fmt.Errorf("read device log state: %w", err)
	}
	if whole != "" {
		if s.LastWhole, err = time.Parse(time.RFC3339, whole); err != nil {
			return s, fmt.Errorf("read device log state: %w", err)
		}
	}
	return s, nil
}

// RecordClosing notes that the archive holds c's closing export.
func (r *FiscalExportRepo) RecordClosing(ctx context.Context, provider, env string, c DayClosing, at time.Time) error {
	return r.record(ctx, "closing_export", provider, env, c, false, 0, at)
}

// RecordDevice notes that the archive holds the device's log up to newest.
func (r *FiscalExportRepo) RecordDevice(ctx context.Context, provider, env string, c DayClosing, whole bool, newest int64, at time.Time) error {
	return r.record(ctx, "device_export", provider, env, c, whole, newest, at)
}

func (r *FiscalExportRepo) record(ctx context.Context, kind, provider, env string, c DayClosing, whole bool, newest int64, at time.Time) error {
	_, err := r.db.ExecContext(ctx, `
INSERT INTO fiscal_export_uploads (kind, provider, environment, receipt_ref, queue_id, whole_log, newest_entry, uploaded_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(kind, provider, environment, receipt_ref) DO NOTHING`,
		kind, provider, env, c.Ref, c.QueueID, whole, newest, at.UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("note %s of %s: %w", kind, c.Ref, err)
	}
	return nil
}
