package data

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"testing"
	"time"
)

// perNumberHeldSince is the former per-number lookup (displayNoHeldSince),
// kept here as the oracle the one-pass block lookup must match (ut-docs#7602).
func perNumberHeldSince(ctx context.Context, exec dbExecutor, no, since string) string {
	latest := ""
	var at sql.NullString
	if err := exec.QueryRowContext(ctx,
		`SELECT created_at FROM sales WHERE display_no = ? AND created_at >= ? AND `+openOrderPredicate+`
ORDER BY created_at DESC LIMIT 1`, no, since).Scan(&at); err == nil && at.Valid {
		latest = at.String
	}
	var held sql.NullString
	if err := exec.QueryRowContext(ctx,
		`SELECT MAX(created_at) FROM kiosk_counter_orders WHERE status = ? AND display_no = ?`,
		KioskCounterOrderStatusHeld, counterOrderDisplayNoPrefix+no).Scan(&held); err == nil && held.Valid && held.String > latest {
		latest = held.String
	}
	return latest
}

func seedCounterOrder(t *testing.T, dbx *posTestDB, id, no, status string, at time.Time) {
	t.Helper()
	if _, err := dbx.d.DB.Exec(`INSERT INTO kiosk_counter_orders (id, display_no, order_type, lines_json, status, created_at) VALUES (?, ?, 'dine_in', '[]', ?, ?)`,
		id, no, status, at.UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
}

func TestDisplayNoHeldBlock_MatchesPerNumberLookup(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name  string
		since string
		seed  func(t *testing.T, dbx *posTestDB)
	}{
		{"nothing held", "", func(t *testing.T, dbx *posTestDB) {}},
		{"next held", "", func(t *testing.T, dbx *posTestDB) {
			openOrder(t, dbx, "a", "1", now.Add(-time.Minute))
			openOrder(t, dbx, "b", "2", now.Add(-2*time.Minute))
		}},
		{"collected and returns do not hold", "", func(t *testing.T, dbx *posTestDB) {
			openOrder(t, dbx, "a", "1", now.Add(-time.Minute))
			closeOrder(t, dbx, "a")
			openOrder(t, dbx, "b", "2", now.Add(-time.Minute))
			if _, err := dbx.d.DB.Exec(`UPDATE sales SET sale_type = 'return' WHERE id = 'b'`); err != nil {
				t.Fatal(err)
			}
		}},
		{"newest holder counts", "", func(t *testing.T, dbx *posTestDB) {
			openOrder(t, dbx, "a", "5", now.Add(-3*time.Hour))
			openOrder(t, dbx, "b", "5", now.Add(-time.Hour))
			openOrder(t, dbx, "c", "5", now.Add(-2*time.Hour))
		}},
		{"all held", "", func(t *testing.T, dbx *posTestDB) {
			for i := 1; i <= 99; i++ {
				openOrder(t, dbx, "o"+strconv.Itoa(i), strconv.Itoa(i), now.Add(-time.Duration(i)*time.Minute))
			}
		}},
		{"held by counter order", "", func(t *testing.T, dbx *posTestDB) {
			seedCounterOrder(t, dbx, "k1", "C-3", "held", now.Add(-time.Minute))
			seedCounterOrder(t, dbx, "k2", "C-4", "collected", now.Add(-time.Minute))
			openOrder(t, dbx, "a", "3", now.Add(-time.Hour)) // counter order is newer
			openOrder(t, dbx, "b", "4", now.Add(-time.Hour))
			seedCounterOrder(t, dbx, "k3", "C-7", "held", now.Add(-time.Hour))
			openOrder(t, dbx, "c", "7", now.Add(-time.Minute)) // sale is newer
		}},
		{"sale before the last day close", now.Add(-time.Hour).UTC().Format(time.RFC3339), func(t *testing.T, dbx *posTestDB) {
			openOrder(t, dbx, "old", "1", now.Add(-2*time.Hour))
			openOrder(t, dbx, "new", "2", now.Add(-time.Minute))
		}},
		{"lifetime ignores the boundary", "", func(t *testing.T, dbx *posTestDB) {
			openOrder(t, dbx, "old", "1", now.Add(-48*time.Hour))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dbx := newPOSLifecycleTestDB(t)
			tc.seed(t, dbx)
			ctx := context.Background()
			got := displayNoHeldBlock(ctx, dbx.d.DB, 1, 99, tc.since)
			for n := int64(1); n <= 99; n++ {
				want := perNumberHeldSince(ctx, dbx.d.DB, strconv.FormatInt(n, 10), tc.since)
				if got[n] != want {
					t.Fatalf("number %d: block lookup %q, per-number lookup %q", n, got[n], want)
				}
			}
		})
	}
}

// countingExec counts the held-order queries (sales / kiosk_counter_orders).
type countingExec struct {
	dbExecutor
	held int
}

func (c *countingExec) note(q string) {
	if strings.Contains(q, "FROM sales") || strings.Contains(q, "FROM kiosk_counter_orders") {
		c.held++
	}
}
func (c *countingExec) QueryRowContext(ctx context.Context, q string, a ...any) *sql.Row {
	c.note(q)
	return c.dbExecutor.QueryRowContext(ctx, q, a...)
}
func (c *countingExec) QueryContext(ctx context.Context, q string, a ...any) (*sql.Rows, error) {
	c.note(q)
	return c.dbExecutor.QueryContext(ctx, q, a...)
}

func TestDisplayNoHeldBlock_TwoQueries(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	openOrder(t, dbx, "a", "1", time.Now().Add(-time.Minute))
	ce := &countingExec{dbExecutor: dbx.d.DB}
	displayNoHeldBlock(context.Background(), ce, 1, 99, "")
	if ce.held != 2 {
		t.Fatalf("held queries for a whole block = %d, want exactly 2", ce.held)
	}
}
