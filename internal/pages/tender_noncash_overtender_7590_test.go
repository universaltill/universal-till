package pages

import (
	"context"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#7590: with payments.refuse_noncash_overtender on, a card leg above
// the amount still due is refused BEFORE payment.<key>.authorize charges it.
func TestTender_FlagOn_CardLegAboveDueRefusedBeforeAuthorize(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	t.Cleanup(plugins.SharedBus(dp.Db).ResetSubscribers)
	_, authIDs := seedCannotSignCardPlugin(t, dp, nil)
	if err := data.NewSettingsRepo(dp.Db).Set(context.Background(), refuseNonCashOvertenderKey, "true"); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTender(t, mux, `{"payments":[{"method":"demopay","amount":5000}]}`)
	if got := len(authIDs()); got != 0 {
		t.Fatalf("authorize calls = %d, want 0 (refused before any charge)", got)
	}
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 {
		t.Fatalf("sales = %d, want 0", n)
	}
	if !strings.Contains(rec.Body.String(), "more than the amount still due") {
		t.Fatalf("want the pos.toast.noncash_overtender toast, got %d: %s", rec.Code, rec.Body.String())
	}
	if lines := dp.Engine.Basket().Lines; len(lines) != 1 {
		t.Fatalf("basket must be kept, got %d lines", len(lines))
	}

	// Review (ut-docs#7590): "change" on a card leg does not shrink what the
	// reader is asked for (only the fiscal device nets change), so it must
	// not slip a 50.00 charge past the check.
	rec = postTender(t, mux, `{"payments":[{"method":"demopay","amount":5000,"change":4880}]}`)
	if got := len(authIDs()); got != 0 {
		t.Fatalf("card leg with change: authorize calls = %d, want 0 (%d: %s)", got, rec.Code, rec.Body.String())
	}
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 {
		t.Fatalf("card leg with change: sales = %d, want 0", n)
	}

	// Exact amount still goes through with the flag on.
	rec = postTender(t, mux, `{"payments":[{"method":"demopay","amount":120}]}`)
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 1 {
		t.Fatalf("exact card leg: sales = %d, want 1 (%d: %s)", n, rec.Code, rec.Body.String())
	}
}

// ut-docs#8465 (owner 2026-12-16, we are live): with the flag off a card leg
// above the whole total is refused too (it has no change to give); the flag
// still adds the stricter per-leg rule above (a card leg after a cash leg).
func TestTender_FlagOff_CardLegAboveTotalRefused(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	t.Cleanup(plugins.SharedBus(dp.Db).ResetSubscribers)
	_, authIDs := seedCannotSignCardPlugin(t, dp, nil)
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTender(t, mux, `{"payments":[{"method":"demopay","amount":5000}]}`)
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 || len(authIDs()) != 0 {
		t.Fatalf("flag off: sales=%d authorize=%d, want 0/0 (%d: %s)", n, len(authIDs()), rec.Code, rec.Body.String())
	}
}
