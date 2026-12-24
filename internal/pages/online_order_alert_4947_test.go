package pages

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#4947 / #4724: a new web shop order alerts the till on every screen
// and stays pinned until someone handles it.

const alertMark = `data-testid="online-order-alert"`

func (e *caEnv) alertOn() {
	e.t.Helper()
	if err := e.d.Settings.Set(context.Background(), webOrderAlertKey, "true"); err != nil {
		e.t.Fatal(err)
	}
}

func (e *caEnv) strip(u auth.User) string { return e.get("/ui/delivery/strip", u).Body.String() }

func TestOnlineOrderAlert_OffUntilSwitchedOn(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	e.order("W1", "new", 0)
	if body := e.strip(manager); strings.Contains(body, alertMark) || !strings.Contains(body, `data-web-count="0"`) {
		t.Fatalf("the alert shows while it is off: %s", body)
	}
}

func TestOnlineOrderAlert_StaysPinnedUntilHandled(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	e.alertOn()
	id := e.order("W1", "new", 0)
	for i := 0; i < 2; i++ { // looking at it does not clear it
		body := e.strip(manager)
		for _, want := range []string{alertMark, "New online order", "#W1", `href="/channel-orders/` + id + `"`, `data-web-count="1"`, `data-web-ids="` + id + `"`} {
			if !strings.Contains(body, want) {
				t.Fatalf("read %d lacks %q: %s", i, want, body)
			}
		}
		if strings.Contains(body, `data-count="1"`) {
			t.Fatal("a web shop order counted as a delivery order")
		}
	}
	// Someone accepts it: gone at once, also while the till is offline.
	if rec := e.post(id, manager, url.Values{"action": {"accept"}}); rec.Code >= 400 {
		t.Fatalf("accept: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(e.strip(manager), alertMark) {
		t.Fatal("still pinned after the accept")
	}
	// The channel refused the accept: nobody has handled it, so it is back.
	if _, err := e.d.Db.Exec(`UPDATE channel_order_actions SET state='refused' WHERE order_id=?`, id); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.strip(manager), alertMark) {
		t.Fatal("a refused accept leaves the order unhandled; the alert must return")
	}
	// The channel moved it on (accepted in my., cancelled at the shop).
	if _, err := e.d.Db.Exec(`UPDATE channel_orders SET status='cancelled' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(e.strip(manager), alertMark) {
		t.Fatal("a cancelled order is still pinned")
	}
}

// ut-docs#7757: money given back for a part does not send the rest. An order
// partly refunded before anyone accepted it is still waiting.
func TestOnlineOrderAlert_APartRefundBeforeTheAcceptKeepsIt(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	e.alertOn()
	accepted := e.order("W0", "accepted", 1)
	id := e.order("W1", "new", 0)
	for _, o := range []string{accepted, id} {
		if _, err := e.d.Db.Exec(`UPDATE channel_orders SET status='partially_refunded' WHERE id=?`, o); err != nil {
			t.Fatal(err)
		}
	}
	body := e.strip(manager)
	if !strings.Contains(body, `href="/channel-orders/`+id+`"`) || !strings.Contains(body, `data-web-count="1"`) {
		t.Fatalf("the order nobody accepted is gone, or the accepted one is back: %s", body)
	}
	if rec := e.post(id, manager, url.Values{"action": {"accept"}}); rec.Code >= 400 {
		t.Fatalf("accept: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(e.strip(manager), alertMark) {
		t.Fatal("still pinned after the accept")
	}
	// The cloud applied it. The order stays partly refunded, so only the answer
	// tells this till that it was accepted: it must not come back.
	repo := data.NewChannelOrderActionsRepo(e.d.Db)
	pending, err := repo.SendableBatch(context.Background(), 5)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending %+v, %v", pending, err)
	}
	if err := repo.AnswerApplied(context.Background(), pending[0].ActionID, 2, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(e.strip(manager), alertMark) {
		t.Fatal("the accepted order is pinned again")
	}
}

func TestOnlineOrderAlert_SeveralOpenTheList(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	e.alertOn()
	e.order("W1", "new", 0)
	e.order("W2", "new", 0)
	e.order("W3", "accepted", 1)
	e.deliveryOrder("d1", "new", nil)
	body := e.strip(manager)
	if !strings.Contains(body, "2 online orders waiting") || !strings.Contains(body, `href="/channel-orders"`) {
		t.Fatalf("two waiting: %s", body)
	}
	if !strings.Contains(body, "New delivery order") {
		t.Fatalf("the delivery alert must stay beside it: %s", body)
	}
}

// Everyone signed in sees it; only people who may open the order get the button.
func TestOnlineOrderAlert_CashierSeesItWithoutTheButton(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	e.alertOn()
	id := e.order("W1", "new", 0)
	body := e.strip(cashier)
	if !strings.Contains(body, alertMark) || !strings.Contains(body, "Ask a manager to open it") || strings.Contains(body, "/channel-orders/"+id) {
		t.Fatalf("cashier: %s", body)
	}
}

// A till that no longer records online orders cannot handle one: nothing to pin.
func TestOnlineOrderAlert_NotOnAnAdditionalTill(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	e.alertOn()
	e.order("W1", "new", 0)
	if err := e.d.Settings.Set(context.Background(), "sync.primary_url", "http://main.example"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(e.strip(manager), alertMark) {
		t.Fatal("an additional till shows the alert")
	}
}

func TestOnlineOrderAlert_SwitchOnTheOrdersPage(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	page := func() string { return e.do(http.MethodGet, "/channel-orders", manager, nil, nil).Body.String() }
	chdirRoot(t)
	if b := page(); !strings.Contains(b, `data-testid="online-order-alert-switch"`) || !strings.Contains(b, `aria-pressed="false"`) {
		t.Fatalf("the page lacks the switch: %s", b)
	}
	if rec := e.do(http.MethodPost, "/ui/channel-orders/alert", manager, url.Values{"alert": {"on"}}, htmx); rec.Code != http.StatusOK || rec.Header().Get("HX-Refresh") != "true" {
		t.Fatalf("switch on: %d %v", rec.Code, rec.Header())
	}
	if v, _, _ := e.d.Settings.Get(context.Background(), webOrderAlertKey); v != "true" {
		t.Fatalf("setting = %q", v)
	}
	if b := page(); !strings.Contains(b, `aria-pressed="true"`) {
		t.Fatal("the switch does not show it is on")
	}
	if rec := e.do(http.MethodPost, "/ui/channel-orders/alert", cashier, url.Values{"alert": {"off"}}, htmx); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier switched it: %d", rec.Code)
	}
	cross := map[string]string{"HX-Request": "true", "Sec-Fetch-Site": "cross-site"}
	if rec := e.do(http.MethodPost, "/ui/channel-orders/alert", manager, url.Values{"alert": {"off"}}, cross); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site switched it: %d", rec.Code)
	}
	if v, _, _ := e.d.Settings.Get(context.Background(), webOrderAlertKey); v != "true" {
		t.Fatalf("a refused request changed the setting to %q", v)
	}
}

func TestOnlineOrderAlert_NeverOnCustomerScreens(t *testing.T) {
	chdirRoot(t)
	raw, err := os.ReadFile("web/ui/partials/delivery_strip.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "online-order-alert") {
		t.Fatal("the alert belongs to the strip partial, which only the staff layout mounts (TestDeliveryStrip_MountInLayoutNeverOnSelfOrderPages)")
	}
}

// The clock may be wrong: what is new is told by the order, not by its time.
func TestOnlineOrdersWaiting_NamesTheOldestAndTheNewestArrivals(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	first, second := e.order("W1", "new", 0), e.order("W2", "new", 0)
	for id, at := range map[string]string{first: "2031-01-01T10:00:00Z", second: "2031-01-01T09:00:00Z"} {
		if _, err := e.d.Db.Exec(`UPDATE channel_orders SET created_at=? WHERE id=?`, at, id); err != nil {
			t.Fatal(err)
		}
	}
	w, err := data.NewChannelOrdersRepo(e.d.Db).OnlineOrdersWaiting(context.Background())
	if err != nil || w.Count != 2 || w.ID != first || w.OrderNumber != "#W1" || strings.Join(w.IDs, " ") != second+" "+first {
		t.Fatalf("%+v, %v", w, err)
	}
}
