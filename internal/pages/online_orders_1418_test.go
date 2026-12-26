package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#1418 (ADR-0285): orders for pickup from the shop's website at the
// main till: a person accepts or refuses, the till prices, and nothing is
// taken while the shop is paused or the item is sold out.

type onlineHarness struct {
	*guestHarness
	mux *http.ServeMux
	now time.Time
}

func newOnlineHarness(t *testing.T) *onlineHarness {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	h := &onlineHarness{guestHarness: newGuestHarness(t), mux: http.NewServeMux(), now: time.Now()}
	h.dp.CloudSyncNow = make(chan struct{}, 1)
	linkTracking(t, h.dp)
	registerOnlineOrders(h.mux, h.dp)
	registerDeliveryUI(h.mux, h.dp)
	registerChannelOrdersPage(h.mux, h.dp)
	deliveryUINow = func() time.Time { return h.now }
	t.Cleanup(func() { deliveryUINow = time.Now })
	setTracking(t, h.dp, "entitlement.online_orders", "true")
	setTracking(t, h.dp, "delivery.online_orders", "on")
	return h
}

func (h *onlineHarness) pickup(id string, quoted int64, lines ...cloudsync.GuestOrderLine) cloudsync.GuestOrderOutcome {
	h.t.Helper()
	return h.apply(cloudsync.GuestOrder{ID: id, DirectiveID: "dir-" + id, Pickup: true, QuotedMinor: quoted,
		ExpiresAt: h.now.Add(10 * time.Minute), Lines: lines})
}

func (h *onlineHarness) req(method, path string, kv ...string) *httptest.ResponseRecorder {
	h.t.Helper()
	form := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		form.Set(kv[i], kv[i+1])
	}
	r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	r.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, r)
	return rec
}

func (h *onlineHarness) board() string {
	h.t.Helper()
	rec := h.req(http.MethodGet, "/ui/online-orders/board")
	if rec.Code != 200 {
		h.t.Fatalf("board = %d %s", rec.Code, rec.Body)
	}
	return rec.Body.String()
}

func (h *onlineHarness) answer(id string) (data.GuestOrderResult, bool) {
	h.t.Helper()
	g, ok, err := data.NewGuestOrderResultsRepo(h.d.DB).Get(context.Background(), id)
	if err != nil {
		h.t.Fatal(err)
	}
	return g, ok
}

func (h *onlineHarness) kicked() bool {
	select {
	case <-h.dp.CloudSyncNow:
		return true
	default:
		return false
	}
}

var cakeLine = cloudsync.GuestOrderLine{ItemID: "itm-cake", Qty: 1}

func TestOnlineOrder_WaitsThenAcceptedAsATakeawayOrder(t *testing.T) {
	h := newOnlineHarness(t)
	out := h.pickup("p1", 1500, coffee(2, "o-shot", "o-oat"), cakeLine)
	if !out.Waiting || out.Refusal != "" || h.count("held_sales") != 0 || h.count("kiosk_counter_orders") != 0 {
		t.Fatalf("outcome %+v; an unanswered order must not be placed", out)
	}
	if out = h.pickup("p1", 1500, cakeLine); !out.Waiting || h.count("online_orders") != 1 {
		t.Fatalf("delivered again: %+v", out)
	}
	for _, want := range []string{`id="online-order-p1"`, "Flat White", "Extra shot", "Carrot Cake", "data-accept-by-ms="} {
		if b := h.board(); !strings.Contains(b, want) {
			t.Fatalf("board lacks %q: %s", want, b)
		}
	}
	strip := h.req(http.MethodGet, "/ui/delivery/strip").Body.String()
	if !strings.Contains(strip, `data-count="1"`) || !strings.Contains(strip, "/channel-orders?view=website#online-order-p1") {
		t.Fatalf("strip = %s", strip)
	}

	if rec := h.req(http.MethodPost, "/ui/online-orders/p1/accept", "minutes", "30"); rec.Code != 200 || rec.Header().Get("HX-Trigger") != "delivery-changed" {
		t.Fatalf("accept = %d %s", rec.Code, rec.Body)
	}
	h.dp.WaitForAsyncWork()
	held, ok, err := data.NewHeldSalesRepo(h.d.DB).Get(context.Background(), mustCounterID(t, h.guestHarness, "p1"))
	if err != nil || !ok {
		t.Fatalf("no parked order: %v", err)
	}
	var snap pos.BasketSnapshot
	if err := json.Unmarshal([]byte(held.Payload), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.OrderType != pos.OrderTypeTakeaway || snap.TableID != "" || snap.TrackingToken == "" || len(snap.Lines) != 2 {
		t.Fatalf("parked %+v", snap)
	}
	g, ok := h.answer("p1")
	if !ok || g.Status != "applied" || g.DisplayNo != snap.DisplayNo || g.TotalMinor != held.TotalMinor || g.TotalMinor != 1500 || g.TrackingToken != snap.TrackingToken ||
		g.ReadyAt != h.now.Add(30*time.Minute).UTC().Format(time.RFC3339) {
		t.Fatalf("answer for the cloud = %+v (parked total %d)", g, held.TotalMinor)
	}
	if !h.kicked() {
		t.Fatal("the answer waits for the next check-in")
	}
	b := h.board()
	if !strings.Contains(b, snap.DisplayNo) || !strings.Contains(b, "/ui/online-orders/p1/ready") || strings.Contains(b, "/ui/online-orders/p1/accept") {
		t.Fatalf("board after accept: %s", b)
	}
	if rec := h.req(http.MethodPost, "/ui/online-orders/p1/accept", "minutes", "30"); rec.Code != http.StatusConflict || h.count("held_sales") != 1 {
		t.Fatalf("second accept = %d", rec.Code)
	}
	if rec := h.req(http.MethodPost, "/ui/online-orders/p1/ready"); rec.Code != 200 {
		t.Fatalf("ready = %d %s", rec.Code, rec.Body)
	}
	if st, _ := data.NewOnlineOrdersRepo(h.d.DB).StagesByToken(context.Background()); st[snap.TrackingToken].Stage != "ready" {
		t.Fatalf("stage = %+v", st)
	}
}

// The till's check is final: what the website let through is refused at once
// when it cannot be made or costs more than the customer agreed to.
func TestOnlineOrder_RefusedAtOnce(t *testing.T) {
	h := newOnlineHarness(t)
	ctx := context.Background()
	refused := func(name, id, want string, quoted int64, lines ...cloudsync.GuestOrderLine) {
		t.Helper()
		if out := h.pickup(id, quoted, lines...); out.Refusal != want || out.Waiting {
			t.Errorf("%s: %+v, want %q", name, out, want)
		}
	}
	refused("dearer than agreed", "r1", cloudsync.GuestOrderPriceChanged, 539, cakeLine)
	refused("retired item", "r2", cloudsync.GuestOrderItemUnavailable, 900, cloudsync.GuestOrderLine{ItemID: "itm-old", Qty: 1})
	refused("missing choice", "r3", cloudsync.GuestOrderBadOrder, 900, coffee(1))
	avail := data.NewDeliveryAvailabilityRepo(h.d.DB)
	if err := avail.SetItemUnavailable(ctx, "itm-cake", h.now.Add(time.Hour), "", h.now); err != nil {
		t.Fatal(err)
	}
	refused("sold out", "r4", cloudsync.GuestOrderItemUnavailable, 900, cakeLine)
	_ = avail.ClearItemUnavailable(ctx, "itm-cake", "", h.now)
	execAll(t, h.d, []string{`UPDATE items SET age_restricted = 1 WHERE id = 'itm-cake'`})
	refused("needs an age check", "r5", cloudsync.GuestOrderItemUnavailable, 900, cakeLine)
	execAll(t, h.d, []string{`UPDATE items SET age_restricted = 0 WHERE id = 'itm-cake'`})
	_ = avail.SetService(ctx, data.ServiceState{State: data.ServicePaused, Until: h.now.Add(time.Hour).UTC().Format(time.RFC3339)}, "", h.now)
	refused("paused", "r6", cloudsync.GuestOrderPaused, 900, cakeLine)
	_ = avail.SetService(ctx, data.ServiceState{State: data.ServicePaused, Until: h.now.Add(-time.Minute).UTC().Format(time.RFC3339)}, "", h.now)
	if out := h.pickup("r7", 900, cakeLine); !out.Waiting {
		t.Errorf("a pause that is over still refuses: %+v", out)
	}
	setTracking(t, h.dp, "delivery.online_orders", "")
	refused("shop turned it off", "r8", cloudsync.GuestOrderPaused, 900, cakeLine)
	setTracking(t, h.dp, "delivery.online_orders", "on")
	setTracking(t, h.dp, "entitlement.online_orders", "false")
	refused("switched off", "r9", cloudsync.GuestOrderPaused, 900, cakeLine)
	if h.count("held_sales") != 0 || h.count("online_orders") != 1 {
		t.Fatal("a refused order left something behind")
	}
}

func TestOnlineOrder_StaffRefuseAndTimeout(t *testing.T) {
	h := newOnlineHarness(t)
	h.pickup("p1", 900, cakeLine)
	h.pickup("p2", 900, cakeLine)
	for _, bad := range []string{"", "paused", "<b>"} {
		if rec := h.req(http.MethodPost, "/ui/online-orders/p1/refuse", "reason", bad); rec.Code != http.StatusBadRequest {
			t.Fatalf("reason %q = %d", bad, rec.Code)
		}
	}
	if rec := h.req(http.MethodPost, "/ui/online-orders/p1/refuse", "reason", "sold_out"); rec.Code != 200 || !h.kicked() {
		t.Fatalf("refuse = %d %s", rec.Code, rec.Body)
	}
	if g, _ := h.answer("p1"); g.Status != "failed" || g.Message != "sold_out" {
		t.Fatalf("answer = %+v", g)
	}
	// One minute before the cloud gives up, the till does: an order accepted
	// in the last second could otherwise be one the customer was told is off.
	h.now = h.now.Add(9*time.Minute + time.Second)
	if rec := h.req(http.MethodPost, "/ui/online-orders/p2/accept", "minutes", "20"); rec.Code != http.StatusConflict || h.count("held_sales") != 0 {
		t.Fatalf("late accept = %d", rec.Code)
	}
	if strings.Contains(h.board(), "online-order-p2") {
		t.Fatal("an overdue order is still on the board")
	}
	if g, ok := h.answer("p2"); !ok || g.Message != "other" {
		t.Fatalf("overdue answer = %+v", g)
	}
}

// Between arrival and the tap the price went up: staff are told, and nothing
// is placed at a price the customer never saw.
func TestOnlineOrder_AcceptChecksThePriceAgain(t *testing.T) {
	h := newOnlineHarness(t)
	h.pickup("p1", 540, cakeLine)
	execAll(t, h.d, []string{`UPDATE items SET base_price = 600 WHERE id = 'itm-cake'`})
	rec := h.req(http.MethodPost, "/ui/online-orders/p1/accept", "minutes", "20")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `role="alert"`) || h.count("held_sales") != 0 {
		t.Fatalf("accept = %d %s", rec.Code, rec.Body)
	}
	if _, ok := h.answer("p1"); ok {
		t.Fatal("answered without a decision")
	}
}

// The till died after placing the order and before saving the decision.
func TestOnlineOrder_AcceptAgainAfterACrash(t *testing.T) {
	h := newOnlineHarness(t)
	h.pickup("p1", 900, cakeLine)
	h.req(http.MethodPost, "/ui/online-orders/p1/accept", "minutes", "20")
	h.dp.WaitForAsyncWork()
	before, _ := h.answer("p1")
	execAll(t, h.d, []string{`UPDATE online_orders SET state = 'waiting', stage = ''`, `DELETE FROM guest_order_results`})
	if rec := h.req(http.MethodPost, "/ui/online-orders/p1/accept", "minutes", "20"); rec.Code != 200 {
		t.Fatalf("accept = %d %s", rec.Code, rec.Body)
	}
	after, _ := h.answer("p1")
	if h.count("held_sales") != 1 || after.DisplayNo != before.DisplayNo || after.TrackingToken != before.TrackingToken || after.TrackingToken == "" || after.TotalMinor != before.TotalMinor {
		t.Fatalf("after = %+v, before = %+v", after, before)
	}
}

func TestOnlineOrders_PauseSoldOutAndReport(t *testing.T) {
	h := newOnlineHarness(t)
	ctx := context.Background()
	rep, ok := remoteOnlineOrdersReport(ctx, h.dp)
	if !ok || rep["enabled"] != true || rep["paused"] != false {
		t.Fatalf("report = %v %v", rep, ok)
	}
	if rec := h.req(http.MethodPost, "/ui/online-orders/service", "state", "paused", "minutes", "30"); rec.Code != 200 || !h.kicked() {
		t.Fatalf("pause = %d %s", rec.Code, rec.Body)
	}
	if rep, _ = remoteOnlineOrdersReport(ctx, h.dp); rep["paused"] != true || rep["paused_until"] != h.now.Add(30*time.Minute).UTC().Format(time.RFC3339) {
		t.Fatalf("report = %v", rep)
	}
	if !strings.Contains(h.board(), `data-testid="online-orders-resume"`) {
		t.Fatal("no way to resume")
	}
	h.req(http.MethodPost, "/ui/online-orders/service", "state", "open")
	if rep, _ = remoteOnlineOrdersReport(ctx, h.dp); rep["paused"] != false {
		t.Fatalf("report = %v", rep)
	}

	if b := h.req(http.MethodGet, "/ui/online-orders/items?q=carrot").Body.String(); !strings.Contains(b, "/ui/online-orders/items/itm-cake/sold-out") || strings.Contains(b, "Flat White") {
		t.Fatalf("search = %s", b)
	}
	h.kicked()
	if rec := h.req(http.MethodPost, "/ui/online-orders/items/itm-cake/sold-out", "sold_out", "1"); rec.Code != 200 || !h.kicked() {
		t.Fatalf("sold out = %d %s", rec.Code, rec.Body)
	}
	if b := h.board(); !strings.Contains(b, "Carrot Cake") {
		t.Fatalf("sold-out list lacks the item: %s", b)
	}
	if out := h.pickup("p1", 900, cakeLine); out.Refusal != cloudsync.GuestOrderItemUnavailable {
		t.Fatalf("sold out item ordered: %+v", out)
	}
	h.req(http.MethodPost, "/ui/online-orders/items/itm-cake/sold-out", "sold_out", "0")
	if out := h.pickup("p2", 900, cakeLine); !out.Waiting {
		t.Fatalf("back on sale: %+v", out)
	}

	h.req(http.MethodPost, "/ui/online-orders/enabled", "enabled", "off")
	if rep, _ = remoteOnlineOrdersReport(ctx, h.dp); rep["enabled"] != false {
		t.Fatalf("report = %v", rep)
	}
	setTracking(t, h.dp, "entitlement.online_orders", "false")
	if _, ok := remoteOnlineOrdersReport(ctx, h.dp); ok {
		t.Fatal("reported although the cloud does not offer it")
	}
	for _, p := range []string{"/ui/online-orders/board", "/ui/online-orders/items?q=c"} {
		if rec := h.req(http.MethodGet, p); rec.Code != http.StatusNotFound {
			t.Errorf("%s with the switch off = %d", p, rec.Code)
		}
	}
	if rec := h.req(http.MethodPost, "/ui/online-orders/p2/accept", "minutes", "20"); rec.Code != http.StatusNotFound {
		t.Errorf("accept with the switch off = %d", rec.Code)
	}
}

// Another website must not be able to press these buttons.
func TestOnlineOrders_CrossOriginRefused(t *testing.T) {
	h := newOnlineHarness(t)
	h.pickup("p1", 900, cakeLine)
	for _, p := range []string{"p1/accept", "p1/refuse", "p1/ready", "service", "enabled", "items/itm-cake/sold-out"} {
		r := httptest.NewRequest(http.MethodPost, "/ui/online-orders/"+p, strings.NewReader("minutes=20&reason=busy&state=paused&enabled=off&sold_out=1"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "https://evil.example")
		rec := httptest.NewRecorder()
		h.mux.ServeHTTP(rec, r)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s = %d", p, rec.Code)
		}
	}
}

// The customer pays like for any parked order: a real sale. It carries the
// customer's link and starts at the state the kitchen had reached.
func TestOnlineOrder_PaidAtTheCounter(t *testing.T) {
	for _, tc := range []struct {
		ready bool
		want  string
	}{{false, pos.OrderStatusPreparing}, {true, pos.OrderStatusCollected}} {
		h := newCounterHeldHarness(t)
		linkTracking(t, h.dp)
		setTracking(t, h.dp, "entitlement.online_orders", "true")
		setTracking(t, h.dp, "delivery.online_orders", "on")
		registerOnlineOrders(h.mux, h.dp)
		out, err := cloudGuestOrder(t.Context(), h.dp, cloudsync.GuestOrder{ID: "p1", DirectiveID: "d1", Pickup: true, QuotedMinor: 5000,
			ExpiresAt: time.Now().Add(10 * time.Minute), Lines: []cloudsync.GuestOrderLine{cakeLine}})
		if err != nil || !out.Waiting {
			t.Fatalf("%+v %v", out, err)
		}
		if rec := h.post("/ui/online-orders/p1/accept", "minutes=15"); rec.Code != 200 {
			t.Fatalf("accept = %d %s", rec.Code, rec.Body)
		}
		h.dp.WaitForAsyncWork()
		if tc.ready {
			h.post("/ui/online-orders/p1/ready", "")
		}
		tok := heldPayloadSnapshot(t, h).TrackingToken
		if rec := h.post("/api/pos/resume", "id="+h.onlyHeld().ID); rec.Code != 200 {
			t.Fatalf("resume = %d %s", rec.Code, rec.Body)
		}
		if rec := h.tenderCash(); rec.Code != 200 {
			t.Fatalf("tender = %d %s", rec.Code, rec.Body)
		}
		var status, token string
		if err := h.db.DB.QueryRow(`SELECT order_status, tracking_token FROM sales WHERE display_no = 'C-1'`).Scan(&status, &token); err != nil {
			t.Fatal(err)
		}
		if status != tc.want || token != tok || tok == "" {
			t.Errorf("ready=%v: sale status %q token %q, want %q %q", tc.ready, status, token, tc.want, tok)
		}
		if open, _ := data.NewOnlineOrdersRepo(h.dp.Db).InProgress(t.Context()); len(open) != 0 {
			t.Errorf("a paid order is still on the board: %+v", open)
		}
	}
}

// A cashier may answer orders, but not pause the shop or change its switch.
func TestOnlineOrders_WhoMayDoWhat(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	registerOnlineOrders(e.mux, e.d)
	setTracking(t, e.d, "entitlement.online_orders", "true")
	cashier := auth.User{ID: "c1", Role: "cashier"}
	for path, want := range map[string]int{"p1/accept": 409, "p1/refuse": 409, "service": 403, "enabled": 403, "items/co-itm/sold-out": 403} {
		form := url.Values{"minutes": {"20"}, "reason": {"busy"}, "state": {"paused"}, "enabled": {"on"}, "sold_out": {"1"}}
		if rec := e.do(http.MethodPost, "/ui/online-orders/"+path, cashier, form, htmx); rec.Code != want {
			t.Errorf("cashier %s = %d, want %d", path, rec.Code, want)
		}
	}
	if rec := e.get("/channel-orders", cashier); rec.Code != 200 || !strings.Contains(rec.Body.String(), `id="online-orders-board"`) || strings.Contains(rec.Body.String(), "online-orders-enable") {
		t.Errorf("a cashier's page = %d", rec.Code)
	}
}

// Review H2: when the cloud refused the accept because the customer had read
// "not accepted", the accepted order tells staff so.
func TestOnlineOrder_AcceptedTooLateIsShown(t *testing.T) {
	h := newOnlineHarness(t)
	h.pickup("p1", 900, cakeLine)
	if rec := h.req(http.MethodPost, "/ui/online-orders/p1/accept", "minutes", "15"); rec.Code != 200 {
		t.Fatalf("accept = %d %s", rec.Code, rec.Body)
	}
	h.dp.WaitForAsyncWork()
	want := "The customer was told that this order was not accepted. They may not come. Cancel the order unless they arrive." // review N6
	if b := h.board(); strings.Contains(b, want) || !strings.Contains(b, `id="online-order-p1"`) {
		t.Fatalf("before the cloud refused the accept: %s", b)
	}
	if err := data.NewOnlineOrdersRepo(h.d.DB).MarkToldExpired(context.Background(), "p1"); err != nil {
		t.Fatal(err)
	}
	if b := h.board(); !strings.Contains(b, want) || !strings.Contains(b, `data-testid="online-order-told-expired"`) {
		t.Fatalf("board: %s", b)
	}
}

// Review H1: "Website only" pauses orders from the shop's website and leaves
// the delivery platforms open.
func TestOnlineOrders_WebsiteOnlyPause(t *testing.T) {
	h := newOnlineHarness(t)
	ctx := context.Background()
	if !strings.Contains(h.board(), `data-testid="online-orders-pause-website"`) {
		t.Fatal("no website-only pause")
	}
	if rec := h.req(http.MethodPost, "/ui/online-orders/service", "state", "paused", "scope", "website", "minutes", "20"); rec.Code != 200 || !h.kicked() {
		t.Fatalf("pause = %d %s", rec.Code, rec.Body)
	}
	if rep, _ := remoteOnlineOrdersReport(ctx, h.dp); rep["paused"] != true || rep["paused_until"] != h.now.Add(20*time.Minute).UTC().Format(time.RFC3339) {
		t.Fatalf("report = %v", rep)
	}
	if st, _ := data.NewDeliveryAvailabilityRepo(h.d.DB).Service(ctx); st.PausedAt(h.now) {
		t.Fatal("the delivery platforms are paused too")
	}
	if out := h.pickup("p1", 900, cakeLine); out.Refusal != cloudsync.GuestOrderPaused {
		t.Fatalf("an order while the website is paused: %+v", out)
	}
	b := h.board()
	if !strings.Contains(b, "Website orders are paused") || !strings.Contains(b, `data-testid="online-orders-resume"`) {
		t.Fatalf("board: %s", b)
	}
	h.req(http.MethodPost, "/ui/online-orders/service", "state", "open", "scope", "website")
	if rep, _ := remoteOnlineOrdersReport(ctx, h.dp); rep["paused"] != false {
		t.Fatalf("after resume: %v", rep)
	}
	if out := h.pickup("p2", 900, cakeLine); !out.Waiting {
		t.Fatalf("after resume: %+v", out)
	}
}

// Mutant T32: accepting and refusing leave an audit entry with who did it.
func TestOnlineOrder_DecisionsAreAudited(t *testing.T) {
	h := newOnlineHarness(t)
	h.pickup("p1", 900, cakeLine)
	h.pickup("p2", 900, cakeLine)
	h.req(http.MethodPost, "/ui/online-orders/p1/accept", "minutes", "15")
	h.req(http.MethodPost, "/ui/online-orders/p2/refuse", "reason", "busy")
	h.dp.WaitForAsyncWork()
	for id, action := range map[string]string{"p1": "online_order_accepted", "p2": "online_order_refused"} {
		var n int
		if err := h.d.DB.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_type = 'online_order' AND entity_id = ? AND action = ?`, id, action).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s: %d audit rows (%v)", action, n, err)
		}
	}
}

// Review (low): old website orders are deleted on every check-in, not only
// when a new order arrives.
func TestOnlineOrders_PrunedOnCheckIn(t *testing.T) {
	h := newOnlineHarness(t)
	old := h.now.Add(-8 * 24 * time.Hour)
	if err := data.NewOnlineOrdersRepo(h.d.DB).Add(context.Background(), data.OnlineOrder{ID: "old", DirectiveID: "d-old", LinesJSON: "[]", PreviewJSON: "[]", Currency: "EUR", ExpiresAt: old.Add(time.Minute).UTC().Format(time.RFC3339)}, old); err != nil {
		t.Fatal(err)
	}
	if _, ok := remoteOnlineOrdersReport(context.Background(), h.dp); !ok {
		t.Fatal("no report")
	}
	if n := h.count("online_orders"); n != 0 {
		t.Errorf("%d old orders kept", n)
	}
}

// Review N1: when the cloud says the shop's limit of website orders is
// reached, the board says that new website orders are refused for now.
func TestOnlineOrders_LimitReachedIsShown(t *testing.T) {
	h := newOnlineHarness(t)
	want := "Your website has taken as many orders as it may"
	if strings.Contains(h.board(), want) {
		t.Fatal("shown without the sign")
	}
	setTracking(t, h.dp, cloudsync.OnlineOrdersLimitedKey, h.now.Add(-2*time.Minute).UTC().Format(time.RFC3339))
	if b := h.board(); !strings.Contains(b, want) || !strings.Contains(b, `data-testid="online-orders-limited"`) {
		t.Fatalf("board: %s", b)
	}
	setTracking(t, h.dp, cloudsync.OnlineOrdersLimitedKey, h.now.Add(-20*time.Minute).UTC().Format(time.RFC3339))
	if strings.Contains(h.board(), want) {
		t.Error("an old sign is still shown")
	}
}

// Review N6(a): the shop cancels the parked order of an accepted website
// order; the customer's tracking then reads "cancelled".
func TestOnlineOrder_CancelledParkedOrderIsMarked(t *testing.T) {
	h := newOnlineHarness(t)
	h.pickup("p1", 1500, cakeLine)
	if rec := h.req(http.MethodPost, "/ui/online-orders/p1/accept", "minutes", "30"); rec.Code != 200 {
		t.Fatalf("accept = %d %s", rec.Code, rec.Body)
	}
	h.dp.WaitForAsyncWork()
	heldID := mustCounterID(t, h.guestHarness, "p1")
	repo := data.NewHeldSalesRepo(h.d.DB)
	h.kicked() // the accept's own check-in
	if got := cancelHeldSale(context.Background(), h.dp, repo, data.NewPOSRepo(h.d.DB), heldID, elevationCheck{Outcome: allowed}, false, nil); got != cancelOK {
		t.Fatalf("cancel = %v", got)
	}
	got, err := data.NewOnlineOrdersRepo(h.d.DB).CancelledSince(context.Background(), h.now.Add(-time.Hour))
	if err != nil || len(got) != 1 || got[0].Status != "cancelled" {
		t.Fatalf("cancelled website orders = %+v %v", got, err)
	}
	if !h.kicked() {
		t.Error("the cancellation waits for the next check-in") // round 3 mutant
	}
}

// Mutants T18 and T19: website orders reach staff only on the main till and
// only while the plan has them; the alert strip follows the same rule.
func TestOnlineOrders_OnlyOnTheMainTillWithThePlan(t *testing.T) {
	h := newOnlineHarness(t)
	h.pickup("p1", 1500, cakeLine)
	strip := func() string { return h.req(http.MethodGet, "/ui/delivery/strip").Body.String() }
	if !strings.Contains(strip(), "online-order-p1") || !strings.Contains(h.board(), `id="online-order-p1"`) {
		t.Fatal("not shown to begin with")
	}
	setTracking(t, h.dp, "entitlement.online_orders", "false")
	if strings.Contains(strip(), "online-order-p1") {
		t.Error("the strip names a website order while the plan has none (T19)")
	}
	setTracking(t, h.dp, "entitlement.online_orders", "true")
	setTracking(t, h.dp, "sync.primary_url", "http://main-till.example.test")
	if strings.Contains(strip(), "online-order-p1") {
		t.Error("an additional till's strip names the website order (T18)")
	}
	if rec := h.req(http.MethodGet, "/ui/online-orders/board"); rec.Code == 200 && strings.Contains(rec.Body.String(), `id="online-order-p1"`) {
		t.Error("an additional till shows the website orders board (T18)")
	}
}

// Round 2 survivors: an unreadable website pause means closed, never open;
// a timed pause ends at its time.
func TestOnlineOrders_WebsitePauseValues(t *testing.T) {
	h := newOnlineHarness(t)
	ctx := context.Background()
	for v, want := range map[string]bool{
		"":     false,
		"open": true,
		"soon": true, // unreadable
		h.now.Add(10 * time.Minute).UTC().Format(time.RFC3339): true,
		h.now.Add(-time.Second).UTC().Format(time.RFC3339):     false,
	} {
		setTracking(t, h.dp, websitePauseKey, v)
		if got, _ := websitePause(ctx, h.dp, h.now); got != want {
			t.Errorf("pause %q: paused = %v", v, got)
		}
	}
}
