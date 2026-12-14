package data

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// OrderNoTillNoKey is an additional till's own stored copy of the till number
// the main till granted it for its offline order-number letter (ADR-0259 D4,
// ut-docs#8210). It sits in the per-till "sync." family: never admin-synced,
// wiped on promotion.
const OrderNoTillNoKey = "sync.order_no_till_no"

// orderTillNoSeriesKind is the number_series kind on the main till holding a
// granted number: series = tills.id, last = the number.
const orderTillNoSeriesKind = "order_till_no"

// GrantOrderNoTillNo returns the till number the main till gives tillID for
// its offline order-number letter. A till whose receipt prefix already
// carries a number (T<n>-, <n>-, n >= 2) gets 0 and nothing is written. Any
// other (M<8hex>-, cloud letter, R<4hex>-, "", "1-") is given the next free
// number by the section A rule (nextFreeTillNo, also above every number
// granted before), stored against its tills row so it is the same on every
// ask and never reused, and the high-water mark is raised so a later
// EnrolTillPrefix never hands the same number out as a receipt prefix. The
// receipt prefix is never touched. One transaction under the write lock.
func (r *TillsRepo) GrantOrderNoTillNo(ctx context.Context, tillID string) (n int, err error) {
	// Read-only fast path, no write lock: every ask after the first (and every
	// till with a numbered prefix) is answered here. A till row or series row
	// that is missing, or changes right after, is settled by the locked path.
	if n, done, ferr := r.orderNoTillNoKnown(ctx, tillID); ferr != nil {
		return 0, ferr
	} else if done {
		return n, nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("grant order till no: begin: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	var prefix string
	if err = tx.QueryRowContext(ctx, `SELECT receipt_prefix FROM tills WHERE id = ?`, tillID).Scan(&prefix); err != nil {
		return 0, fmt.Errorf("grant order till no: read till: %w", err)
	}
	if tillNoOf(prefix) >= 2 {
		return 0, tx.Commit()
	}
	if last, _, ok, serr := seriesLast(ctx, tx, orderTillNoSeriesKind, tillID); serr != nil {
		err = serr
		return 0, err
	} else if ok && last >= 2 {
		return int(last), tx.Commit()
	}
	used, err := receiptPrefixesInUse(ctx, tx)
	if err != nil {
		return 0, fmt.Errorf("grant order till no: %w", err)
	}
	highWater, next, err := nextFreeTillNo(ctx, tx, used)
	if err != nil {
		return 0, fmt.Errorf("grant order till no: %w", err)
	}
	var maxGranted sql.NullInt64
	if err = tx.QueryRowContext(ctx, `SELECT MAX(last) FROM number_series WHERE kind = ?`, orderTillNoSeriesKind).Scan(&maxGranted); err != nil {
		return 0, fmt.Errorf("grant order till no: read granted: %w", err)
	}
	if maxGranted.Valid {
		next = max(next, int(maxGranted.Int64)+1)
	}
	if next > maxTillNo {
		err = fmt.Errorf("grant order till no: no till number left (highest granted %d)", next-1)
		return 0, err
	}
	if err = storeSeries(ctx, tx, orderTillNoSeriesKind, tillID, int64(next), ""); err != nil {
		return 0, fmt.Errorf("grant order till no: %w", err)
	}
	if next > highWater {
		if _, err = tx.ExecContext(ctx, `
INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			TillNoHighWaterSettingsKey, strconv.Itoa(next), time.Now().UTC()); err != nil {
			return 0, fmt.Errorf("grant order till no: record %s: %w", TillNoHighWaterSettingsKey, err)
		}
	}
	if err = tx.Commit(); err != nil {
		return 0, fmt.Errorf("grant order till no: commit: %w", err)
	}
	return next, nil
}

// orderNoTillNoKnown answers a grant ask without a transaction when the till
// needs no new grant: its prefix has a number (0) or a number is stored (n).
// done is false when a grant (or an unknown-till error) needs the locked path.
func (r *TillsRepo) orderNoTillNoKnown(ctx context.Context, tillID string) (n int, done bool, err error) {
	var prefix string
	if err := r.db.QueryRowContext(ctx, `SELECT receipt_prefix FROM tills WHERE id = ?`, tillID).Scan(&prefix); err != nil {
		if err == sql.ErrNoRows {
			return 0, false, nil
		}
		return 0, false, fmt.Errorf("grant order till no: read till: %w", err)
	}
	if tillNoOf(prefix) >= 2 {
		return 0, true, nil
	}
	last, _, ok, err := seriesLast(ctx, r.db, orderTillNoSeriesKind, tillID)
	if err != nil {
		return 0, false, fmt.Errorf("grant order till no: %w", err)
	}
	if ok && last >= 2 {
		return int(last), true, nil
	}
	return 0, false, nil
}

// orderTillNosGranted is every till number granted for an order letter.
func orderTillNosGranted(ctx context.Context, q dbExecutor) (map[int]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT last FROM number_series WHERE kind = ?`, orderTillNoSeriesKind)
	if err != nil {
		return nil, fmt.Errorf("read granted order till numbers: %w", err)
	}
	defer rows.Close()
	out := map[int]bool{}
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			return nil, fmt.Errorf("scan granted order till number: %w", err)
		}
		out[n] = true
	}
	return out, rows.Err()
}

// learnedOrderTillNo reads this till's stored granted number; 0 when unset,
// unreadable or below 2 (till 1 / "A" is the main till's).
func learnedOrderTillNo(ctx context.Context, exec dbExecutor) int {
	var raw string
	_ = exec.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, OrderNoTillNoKey).Scan(&raw)
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 2 || n > maxTillNo {
		return 0
	}
	return n
}
