package data

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// A paid shop's customers held in the cloud (ADR-0273, ADR-0255 class 1).
// customers, customer_address and customer_visit_notes already carry rev and
// sync_state (migrations 152, 153, 155): every writer bumps the customer's
// rev and turns a 'sent' row 'pending'; a row never sent is 'local'. This
// file reads what the cloud does not hold yet and stamps what it accepted.
// An erased customer is gone from `customers`, so its erasure rides
// customer_cloud_tombstones (migration 163). Personal data: the callers
// never log a row.

// CustomerCloudRow is one customer to upload: its id, revision and every
// column of the customer, its addresses and visit notes. Fields holds no
// technical column (id, rev, sync_state).
type CustomerCloudRow struct {
	CustomerID string
	Rev        int
	Fields     map[string]any
}

// CustomerCloudMark names a customer revision the cloud accepted.
type CustomerCloudMark struct {
	CustomerID string
	Rev        int
}

// customerCloudSkip are the columns of a customers / address row that stay on
// the till: the key and the sync bookkeeping.
var customerCloudSkip = map[string]bool{"id": true, "rev": true, "sync_state": true, "customer_id": true}

// CustomersCloudPending lists up to limit live customers the cloud does not
// hold in their current form, oldest change first.
func (r *POSRepo) CustomersCloudPending(ctx context.Context, limit int) ([]CustomerCloudRow, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := r.db.QueryContext(ctx, `
SELECT id, rev FROM customers WHERE sync_state <> 'sent' AND name <> ''
ORDER BY COALESCE(updated_at, ''), id LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("customers cloud pending: %w", err)
	}
	var out []CustomerCloudRow
	for rows.Next() {
		var c CustomerCloudRow
		if err := rows.Scan(&c.CustomerID, &c.Rev); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan customers cloud pending: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for i := range out {
		f, err := r.customerCloudFields(ctx, out[i].CustomerID)
		if err != nil {
			return nil, err
		}
		out[i].Fields = f
	}
	return out, nil
}

// customerCloudFields reads one customer whole: columns of customers, then
// "addresses" (current and history) and "visit_notes".
func (r *POSRepo) customerCloudFields(ctx context.Context, id string) (map[string]any, error) {
	fields, err := r.rowAsMap(ctx, `SELECT * FROM customers WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	if len(fields) == 0 {
		return nil, sql.ErrNoRows
	}
	addrs, err := r.rowsAsMaps(ctx, `SELECT * FROM customer_address WHERE customer_id = ? ORDER BY kind, valid_from, id`, id)
	if err != nil {
		return nil, err
	}
	notes, err := r.rowsAsMaps(ctx, `SELECT * FROM customer_visit_notes WHERE customer_id = ? ORDER BY created_at, id`, id)
	if err != nil {
		return nil, err
	}
	fields["addresses"] = addrs
	fields["visit_notes"] = notes
	return fields, nil
}

func (r *POSRepo) rowAsMap(ctx context.Context, q string, args ...any) (map[string]any, error) {
	rows, err := r.rowsAsMaps(ctx, q, args...)
	if err != nil || len(rows) == 0 {
		return map[string]any{}, err
	}
	return rows[0], nil
}

// rowsAsMaps reads every row as column -> value, dropping customerCloudSkip
// columns and NULLs; integer columns stay integers, text stays text.
func (r *POSRepo) rowsAsMaps(ctx context.Context, q string, args ...any) ([]map[string]any, error) {
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("customer cloud read: %w", err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, fmt.Errorf("customer cloud scan: %w", err)
		}
		m := map[string]any{}
		for i, c := range cols {
			if customerCloudSkip[c] || vals[i] == nil {
				continue
			}
			if b, ok := vals[i].([]byte); ok {
				m[c] = string(b)
				continue
			}
			m[c] = vals[i]
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// MarkCustomersCloudSent stamps the customers the cloud accepted as 'sent',
// but only at the revision that was sent: an edit made while the request was
// in flight keeps the row pending.
func (r *POSRepo) MarkCustomersCloudSent(ctx context.Context, marks []CustomerCloudMark) error {
	if len(marks) == 0 {
		return nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, m := range marks {
		if _, err := tx.ExecContext(ctx, `UPDATE customers SET sync_state = 'sent' WHERE id = ? AND rev = ?`, m.CustomerID, m.Rev); err != nil {
			return fmt.Errorf("mark customer sent: %w", err)
		}
	}
	return tx.Commit()
}

// CustomerTombstonesPending lists up to limit erasures the cloud was not told.
func (r *POSRepo) CustomerTombstonesPending(ctx context.Context, limit int) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT customer_id FROM customer_cloud_tombstones WHERE sent_at IS NULL ORDER BY erased_at, customer_id LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("customer tombstones pending: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// MarkCustomerTombstonesSent stamps erasures the cloud accepted.
func (r *POSRepo) MarkCustomerTombstonesSent(ctx context.Context, ids []string, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE customer_cloud_tombstones SET sent_at = ? WHERE customer_id = ?`, at.UTC().Format(time.RFC3339), id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// CustomersCloudCounts reports live customers and how many the cloud holds
// (Settings > Cloud progress line).
func (r *POSRepo) CustomersCloudCounts(ctx context.Context) (total, held int, err error) {
	err = r.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(sync_state = 'sent'), 0) FROM customers WHERE name <> ''`).Scan(&total, &held)
	return total, held, err
}

// ResetCustomersCloud forgets what the cloud holds (the till moved into
// another shop): every customer is sent again, every erasure is told again.
func (r *POSRepo) ResetCustomersCloud(ctx context.Context) error {
	if _, err := r.db.ExecContext(ctx, `UPDATE customers SET sync_state = 'local' WHERE sync_state <> 'local'`); err != nil {
		return fmt.Errorf("reset customers cloud: %w", err)
	}
	if _, err := r.db.ExecContext(ctx, `UPDATE customer_cloud_tombstones SET sent_at = NULL`); err != nil {
		return fmt.Errorf("reset customer tombstones: %w", err)
	}
	return nil
}

// CustomerCloudVersion is the revision and updated_at of a live customer, the
// base of a change request from my. found is false for no such customer.
func (r *POSRepo) CustomerCloudVersion(ctx context.Context, id string) (rev int, updatedAt string, found bool, err error) {
	var upd sql.NullString
	err = r.db.QueryRowContext(ctx, `SELECT rev, updated_at FROM customers WHERE id = ? AND name <> ''`, id).Scan(&rev, &upd)
	if err == sql.ErrNoRows {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, fmt.Errorf("customer version: %w", err)
	}
	return rev, upd.String, true, nil
}
