package data

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Customer order tracking via QR (ut-docs#527), extending #526's order-status
// backbone (order_status_repo.go). A sale's tracking_token is an unguessable
// capability handed to the customer as a QR on the self-order confirmation
// screen or a counter sale's receipt (ut-docs#908); anyone holding it may read the order's STATUS and nothing else —
// TrackedOrder deliberately carries no total, no basket lines, no payment
// data, because the cloud page that shows it (/o/{token}, ut-docs#4238) is an
// anonymous, unauthenticated surface.

// TrackedOrder is the status-only view of a sale the customer's page may
// show. Timestamps are RFC3339 TEXT, same as the sales table itself. DisplayNo
// (ut-docs#1817) is the short, customer-facing order number, already resolved
// to ReceiptNo when the sale has none, the convention of SaleDetail.DisplayNo.
type TrackedOrder struct {
	ReceiptNo       string
	DisplayNo       string
	Status          string
	StatusUpdatedAt string
	CreatedAt       string
	// RefundedAt is when the last refund paid the whole total back, "" while
	// something is left. A refund never touches the order's own status.
	RefundedAt string
}

// NewOrderTrackingToken mints 16 bytes of crypto/rand as lowercase hex — the
// same convention as the sync enrolment tokens (sync_api.go
// enrolTokens.issue): never uuid (v4 leaks its version/variant bits), never
// math/rand. Exported for the kiosk pay-at-counter checkout (ut-docs#4206),
// which mints the token before any sale exists and carries it in the held
// order's payload until the sale adopts it (AdoptOrderTrackingToken).
func NewOrderTrackingToken() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("tracking token: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// EnsureOrderTrackingToken returns the sale's tracking token, minting and
// persisting one on first call. Idempotent: a re-rendered confirmation screen
// gets the SAME token back, never a second URL for the same order. The write
// is guarded (`AND tracking_token IS NULL`) and the result re-read, so a
// concurrent first call can never overwrite an already-issued token; a
// unique-index collision with ANOTHER sale's token (vanishingly unlikely with
// 128 random bits, but cheap to handle) regenerates once and retries.
//
// An unknown receipt is an error: checkout calls this right after committing the sale, so a
// missing row means miswired code, not customer input.
func (r *POSRepo) EnsureOrderTrackingToken(ctx context.Context, receiptNo string) (string, error) {
	read := func() (string, bool, error) {
		tok, err := r.OrderTrackingToken(ctx, receiptNo)
		return tok, tok != "", err
	}

	if tok, ok, err := read(); err != nil || ok {
		return tok, err
	}
	for attempt := 0; ; attempt++ {
		tok, err := NewOrderTrackingToken()
		if err != nil {
			return "", err
		}
		_, err = r.db.ExecContext(ctx,
			`UPDATE sales SET tracking_token = ? WHERE receipt_no = ? AND tracking_token IS NULL`,
			tok, receiptNo)
		if err == nil {
			break
		}
		if attempt == 0 && strings.Contains(err.Error(), "UNIQUE") {
			continue // collided with another sale's token — regenerate once
		}
		return "", fmt.Errorf("ensure order tracking token: update: %w", err)
	}
	// Re-read rather than returning our candidate: if a concurrent call won
	// the guarded UPDATE, the stored token — not ours — is the sale's token.
	tok, ok, err := read()
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("ensure order tracking token: token not persisted for receipt %q", receiptNo)
	}
	return tok, nil
}

// OrderTrackingToken returns the token a sale already holds, "" when it has
// none; it never mints one. An unknown receipt is an error.
func (r *POSRepo) OrderTrackingToken(ctx context.Context, receiptNo string) (string, error) {
	var tok sql.NullString
	err := r.db.QueryRowContext(ctx, `SELECT tracking_token FROM sales WHERE receipt_no = ?`, receiptNo).Scan(&tok)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("order tracking token: no sale with receipt %q", receiptNo)
	}
	if err != nil {
		return "", fmt.Errorf("order tracking token: read: %w", err)
	}
	return tok.String, nil
}

// TrackedSale is what decides whether a sale's receipt may still offer a
// tracking QR: its token ("" when it has none) and its status with the times
// the liveness rule needs. An unknown receipt is an error.
func (r *POSRepo) TrackedSale(ctx context.Context, receiptNo string) (LiveTrackedOrder, error) {
	o := LiveTrackedOrder{TrackedOrder: TrackedOrder{ReceiptNo: receiptNo}}
	err := r.db.QueryRowContext(ctx, `
SELECT COALESCE(tracking_token, ''), order_status, COALESCE(order_status_updated_at, ''), created_at
FROM sales WHERE receipt_no = ?`, receiptNo).Scan(&o.Token, &o.Status, &o.StatusUpdatedAt, &o.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return o, fmt.Errorf("tracked sale: no sale with receipt %q", receiptNo)
	}
	if err != nil {
		return o, fmt.Errorf("tracked sale: read: %w", err)
	}
	return o, nil
}

// LiveTrackedOrder is a TrackedOrder plus its tracking token — the row shape
// the cloud relay push (ADR-0070, ut-docs#907) reports upstream: the cloud
// stores the token as the lookup key.
type LiveTrackedOrder struct {
	Token string
	TrackedOrder
	// Unpaid: the order was never paid (a cancelled parked website order,
	// ut-docs#8787); the customer's page then says nothing is to be paid.
	Unpaid bool
}

// ListLiveTrackedOrders returns every sale (not a voided one) holding a
// tracking token whose
// status view the visible callback still considers live. The liveness rule
// (pos.OrderTrackingVisible — terminal statuses expire 2h after their last
// write, an untracked "" sale 12h after it was created, a TRACKED live
// status 14 days after its last change, ut-docs#527/#908/#4238; a voided sale
// reads "cancelled" from voided_at) reaches this
// method as a callback rather than a direct import, exactly like
// ApplyOrderStatus's allowed callback and for the same reason: internal/pos
// imports internal/data, so importing it back would be a cycle. Ordering is
// deterministic (created_at, then receipt_no) so the caller's content-hash
// push gate never sees phantom changes from row order.
//
// ut-docs#1321: without a bound this pulled every tokened sale a shop has
// EVER issued on every cloud-sync tick, to filter almost all of them out in
// Go. terminalStatuses + terminalCutoff let SQL prune the same rows the
// visible callback would reject anyway — but ONLY rows whose order_status is
// one of terminalStatuses. ut-docs#908 added untrackedCutoff, the same prune
// for untracked (empty order_status) rows on created_at (counter receipts mint a token
// for nearly every sale, and almost none are ever tracked). A tracked live
// row (new/preparing/ready) is never bounded by either cutoff; the
// callback alone ends it after 14 days (SQL keeps more, never fewer, so this
// can never disagree with the callback it still runs). An empty terminalStatuses / zero untrackedCutoff leaves that part
// of the query unbounded (fails open, not closed — a caller that can't yet
// name its bound gets every row, not a silently-empty result).
func (r *POSRepo) ListLiveTrackedOrders(ctx context.Context, terminalStatuses []string, terminalCutoff, untrackedCutoff time.Time, visible func(TrackedOrder) bool) ([]LiveTrackedOrder, error) {
	return r.ListLiveTrackedOrdersSince(ctx, time.Time{}, terminalStatuses, terminalCutoff, untrackedCutoff, visible)
}

// TrackedSince is the lower bound on created_at that
// ListLiveTrackedOrdersSince uses for since: its day, which sorts before both
// shapes created_at is stored in (RFC3339 and SQLite's datetime('now')).
func TrackedSince(since time.Time) string { return since.UTC().Format("2006-01-02") }

// ListLiveTrackedOrdersSince is ListLiveTrackedOrders for sales created since
// (TrackedSince), found by the created_at index: cheap enough to run after
// every order (ut-docs#4238). A zero since reads every sale.
func (r *POSRepo) ListLiveTrackedOrdersSince(ctx context.Context, since time.Time, terminalStatuses []string, terminalCutoff, untrackedCutoff time.Time, visible func(TrackedOrder) bool) ([]LiveTrackedOrder, error) {
	query, args := liveTrackedOrdersQuery(terminalStatuses, terminalCutoff, untrackedCutoff, since)
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list live tracked orders: %w", err)
	}
	defer rows.Close()
	out := []LiveTrackedOrder{}
	for rows.Next() {
		var o LiveTrackedOrder
		if err := rows.Scan(&o.Token, &o.ReceiptNo, &o.DisplayNo, &o.Status, &o.StatusUpdatedAt, &o.CreatedAt, &o.RefundedAt); err != nil {
			return nil, fmt.Errorf("scan live tracked order: %w", err)
		}
		if visible(o.TrackedOrder) {
			out = append(out, o)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list live tracked orders: %w", err)
	}
	return out, nil
}

func liveTrackedOrdersQuery(terminalStatuses []string, terminalCutoff, untrackedCutoff, since time.Time) (string, []any) {
	query := `
SELECT tracking_token, receipt_no, COALESCE(NULLIF(display_no, ''), receipt_no),
  CASE WHEN status = 'voided' THEN 'cancelled' ELSE order_status END,
  CASE WHEN status = 'voided' THEN COALESCE(voided_at, '') ELSE COALESCE(order_status_updated_at, '') END, created_at,
  COALESCE((SELECT CASE WHEN sales.total > 0 AND SUM(b.total) >= sales.total THEN strftime('%Y-%m-%dT%H:%M:%SZ', MAX(b.created_at)) END
    FROM sale_links k JOIN sales b ON b.id = k.sale_id AND b.sale_type = 'return' AND b.status = 'completed'
    WHERE k.original_sale_id = sales.id), '')
FROM sales
WHERE tracking_token IS NOT NULL AND tracking_token != ''
  AND (status != 'voided' OR COALESCE(voided_at, '') >= ?)
`
	// ut-docs#4238 review T3: a voided sale reads "cancelled" from the time of
	// the void, for as long as a finished order does (terminalCutoff).
	args := []any{terminalCutoff.UTC().Format("2006-01-02T15:04:05Z07:00")}
	if len(terminalStatuses) > 0 {
		placeholders := make([]string, len(terminalStatuses))
		for i, s := range terminalStatuses {
			placeholders[i] = "?"
			args = append(args, s)
		}
		// A terminal row only survives the prune if its last write (status
		// update, falling back to created_at when never updated) is within
		// the cutoff — the same instant OrderTrackingVisible itself compares
		// against for a terminal status.
		//
		// This is a plain TEXT comparison, sound only because every writer
		// of these columns formats with time.RFC3339 via time.Now().UTC() —
		// no fractional seconds, always a literal "Z" offset (order_status.go,
		// pos/sales.go) — which sorts identically to a real time comparison
		// against another value in that exact shape. A future writer using
		// RFC3339Nano or a numeric offset would compare INCORRECTLY at the
		// boundary (e.g. "...10:00:00.500Z" is lexicographically LESS than
		// "...10:00:00Z", the opposite of chronological order) — if that ever
		// changes, this needs a real time comparison, not a text one. (The
		// untracked bound below already uses one.)
		query += `  AND (status = 'voided' OR order_status NOT IN (` + strings.Join(placeholders, ",") + `)
       OR COALESCE(NULLIF(order_status_updated_at, ''), created_at) >= ?)
`
		args = append(args, terminalCutoff.UTC().Format("2006-01-02T15:04:05Z07:00"))
	}
	if !untrackedCutoff.IsZero() {
		// ut-docs#908: an untracked row survives only while created_at is
		// within untrackedCutoff. julianday(), not a TEXT compare: created_at
		// may also hold SQLite's own datetime('now') shape (the column
		// default, "YYYY-MM-DD HH:MM:SS"), which does not sort against an
		// RFC3339 string; julianday reads both — the same two shapes
		// pos.OrderTrackingVisible parses — and returns NULL for anything
		// else, so an unparseable created_at is pruned here exactly as the
		// callback would fail it closed.
		query += `  AND (order_status != '' OR julianday(created_at) >= julianday(?))
`
		args = append(args, untrackedCutoff.UTC().Format(time.RFC3339))
	}
	if !since.IsZero() {
		query += `  AND created_at >= ?
`
		args = append(args, TrackedSince(since))
	}
	return query + `ORDER BY created_at ASC, receipt_no ASC`, args
}

// AdoptOrderTrackingToken (ut-docs#4206) gives a just-tendered sale the
// tracking token its held kiosk pay-at-counter order carried
// (pos.BasketSnapshot.TrackingToken), so the QR the customer scanned at the
// kiosk keeps resolving once the order is paid. Same guarded write as
// EnsureOrderTrackingToken (`AND tracking_token IS NULL`): a sale that
// already holds a token keeps it, and adopted reports whether this call
// wrote one. An empty token or an unknown receipt is a no-op. A token
// another sale already holds fails the UNIQUE index and comes back as an
// error — the caller logs it; it is never regenerated here, because the
// customer's QR names exactly this token.
func (r *POSRepo) AdoptOrderTrackingToken(ctx context.Context, receiptNo, token string) (adopted bool, err error) {
	if token == "" || receiptNo == "" {
		return false, nil
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE sales SET tracking_token = ? WHERE receipt_no = ? AND tracking_token IS NULL`,
		token, receiptNo)
	if err != nil {
		return false, fmt.Errorf("adopt order tracking token: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("adopt order tracking token: %w", err)
	}
	return n > 0, nil
}

// ListTrackedHeldOrders returns the kiosk pay-at-counter orders still waiting
// for payment (ut-docs#4206, #4238): parked as held_sales rows, their token in
// the payload (pos.BasketSnapshot's "tracking_token") until the tender hands
// it to the sale. Only the customer's order number is read back, as both
// DisplayNo and ReceiptNo: the held row's own id, label and lines never leave
// this method. StatusUpdatedAt is the row's last write; the caller names the
// status.
//
// notBefore drops a row last written before it: a held order nobody touched
// for that long is abandoned, or a leftover mirror. A token a sale already
// holds is left out, so a paid order shows its sale's status. json_valid
// guards inside a CASE (evaluated lazily, unlike AND), so one malformed
// payload can never fail the query. held_sales holds only the parked orders,
// so the scan is small.
func (r *POSRepo) ListTrackedHeldOrders(ctx context.Context, notBefore time.Time) ([]LiveTrackedOrder, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT h.token, h.display_no, strftime('%Y-%m-%dT%H:%M:%SZ', h.at)
FROM (
  SELECT id, created_at, COALESCE(NULLIF(updated_at, ''), created_at) AS at,
    CASE WHEN json_valid(payload) THEN json_extract(payload, '$.tracking_token') END AS token,
    CASE WHEN json_valid(payload) THEN COALESCE(json_extract(payload, '$.display_no'), '') END AS display_no
  FROM held_sales
) h
WHERE h.token IS NOT NULL AND h.token != ''
  AND julianday(h.at) >= julianday(?)
  AND NOT EXISTS (SELECT 1 FROM sales s WHERE s.tracking_token = h.token)
ORDER BY h.created_at ASC, h.id ASC
`, notBefore.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, fmt.Errorf("list tracked held orders: %w", err)
	}
	defer rows.Close()
	var out []LiveTrackedOrder
	for rows.Next() {
		var o LiveTrackedOrder
		if err := rows.Scan(&o.Token, &o.DisplayNo, &o.StatusUpdatedAt); err != nil {
			return nil, fmt.Errorf("scan tracked held order: %w", err)
		}
		o.ReceiptNo = o.DisplayNo
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list tracked held orders: %w", err)
	}
	return out, nil
}
