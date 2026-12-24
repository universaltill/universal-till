package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/settings"
)

func trackingKicked(d *common.Deps) bool {
	select {
	case <-d.OrderTrackingNow:
		return true
	default:
		return false
	}
}

// ut-docs#4238: whatever changes an order on this till, or arrives here from
// another till, asks for the quick push to the customer's page. It never
// waits: with the loop busy and the channel full the caller goes on.
func TestOrderChangesAskForTheQuickTrackingPush(t *testing.T) {
	d := &common.Deps{OrderTrackingNow: make(chan struct{}, 1)}
	for name, c := range map[string]struct {
		scopes []fleetlink.Scope
		want   bool
	}{
		"orders board": {[]fleetlink.Scope{fleetlink.ScopeStock, fleetlink.ScopeOrders}, true},
		"parked order": {[]fleetlink.Scope{fleetlink.ScopeHeldSales, fleetlink.ScopeTables}, true},
		"tables only":  {[]fleetlink.Scope{fleetlink.ScopeTables}, false},
		"catalogue":    {[]fleetlink.Scope{fleetlink.ScopeAdmin}, false},
	} {
		d.NudgeLink(c.scopes...)
		d.NudgeLink(c.scopes...) // the channel is full by now: must not block
		if got := trackingKicked(d); got != c.want {
			t.Errorf("%s: asked = %v, want %v", name, got, c.want)
		}
	}
	(&common.Deps{}).NudgeLink(fleetlink.ScopeOrders) // no loop: a no-op
}

// The one-tap status change asks for it, and so does a token minted while the
// receipt is drawn, after the sale itself was announced.
func TestStatusTapAndLateTokenAskForTheQuickTrackingPush(t *testing.T) {
	chdirRoot(t)
	db := openPagesTestDB(t)
	defer db.Close()
	seedForPages(t, db)
	dp := &common.Deps{Db: db, OrderStatus: pos.NewOrderStatusBroadcaster(), Settings: settings.NewStore(db), OrderTrackingNow: make(chan struct{}, 1)}
	if _, err := db.Exec(`INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at) VALUES ('s1','R-1','completed','sale','GBP',1,0,0,1,datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := saleTrackingTokenForQR(context.Background(), dp, "R-1"); err != nil {
		t.Fatal(err)
	}
	if !trackingKicked(dp) {
		t.Error("a token minted for the receipt's QR did not ask for a push")
	}
	mux := http.NewServeMux()
	registerOrderStatus(mux, dp)
	req := httptest.NewRequest(http.MethodPost, "/api/orders/R-1/status", strings.NewReader("status=ready"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if ev, ok, _ := data.NewPOSRepo(db).LatestOrderStatus(context.Background(), "R-1"); rec.Code != http.StatusOK || !ok || ev.Status != "ready" {
		t.Fatalf("tap = %d %s", rec.Code, rec.Body.String())
	}
	if !trackingKicked(dp) {
		t.Error("a status tap did not ask for a push")
	}
}
