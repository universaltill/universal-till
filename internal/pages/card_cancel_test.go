package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

func realCashier(t *testing.T, dp *common.Deps) auth.User {
	t.Helper()
	id, err := data.NewAuthRepo(dp.Db).CreateUser(context.Background(), "cc-cashier", "Cc", "cashier")
	if err != nil {
		t.Fatal(err)
	}
	return auth.User{ID: id, Role: "cashier"}
}

func postCardCancel(mux *http.ServeMux, signedIn bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/pay/card/cancel", nil)
	if signedIn {
		req = asRole(req, "cashier")
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func requestedOf(t *testing.T, rec *httptest.ResponseRecorder) bool {
	t.Helper()
	var env struct {
		Data struct {
			Requested bool `json:"requested"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("not the JSON envelope: %q", rec.Body.String())
	}
	return env.Data.Requested
}

// The cashier's Cancel reaches the plugin whose authorize is running, names that
// authorize and its reader, and the still-open tender request ends with the
// plugin's own "cancelled" verdict: nothing charged, no sale, no lock.
func TestCardCancel_ReachesTheRunningAuthorizeAndEndsCancelled(t *testing.T) {
	mux, dp := authRig(t)
	registerCardCancel(mux, dp)
	rp := seedReaderPlugin(t, dp, "p.demo", "demopay", true)
	a := addReader(t, dp, rp, "A", "tmr_A")
	if _, err := dp.Db.Exec(`UPDATE inventory SET quantity = 100000 WHERE id = 'inv1'`); err != nil {
		t.Fatal(err)
	}
	scan(t, dp)
	cashier := realCashier(t, dp)

	entered := make(chan struct{})
	release := make(chan struct{})
	rp.onAuth = func(ctx context.Context, ev plugins.Event) {
		close(entered)
		<-release
	}
	rp.answer = func(int) string { return "DECLINE:cancelled" }
	rp.onCancel = func() { close(release) } // the plugin tells its running authorize to stop

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/api/pos/tender", strings.NewReader(tenderBody(leg("demopay", 120, a.ID))))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, auth.WithUser(req, cashier))
		done <- rec
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the authorize never started")
	}

	rec := postCardCancel(mux, true)
	if rec.Code != http.StatusOK || !requestedOf(t, rec) {
		t.Fatalf("cancel = %d %s, want requested:true", rec.Code, rec.Body.String())
	}
	var tender *httptest.ResponseRecorder
	select {
	case tender = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the tender request never ended")
	}
	calls := rp.cancelCalls()
	auths := rp.authCalls()
	if len(calls) != 1 || len(auths) != 1 {
		t.Fatalf("want 1 cancel and 1 authorize, got %d and %d", len(calls), len(auths))
	}
	if calls[0]["authorize_request_id"] != auths[0].ID {
		t.Fatalf("cancel must name the running authorize: %v vs %s", calls[0], auths[0].ID)
	}
	if calls[0]["reader_id"] != auths[0].Payload["reader_id"] || calls[0]["reader_id"] == "" {
		t.Fatalf("cancel must carry the reader of that authorize: %v", calls[0])
	}
	if tender.Code == http.StatusOK || countRows(t, dp, "SELECT COUNT(*) FROM sales") != 0 {
		t.Fatalf("a cancelled card payment records no sale: %d %s", tender.Code, tender.Body.String())
	}
	if !strings.Contains(tender.Body.String(), "Nothing was charged") {
		t.Fatalf("the cashier must be told nothing was charged: %s", tender.Body.String())
	}
	if dp.Engine.TenderLock() != "" {
		t.Fatal("a confirmed cancel must not lock the basket")
	}
	if len(activeCardAuths()) != 0 {
		t.Fatal("the in-flight record must be removed when the authorize ends")
	}
}

// When the customer had already paid, Cancel changes nothing about the verdict:
// the plugin approves and the sale completes (the cancel is only a request).
func TestCardCancel_CustomerAlreadyPaidStillCompletesTheSale(t *testing.T) {
	mux, dp := authRig(t)
	registerCardCancel(mux, dp)
	rp := seedReaderPlugin(t, dp, "p.demo", "demopay", true)
	a := addReader(t, dp, rp, "A", "tmr_A")
	if _, err := dp.Db.Exec(`UPDATE inventory SET quantity = 100000 WHERE id = 'inv1'`); err != nil {
		t.Fatal(err)
	}
	scan(t, dp)
	cashier := realCashier(t, dp)
	entered := make(chan struct{})
	release := make(chan struct{})
	rp.onAuth = func(ctx context.Context, ev plugins.Event) { close(entered); <-release }
	rp.onCancel = func() { close(release) } // answer stays the default approval

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/api/pos/tender", strings.NewReader(tenderBody(leg("demopay", 120, a.ID))))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, auth.WithUser(req, cashier))
		done <- rec
	}()
	<-entered
	if rec := postCardCancel(mux, true); !requestedOf(t, rec) {
		t.Fatalf("cancel = %s", rec.Body.String())
	}
	select {
	case rec := <-done:
		if rec.Code != http.StatusOK || countRows(t, dp, "SELECT COUNT(*) FROM sales") != 1 {
			t.Fatalf("a paid card must complete the sale: %d rows=%d hdr=%v", rec.Code, countRows(t, dp, "SELECT COUNT(*) FROM sales"), rec.Header())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the tender request never ended")
	}
}

func TestCardCancel_NothingWaitingSendsNothing(t *testing.T) {
	mux, dp := authRig(t)
	registerCardCancel(mux, dp)
	rp := seedReaderPlugin(t, dp, "p.demo", "demopay", true)
	rec := postCardCancel(mux, true)
	if rec.Code != http.StatusOK || requestedOf(t, rec) {
		t.Fatalf("cancel with nothing waiting = %d %s, want requested:false", rec.Code, rec.Body.String())
	}
	if len(rp.cancelCalls()) != 0 {
		t.Fatal("no plugin may be called when nothing is waiting")
	}
}

func TestCardCancel_PluginWithoutACancelHookIsNotCalledAndSaysSo(t *testing.T) {
	mux, dp := authRig(t)
	registerCardCancel(mux, dp)
	rp := seedReaderPlugin(t, dp, "p.demo", "demopay", false) // no readers/cancel hooks
	scan(t, dp)
	cashier := realCashier(t, dp)
	entered := make(chan struct{})
	release := make(chan struct{})
	rp.onAuth = func(ctx context.Context, ev plugins.Event) { close(entered); <-release }
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest(http.MethodPost, "/api/pos/tender", strings.NewReader(tenderBody(leg("demopay", 120, ""))))
		req.Header.Set("Content-Type", "application/json")
		mux.ServeHTTP(httptest.NewRecorder(), auth.WithUser(req, cashier))
	}()
	<-entered
	rec := postCardCancel(mux, true)
	close(release)
	<-done
	if requestedOf(t, rec) {
		t.Fatal("a plugin that cannot cancel must not be reported as asked")
	}
}

func TestCardCancel_SignedOutIs401(t *testing.T) {
	mux, dp := authRig(t)
	registerCardCancel(mux, dp)
	if rec := postCardCancel(mux, false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("signed out = %d, want 401", rec.Code)
	}
}

func TestCardCancel_DeclineCodeMapsToTheCancelledMessage(t *testing.T) {
	err := &plugins.HandlerExitError{Code: 2, Stdout: json.RawMessage(`{"decline_code":"cancelled"}`)}
	if got := tenderDeclineKey(err); got != "pos.toast.payment_cancelled" {
		t.Fatalf("got %s", got)
	}
}

// Core passes the tender's tip to the plugin inside the amount (never on top),
// and a tender without a tip keeps its payload (and request id) unchanged.
func TestAuthorizePayloadCarriesTheTipInsideTheAmount(t *testing.T) {
	mux, dp := readerRig(t)
	rp := seedReaderPlugin(t, dp, "p.demo", "demopay", false)
	scan(t, dp)
	body := `{"payments":[{"method":"demopay","amount":140,"tip":20}]}`
	if rec := postTender(t, mux, body); rec.Code != http.StatusOK {
		t.Fatalf("tender: %d %.300s", rec.Code, rec.Body.String())
	}
	calls := rp.authCalls()
	if len(calls) != 1 {
		t.Fatalf("want 1 authorize, got %d", len(calls))
	}
	p := calls[0].Payload
	if p["tip"] != float64(20) || p["amount"] != float64(140) {
		t.Fatalf("want amount 140 including tip 20, got %v", p)
	}
}
