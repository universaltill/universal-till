package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#8740 (ADR-0277): the kiosk's checkout POST carries a request id. A
// browser resends a POST by itself when its connection drops; the copy never
// pays, it gets the answer of the first request.

type kioskResendRig struct {
	t     *testing.T
	dp    *common.Deps
	mux   *http.ServeMux
	calls atomic.Int32
}

// newKioskResendRig is a walk-up kiosk with one coffee in the basket and a
// card plugin whose authorize is answered by answer.
func newKioskResendRig(t *testing.T, answer func() (json.RawMessage, error)) *kioskResendRig {
	t.Helper()
	dp, d := setupSelfOrderShopDeps(t)
	seedShopItem(t, d, "itm-coffee", "COFFEE", "5000001", "Flat White", 320)
	seedStock(t, d, "itm-coffee", 10)
	for _, q := range []string{
		`INSERT INTO plugin_catalog (id, version, name, runtime, entrypoint, package_url, sha256, min_pos_version, api_version, published_at)
		 VALUES ('com.universaltill.payment-demo', '1.0.0', 'Demo Pay', 'wasm', 'demo.wasm', 'https://example.test/demo.wasm', 'deadbeef', '0.1.0', '1', '2026-07-17')`,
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
	r := &kioskResendRig{t: t, dp: dp, mux: http.NewServeMux()}
	bus := plugins.SharedBus(d.DB)
	t.Cleanup(bus.ResetSubscribers)
	bus.SetEventMode("payment.demopay.authorize", plugins.Blocking)
	if _, err := bus.SubscribeWithHandler(context.Background(), "com.universaltill.payment-demo", []string{"payment.demopay.authorize"},
		func(context.Context, plugins.Event) (json.RawMessage, error) {
			r.calls.Add(1)
			return answer()
		}); err != nil {
		t.Fatal(err)
	}
	registerSelfOrderShop(r.mux, dp)
	r.fill()
	return r
}

func (r *kioskResendRig) fill() {
	r.t.Helper()
	if rec := kioskPost(r.mux, "/api/self-order/scan", "code=5000001"); rec.Code != http.StatusOK {
		r.t.Fatalf("scan = %d: %s", rec.Code, rec.Body.String())
	}
}

func (r *kioskResendRig) pay(id string) *httptest.ResponseRecorder {
	return kioskCheckout(context.Background(), r.mux, r.dp.KioskEngine, id, false)
}

// kioskCheckout posts a checkout the way the kiosk page does: with a request
// id, the basket it was made for and a deadline to start by. lost says
// instead that the page gave this id up (X-UT-Tender-Lost).
func kioskCheckout(ctx context.Context, mux http.Handler, eng *pos.Service, id string, lost bool) *httptest.ResponseRecorder {
	basket, deadline := "", ""
	if id != "" && !lost {
		basket = kioskBasketToken(eng)
		deadline = fmt.Sprint(time.Now().Add(kioskStartWindow).UnixMilli())
	}
	return kioskCheckoutWith(ctx, mux, id, lost, basket, deadline, "")
}

func kioskCheckoutWith(ctx context.Context, mux http.Handler, id string, lost bool, basket, deadline, remote string) *httptest.ResponseRecorder {
	form := "method=demopay"
	if basket != "" {
		form += "&basket=" + basket
	}
	req := httptest.NewRequest(http.MethodPost, "/api/self-order/checkout", strings.NewReader(form)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if remote != "" {
		req.RemoteAddr = remote
	}
	if id != "" {
		req.Header.Set("X-UT-Tender-Request", id)
	}
	if deadline != "" {
		req.Header.Set("X-UT-Tender-Deadline", deadline)
	}
	if lost {
		req.Header.Set("X-UT-Tender-Lost", "1")
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func (r *kioskResendRig) sales() int { return countRows(r.t, r.dp, "SELECT COUNT(*) FROM sales") }

func waitForCard(t *testing.T, c <-chan struct{}) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(10 * time.Second):
		t.Fatal("the payment never reached the card plugin")
	}
}

func approveCard() (json.RawMessage, error) { return json.RawMessage(approvedAnswer), nil }

func TestKioskResend_OfAPaidOrderShowsThatOrder_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	first := r.pay(tReqA)
	if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), "order-confirmation") {
		t.Fatalf("setup: %d %s", first.Code, first.Body.String())
	}
	again := r.pay(tReqA)
	if again.Code != http.StatusOK || again.Body.String() != first.Body.String() {
		t.Fatalf("the copy must get the paid order's own answer, got %d: %s", again.Code, again.Body.String())
	}
	if r.sales() != 1 || r.calls.Load() != 1 {
		t.Fatalf("sales=%d authorize=%d, want 1 and 1", r.sales(), r.calls.Load())
	}
	// Another id never sees that order.
	if other := r.pay(tReqB); strings.Contains(other.Body.String(), "order-confirmation") {
		t.Fatalf("another request got the order: %s", other.Body.String())
	}
}

func TestKioskResend_WhileThePaymentRunsWaitsForItsAnswer_8740(t *testing.T) {
	entered, leave := make(chan struct{}), make(chan struct{})
	r := newKioskResendRig(t, func() (json.RawMessage, error) {
		close(entered)
		<-leave
		return approveCard()
	})
	first, second := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- r.pay(tReqA) }()
	waitForCard(t, entered)
	go func() { second <- r.pay(tReqA) }()
	select {
	case rec := <-second:
		close(leave)
		<-first
		t.Fatalf("the copy was answered while the payment still runs: %d %q", rec.Code, rec.Body.String())
	case <-time.After(400 * time.Millisecond):
	}
	// A different request is still refused at once.
	if rec := r.pay(tReqB); rec.Code != http.StatusConflict {
		t.Fatalf("a second checkout = %d, want 409", rec.Code)
	}
	close(leave)
	a, b := <-first, <-second
	if a.Code != http.StatusOK || b.Code != http.StatusOK || a.Body.String() != b.Body.String() {
		t.Fatalf("copy = %d %s, want the first answer (%d)", b.Code, b.Body.String(), a.Code)
	}
	if r.sales() != 1 || r.calls.Load() != 1 {
		t.Fatalf("sales=%d authorize=%d, want 1 and 1", r.sales(), r.calls.Load())
	}
}

// The browser that sent the copy leaves: the wait ends with it.
func TestKioskResend_WaitEndsWithItsClient_8740(t *testing.T) {
	entered, leave := make(chan struct{}), make(chan struct{})
	r := newKioskResendRig(t, func() (json.RawMessage, error) {
		close(entered)
		<-leave
		return approveCard()
	})
	first := make(chan struct{})
	go func() { defer close(first); r.pay(tReqA) }()
	waitForCard(t, entered)
	defer func() { close(leave); <-first }()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest(http.MethodPost, "/api/self-order/checkout", nil).WithContext(ctx)
		req.Header.Set("X-UT-Tender-Request", tReqA)
		r.mux.ServeHTTP(httptest.NewRecorder(), req)
	}()
	select {
	case <-done:
		t.Fatal("the copy was answered while the payment still runs")
	case <-time.After(300 * time.Millisecond):
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the copy still waits after its client left")
	}
}

func TestKioskResend_AfterADeclineAsksNoCardAgain_8740(t *testing.T) {
	r := newKioskResendRig(t, func() (json.RawMessage, error) { return nil, errors.New("demopay: card declined") })
	first := r.pay(tReqA)
	asked := r.calls.Load()
	if first.Code == http.StatusOK || asked == 0 {
		t.Fatalf("setup: want a decline, got %d after %d calls", first.Code, asked)
	}
	again := r.pay(tReqA)
	if n := r.calls.Load(); n != asked {
		t.Fatalf("the copy asked the card machine again (%d -> %d)", asked, n)
	}
	if again.Code != first.Code || again.Body.String() != first.Body.String() {
		t.Fatalf("the copy must get the decline, got %d: %s", again.Code, again.Body.String())
	}
	// The customer's own next try is a new request and asks again.
	r.pay(tReqB)
	if r.calls.Load() == asked {
		t.Fatal("a new try must reach the card machine")
	}
}

// A late copy, after the next customer's order: its own order, no payment.
func TestKioskResend_AfterTheNextOrderStillGetsItsOwn_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	first := r.pay(tReqA)
	r.fill()
	r.pay(tReqB)
	r.fill()
	rec := r.pay(tReqA)
	if rec.Code != http.StatusOK || rec.Body.String() != first.Body.String() {
		t.Fatalf("copy = %d: %s", rec.Code, rec.Body.String())
	}
	if r.sales() != 2 || r.calls.Load() != 2 {
		t.Fatalf("sales=%d authorize=%d, want 2 and 2", r.sales(), r.calls.Load())
	}
}

// 429 lets the page offer the payment methods again, so a copy never gets it.
func TestKioskResend_IsNotRateLimited_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	first := r.pay(tReqA)
	for i := 0; i < 25; i++ {
		r.pay("")
	}
	if rec := r.pay(""); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("setup: the limiter must be used up, got %d", rec.Code)
	}
	if rec := r.pay(tReqA); rec.Code != http.StatusOK || rec.Body.String() != first.Body.String() {
		t.Fatalf("copy = %d: %s", rec.Code, rec.Body.String())
	}
}

// After a till restart the id and the basket are gone.
func TestKioskCheckout_EmptyBasketShowsNoUntranslatedText_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	r.dp.KioskEngine.Reset()
	rec := r.pay(tReqA)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	assertKioskRefusalPaintsNothing(t, rec)
	if r.calls.Load() != 0 {
		t.Fatal("nothing to pay for")
	}
}

// Cancel after a lost answer, then Pay again: the page still lists the items.
func TestKioskPicker_EmptyBasketShowsNoUntranslatedText_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	r.pay(tReqA)
	rec := kioskGet(r.mux, "/api/self-order/checkout")
	if body := rec.Body.String(); rec.Code != http.StatusBadRequest || strings.Contains(body, "basket is empty") ||
		!strings.Contains(body, "Do not pay again") || strings.Contains(body, `name="method"`) {
		t.Fatalf("picker = %d: %s", rec.Code, body)
	}
}

func TestKioskAnswers_NoAnswerAndLimits_8740(t *testing.T) {
	now := time.Now()
	k := newKioskAnswers()
	running, _ := k.begin("running", now)
	// The handler ended without an answer (a panic): the copy paints nothing.
	broken, _ := k.begin("broken", now.Add(time.Second))
	close(broken.done)
	rec := httptest.NewRecorder()
	broken.replay(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", rec.Code)
	}
	assertKioskRefusalPaintsNothing(t, rec)
	for i := 0; i < 2*kioskAnswerCap; i++ {
		a, isCopy := k.begin(fmt.Sprint(i), now.Add(time.Duration(i+2)*time.Second))
		if isCopy {
			t.Fatal("a new id is not a copy")
		}
		close(a.done)
	}
	if n := len(k.byID); n != kioskAnswerCap {
		t.Fatalf("kept %d answers, want %d", n, kioskAnswerCap)
	}
	if a, isCopy := k.begin("running", now.Add(time.Hour)); !isCopy || a != running {
		t.Fatal("a running checkout must stay known")
	}
	k.begin("next", now.Add(24*time.Hour))
	if n := len(k.byID); n != 2 {
		t.Fatalf("kept %d answers past the retention, want the running and the new one", n)
	}
}

// The connection drops while the customer pays, so the first request's context
// is cancelled: the order number must still be the order's, not the sale's id.
func TestKioskResend_AfterADropShowsTheOrderNumber_8740(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := newKioskResendRig(t, func() (json.RawMessage, error) {
		cancel()
		return approveCard()
	})
	kioskCheckout(ctx, r.mux, r.dp.KioskEngine, tReqA, false)
	if ctx.Err() == nil || r.sales() != 1 {
		t.Fatalf("setup: want one sale on a dropped connection, have %d", r.sales())
	}
	var saleID, number string
	if err := r.dp.Db.QueryRow(`SELECT id, COALESCE(NULLIF(display_no,''), receipt_no) FROM sales`).Scan(&saleID, &number); err != nil {
		t.Fatal(err)
	}
	body := r.pay(tReqA).Body.String()
	if number == "" || strings.Contains(body, saleID) || !strings.Contains(body, `dir="ltr">`+number+`</span>`) {
		t.Fatalf("want order number %q, not the sale id %s: %s", number, saleID, body)
	}
}

// The page gave the checkout up; the POST itself arrives only now, on whatever
// basket is there. Its id is spent, as on the cashier screen.
func TestKioskGivenUp_ALateFirstRequestNeverPays_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	if rec := kioskCheckout(context.Background(), r.mux, r.dp.KioskEngine, tReqA, true); rec.Code != http.StatusNoContent {
		t.Fatalf("giving up = %d, want 204: %s", rec.Code, rec.Body.String())
	}
	late := r.pay(tReqA)
	if late.Code != http.StatusConflict {
		t.Fatalf("late checkout = %d, want 409: %s", late.Code, late.Body.String())
	}
	assertKioskRefusalPaintsNothing(t, late)
	if r.sales() != 0 || r.calls.Load() != 0 || len(r.dp.KioskEngine.Lines()) != 1 {
		t.Fatalf("sales=%d authorize=%d lines=%d, want 0, 0 and the basket kept", r.sales(), r.calls.Load(), len(r.dp.KioskEngine.Lines()))
	}
	if rec := r.pay(tReqB); rec.Code != http.StatusOK {
		t.Fatalf("the next checkout = %d", rec.Code)
	}
}

// Giving up never pays by itself, needs a valid id, and changes nothing about
// an order the till has already taken.
func TestKioskGivenUp_KeepsAKnownAnswer_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	for _, id := range []string{"", "nonsense"} {
		kioskCheckout(context.Background(), r.mux, r.dp.KioskEngine, id, true)
	}
	if r.sales() != 0 || r.calls.Load() != 0 {
		t.Fatal("giving up must never pay")
	}
	first := r.pay(tReqA)
	kioskCheckout(context.Background(), r.mux, r.dp.KioskEngine, tReqA, true)
	if again := r.pay(tReqA); again.Code != http.StatusOK || again.Body.String() != first.Body.String() {
		t.Fatalf("copy = %d: %s", again.Code, again.Body.String())
	}
}

const kioskCounterUnknown = "We could not confirm your order"

// Counter mode takes no card payment, so no message may speak of one.
func TestKioskCounter_EmptyBasketSaysAskAtTheCounter_8740(t *testing.T) {
	h := newCounterHeldHarness(t)
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"opening the window": kioskGet(h.mux, "/api/self-order/checkout"),
		"Place order":        h.post("/api/self-order/checkout", ""),
	} {
		body := rec.Body.String()
		if rec.Code != http.StatusBadRequest || rec.Header().Get("HX-Reswap") != "" ||
			!strings.Contains(body, kioskCounterUnknown) || strings.Contains(body, "card payment") || strings.Contains(body, "<form") {
			t.Errorf("%s = %d %q: %s", name, rec.Code, rec.Header().Get("HX-Reswap"), body)
		}
	}
	// A table guest whose order completed: the session is gone, its cookie is
	// not, and the till itself is in card mode.
	h.dp.State.KioskPaymentMode = common.KioskPaymentModeKiosk
	req := httptest.NewRequest(http.MethodGet, "/api/self-order/checkout", nil)
	req.AddCookie(&http.Cookie{Name: selfOrderSessionCookie, Value: "gone"})
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	if body := rec.Body.String(); !strings.Contains(body, kioskCounterUnknown) || strings.Contains(body, "card payment") {
		t.Errorf("table guest: %s", body)
	}
}

// The connection was lost before the order started: nothing is placed, and
// the browser's copy is told so: try again, with Place order.
func TestKioskCounter_DroppedBeforeTheOrderPlacesNothing_8740(t *testing.T) {
	h := newCounterHeldHarness(t)
	h.fillWalkUpBasket()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	first := kioskCheckout(ctx, h.mux, h.dp.KioskEngine, tReqA, false)
	copied := kioskCheckout(context.Background(), h.mux, h.dp.KioskEngine, tReqA, false)
	for name, rec := range map[string]*httptest.ResponseRecorder{"first": first, "copy": copied} {
		body := rec.Body.String()
		if rec.Code != http.StatusConflict || !strings.Contains(body, `data-pay-choice>Something went wrong completing your order — please try again.`) ||
			!strings.Contains(body, "Place order") {
			t.Errorf("%s = %d: %s", name, rec.Code, body)
		}
	}
	if n := h.countCounterRows(); n != 0 || len(h.dp.KioskEngine.Lines()) != 1 {
		t.Fatalf("orders = %d, lines = %d; want nothing placed, the basket kept", n, len(h.dp.KioskEngine.Lines()))
	}
}

func TestKioskAnswers_ReplayKeepsHeaders_8740(t *testing.T) {
	a, _ := newKioskAnswers().begin("x", time.Now())
	first := httptest.NewRecorder()
	w := a.record(first)
	w.Header().Set("Content-Type", "text/html")
	w.Header().Add("Set-Cookie", "a=1")
	w.Header().Add("Set-Cookie", "b=2")
	w.WriteHeader(http.StatusConflict)
	_, _ = w.Write([]byte("body"))
	close(a.done)
	copied := httptest.NewRecorder()
	a.replay(copied, httptest.NewRequest(http.MethodPost, "/", nil))
	copied.Header().Del("X-UT-Till-Now") // the copy's own clock, see the round 3 test
	if copied.Code != http.StatusConflict || copied.Body.String() != "body" || !reflect.DeepEqual(copied.Header(), first.Header()) {
		t.Fatalf("copy = %d %q %v, want the first answer %v", copied.Code, copied.Body.String(), copied.Header(), first.Header())
	}
}

// At the cap a given-up id goes first (the deadline and the basket token
// still refuse its late checkout), then the oldest kept answer.
func TestKioskAnswers_EvictsGivenUpThenTheOldest_8740(t *testing.T) {
	now := time.Now()
	k := newKioskAnswers()
	k.spend("spent", "192.0.2.9", now)
	for i := 0; i < kioskAnswerCap; i++ {
		a, _ := k.begin(fmt.Sprint(i), now.Add(time.Duration(i+1)*time.Second))
		close(a.done)
	}
	if k.known("spent") || !k.known("0") {
		t.Error("at the cap the given-up id must go before any kept answer")
	}
	for i := 0; i < 2; i++ {
		a, _ := k.begin(fmt.Sprint("n", i), now.Add(time.Duration(kioskAnswerCap+1+i)*time.Second))
		close(a.done)
	}
	if k.known("0") || k.known("1") {
		t.Error("the oldest answers must go next")
	}
	if !k.known("2") || !k.known("n0") || !k.known("n1") {
		t.Error("newer answers must stay")
	}
}

// wantNotStarted: the checkout was refused before any payment, and the answer
// says so honestly: try again, with the basket's methods.
func wantNotStarted(t *testing.T, r *kioskResendRig, rec *httptest.ResponseRecorder) {
	t.Helper()
	body := rec.Body.String()
	if rec.Code != http.StatusConflict || !strings.Contains(body, `data-pay-choice>Something went wrong completing your order — please try again.`) || !strings.Contains(body, `name="method"`) {
		t.Errorf("answer = %d: %s", rec.Code, body)
	}
	if r.sales() != 0 || r.calls.Load() != 0 || len(r.dp.KioskEngine.Lines()) != 1 {
		t.Errorf("sales=%d authorize=%d lines=%d, want 0, 0 and the basket kept", r.sales(), r.calls.Load(), len(r.dp.KioskEngine.Lines()))
	}
}

// The client closed the connection before the payment started: the till does
// not start it (a checkout that reaches the till late, after the kiosk gave up).
func TestKioskCheckout_ClosedBeforeTheStartPaysNothing_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	wantNotStarted(t, r, kioskCheckout(ctx, r.mux, r.dp.KioskEngine, tReqA, false))
	// Its copy gets the same answer, and starts nothing either.
	wantNotStarted(t, r, r.pay(tReqA))
}

func TestKioskCheckout_RefusedAfterItsDeadline_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	past := fmt.Sprint(time.Now().Add(-time.Second).UnixMilli())
	wantNotStarted(t, r, kioskCheckoutWith(context.Background(), r.mux, tReqA, false, kioskBasketToken(r.dp.KioskEngine), past, ""))
}

// A deadline far ahead is a broken or forged page, not a late one.
func TestKioskCheckout_RefusesADeadlineTooFarAhead_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	far := fmt.Sprint(time.Now().Add(kioskStartWindow + time.Minute).UnixMilli())
	wantNotStarted(t, r, kioskCheckoutWith(context.Background(), r.mux, tReqA, false, kioskBasketToken(r.dp.KioskEngine), far, ""))
}

// With a request id, the basket and the deadline are required.
func TestKioskCheckout_NeedsItsBasketAndDeadline_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	soon := fmt.Sprint(time.Now().Add(10 * time.Second).UnixMilli())
	// No basket named: nobody can say whose order it was, so nothing to tap.
	if rec := kioskCheckoutWith(context.Background(), r.mux, tReqA, false, "", soon, ""); rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), `name="method"`) || r.sales() != 0 || r.calls.Load() != 0 {
		t.Errorf("no basket: %d %s", rec.Code, rec.Body.String())
	}
	wantNotStarted(t, r, kioskCheckoutWith(context.Background(), r.mux, tReqB, false, kioskBasketToken(r.dp.KioskEngine), "", ""))
}

// A late checkout of customer 1 never pays the next customer's basket.
func TestKioskCheckout_BoundToItsBasket_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	old := kioskBasketToken(r.dp.KioskEngine)
	r.pay(tReqA) // customer 1 pays
	r.fill()     // the next customer
	for id, in := range map[string]time.Duration{tReqB: 10 * time.Second, "cccccccccccccccccccccccccccccccc": -time.Second} {
		deadline := fmt.Sprint(time.Now().Add(in).UnixMilli())
		rec := kioskCheckoutWith(context.Background(), r.mux, id, false, old, deadline, "")
		if rec.Code != http.StatusConflict || r.sales() != 1 || r.calls.Load() != 1 || len(r.dp.KioskEngine.Lines()) != 1 {
			t.Fatalf("answer %d, sales=%d authorize=%d lines=%d; want 409, 1, 1 and the next basket kept", rec.Code, r.sales(), r.calls.Load(), len(r.dp.KioskEngine.Lines()))
		}
		// A finished order is never offered to the next customer, or the
		// other way round: nothing to tap.
		body := rec.Body.String()
		if strings.Contains(body, `name="method"`) || strings.Contains(body, kioskBasketToken(r.dp.KioskEngine)) || !strings.Contains(body, enText(t, "selforder.checkout.outcome_unknown")) {
			t.Fatalf("deadline in %s: %s", in, body)
		}
	}
}

// The same at a kiosk where the customer pays at the counter.
func TestKioskCounterOrder_BoundToItsBasket_8740(t *testing.T) {
	h := newCounterHeldHarness(t)
	h.fillWalkUpBasket()
	old := kioskBasketToken(h.dp.KioskEngine)
	soon := fmt.Sprint(time.Now().Add(10 * time.Second).UnixMilli())
	if rec := kioskCheckoutWith(context.Background(), h.mux, tReqA, false, old, soon, ""); rec.Code != http.StatusOK {
		t.Fatalf("order A = %d: %s", rec.Code, rec.Body.String())
	}
	h.fillWalkUpBasket() // the next customer
	rec := kioskCheckoutWith(context.Background(), h.mux, tReqB, false, old, soon, "")
	body := rec.Body.String()
	if rec.Code != http.StatusConflict || strings.Contains(body, "hx-post") || !strings.Contains(body, enText(t, "selforder.counter.order_unknown")) {
		t.Fatalf("answer = %d: %s", rec.Code, body)
	}
	if len(h.dp.KioskEngine.Lines()) == 0 {
		t.Fatal("the next customer's basket was ordered")
	}
}

// The picker carries the basket it shows, in both modes.
func TestKioskPicker_CarriesItsBasket_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	want := `name="basket" value="` + kioskBasketToken(r.dp.KioskEngine) + `"`
	if body := kioskGet(r.mux, "/api/self-order/checkout").Body.String(); !strings.Contains(body, want) {
		t.Fatalf("card picker: %s", body)
	}
	h := newCounterHeldHarness(t)
	h.fillWalkUpBasket()
	want = `name="basket" value="` + kioskBasketToken(h.dp.KioskEngine) + `"`
	if body := kioskGet(h.mux, "/api/self-order/checkout").Body.String(); !strings.Contains(body, want) {
		t.Fatalf("counter picker: %s", body)
	}
	if strings.Contains(want, h.dp.KioskEngine.TenderAttemptID()) {
		t.Fatal("the token must not be the payment attempt id itself")
	}
}

// Another screen checks out the same basket: "busy", painting nothing, never
// "could not confirm".
func TestKioskCheckout_BusyIsMarked_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	if !r.dp.KioskEngine.TryBeginTender() {
		t.Fatal("claim refused")
	}
	rec := r.pay(tReqA)
	r.dp.KioskEngine.EndTender()
	if rec.Code != http.StatusConflict || rec.Header().Get("X-UT-Kiosk-Busy") != "1" {
		t.Fatalf("answer = %d busy=%q", rec.Code, rec.Header().Get("X-UT-Kiosk-Busy"))
	}
	assertKioskRefusalPaintsNothing(t, rec)
	// Other refusals are not "busy".
	past := fmt.Sprint(time.Now().Add(-time.Second).UnixMilli())
	if rec := kioskCheckoutWith(context.Background(), r.mux, tReqB, false, kioskBasketToken(r.dp.KioskEngine), past, ""); rec.Code != http.StatusConflict || rec.Header().Get("X-UT-Kiosk-Busy") != "" {
		t.Fatalf("a late checkout = %d, busy %q", rec.Code, rec.Header().Get("X-UT-Kiosk-Busy"))
	}
}

// One address cannot fill the given-up ids: they leave by age, and each
// address keeps only its newest few.
func TestKioskAnswers_GivenUpIdsPerSourceAndAge_8740(t *testing.T) {
	now := time.Now()
	k := newKioskAnswers()
	k.spend("other", "192.0.2.2", now)
	for i := 0; i < 3*kioskSpentPerSource; i++ {
		if !k.spend(fmt.Sprint(i), "192.0.2.1", now.Add(time.Duration(i+1)*time.Second)) {
			t.Fatal("one address must never be refused room for its own newest id")
		}
	}
	n := 0
	for i := 0; i < 3*kioskSpentPerSource; i++ {
		if k.known(fmt.Sprint(i)) {
			n++
		}
	}
	if n != kioskSpentPerSource || !k.known(fmt.Sprint(3*kioskSpentPerSource-1)) || k.known("0") {
		t.Fatalf("kept %d of the address's ids, want its newest %d", n, kioskSpentPerSource)
	}
	if !k.known("other") {
		t.Fatal("another address's id must stay")
	}
	k.spend("late", "192.0.2.3", now.Add(kioskSpentRetention+time.Minute)) // well inside an answer's 30 minutes
	if k.known("other") {
		t.Fatal("a given-up id must leave by age")
	}
}

// The real server: a client sends the whole checkout and closes the
// connection, as a request that arrives after the kiosk gave up and reset.
func TestKioskCheckout_HalfClosedConnectionPaysNothing_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	noticed := make(chan bool, 1)
	kioskCheckoutBeforeStart = func(ctx context.Context) {
		select {
		case <-ctx.Done():
			noticed <- true
		case <-time.After(3 * time.Second):
			noticed <- false
		}
	}
	t.Cleanup(func() { kioskCheckoutBeforeStart = nil })
	srv := httptest.NewServer(r.mux)
	t.Cleanup(srv.Close)
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	form := "method=demopay&basket=" + kioskBasketToken(r.dp.KioskEngine)
	fmt.Fprintf(conn, "POST /api/self-order/checkout HTTP/1.1\r\nHost: kiosk\r\nContent-Type: application/x-www-form-urlencoded\r\n"+
		"X-UT-Tender-Request: %s\r\nX-UT-Tender-Deadline: %d\r\nContent-Length: %d\r\n\r\n%s",
		tReqA, time.Now().Add(kioskStartWindow).UnixMilli(), len(form), form)
	_ = conn.(*net.TCPConn).CloseWrite()
	select {
	case ok := <-noticed:
		if !ok {
			t.Error("the checkout did not see its connection close")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the checkout never reached the start")
	}
	_ = conn.Close()
	deadline := time.Now().Add(5 * time.Second)
	for r.dp.KioskEngine.TenderInFlight() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if r.sales() != 0 || r.calls.Load() != 0 || len(r.dp.KioskEngine.Lines()) != 1 {
		t.Fatalf("sales=%d authorize=%d lines=%d, want 0, 0 and the basket kept", r.sales(), r.calls.Load(), len(r.dp.KioskEngine.Lines()))
	}
}

// The connection closes after the first check, while the methods and stock are
// read: the check right before the payment still stops it.
func TestKioskCheckout_ClosedJustBeforeThePaymentPaysNothing_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	kioskCheckoutBeforeStart = func(context.Context) {
		if calls++; calls == 2 {
			cancel()
		}
	}
	t.Cleanup(func() { kioskCheckoutBeforeStart = nil })
	wantNotStarted(t, r, kioskCheckout(ctx, r.mux, r.dp.KioskEngine, tReqA, false))
	if calls != 2 {
		t.Fatalf("checked %d times, want twice (on arrival and right before the payment)", calls)
	}
}

// The connection drops after the order started (here while the main till
// parks it): the order is still placed once, and the copy gets its number.
func TestKioskCounter_DroppedAfterTheStartIsPlacedOnce_8740(t *testing.T) {
	h := newCounterHeldHarness(t)
	primary := newBlockingPrimary(t)
	prev := heldSaleProxyClient
	heldSaleProxyClient = &http.Client{Timeout: 10 * time.Second}
	t.Cleanup(func() { heldSaleProxyClient = prev })
	setReplicaSettings(t, h.dp.Settings, primary.srv.URL, "tok")
	h.fillWalkUpBasket()
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan *httptest.ResponseRecorder, 1)
	go func() { first <- kioskCheckout(ctx, h.mux, h.dp.KioskEngine, tReqA, false) }()
	select {
	case <-primary.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the order never reached the main till")
	}
	cancel()
	time.Sleep(100 * time.Millisecond)
	close(primary.release)
	<-first
	rec := kioskCheckout(context.Background(), h.mux, h.dp.KioskEngine, tReqA, false)
	if rec.Code != http.StatusOK || !regexp.MustCompile(`dir="ltr">C-[A-Z0-9-]*1</span>`).MatchString(rec.Body.String()) {
		t.Fatalf("copy = %d: %s", rec.Code, rec.Body.String())
	}
	if n := h.countCounterRows(); n != 1 {
		t.Fatalf("orders = %d, want 1", n)
	}
}
