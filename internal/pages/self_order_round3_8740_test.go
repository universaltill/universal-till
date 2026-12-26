package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Round 3 of the review of universal-till#3130 (ut-docs#8740).

// tillNowNear: the answer carries the till's clock (X-UT-Till-Now), fresh.
func tillNowNear(t *testing.T, name string, rec *httptest.ResponseRecorder) {
	t.Helper()
	ms, err := strconv.ParseInt(rec.Header().Get("X-UT-Till-Now"), 10, 64)
	if err != nil || time.Since(time.UnixMilli(ms)).Abs() > 2*time.Second {
		t.Errorf("%s: X-UT-Till-Now = %q, want the till's time now", name, rec.Header().Get("X-UT-Till-Now"))
	}
}

// After a clock step, or on a stale page, the deadline is refused; the answer
// gives the page the till's time so its next try is right.
func TestKioskCheckout_RefusalsCarryTheTillTime_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	past := fmt.Sprint(time.Now().Add(-time.Hour).UnixMilli())
	tillNowNear(t, "late", kioskCheckoutWith(context.Background(), r.mux, tReqA, false, kioskBasketToken(r.dp.KioskEngine), past, ""))
	if !r.dp.KioskEngine.TryBeginTender() {
		t.Fatal("claim refused")
	}
	tillNowNear(t, "busy", r.pay(tReqB))
	r.dp.KioskEngine.EndTender()
	// A copy gets the time of its own answer, not the first request's.
	a, _ := newKioskAnswers().begin("x", time.Now())
	w := a.record(httptest.NewRecorder())
	w.Header().Set("X-UT-Till-Now", "1")
	w.WriteHeader(http.StatusConflict)
	close(a.done)
	copied := httptest.NewRecorder()
	a.replay(copied, httptest.NewRequest(http.MethodPost, "/", nil))
	tillNowNear(t, "copy", copied)
}

// The page that holds the till's time is never served from a cache.
func TestKioskShopPage_NotCachedAndPinsTheWindow_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	rec := kioskGet(r.mux, "/self-order/shop")
	if got := rec.Header().Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	// The page adds exactly 30 s to the tap, and waits 360 s in all.
	body := rec.Body.String()
	if !regexp.MustCompile(`START_MS = +30000 *;`).MatchString(body) || !strings.Contains(body, "PAY_MAX_MS = 360000;") {
		i := strings.Index(body, "var tillOffset")
		t.Errorf("the page must start within 30 s and wait 360 s (%d): %.200s", rec.Code, body[max(i, 0):])
	}
}

// The till accepts a deadline up to 30 s plus 5 s of clock slack ahead.
func TestKioskCheckout_StartWindowIs30sPlusSlack_8740(t *testing.T) {
	if kioskStartWindow != 30*time.Second || kioskClockSlack != 5*time.Second {
		t.Fatalf("window %s, slack %s; ut-docs#8740 fixed 30 s and 5 s", kioskStartWindow, kioskClockSlack)
	}
	r := newKioskResendRig(t, approveCard)
	tooFar := fmt.Sprint(time.Now().Add(35*time.Second + 500*time.Millisecond).UnixMilli())
	wantNotStarted(t, r, kioskCheckoutWith(context.Background(), r.mux, tReqA, false, kioskBasketToken(r.dp.KioskEngine), tooFar, ""))
	inside := fmt.Sprint(time.Now().Add(34 * time.Second).UnixMilli())
	if rec := kioskCheckoutWith(context.Background(), r.mux, tReqB, false, kioskBasketToken(r.dp.KioskEngine), inside, ""); rec.Code != http.StatusOK || r.sales() != 1 {
		t.Fatalf("a deadline 34 s ahead = %d, sales %d; want paid", rec.Code, r.sales())
	}
}

// The deadline passes between the two checks: the second one reads the clock
// again and refuses.
func TestKioskCheckout_SecondCheckReadsTheClockAgain_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	calls := 0
	kioskCheckoutBeforeStart = func(context.Context) {
		if calls++; calls == 2 { // after the first check passed
			time.Sleep(600 * time.Millisecond)
		}
	}
	t.Cleanup(func() { kioskCheckoutBeforeStart = nil })
	soon := fmt.Sprint(time.Now().Add(300 * time.Millisecond).UnixMilli())
	wantNotStarted(t, r, kioskCheckoutWith(context.Background(), r.mux, tReqA, false, kioskBasketToken(r.dp.KioskEngine), soon, ""))
	if calls != 2 {
		t.Fatalf("checks = %d, want the second one to refuse", calls)
	}
}

// The till's time is taken when the answer is written: a decline after a
// long card wait must not carry the time the request arrived.
func TestKioskCheckout_TillTimeIsWhenTheAnswerIsWritten_8740(t *testing.T) {
	var returned time.Time
	r := newKioskResendRig(t, func() (json.RawMessage, error) {
		time.Sleep(1500 * time.Millisecond)
		returned = time.Now()
		return nil, fmt.Errorf("declined")
	})
	rec := r.pay(tReqA)
	ms, err := strconv.ParseInt(rec.Header().Get("X-UT-Till-Now"), 10, 64)
	if err != nil || time.UnixMilli(ms).Before(returned.Truncate(time.Millisecond)) {
		t.Fatalf("X-UT-Till-Now = %q, card answered at %d; want the time of the answer", rec.Header().Get("X-UT-Till-Now"), returned.UnixMilli())
	}
}

// A table full of given-up ids keeps the answers of real checkouts: a copy of
// a paid order still gets its order number.
func TestKioskAnswers_GivenUpIdsGoBeforeKeptAnswers_8740(t *testing.T) {
	prev := kioskAnswerCap
	kioskAnswerCap = 4
	t.Cleanup(func() { kioskAnswerCap = prev })
	now := time.Now()
	k := newKioskAnswers()
	kept, _ := k.begin("kept", now)
	kept.status = http.StatusOK
	close(kept.done)
	for i := 0; i < 3; i++ {
		k.spend(fmt.Sprint("s", i), fmt.Sprint("192.0.2.", i), now.Add(time.Duration(i+1)*time.Second))
	}
	if !k.spend("s9", "192.0.2.9", now.Add(10*time.Second)) || !k.known("kept") {
		t.Fatal("given up into a full table: the kept answer must stay")
	}
	k.begin("next", now.Add(11*time.Second))
	if !k.known("kept") || !k.known("next") {
		t.Fatal("a new checkout into a full table: the kept answer must stay")
	}
}

// A malformed request id is no page of ours: refused, nothing paid. (A missing
// id is an older page; required from the release after this one.)
func TestKioskCheckout_MalformedIdPaysNothing_8740(t *testing.T) {
	r := newKioskResendRig(t, approveCard)
	soon := fmt.Sprint(time.Now().Add(10 * time.Second).UnixMilli())
	for _, id := range []string{"nothex", strings.ToUpper(tReqA), tReqA + "0"} {
		rec := kioskCheckoutWith(context.Background(), r.mux, id, false, kioskBasketToken(r.dp.KioskEngine), soon, "")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("id %q = %d, want 400", id, rec.Code)
		}
		assertKioskRefusalPaintsNothing(t, rec)
	}
	if r.sales() != 0 || r.calls.Load() != 0 {
		t.Fatalf("sales=%d authorize=%d, want none", r.sales(), r.calls.Load())
	}
}

// The till has no room for a given-up id while every place holds a running
// checkout: 409, and the page asks again; once there is room, 204.
func TestKioskGivenUp_NoRoomIs409_8740(t *testing.T) {
	prev := kioskAnswerCap
	kioskAnswerCap = 1
	t.Cleanup(func() { kioskAnswerCap = prev })
	entered, leave := make(chan struct{}), make(chan struct{})
	r := newKioskResendRig(t, func() (json.RawMessage, error) {
		close(entered)
		<-leave
		return approveCard()
	})
	first := make(chan struct{})
	go func() { defer close(first); r.pay(tReqA) }()
	waitForCard(t, entered)
	if rec := kioskCheckout(context.Background(), r.mux, r.dp.KioskEngine, tReqB, true); rec.Code != http.StatusConflict {
		t.Errorf("given up with no room = %d, want 409", rec.Code)
	}
	close(leave)
	<-first
	if rec := kioskCheckout(context.Background(), r.mux, r.dp.KioskEngine, tReqB, true); rec.Code != http.StatusNoContent {
		t.Errorf("given up with room = %d, want 204", rec.Code)
	}
}

// Many addresses fill the table: the busiest address's oldest ids go first.
func TestKioskAnswers_FullTableEvictsTheBusiestAddress_8740(t *testing.T) {
	prev := kioskAnswerCap
	kioskAnswerCap = 12
	t.Cleanup(func() { kioskAnswerCap = prev })
	now := time.Now()
	k := newKioskAnswers()
	at := func(i int) time.Time { return now.Add(time.Duration(i) * time.Second) }
	for i := 0; i < 8; i++ {
		k.spend(fmt.Sprint("a", i), "192.0.2.1", at(i))
	}
	for i := 0; i < 4; i++ {
		k.spend(fmt.Sprint("b", i), "192.0.2.2", at(100+i)) // newer, but fewer
	}
	for i := 0; i < 3; i++ {
		if !k.spend(fmt.Sprint("c", i), "192.0.2.3", at(200+i)) {
			t.Fatal("a full table of given-up ids must make room")
		}
	}
	if k.known("a0") || k.known("a1") || k.known("a2") || !k.known("a3") {
		t.Error("the busiest address's oldest ids must go first")
	}
	for i := 0; i < 4; i++ {
		if !k.known(fmt.Sprint("b", i)) {
			t.Errorf("b%d of a quieter address went", i)
		}
	}
	if len(k.byID) != kioskAnswerCap {
		t.Errorf("table holds %d, want the cap %d", len(k.byID), kioskAnswerCap)
	}
}
