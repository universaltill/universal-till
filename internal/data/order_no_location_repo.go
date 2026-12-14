package data

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ADR-0259: order numbers are ONE sequence per shop location while tills are
// connected, issued by the main till; an offline additional till continues
// with its own letter. Only sales.display_no is touched: the receipt number,
// its prefix and the cloud counter stay as ADR-0166 section A to D shipped.

// OrderNoLocationCap is the capability a till reports on its ping once it
// can both ask the main till for an order number and show a letter-form one.
const OrderNoLocationCap = "order_no.location.v1"

const (
	// LocationOrderNoMax is the top of a location's shared sequence.
	LocationOrderNoMax = 999
	// OfflineOrderNoMax is the top of an offline till's own count.
	OfflineOrderNoMax = 99
	// orderNoLetterAlphabet is ADR-0166 section A's alphabet (no I, O, M, R, T).
	orderNoLetterAlphabet = "ABCDEFGHJKLNPQSUVWXYZ"
	// OrderNoLaneSeries is the number_series key of an offline till's count.
	orderNoLaneSeries = "lane"
)

// OrderNoLetter writes till number n (1 = "A") in the section A alphabet:
// A..Z (21 letters), then AA, AB, ... Anything below 1 gives "".
func OrderNoLetter(n int) string {
	if n < 1 {
		return ""
	}
	base := len(orderNoLetterAlphabet)
	var out []byte
	for n > 0 {
		n--
		out = append([]byte{orderNoLetterAlphabet[n%base]}, out...)
		n /= base
	}
	return string(out)
}

// RecordTillCapabilities stores what a till reported (main till side).
func (r *TillsRepo) RecordTillCapabilities(ctx context.Context, tillID string, caps []string, now time.Time) error {
	_, err := r.db.ExecContext(ctx, `
INSERT INTO till_capabilities (till_id, caps, updated_at) VALUES (?, ?, ?)
ON CONFLICT(till_id) DO UPDATE SET caps = excluded.caps, updated_at = excluded.updated_at
WHERE caps <> excluded.caps`, tillID, strings.Join(caps, " "), now.UTC().Format(time.RFC3339))
	return err
}

// OrderNoLocationActive reports whether the shared sequence is in force on
// this main till: at least one additional till is enrolled and EVERY enrolled
// till reports OrderNoLocationCap (ADR-0259 decision 7). A shop with no
// additional till keeps its own block (a lone till needs no shared number).
func (r *POSRepo) OrderNoLocationActive(ctx context.Context) bool {
	return orderNoLocationActive(ctx, r.db)
}

// OrderNoLocationActiveIn is OrderNoLocationActive inside the caller's
// transaction (a second connection would deadlock under the write lock).
func (r *POSRepo) OrderNoLocationActiveIn(ctx context.Context, tx *sql.Tx) bool {
	return orderNoLocationActive(ctx, r.exec(tx))
}

func orderNoLocationActive(ctx context.Context, exec dbExecutor) bool {
	var total, capable int
	err := exec.QueryRowContext(ctx, `
SELECT COUNT(*),
       COALESCE(SUM(CASE WHEN (' ' || COALESCE(c.caps, '') || ' ') LIKE '% `+OrderNoLocationCap+` %' THEN 1 ELSE 0 END), 0)
FROM tills t LEFT JOIN till_capabilities c ON c.till_id = t.id`).Scan(&total, &capable)
	return err == nil && total > 0 && total == capable
}

// locationOfRegister is the stock location a register belongs to ("" when
// unknown): the sequence is per location.
func locationOfRegister(ctx context.Context, exec dbExecutor, registerID string) string {
	var loc sql.NullString
	_ = exec.QueryRowContext(ctx, `SELECT location_id FROM registers WHERE id = ?`, registerID).Scan(&loc)
	if loc.String != "" {
		return loc.String
	}
	// No register on the sale, a register this till does not know, or one
	// with no location: a shop whose registers name exactly one location has
	// one sequence, so such a sale joins it instead of starting a second
	// sequence at 1.
	rows, err := exec.QueryContext(ctx, `SELECT DISTINCT location_id FROM registers WHERE COALESCE(location_id, '') <> '' LIMIT 2`)
	if err != nil {
		return ""
	}
	defer rows.Close()
	var only []string
	for rows.Next() {
		var l string
		if rows.Scan(&l) == nil {
			only = append(only, l)
		}
	}
	if len(only) == 1 {
		return only[0]
	}
	return ""
}

// orderNoIssuedKeep bounds order_no_issued: the idempotency token of a sale
// matters for its retries only, never a week later.
const orderNoIssuedKeep = 7 * 24 * time.Hour

// IssueLocationDisplayNo is the main till's issuer: the next order number of
// the register's location, 1 to LocationOrderNoMax, round again, skipping a
// number an open order or a held counter order still holds; it restarts at 1
// after each day close (trading_period_reset) and keeps going round under
// lifetime_no_reset. saleID is the idempotency token: asking again for the
// same sale returns the number already given. Runs in the caller's tx (tx may
// be nil in a test). If every number is held the oldest-given is reused: a
// sale is never refused over an order number.
func (r *POSRepo) IssueLocationDisplayNo(ctx context.Context, tx *sql.Tx, saleID, registerID string) (string, error) {
	if tx == nil {
		// The LAN route has no transaction of its own. The read of the counter,
		// the pick and the write must be one write transaction (BEGIN
		// IMMEDIATE, db.Open's _txlock), or two tills asking at once, or a till
		// asking while the main till sells, are given the same number.
		own, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			return "", fmt.Errorf("issue order number: %w", err)
		}
		no, err := r.IssueLocationDisplayNo(ctx, own, saleID, registerID)
		if err != nil {
			_ = own.Rollback()
			return "", err
		}
		if err := own.Commit(); err != nil {
			return "", fmt.Errorf("issue order number: %w", err)
		}
		return no, nil
	}
	exec := r.exec(tx)
	if saleID != "" {
		var no string
		if err := exec.QueryRowContext(ctx, `SELECT display_no FROM order_no_issued WHERE sale_id = ?`, saleID).Scan(&no); err == nil {
			return no, nil
		} else if err != sql.ErrNoRows {
			return "", fmt.Errorf("issue order number: %w", err)
		}
	}
	loc := locationOfRegister(ctx, exec, registerID)
	no, err := allocateOrderNo(ctx, exec, "loc:"+loc, 1, LocationOrderNoMax, "")
	if err != nil {
		return "", err
	}
	if saleID != "" {
		if _, err := exec.ExecContext(ctx,
			`INSERT OR IGNORE INTO order_no_issued (sale_id, location_id, display_no, issued_at) VALUES (?, ?, ?, ?)`,
			saleID, loc, no, time.Now().UTC().Format(time.RFC3339)); err != nil {
			return "", fmt.Errorf("issue order number: %w", err)
		}
		// Bounded: a failed prune never fails the sale.
		_, _ = exec.ExecContext(ctx, `DELETE FROM order_no_issued WHERE issued_at < ?`,
			time.Now().UTC().Add(-orderNoIssuedKeep).Format(time.RFC3339))
	}
	return no, nil
}

// NextOfflineDisplayNo is an additional till's own number while it cannot
// reach the main till: <letter><n>, n from this till's stored lane count,
// 1 to OfflineOrderNoMax, round again, skipping its own open orders,
// restarting at day close. The letter is the till's number in the section A
// alphabet, so no two tills share a letter and a letter number never equals
// a plain one or a kiosk "C-<n>".
func (r *POSRepo) NextOfflineDisplayNo(ctx context.Context, tx *sql.Tx) (string, error) {
	exec := r.exec(tx)
	letter := OrderNoLetter(TillNumberOfPrefix(strings.TrimSpace(receiptPrefix(ctx, exec))))
	return allocateOrderNo(ctx, exec, orderNoLaneSeries, 1, OfflineOrderNoMax, letter)
}

// allocateOrderNo is the shared picker: the next free number lo..hi of the
// number_series row `series`, formatted letter+n.
func allocateOrderNo(ctx context.Context, exec dbExecutor, series string, lo, hi int64, letter string) (string, error) {
	var scheme string
	_ = exec.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, SaleDisplayNoSchemeKey).Scan(&scheme)
	lifetime := scheme == DisplayNoSchemeLifetimeNoReset
	var boundary, since string
	if !lifetime {
		var raw sql.NullString
		_ = exec.QueryRowContext(ctx, `SELECT MAX(created_at) FROM report_archive WHERE kind = 'eod'`).Scan(&raw)
		if raw.Valid {
			boundary = raw.String
			if ts, err := time.Parse(archiveTimestampFmt, raw.String); err == nil {
				since = ts.UTC().Format(time.RFC3339)
			}
		}
	}
	last, period, ok, err := seriesLast(ctx, exec, numberKindOrder, series)
	if err != nil {
		return "", fmt.Errorf("order number: %w", err)
	}
	if !ok || (!lifetime && period != boundary) || last < lo-1 || last > hi {
		last = lo - 1
	}
	held := orderNoHeld(ctx, exec, lo, hi, letter, since)
	size := hi - lo + 1
	pick, oldest, oldestAt := int64(0), int64(0), ""
	for i := int64(1); i <= size; i++ {
		cand := last + i
		if cand > hi {
			cand = lo + (cand-hi-1)%size
		}
		heldAt := held[cand]
		if heldAt == "" {
			pick = cand
			break
		}
		if oldestAt == "" || heldAt < oldestAt {
			oldest, oldestAt = cand, heldAt
		}
	}
	if pick == 0 {
		pick = oldest
	}
	if err := storeSeries(ctx, exec, numberKindOrder, series, pick, boundary); err != nil {
		return "", fmt.Errorf("order number: %w", err)
	}
	return letter + strconv.FormatInt(pick, 10), nil
}

// orderNoHeld is, for letter+n (lo..hi), when each number was last given to
// an order that still holds it. Plain numbers also count held counter
// orders (kiosk "C-<n>" shares the plain range).
func orderNoHeld(ctx context.Context, exec dbExecutor, lo, hi int64, letter, since string) map[int64]string {
	held := map[int64]string{}
	var names, counters strings.Builder
	for n := lo; n <= hi; n++ {
		if n > lo {
			names.WriteByte(',')
			counters.WriteByte(',')
		}
		names.WriteString("'" + letter + strconv.FormatInt(n, 10) + "'")
		counters.WriteString("'" + counterOrderDisplayNoPrefix + strconv.FormatInt(n, 10) + "'")
	}
	collect := func(query string, args []any, prefix string) {
		rows, err := exec.QueryContext(ctx, query, args...)
		if err != nil {
			return
		}
		defer rows.Close()
		for rows.Next() {
			var no, at sql.NullString
			if rows.Scan(&no, &at) != nil || !no.Valid || !at.Valid {
				continue
			}
			n, err := strconv.ParseInt(strings.TrimPrefix(no.String, prefix), 10, 64)
			if err != nil {
				continue
			}
			if at.String > held[n] {
				held[n] = at.String
			}
		}
	}
	collect(`SELECT display_no, MAX(created_at) FROM sales WHERE display_no IN (`+names.String()+`) AND created_at >= ? AND `+openOrderPredicate+` GROUP BY display_no`,
		[]any{since}, letter)
	if letter == "" {
		collect(`SELECT display_no, MAX(created_at) FROM kiosk_counter_orders WHERE status = ? AND display_no IN (`+counters.String()+`) GROUP BY display_no`,
			[]any{KioskCounterOrderStatusHeld}, counterOrderDisplayNoPrefix)
	}
	return held
}

// OrderNoMode says how a sale's order number is issued (ADR-0259).
type OrderNoMode int

const (
	// OrderNoLegacy: the till's own block of 100 (today's scheme).
	OrderNoLegacy OrderNoMode = iota
	// OrderNoRemote: the main till already issued Remote for this sale.
	OrderNoRemote
	// OrderNoOffline: the shared sequence is in force but the main till did
	// not answer: <letter><n>.
	OrderNoOffline
)

// AllocateOrderNo is CompleteSale's one entry point for a new sale's order
// number, in the sale's own transaction. mode and remote come from the
// additional till's pre-transaction ask (OrderNoLegacy on a main till).
// A main till issues from the shared sequence once every till reports the
// capability; everything else keeps the per-till block.
func (r *POSRepo) AllocateOrderNo(ctx context.Context, tx *sql.Tx, saleID, registerID string, mode OrderNoMode, remote string) (string, error) {
	switch mode {
	case OrderNoRemote:
		if remote != "" {
			return remote, nil
		}
	case OrderNoOffline:
		return r.NextOfflineDisplayNo(ctx, tx)
	}
	exec := r.exec(tx)
	var primary string
	_ = exec.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'sync.primary_url'`).Scan(&primary)
	if strings.TrimSpace(primary) == "" && orderNoLocationActive(ctx, exec) {
		return r.IssueLocationDisplayNo(ctx, tx, saleID, registerID)
	}
	return r.NextDisplayNo(ctx, tx)
}
