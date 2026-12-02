package pages

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7596 AC9 (Tester): the D3b stock gate reads "unpushed" by marker. A
// sale stamped BEFORE the high-water cursor (clock stepped back) that the main
// till never accepted keeps the stock pull off; once accepted, it runs.
// Fixed dates are far outside the 60-day fixture window (guard-fixed-dates).
func TestSyncPullTick_StrandedBackdatedSaleHoldsStockGate_7596(t *testing.T) {
	primary := newPullTestPrimary(t)
	ctx := t.Context()
	replica := newPullTestReplica(t, primary.server.URL)
	repo := data.NewPOSRepo(replica.Db)
	T := time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC)
	seed := func(id string, at time.Time) {
		t.Helper()
		if _, err := replica.Db.ExecContext(ctx, `
INSERT INTO sales(id, receipt_no, status, sale_type, till_id, currency, subtotal, discount_total, tax_total, total, created_at, completed_at)
VALUES(?, ?, 'completed', 'sale', '', 'GBP', 100, 0, 20, 120, ?, ?)`, id, "R-"+id, at.Format(time.RFC3339), at.Format(time.RFC3339)); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	seed("gate-a", T)
	if err := repo.MarkSalesPushed(ctx, []string{"gate-a"}, T); err != nil {
		t.Fatal(err)
	}
	if err := replica.Settings.Set(ctx, "sync.push_cursor", T.Format(time.RFC3339)+"|gate-a"); err != nil {
		t.Fatal(err)
	}
	seed("gate-b", T.Add(-40*time.Minute))

	client := &http.Client{Timeout: 5 * time.Second}
	syncPullTick(ctx, replica, client, func(context.Context) {})
	if primary.hitStock() {
		t.Fatal("stock pull ran while a back-dated sale is still unpushed")
	}

	if err := repo.MarkSalesPushed(ctx, []string{"gate-b"}, T); err != nil {
		t.Fatal(err)
	}
	syncPullTick(ctx, replica, client, func(context.Context) {})
	if !primary.hitStock() {
		t.Fatal("stock pull did not run once every own sale was accepted")
	}
}
