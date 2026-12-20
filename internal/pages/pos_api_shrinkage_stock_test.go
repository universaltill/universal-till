package pages

import (
	"net/http"
	"net/url"
	"testing"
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
