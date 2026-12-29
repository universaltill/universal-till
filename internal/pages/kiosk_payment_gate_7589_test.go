package pages

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#7589: with kiosk.require_payment_plugin on, an unattended kiosk
// completes card/gift/voucher only through a payment plugin that declares a
// payment.<key>.authorize hook; the built-in methods have no authorize step
// and would complete a sale without taking money.

func kioskGateSetup(t *testing.T, flag string) (*common.Deps, *http.ServeMux) {
	t.Helper()
	dp, d := setupSelfOrderShopDeps(t)
	seedShopItem(t, d, "itm-coffee", "COFFEE", "5000001", "Flat White", 320)
	seedStock(t, d, "itm-coffee", 10)
	if flag == "" {
		if _, err := d.Exec(`DELETE FROM settings WHERE key = ?`, kioskRequirePaymentPluginKey); err != nil {
			t.Fatal(err)
		}
	} else {
		if err := data.NewSettingsRepo(d.DB).Set(context.Background(), kioskRequirePaymentPluginKey, flag); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	registerSelfOrderShop(mux, dp)
	kioskPost(mux, "/api/self-order/scan", "code=5000001")
	return dp, mux
}

func TestKioskCheckout_FlagOn_NoAuthorizeHookRefusesCardGiftVoucher(t *testing.T) {
	for _, flag := range []string{"", "true"} {
		t.Run("flag="+flag, func(t *testing.T) { testKioskWithoutCardMachine(t, flag) })
	}
}

// No card machine: the kiosk takes no money, it offers to place the order and
// pay at the counter.
func testKioskWithoutCardMachine(t *testing.T, flag string) {
	dp, mux := kioskGateSetup(t, flag)

	rec := kioskGet(mux, "/api/self-order/checkout")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET picker: %d", rec.Code)
	}
	for _, m := range []string{"card", "gift", "voucher"} {
		if strings.Contains(rec.Body.String(), `value="`+m+`"`) {
			t.Fatalf("picker must not list %q with no authorize hook: %s", m, rec.Body.String())
		}
	}
	if !strings.Contains(rec.Body.String(), enText(t, "selforder.counter.place_order")) {
		t.Fatalf("kiosk must offer to pay at the counter: %s", rec.Body.String())
	}
	for _, m := range []string{"card", "gift", "voucher"} {
		rec := kioskPost(mux, "/api/self-order/checkout", "method="+m)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("method=%s: want 400, got %d: %s", m, rec.Code, rec.Body.String())
		}
	}
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 {
		t.Fatalf("sales = %d, want 0", n)
	}
	if n := countRows(t, dp, "SELECT COUNT(*) FROM payments"); n != 0 {
		t.Fatalf("payments = %d, want 0", n)
	}
	if got := len(dp.KioskEngine.Basket().Lines); got != 1 {
		t.Fatalf("kiosk basket lines = %d, want 1 (untouched)", got)
	}
}

func TestKioskCheckout_FlagOff_Unchanged(t *testing.T) {
	for _, flag := range []string{"false"} {
		dp, mux := kioskGateSetup(t, flag)
		rec := kioskPost(mux, "/api/self-order/checkout", "method=card")
		if rec.Code != http.StatusOK {
			t.Fatalf("flag %q: want 200, got %d: %s", flag, rec.Code, rec.Body.String())
		}
		var total int64
		if err := dp.Db.QueryRow(`SELECT total FROM sales WHERE status='completed'`).Scan(&total); err != nil || total != 384 {
			t.Fatalf("flag %q: sale total = %d err=%v, want 384", flag, total, err)
		}
	}
}

func TestKioskCheckout_ConnectedTerminalNeverOffersOrAcceptsPlainCard(t *testing.T) {
	for _, flag := range []string{"false"} {
		t.Run("gate="+flag, func(t *testing.T) {
			dp, mux := kioskGateSetup(t, flag)
			rp := seedReaderPlugin(t, dp, "com.example.kiosk", "kioskcard", true)
			addReader(t, dp, rp, "Front", "ref_kiosk")
			picker := kioskGet(mux, "/api/self-order/checkout")
			if strings.Contains(picker.Body.String(), `value="card"`) {
				t.Fatalf("kiosk offered plain Card beside a connected terminal: %s", picker.Body.String())
			}
			rec := kioskPost(mux, "/api/self-order/checkout", "method=card")
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), enText(t, "pos.toast.plain_card_hidden")) {
				t.Fatalf("plain Card checkout = %d: %s", rec.Code, rec.Body.String())
			}
			if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 {
				t.Fatalf("sales = %d, want 0", n)
			}
			if got := len(dp.KioskEngine.Basket().Lines); got != 1 {
				t.Fatalf("kiosk basket lines = %d, want 1 (untouched)", got)
			}
		})
	}
}

func TestKioskCheckout_FlagOn_PluginWithAuthorizeHookCompletes(t *testing.T) {
	dp, mux := kioskGateSetup(t, "true")
	t.Cleanup(plugins.SharedBus(dp.Db).ResetSubscribers)
	_, authIDs := seedCannotSignCardPlugin(t, dp, nil)
	if err := data.NewPluginRepo(dp.Db).SyncPluginPaymentMethods(context.Background()); err != nil {
		t.Fatal(err)
	}
	rec := kioskGet(mux, "/api/self-order/checkout")
	if !strings.Contains(rec.Body.String(), `value="demopay"`) {
		t.Fatalf("picker must offer demopay: %s", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `value="card"`) {
		t.Fatalf("picker must not offer built-in card: %s", rec.Body.String())
	}
	rec = kioskPost(mux, "/api/self-order/checkout", "method=demopay")
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var total, amt int64
	if err := dp.Db.QueryRow(`SELECT total FROM sales WHERE status='completed'`).Scan(&total); err != nil || total != 384 {
		t.Fatalf("sale total = %d err=%v, want 384", total, err)
	}
	if err := dp.Db.QueryRow(`SELECT amount FROM payments WHERE method_id='demopay'`).Scan(&amt); err != nil || amt != 384 {
		t.Fatalf("demopay payment = %d err=%v, want 384", amt, err)
	}
	if got := len(authIDs()); got != 1 {
		t.Fatalf("authorize calls = %d, want 1", got)
	}
}
