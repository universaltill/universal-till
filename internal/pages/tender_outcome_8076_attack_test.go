package pages

import (
	"net/http"
	"strings"
	"sync"
	"testing"
)

// ut-docs#8076 Tester attacks on ADR-0277's invariant.

const tReqC = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// A tender refused because an EARLIER tender left the till locked
// (pos_api.go TenderLock mismatch) must not read "did not go through, you can
// take payment again": a card may already be charged for this basket.
func TestTenderOutcome_RefusedByEarlierTenderLock_8076(t *testing.T) {
	e := tapRig(t)
	registerBasket(e.mux, e.dp)
	first := e.tenderWith(t, tReqA, tenderBody(leg("tapstripe", 120, "")), false)
	t.Logf("first tender: %d lock=%q sales=%d body=%.200s", first.Code, e.dp.Engine.TenderLock(), e.sales(t), first.Body.String())
	if e.dp.Engine.TenderLock() == "" {
		t.Skip("rig did not leave a tender lock")
	}
	calls := len(e.plugin.authCalls())
	second := e.tenderWith(t, tReqB, tenderBody(leg("cash", 120, "")), false)
	t.Logf("second tender (what the cashier would have seen): %d %.400s", second.Code, second.Body.String())
	if e.sales(t) != 0 || len(e.plugin.authCalls()) != calls {
		t.Fatalf("second tender must be refused (sales=%d)", e.sales(t))
	}
	rec := e.lostBasketReq(e.cashier, tReqB, true)
	t.Logf("re-read outcome=%q lock=%q", rec.Header().Get("X-UT-Tender-Outcome"), e.dp.Engine.TenderLock())
	const warn = "The customer may have been charged"
	t.Logf("lock warning in the refused tender's own answer: %v; in the re-read basket the cashier is left with: %v",
		strings.Contains(second.Body.String(), warn), strings.Contains(rec.Body.String(), warn))
	if got := rec.Header().Get("X-UT-Tender-Outcome"); got != "unknown" {
		t.Errorf("a tender refused by an earlier tender's lock read %q, want unknown (a card may be charged for this basket)", got)
	}
	// Same state, a tender that never reached the till (row 2).
	if got := e.lostBasketReq(e.cashier, tReqC, true).Header().Get("X-UT-Tender-Outcome"); got != "unknown" {
		t.Errorf("an unseen id on a locked till read %q, want unknown", got)
	}
}

// Re-reads racing a real tender through the mux: once any read said "none",
// no sale may exist and no authorize may have run for that id.
func TestTenderOutcome_ReReadsRacingTheTender_8076(t *testing.T) {
	for i := 0; i < 15; i++ {
		e := tapRig(t)
		registerBasket(e.mux, e.dp)
		e.broker.setStatus(piStatus("succeeded", 120))
		var wg sync.WaitGroup
		var mu sync.Mutex
		seen := map[string]int{}
		start := make(chan struct{})
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for k := 0; k < 30; k++ {
					o := e.lostBasketReq(e.cashier, tReqC, true).Header().Get("X-UT-Tender-Outcome")
					mu.Lock()
					seen[o]++
					mu.Unlock()
				}
			}()
		}
		var code int
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			code = e.tenderWith(t, tReqC, tenderBody(leg("tapstripe", 120, "")), false).Code
		}()
		close(start)
		wg.Wait()
		sales := e.sales(t)
		if seen["none"] > 0 && (sales != 0 || code != http.StatusConflict) {
			t.Fatalf("iter %d: a read said none but sales=%d tender=%d seen=%v", i, sales, code, seen)
		}
		if sales == 1 && seen["none"] > 0 {
			t.Fatalf("iter %d: committed sale read none: %v", i, seen)
		}
		if seen[""] > 0 {
			t.Fatalf("iter %d: a lost re-read without an outcome: %v", i, seen)
		}
		// After the dust settles the answer is stable and consistent.
		final := e.lostBasketReq(e.cashier, tReqC, true).Header().Get("X-UT-Tender-Outcome")
		if sales == 1 && final != "recovered" && final != "unknown" {
			t.Fatalf("iter %d: sale saved, final %q", i, final)
		}
		if sales == 0 && final == "recovered" {
			t.Fatalf("iter %d: no sale, final recovered", i)
		}
	}
}

// The saved sale, asked again after the basket got new lines, is unknown; and
// the answer for an id is never "none" once its sale committed.
func TestTenderOutcome_CommittedThenBasketChanged_8076(t *testing.T) {
	e := tapRig(t)
	registerBasket(e.mux, e.dp)
	e.broker.setStatus(piStatus("succeeded", 120))
	e.tenderWith(t, tReqA, tenderBody(leg("tapstripe", 120, "")), true)
	if e.sales(t) != 1 {
		t.Fatal("setup")
	}
	// empty basket, a never-seen id: unknown (not none)
	wantOutcome(t, e.lostBasketReq(e.cashier, tReqB, true), "unknown")
	if _, err := e.dp.Engine.Scan("A"); err != nil {
		t.Logf("scan: %v", err)
	}
	rec := e.lostBasketReq(e.cashier, tReqA, true)
	if got := rec.Header().Get("X-UT-Tender-Outcome"); got == "none" || got == "" {
		t.Fatalf("committed sale read %q after a basket change", got)
	}
	if strings.Contains(rec.Body.String(), "receipt-view") && rec.Header().Get("X-UT-Tender-Outcome") != "recovered" {
		t.Fatal("receipt without recovered")
	}
	// the late duplicate POST of the committed id is refused
	calls := len(e.plugin.authCalls())
	dup := e.tenderWith(t, tReqA, tenderBody(leg("tapstripe", 120, "")), false)
	if dup.Code != http.StatusConflict || e.sales(t) != 1 || len(e.plugin.authCalls()) != calls {
		t.Fatalf("duplicate POST of a committed id: %d sales=%d", dup.Code, e.sales(t))
	}
}
