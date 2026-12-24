package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#8076 (ADR-0277): /ui/basket answers a lost-tender re-read with
// X-UT-Tender-Outcome, decided once under one engine lock from the request id
// the client sent on the tender POST.

const (
	tReqA = "0123456789abcdef0123456789abcdef"
	tReqB = "fedcba9876543210fedcba9876543210"
)

func (e *tapEnv) lostBasketReq(u auth.User, id string, lost bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/ui/basket", nil)
	req.Header.Set("X-UT-Resync", "1")
	if lost {
		req.Header.Set("X-UT-Tender-Lost", "1")
	}
	if id != "" {
		req.Header.Set("X-UT-Tender-Request", id)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, auth.WithUser(req, u))
	return rec
}

// tenderWith is a tender POST carrying request id (cashier, client gone once
// the sale committed when drop is set).
func (e *tapEnv) tenderWith(t *testing.T, id, body string, drop bool) *httptest.ResponseRecorder {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if drop {
		prev := tenderCommittedHook
		tenderCommittedHook = func(engine *pos.Service) {
			if engine == e.dp.Engine {
				cancel()
			}
		}
		defer func() { tenderCommittedHook = prev }()
	}
	req := httptest.NewRequest(http.MethodPost, "/api/pos/tender", strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	if id != "" {
		req.Header.Set("X-UT-Tender-Request", id)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, auth.WithUser(req, e.cashier))
	return rec
}

func wantOutcome(t *testing.T, rec *httptest.ResponseRecorder, want string) {
	t.Helper()
	if got := rec.Header().Get("X-UT-Tender-Outcome"); got != want {
		t.Fatalf("X-UT-Tender-Outcome = %q, want %q (status %d)", got, want, rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
}

func TestTenderOutcome_RecoveredWithId_8076(t *testing.T) {
	e := tapRig(t)
	registerBasket(e.mux, e.dp)
	e.broker.setStatus(piStatus("succeeded", 120))
	e.tenderWith(t, tReqA, tenderBody(leg("tapstripe", 120, "")), true)
	if e.sales(t) != 1 {
		t.Fatalf("sale not committed: %d", e.sales(t))
	}
	rec := e.lostBasketReq(e.cashier, tReqA, true)
	wantOutcome(t, rec, "recovered")
	if !strings.Contains(rec.Body.String(), "receipt-view") {
		t.Fatalf("recovered must carry the receipt: %s", rec.Body.String())
	}
	// A different user never gets the receipt: unknown.
	wantOutcome(t, e.lostBasketReq(e.manager, tReqA, true), "unknown")
}

func TestTenderOutcome_PlainBasketHasNoOutcomeHeader_8076(t *testing.T) {
	e := tapRig(t)
	registerBasket(e.mux, e.dp)
	rec := e.lostBasketReq(e.cashier, tReqA, false)
	if h := rec.Header().Get("X-UT-Tender-Outcome"); h != "" {
		t.Fatalf("a plain read must not carry an outcome, got %q", h)
	}
	// ...and spends nothing: the tender with that id still runs.
	e.broker.setStatus(piStatus("succeeded", 120))
	e.tenderWith(t, tReqA, tenderBody(leg("tapstripe", 120, "")), false)
	if e.sales(t) != 1 {
		t.Fatal("a plain read must not spend the request id")
	}
}

func TestTenderOutcome_NoneSpendsIdAndLateTenderRefused_8076(t *testing.T) {
	e := tapRig(t)
	registerBasket(e.mux, e.dp)
	// The request never reached the till: the basket still has its line.
	wantOutcome(t, e.lostBasketReq(e.cashier, tReqA, true), "none")
	calls := len(e.plugin.authCalls())
	// The lost tender arrives late, carrying the id already answered "none".
	rec := e.tenderWith(t, tReqA, tenderBody(leg("tapstripe", 120, "")), false)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "tender_in_flight") {
		t.Fatalf("late tender must be refused 409 tender_in_flight, got %d: %s", rec.Code, rec.Body.String())
	}
	if e.sales(t) != 0 || len(e.plugin.authCalls()) != calls {
		t.Fatalf("nothing may be charged or saved (sales=%d, authorize calls %d->%d)", e.sales(t), calls, len(e.plugin.authCalls()))
	}
	if e.dp.Engine.TenderInFlight() {
		t.Fatal("a refused tender must not hold the engine")
	}
}

func TestTenderOutcome_OldClientNeverGetsNone_8076(t *testing.T) {
	e := tapRig(t)
	registerBasket(e.mux, e.dp)
	for _, id := range []string{"", "not-an-id", strings.ToUpper(tReqA), tReqA + "0"} {
		rec := e.lostBasketReq(e.cashier, id, true)
		wantOutcome(t, rec, "unknown")
	}
	// An invalid id spends nothing either.
	e.broker.setStatus(piStatus("succeeded", 120))
	e.tenderWith(t, tReqA, tenderBody(leg("tapstripe", 120, "")), false)
	if e.sales(t) != 1 {
		t.Fatal("legacy re-reads must not have spent anything")
	}
}

func TestTenderOutcome_CardLegThatWasNotConfirmedIsUnknown_8076(t *testing.T) {
	e := tapRig(t)
	registerBasket(e.mux, e.dp)
	// The plugin approves but the broker says processing: the card may be
	// charged, the tender is locked, no sale saved.
	e.tenderWith(t, tReqA, tenderBody(leg("tapstripe", 120, "")), false)
	if e.sales(t) != 0 {
		t.Fatal("setup: sale must not be saved")
	}
	wantOutcome(t, e.lostBasketReq(e.cashier, tReqA, true), "unknown")
}

func TestTenderOutcome_RefusedBeforeAnyProviderIsNone_8076(t *testing.T) {
	e := tapRig(t)
	registerBasket(e.mux, e.dp)
	// A payment below the basket total is refused before any leg is sent.
	rec := e.tenderWith(t, tReqA, tenderBody(leg("cash", 10, "")), false)
	t.Logf("underpayment answered %d: %.120s", rec.Code, rec.Body.String())
	if e.sales(t) != 0 || len(e.plugin.authCalls()) != 0 {
		t.Fatalf("setup: nothing may reach the provider (sales=%d)", e.sales(t))
	}
	wantOutcome(t, e.lostBasketReq(e.cashier, tReqA, true), "none")
}

// ut-docs#8740: a browser resends a POST by itself when its connection drops
// (seen in Chromium). The till refuses the copy, and says that it is a copy:
// the page must keep watching the first one, not take the 409 as its answer.
func TestTenderResend_IsMarkedAsACopy_8740(t *testing.T) {
	e := tapRig(t)
	registerBasket(e.mux, e.dp)
	body := tenderBody(leg("tapstripe", 120, ""))
	resent := func(rec *httptest.ResponseRecorder) string {
		t.Helper()
		if rec.Code != http.StatusConflict {
			t.Fatalf("status = %d, want 409", rec.Code)
		}
		return rec.Header().Get("X-UT-Tender-Resent")
	}
	if !e.dp.Engine.TryBeginTenderFor(tReqA, e.cashier.ID) {
		t.Fatal("claim refused")
	}
	if got := resent(e.tenderWith(t, tReqA, body, false)); got != "1" {
		t.Fatalf("copy of the running tender: X-UT-Tender-Resent = %q, want 1", got)
	}
	if got := resent(e.tenderWith(t, tReqB, body, false)); got != "" {
		t.Fatalf("another tender is not a copy, got %q", got)
	}
	// The same id from another cashier is not that cashier's copy.
	asManager := httptest.NewRequest(http.MethodPost, "/api/pos/tender", strings.NewReader(body))
	asManager.Header.Set("X-UT-Tender-Request", tReqA)
	mrec := httptest.NewRecorder()
	e.mux.ServeHTTP(mrec, auth.WithUser(asManager, e.manager))
	if got := resent(mrec); got != "" {
		t.Fatalf("another cashier's request is not a copy, got %q", got)
	}
	if got := resent(e.tenderWith(t, "", body, false)); got != "" {
		t.Fatalf("a tender without an id is not a copy, got %q", got)
	}
	e.dp.Engine.EndTender()
	if got := resent(e.tenderWith(t, tReqA, body, false)); got != "1" {
		t.Fatalf("copy after the first ended: X-UT-Tender-Resent = %q, want 1", got)
	}
	// Already answered "did not go through": final, nothing left to watch.
	wantOutcome(t, e.lostBasketReq(e.cashier, tReqB, true), "none")
	if got := resent(e.tenderWith(t, tReqB, body, false)); got != "" {
		t.Fatalf("a spent id is not a running copy, got %q", got)
	}
	if e.sales(t) != 0 {
		t.Fatal("a refused copy must save nothing")
	}
}
