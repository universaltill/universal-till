package data

import (
	"context"
	"strings"
	"testing"
	"time"
)

// ut-docs#4238: the push after every order change must not read every sale the
// shop ever made. It asks for recent sales only, and SQLite finds them by the
// created_at index.
func TestListLiveTrackedOrdersSinceUsesTheIndex(t *testing.T) {
	d := openOrderStatusDB(t, "tracking-recent.db")
	db, r := d.DB, NewPOSRepo(d.DB)
	now := time.Now().UTC()
	query, args := liveTrackedOrdersQuery([]string{"collected"}, now.Add(-2*time.Hour), now.Add(-12*time.Hour), now.Add(-36*time.Hour))
	rows, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	plan := ""
	for rows.Next() {
		var a, b, c int
		var d string
		if err := rows.Scan(&a, &b, &c, &d); err != nil {
			t.Fatal(err)
		}
		plan += d + "\n"
	}
	if !strings.Contains(plan, "SEARCH sales USING INDEX idx_sales_created (created_at>?)") {
		t.Errorf("plan = %s", plan)
	}

	// Both shapes created_at is stored in are read, and older sales are not.
	for id, at := range map[string]string{
		"rfc":    now.Add(-time.Hour).Format(time.RFC3339),
		"sqlite": now.Add(-time.Hour).Format("2006-01-02 15:04:05"),
		"old":    now.AddDate(0, 0, -5).Format(time.RFC3339),
	} {
		if _, err := db.Exec(`INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at, order_status, tracking_token) VALUES (?,?,'completed','sale','GBP',1,0,0,1,?,'preparing',?)`, id, id, at, "tok-"+id); err != nil {
			t.Fatal(err)
		}
	}
	got, err := r.ListLiveTrackedOrdersSince(context.Background(), now.Add(-36*time.Hour), nil, time.Time{}, time.Time{}, func(TrackedOrder) bool { return true })
	if err != nil || len(got) != 2 {
		t.Fatalf("recent = %v (%v), want the two recent sales", got, err)
	}
}
