package pages

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// Owner decision 2026-12-20: removing a line as comp or waste takes it out of
// stock; void (an entry mistake) does not.

func TestRemoveHandler_StockByReason(t *testing.T) {
	cases := []struct {
		reason string
		want   float64
	}{{"comp", 49}, {"waste", 49}, {"void", 50}}
	for _, tc := range cases {
		t.Run(tc.reason, func(t *testing.T) {
			t.Setenv("UT_AUTH", "off")
			mux, dp := newPOSTestDeps(t)
			if _, err := dp.Engine.Scan("PLAIN"); err != nil {
				t.Fatal(err)
			}
			key := dp.Engine.Basket().Lines[0].LineKey
			rec := posPostForm(mux, "/api/pos/remove", "key="+key+"&reason="+tc.reason)
			if rec.Code != http.StatusOK {
				t.Fatalf("code=%d %s", rec.Code, rec.Body.String())
			}
			var q float64
			if err := dp.Db.QueryRow(`SELECT quantity FROM inventory WHERE item_id='itm-plain2'`).Scan(&q); err != nil {
				t.Fatal(err)
			}
			if q != tc.want {
				t.Fatalf("stock after %s = %v, want %v", tc.reason, q, tc.want)
			}
			var n int
			_ = dp.Db.QueryRow(`SELECT COUNT(*) FROM stock_movements WHERE type=? AND shrinkage_event_id IS NOT NULL`, tc.reason).Scan(&n)
			if (tc.reason != "void") != (n == 1) {
				t.Fatalf("%d movements linked for %s", n, tc.reason)
			}
		})
	}
}

func TestRemoveHandler_VariantLineCompMovesVariantStock(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPOSTestDeps(t)
	if _, err := dp.Engine.Scan("VAR"); err != nil {
		t.Fatal(err)
	}
	key := dp.Engine.Basket().Lines[0].LineKey
	if rec := posPostForm(mux, "/api/pos/remove", "key="+key+"&reason=comp"); rec.Code != http.StatusOK {
		t.Fatalf("code=%d", rec.Code)
	}
	var q float64
	if err := dp.Db.QueryRow(`SELECT quantity FROM inventory WHERE variant_id='var1' AND location_id='loc_main'`).Scan(&q); err != nil {
		t.Fatal(err)
	}
	if q != 29 {
		t.Fatalf("variant stock = %v, want 29", q)
	}
}

func TestLineHandler_ReduceAsWasteMovesStockByReducedQty(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPOSTestDeps(t)
	for i := 0; i < 3; i++ {
		if _, err := dp.Engine.Scan("PLAIN"); err != nil {
			t.Fatal(err)
		}
	}
	key := dp.Engine.Basket().Lines[0].LineKey
	form := url.Values{"key": {key}, "qty": {"1"}, "reason": {"waste"}}.Encode()
	if rec := posPostForm(mux, "/api/pos/line", form); rec.Code != http.StatusOK {
		t.Fatalf("code=%d %s", rec.Code, rec.Body.String())
	}
	var q float64
	if err := dp.Db.QueryRow(`SELECT quantity FROM inventory WHERE item_id='itm-plain2'`).Scan(&q); err != nil {
		t.Fatal(err)
	}
	if q != 48 {
		t.Fatalf("stock = %v, want 48 (3 -> 1 wasted 2)", q)
	}
}

// A double tap on the same line must be one event: the event id is derived
// from the line instance, so a concurrent twin request that also snapshotted
// the line is a no-op at the repository.
func TestRemoveHandler_EventIDIsTheLineKey(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPOSTestDeps(t)
	if _, err := dp.Engine.Scan("PLAIN"); err != nil {
		t.Fatal(err)
	}
	key := dp.Engine.Basket().Lines[0].LineKey
	if rec := posPostForm(mux, "/api/pos/remove", "key="+key+"&reason=comp"); rec.Code != http.StatusOK {
		t.Fatalf("code=%d", rec.Code)
	}
	var id string
	if err := dp.Db.QueryRow(`SELECT id FROM shrinkage_events`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if id != "remove:"+key {
		t.Fatalf("event id = %q, want remove:%s", id, key)
	}
}

// A stock failure must never lose the loss record or block the removal: the
// event is re-logged without a movement.
func TestRemoveHandler_StockFailureStillLogsEvent(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPOSTestDeps(t)
	if _, err := dp.Db.Exec(`CREATE TRIGGER boom BEFORE INSERT ON stock_movements BEGIN SELECT RAISE(ABORT,'boom'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Engine.Scan("PLAIN"); err != nil {
		t.Fatal(err)
	}
	key := dp.Engine.Basket().Lines[0].LineKey
	if rec := posPostForm(mux, "/api/pos/remove", "key="+key+"&reason=waste"); rec.Code != http.StatusOK {
		t.Fatalf("code=%d", rec.Code)
	}
	var n int
	_ = dp.Db.QueryRow(`SELECT COUNT(*) FROM shrinkage_events`).Scan(&n)
	if n != 1 {
		t.Fatalf("%d events, want 1", n)
	}
	if len(dp.Engine.Basket().Lines) != 0 {
		t.Fatal("line must be removed")
	}
}

// Review 2026-12-20 S3: when the shop forbids negative stock the removal is
// clamped to what is on hand; that gap between the report and the stock
// ledger is surfaced as a Problem, not hidden in a log.
func TestRemoveHandler_ClampedRemovalSurfacesProblem(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPOSTestDeps(t)
	if _, err := dp.Db.Exec(`UPDATE inventory SET quantity = 0 WHERE item_id = 'itm-plain2'`); err != nil {
		t.Fatal(err)
	}
	logging.ResetRecent()
	if _, err := dp.Engine.Scan("PLAIN"); err != nil {
		t.Fatal(err)
	}
	key := dp.Engine.Basket().Lines[0].LineKey
	if rec := posPostForm(mux, "/api/pos/remove", "key="+key+"&reason=waste"); rec.Code != http.StatusOK {
		t.Fatalf("code=%d", rec.Code)
	}
	if n := recentMatches("Plain Item", "not enough stock"); n != 1 {
		t.Fatalf("clamp problems = %d, want 1; recent %+v", n, logging.Recent())
	}
}

// Review 2026-12-20 S2: a removal that takes allowed stock below zero is a
// Problem, exactly like a sale that does (warnIfStockNegative).
func TestRemoveHandler_NegativeStockAfterWasteSurfacesProblem(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPOSTestDeps(t)
	dp.UpdateState(func(st *common.RuntimeState) { st.AllowNegativeInventory = true })
	if _, err := dp.Db.Exec(`UPDATE inventory SET quantity = 0 WHERE item_id = 'itm-plain2'`); err != nil {
		t.Fatal(err)
	}
	logging.ResetRecent()
	if _, err := dp.Engine.Scan("PLAIN"); err != nil {
		t.Fatal(err)
	}
	key := dp.Engine.Basket().Lines[0].LineKey
	if rec := posPostForm(mux, "/api/pos/remove", "key="+key+"&reason=waste"); rec.Code != http.StatusOK {
		t.Fatalf("code=%d", rec.Code)
	}
	if n := recentMatches("negative stock", "Plain Item"); n != 1 {
		t.Fatalf("negative-stock problems = %d, want 1; recent %+v", n, logging.Recent())
	}
}
