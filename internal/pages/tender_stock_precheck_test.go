package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Owner bug 2026-12-23 (live card test): the card was charged, THEN the sale
// was refused for stock and the charge refunded. A sale the stock rule
// refuses must be refused before any payment plugin is asked.

func setApplesInStock(t *testing.T, dp *common.Deps, qty int) {
	t.Helper()
	if _, err := dp.Db.Exec(`UPDATE inventory SET quantity = ? WHERE item_id = 'itm1' AND location_id = 'loc_main'`, qty); err != nil {
		t.Fatalf("set stock: %v", err)
	}
}

func assertStockRefusedBeforeCharge(t *testing.T, dp *common.Deps, body string, refunds func() []map[string]any, authIDs func() []string) {
	t.Helper()
	if ids := authIDs(); len(ids) != 0 {
		t.Fatalf("the payment plugin was asked to authorize %d time(s); a sale the stock rule refuses must never reach it", len(ids))
	}
	if got := refunds(); len(got) != 0 {
		t.Fatalf("nothing was charged, so nothing may be refunded, got %+v", got)
	}
	if !strings.Contains(body, "pos-notice error") || !strings.Contains(body, "Not enough stock to complete this sale") {
		t.Fatalf("want the not-enough-stock notice, got: %s", body)
	}
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 {
		t.Fatalf("sales = %d, want 0", n)
	}
	if len(dp.Engine.Basket().Lines) == 0 {
		t.Fatal("the basket must survive the refusal")
	}
}

func TestTender_OutOfStockRefusedBeforeCardIsCharged(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	refunds, authIDs := seedCannotSignCardPlugin(t, dp, nil)
	setApplesInStock(t, dp, 0)
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTender(t, mux, `{"payments":[{"method":"demopay","amount":120}],"allowNegativeInventory":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (in-place notice): %s", rec.Code, rec.Body.String())
	}
	assertStockRefusedBeforeCharge(t, dp, rec.Body.String(), refunds, authIDs)
}

func TestTender_OutOfStockSplitTenderRefusedBeforeCardIsCharged(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	refunds, authIDs := seedCannotSignCardPlugin(t, dp, nil)
	setApplesInStock(t, dp, 0)
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTender(t, mux, `{"payments":[{"method":"demopay","amount":70},{"method":"cash","amount":50}],"allowNegativeInventory":false}`)
	assertStockRefusedBeforeCharge(t, dp, rec.Body.String(), refunds, authIDs)
}

func TestTender_InStockCardSaleStillCompletes(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	refunds, authIDs := seedCannotSignCardPlugin(t, dp, nil)
	setApplesInStock(t, dp, 1)
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTender(t, mux, `{"payments":[{"method":"demopay","amount":120}],"allowNegativeInventory":false}`)
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 1 {
		t.Fatalf("sales = %d, want 1 (response %d: %s)", n, rec.Code, rec.Body.String())
	}
	if len(authIDs()) != 1 || len(refunds()) != 0 {
		t.Fatalf("want one authorize and no refund, got %d / %+v", len(authIDs()), refunds())
	}
}

// With the shop allowing negative stock the early check must not refuse.
func TestTender_OutOfStockAllowedWhenNegativeStockPermitted(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	_, authIDs := seedCannotSignCardPlugin(t, dp, nil)
	setApplesInStock(t, dp, 0)
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTender(t, mux, `{"payments":[{"method":"demopay","amount":120}],"allowNegativeInventory":true}`)
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 1 || len(authIDs()) != 1 {
		t.Fatalf("sales = %d, authorizes = %d, want 1/1 (response %d: %s)", n, len(authIDs()), rec.Code, rec.Body.String())
	}
}

// Safety net: the last unit is sold elsewhere while the customer is at the
// card machine (after the early check, before the sale is saved). The sale is
// refused at commit and the captured card leg is sent back, exactly once.
func TestTender_StockGoneDuringAuthorizeStillReversesCapturedLeg(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	refunds, authIDs := seedCardPluginWithAnswerFunc(t, dp, nil, func(int) string {
		setApplesInStock(t, dp, 0)
		return approvedAnswer
	})
	setApplesInStock(t, dp, 1)
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTender(t, mux, `{"payments":[{"method":"demopay","amount":120}],"allowNegativeInventory":false}`)
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 {
		t.Fatalf("sales = %d, want 0", n)
	}
	got, ids := refunds(), authIDs()
	if len(ids) != 1 || len(got) != 1 || got[0]["reversal"] != true || got[0]["authorize_request_id"] != ids[0] {
		t.Fatalf("want one authorize and exactly one reversal of it, got %+v (authorize ids %v)", got, ids)
	}
	if !strings.Contains(rec.Body.String(), "Not enough stock to complete this sale") {
		t.Fatalf("want the not-enough-stock notice, got: %s", rec.Body.String())
	}
}

// A basket locked on a possibly-charged tender is not stopped by the early
// check: the retry must reach the provider to settle the question, and the
// charge is then sent back when the sale is refused for stock at commit.
func TestTender_LockedRetrySkipsEarlyStockCheckAndReverses(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	refunds, authIDs := seedCardPluginWithAnswerFunc(t, dp, nil, func(n int) string {
		if n == 1 {
			return "UNKNOWN"
		}
		return approvedAnswer
	})
	setApplesInStock(t, dp, 1)
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	body := `{"payments":[{"method":"demopay","amount":120}],"allowNegativeInventory":false}`
	postTender(t, mux, body)
	if dp.Engine.TenderLock() == "" {
		t.Fatal("setup: the unknown outcome must lock the tender")
	}
	setApplesInStock(t, dp, 0)
	postTender(t, mux, body)
	got, ids := refunds(), authIDs()
	if len(ids) != 2 {
		t.Fatalf("the locked retry must ask the provider again, authorize ids %v", ids)
	}
	if len(got) != 1 || got[0]["reversal"] != true {
		t.Fatalf("want exactly one reversal of the settled charge, got %+v", got)
	}
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 {
		t.Fatalf("sales = %d, want 0", n)
	}
}

// The self-order kiosk pays through the same choke point: a customer's card
// is not charged for an item that ran out after it went into the basket.
func TestSelfOrderShop_OutOfStockRefusedBeforeCardIsCharged(t *testing.T) {
	dp, d := setupSelfOrderShopDeps(t)
	seedShopItem(t, d, "itm-coffee", "COFFEE", "5000001", "Flat White", 320)
	seedStock(t, d, "itm-coffee", 10)
	for _, q := range []string{
		`INSERT INTO plugin_catalog (id, version, name, runtime, entrypoint, package_url, sha256, min_pos_version, api_version, published_at)
		 VALUES ('com.universaltill.payment-demo', '1.0.0', 'Demo Pay', 'wasm', 'demo.wasm', 'https://example.test/demo.wasm', 'deadbeef', '0.1.0', '1', datetime('now'))`,
		`INSERT INTO plugins (id, name, version, entrypoint, runtime, is_active) VALUES ('com.universaltill.payment-demo', 'Demo Pay', '1.0.0', 'demo.wasm', 'wasm', 1)`,
		`INSERT INTO plugin_entries (id, plugin_id, key, label, type, trigger_event, is_active)
		 VALUES ('e1', 'com.universaltill.payment-demo', 'demopay', 'Demo Pay', 'payment', 'payment.demopay.requested', 1)`,
		`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active)
		 VALUES ('h1', 'com.universaltill.payment-demo', 'payment.demopay.authorize', 'handle_authorize', 1)`,
		`INSERT INTO plugin_permissions (id, plugin_id, permission, granted)
		 VALUES ('p1', 'com.universaltill.payment-demo', 'events:receive', 1)`,
	} {
		if _, err := d.DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := data.NewPluginRepo(d.DB).SyncPluginPaymentMethods(context.Background()); err != nil {
		t.Fatal(err)
	}
	var authorizes atomic.Int32
	bus := plugins.SharedBus(d.DB)
	t.Cleanup(bus.ResetSubscribers)
	bus.SetEventMode("payment.demopay.authorize", plugins.Blocking)
	if _, err := bus.SubscribeWithHandler(context.Background(), "com.universaltill.payment-demo",
		[]string{"payment.demopay.authorize"},
		func(context.Context, plugins.Event) (json.RawMessage, error) {
			authorizes.Add(1)
			return json.RawMessage(approvedAnswer), nil
		}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerSelfOrderShop(mux, dp)

	scan := httptest.NewRequest(http.MethodPost, "/api/self-order/scan", strings.NewReader("code=5000001"))
	scan.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(httptest.NewRecorder(), scan)
	if len(dp.KioskEngine.Basket().Lines) != 1 {
		t.Fatal("setup: the kiosk basket must hold the scanned item")
	}
	// The last one is sold at the counter while the customer is choosing.
	if _, err := d.DB.Exec(`UPDATE inventory SET quantity = 0 WHERE item_id = 'itm-coffee'`); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/self-order/checkout", strings.NewReader("method=demopay"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if n := authorizes.Load(); n != 0 {
		t.Fatalf("the payment plugin was asked to authorize %d time(s) for an out-of-stock kiosk basket (response %d: %s)", n, rec.Code, rec.Body.String())
	}
	var n int
	_ = d.DB.QueryRow(`SELECT COUNT(*) FROM sales`).Scan(&n)
	if n != 0 {
		t.Fatalf("sales = %d, want 0", n)
	}
}
