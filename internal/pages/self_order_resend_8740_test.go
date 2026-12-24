package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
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
	req := httptest.NewRequest(http.MethodPost, "/api/self-order/checkout", strings.NewReader("method=demopay"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if id != "" {
		req.Header.Set("X-UT-Tender-Request", id)
	}
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, req)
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
