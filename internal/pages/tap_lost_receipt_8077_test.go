package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#8077 (R3 of the #6925 review): a tap sale left pending is finished
// by the same cashier tender POST as any other sale (the tap check and the
// manager resolve only mark the leg paid; neither commits a sale). So a
// response lost on that final tender must re-show the receipt like #6925's.

// lostBasketAs is /ui/basket with X-UT-Tender-Lost, as u.
func (e *tapEnv) lostBasketAs(u auth.User) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/ui/basket", nil)
	req.Header.Set("X-UT-Resync", "1")
	req.Header.Set("X-UT-Tender-Lost", "1")
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, auth.WithUser(req, u))
	return rec
}

// tenderDropped is tender, with the client gone once the sale is committed.
func (e *tapEnv) tenderDropped(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	prev := tenderCommittedHook
	tenderCommittedHook = func(engine *pos.Service) {
		if engine == e.dp.Engine {
			cancel()
		}
	}
	defer func() { tenderCommittedHook = prev }()
	req := httptest.NewRequest(http.MethodPost, "/api/pos/tender", strings.NewReader(tenderBody(leg("tapstripe", 120, "")))).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	e.mux.ServeHTTP(httptest.NewRecorder(), auth.WithUser(req, e.cashier))
}

func (e *tapEnv) wantRecovered(t *testing.T) {
	t.Helper()
	if e.sales(t) != 1 {
		t.Fatalf("the settled tap tender must complete the sale (sales=%d)", e.sales(t))
	}
	no := lastReceiptNo(t, e.dp)
	rec := e.lostBasketAs(e.cashier)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "receipt-view") || !strings.Contains(body, no) {
		t.Fatalf("want receipt %q re-shown after the lost tap tender response, got %d: %s", no, rec.Code, body)
	}
	if !strings.Contains(body, lostNoticeText) || !strings.Contains(body, "receipt-recovered-notice") {
		t.Fatalf("recovered tap receipt lacks the lost-response notice: %s", body)
	}
	// Another cashier never gets it.
	if other := e.lostBasketAs(e.manager).Body.String(); strings.Contains(other, no) {
		t.Fatalf("another user must not recover this cashier's receipt: %s", other)
	}
}

func TestTapPending_CheckPaidThenLostTenderResponseReShowsReceipt_8077(t *testing.T) {
	e := tapRig(t)
	registerBasket(e.mux, e.dp)
	e.pending(t)
	// While the tap is pending nothing is recoverable: the live (pending) basket.
	if body := e.lostBasketAs(e.cashier).Body.String(); strings.Contains(body, "receipt-view") {
		t.Fatalf("a pending tap tender has no receipt to recover: %s", body)
	}
	e.broker.setStatus(piStatus("succeeded", 120))
	e.wantText(t, e.do(t, e.cashier, http.MethodPost, "/pay/tap/check", url.Values{"leg": {"0"}}), "tap.paid_already")
	e.tenderDropped(t)
	e.wantRecovered(t)
}

func TestTapPending_ManagerApproveThenLostTenderResponseReShowsReceipt_8077(t *testing.T) {
	e := tapRig(t)
	registerBasket(e.mux, e.dp)
	e.pending(t)
	e.broker.setStatus(piStatus("succeeded", 120))
	rec := e.resolve(t, e.manager, url.Values{"decision": {"approve"}, "override_pin": {dataAPITestManagerPIN}})
	e.wantText(t, rec, "tap.paid_already")
	e.tenderDropped(t)
	e.wantRecovered(t)
}
