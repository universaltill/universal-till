package data

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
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

// OrderNoLocationActiveIn reports whether the shared sequence is IN FORCE on
// this main till, inside the caller's transaction (a second connection would
// deadlock under the write lock). It reads the stored decision, never the
// live count: the decision changes only at a day close (ADR-0259 decision 7
// and Q4, never mid-day for a till). See orderNoLocationInForce.
func (r *POSRepo) OrderNoLocationActiveIn(ctx context.Context, tx *sql.Tx) bool {
	inForce, eligible := orderNoLocationInForce(ctx, r.exec(tx))
	warnInForceNotEligible(inForce, eligible)
	return inForce
}

// IssueLocationDisplayNoIfInForce is the LAN route's one call: in a single
// write transaction it latches the in-force decision and, only when the
// sequence is in force, issues saleID's number. inForce=false means the till
// keeps its block (the route answers 409 not_active).
func (r *POSRepo) IssueLocationDisplayNoIfInForce(ctx context.Context, saleID, registerID string) (no string, inForce bool, err error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, fmt.Errorf("issue order number: %w", err)
	}
	on, eligible := orderNoLocationInForce(ctx, tx)
	if !on {
		// Commit, not roll back: the latch itself may have been written. A
		// latch that failed half way (loc: rows deleted, gate row not stored)
		// is safe to commit: the next read repeats both steps.
		if err := tx.Commit(); err != nil {
			return "", false, fmt.Errorf("issue order number: %w", err)
		}
		return "", false, nil
	}
	no, err = r.IssueLocationDisplayNo(ctx, tx, saleID, registerID)
	if err != nil {
		_ = tx.Rollback()
		return "", true, err
	}
	if err := tx.Commit(); err != nil {
		return "", true, fmt.Errorf("issue order number: %w", err)
	}
	warnInForceNotEligible(on, eligible)
	return no, true, nil
}

var (
	warnedNotEligibleMu sync.Mutex
	warnedNotEligible   bool
)

// warnInForceNotEligible logs (OQ1) that a till which cannot yet take part
// enrolled while the sequence is in force: it keeps issuing until the close.
// Once per run of that state, not once per sale.
func warnInForceNotEligible(inForce, eligible bool) {
	warnedNotEligibleMu.Lock()
	defer warnedNotEligibleMu.Unlock()
	if inForce && !eligible {
		if !warnedNotEligible {
			warnedNotEligible = true
			logging.L().Warnf("order number: the shared sequence stays in force until the next day close although a till does not report %s", OrderNoLocationCap)
		}
		return
	}
	warnedNotEligible = false
}

// orderNoGateKind is the number_series kind of the stored in-force decision:
// series ”, last 0/1, period = the EOD boundary it was decided for.
const orderNoGateKind = "order_no_gate"

// orderNoLocationInForce is the stored decision (ADR-0259 D7, Q4). Runs in
// the caller's write tx. It is latched at the first read after a day close
// and keyed to that close, so it cannot change again until the next close:
//   - an additional till (sync.primary_url set) is never the issuer: false,
//     nothing written;
//   - row for the current boundary: read only;
//   - no row (first run of this build): adopt the live state, no reset;
//   - boundary moved (a close): store the live state; on a switch-on drop the
//     old loc: counters so the sequence starts at 1 (also under
//     lifetime_no_reset).
//
// Any error is logged and answers false (the till's own block): a sale is
// never refused over an order number. eligible is the live count.
func orderNoLocationInForce(ctx context.Context, exec dbExecutor) (inForce, eligible bool) {
	var primary string
	_ = exec.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'sync.primary_url'`).Scan(&primary)
	if strings.TrimSpace(primary) != "" {
		return false, false
	}
	eligible = orderNoLocationEligible(ctx, exec)
	var raw sql.NullString
	if err := exec.QueryRowContext(ctx, `SELECT MAX(created_at) FROM report_archive WHERE kind = 'eod'`).Scan(&raw); err != nil {
		logging.L().Errorf("order number gate: read close: %v", err)
		return false, eligible
	}
	boundary := raw.String
	last, period, ok, err := seriesLast(ctx, exec, orderNoGateKind, "")
	if err != nil {
		logging.L().Errorf("order number gate: %v", err)
		return false, eligible
	}
	if ok && period == boundary {
		return last == 1, eligible
	}
	want := int64(0)
	if eligible {
		want = 1
	}
	if ok && eligible && last != 1 {
		if _, err := exec.ExecContext(ctx, `DELETE FROM number_series WHERE kind = ? AND series LIKE 'loc:%'`, numberKindOrder); err != nil {
			logging.L().Errorf("order number gate: restart sequence: %v", err)
			return false, eligible
		}
	}
	if err := storeSeries(ctx, exec, orderNoGateKind, "", want, boundary); err != nil {
		logging.L().Errorf("order number gate: %v", err)
		return false, eligible
	}
	return eligible, eligible
}

// orderNoLocationEligible is the live count: at least one additional till is
// enrolled and EVERY enrolled till reports OrderNoLocationCap. A shop with no
// additional till keeps its own block (a lone till needs no shared number).
// It is only what the next close will decide, never what is in force.
func orderNoLocationEligible(ctx context.Context, exec dbExecutor) bool {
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
// a plain one or a kiosk "C-<n>". The number is the one in the till's own
// receipt prefix (T<n>-, <n>-) or, for a till whose prefix has none
// (M<8hex>-, cloud letter, R<4hex>-, "", "1-"), the one the main till granted
// it (OrderNoTillNoKey, ut-docs#8210). A till that never learned one has no
// letter, never "A" (that is the main till's): it keeps its own legacy block.
func (r *POSRepo) NextOfflineDisplayNo(ctx context.Context, tx *sql.Tx) (string, error) {
	exec := r.exec(tx)
	n := tillNoOf(strings.TrimSpace(receiptPrefix(ctx, exec)))
	if n < 2 {
		n = learnedOrderTillNo(ctx, exec)
	}
	if n < 2 {
		return r.NextDisplayNo(ctx, tx)
	}
	return allocateOrderNo(ctx, exec, orderNoLaneSeries, 1, OfflineOrderNoMax, OrderNoLetter(n))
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
	inForce, eligible := orderNoLocationInForce(ctx, r.exec(tx))
	warnInForceNotEligible(inForce, eligible)
	if inForce {
		return r.IssueLocationDisplayNo(ctx, tx, saleID, registerID)
	}
	return r.NextDisplayNo(ctx, tx)
}
