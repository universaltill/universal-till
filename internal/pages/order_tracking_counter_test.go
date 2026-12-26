package pages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#4206: order tracking is a Shop-and-up feature (owner decision):
// the kiosk confirmation shows the tracking QR only while this till's
// cached entitlement allows cloud_sync, on BOTH checkout paths. A
// pay-at-counter order is a held sale until the cashier tenders it, so its
// token rides in the held payload first and moves to the sale on payment.

// seedTrackingPlan caches a fresh, active entitlement block for plan.
func seedTrackingPlan(t *testing.T, dp *common.Deps, plan entitlement.Plan) {
	t.Helper()
	seedRetentionEntitlement(t, dp, string(plan), entitlement.StatusActive, time.Now())
}

func heldPayloadSnapshot(t *testing.T, h *counterHeldHarness) pos.BasketSnapshot {
	t.Helper()
	held := h.onlyHeld()
	var snap pos.BasketSnapshot
	if err := json.Unmarshal([]byte(held.Payload), &snap); err != nil {
		t.Fatalf("payload is not a BasketSnapshot: %v", err)
	}
	return snap
}

func TestCounterCheckout_UnlinkedShopParksTokenWithoutQR(t *testing.T) {
	h := newCounterHeldHarness(t)
	seedTrackingPlan(t, h.dp, entitlement.PlanShop)

	rec := h.kioskOrder()
	body := rec.Body.String()
	snap := heldPayloadSnapshot(t, h)
	if len(snap.TrackingToken) != 32 {
		t.Fatalf("held payload must carry a 32-char tracking token, got %q", snap.TrackingToken)
	}
	if !strings.Contains(h.onlyHeld().Payload, `"tracking_token":"`+snap.TrackingToken+`"`) {
		t.Fatalf("payload JSON must carry tracking_token: %s", h.onlyHeld().Payload)
	}
	// ut-docs#4260: no tracking QR without a cloud link, and never a link
	// to the till itself.
	if strings.Contains(body, "data:image/png;base64,") || strings.Contains(body, "/o/") {
		t.Fatalf("counter confirmation must not show a tracking QR or link: %s", body)
	}
	// Still no sale: the token waits in the held order.
	var n int
	_ = h.db.DB.QueryRow(`SELECT COUNT(*) FROM sales`).Scan(&n)
	if n != 0 {
		t.Fatalf("a pay-at-counter order must not create a sale, got %d", n)
	}
}

func TestCounterCheckout_LocalPlanShowsNoQRAndMintsNoToken(t *testing.T) {
	h := newCounterHeldHarness(t)
	// No cached entitlement at all = Local.
	rec := h.kioskOrder()
	if strings.Contains(rec.Body.String(), "data:image/png;base64,") || strings.Contains(rec.Body.String(), "/o/") {
		t.Fatalf("a Local till must not show a tracking QR: %s", rec.Body.String())
	}
	if snap := heldPayloadSnapshot(t, h); snap.TrackingToken != "" {
		t.Fatalf("a Local till must not mint a tracking token, got %q", snap.TrackingToken)
	}
	if strings.Contains(h.onlyHeld().Payload, "tracking_token") {
		t.Fatalf("payload must omit tracking_token on Local: %s", h.onlyHeld().Payload)
	}
}

// A lapsed Shop subscription is Local for this feature too (fail closed).
func TestCounterCheckout_LapsedPlanShowsNoQR(t *testing.T) {
	h := newCounterHeldHarness(t)
	seedRetentionEntitlement(t, h.dp, string(entitlement.PlanShop), entitlement.StatusLapsed, time.Now())
	rec := h.kioskOrder()
	if strings.Contains(rec.Body.String(), "data:image/png;base64,") {
		t.Fatalf("a lapsed plan must not show a tracking QR: %s", rec.Body.String())
	}
	if snap := heldPayloadSnapshot(t, h); snap.TrackingToken != "" {
		t.Fatalf("a lapsed plan must not mint a tracking token, got %q", snap.TrackingToken)
	}
}

// Pay-at-kiosk on a Local till: no QR, and no token minted on the sale.
func TestSelfOrderShop_CheckoutOnLocalPlanHasNoTrackingQR(t *testing.T) {
	dp, d := setupSelfOrderShopDeps(t)
	seedShopItem(t, d, "itm-coffee", "COFFEE", "5000001", "Flat White", 320)
	seedStock(t, d, "itm-coffee", 10)
	mux := http.NewServeMux()
	registerSelfOrderShop(mux, dp)

	post := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	post("/api/self-order/scan", "code=5000001")
	rec := post("/api/self-order/checkout", "method=card")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Order placed") {
		t.Fatalf("checkout = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "data:image/png;base64,") || strings.Contains(rec.Body.String(), "/o/") {
		t.Fatalf("a Local till must not show a tracking QR: %s", rec.Body.String())
	}
	var token string
	if err := d.DB.QueryRow(`SELECT COALESCE(tracking_token,'') FROM sales WHERE status='completed'`).Scan(&token); err != nil {
		t.Fatal(err)
	}
	if token != "" {
		t.Fatalf("a Local till must not mint a tracking token, got %q", token)
	}
}

// The customer's link names one token for the whole journey: parked, resumed,
// parked again, paid. The cloud push reports it as "waiting for payment"
// while the order is parked and as the sale's own status afterwards.
func TestCounterCheckout_TrackingTokenFollowsTheOrderThroughPayment(t *testing.T) {
	h := newCounterHeldHarness(t)
	seedTrackingPlan(t, h.dp, entitlement.PlanShop)
	repo := data.NewPOSRepo(h.dp.Db)
	waiting := func() []data.LiveTrackedOrder {
		t.Helper()
		l, err := repo.ListTrackedHeldOrders(t.Context(), time.Now().Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}

	h.kioskOrder()
	tok := heldPayloadSnapshot(t, h).TrackingToken
	if l := waiting(); len(l) != 1 || l[0].Token != tok || l[0].DisplayNo != "C-1" {
		t.Fatalf("parked order = %+v, want token %q and number C-1", l, tok)
	}
	resume := func() {
		t.Helper()
		if rec := h.post("/api/pos/resume", "id="+h.onlyHeld().ID); rec.Code != http.StatusOK {
			t.Fatalf("resume = %d: %s", rec.Code, rec.Body.String())
		}
	}
	resume()
	if rec := h.post("/api/pos/hold", ""); rec.Code != http.StatusOK {
		t.Fatalf("re-park = %d: %s", rec.Code, rec.Body.String())
	}
	if l := waiting(); len(l) != 1 || l[0].Token != tok {
		t.Fatalf("re-parked order = %+v, want the same token %q", l, tok)
	}
	resume()
	if rec := h.tenderCash(); rec.Code != http.StatusOK {
		t.Fatalf("tender = %d: %s", rec.Code, rec.Body.String())
	}
	h.dp.WaitForAsyncWork()

	var saleTok, displayNo string
	if err := h.db.DB.QueryRow(`SELECT COALESCE(tracking_token,''), display_no FROM sales`).Scan(&saleTok, &displayNo); err != nil {
		t.Fatalf("want exactly one sale: %v", err)
	}
	if saleTok != tok || displayNo != "C-1" {
		t.Fatalf("paid sale = %q %q, want the held order's token %q and number", saleTok, displayNo, tok)
	}
	if l := waiting(); len(l) != 0 {
		t.Fatalf("still waiting after payment: %+v", l)
	}
	if h.dp.Engine.OrderTrackingToken() != "" {
		t.Fatal("the next sale must not carry the paid order's tracking token")
	}
}
