package devicepay

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"
)

// Simulator is the Go-side stand-in for the on-reader native shell (ADR-0235
// Decision 7): a bridge that keeps the wire contract (Request in, Result out
// as JSON) so what GO does with each native verdict can be pinned: approve /
// decline / customer cancel pass through, a no-tap expiry is pending (never
// declined) with one native cancel, and the cashier's CancelActive reaches the
// live collect.
//
// It deliberately does NOT model the Activity lifecycle, the handoff gate or
// the per-key charge rules (review R6, ut-docs#7093): those live in Kotlin and
// are pinned there against the real engine, not against a Go model of it:
//   - gate rules 1-5 of D7 (stop/destroy during a live flow, grace window,
//     idle stop = not_foreground): android/app/src/test/java/com/universaltill/pos/tap/HandoffGateTest.kt
//   - same key never charged twice, unknown/declined/succeeded key replays:
//     android/app/src/test/java/com/universaltill/pos/tap/TapToPayEngineTest.kt
//
// The same-key repeat while a collect is live is pinned on the Go side in
// cancel_active_refcount_test.go.
type Simulator struct {
	mu      sync.Mutex
	script  string // approve | decline | customer_cancel | no_tap
	charges int
	cancel  map[string]chan struct{}
	cancels []string
}

func newSim(script string) *Simulator {
	s := &Simulator{script: script, cancel: map[string]chan struct{}{}}
	SetBridge(s)
	return s
}

func (s *Simulator) Capabilities() string {
	return `{"tap_to_pay":{"stripe":{"ready":true,"state":"ready","progress":0}}}`
}

func (s *Simulator) Collect(reqJSON string) string {
	var req Request
	_ = json.Unmarshal([]byte(reqJSON), &req)
	s.mu.Lock()
	ch := make(chan struct{})
	s.cancel[req.IdempotencyKey] = ch
	script := s.script
	s.mu.Unlock()

	var res Result
	switch script {
	case "approve":
		res = Result{Status: StatusApproved, ProviderTxnID: "pi_sim_" + req.IdempotencyKey, CardBrand: "visa", Last4: "4242"}
		s.mu.Lock()
		s.charges++
		s.mu.Unlock()
	case "decline":
		res = Result{Status: StatusDeclined, DeclineCode: "insufficient_funds"}
	case "customer_cancel":
		res = Result{Status: StatusCancelled}
	case "no_tap":
		select {
		case <-ch:
			res = Result{Status: StatusCancelled}
		case <-time.After(5 * time.Second):
			res = Result{Status: StatusPending, Reason: ReasonTimeout}
		}
	}
	return resultJSON(res)
}

func (s *Simulator) Cancel(key string) {
	s.mu.Lock()
	s.cancels = append(s.cancels, key)
	ch := s.cancel[key]
	s.mu.Unlock()
	if ch != nil {
		select {
		case <-ch:
		default:
			close(ch)
		}
	}
}
func (s *Simulator) Setup(string) string         { return `{"ok":true}` }
func (s *Simulator) ShowEducation(string) string { return `{"ok":true}` }

func resultJSON(r Result) string { b, _ := json.Marshal(r); return string(b) }

func simReq(key string) Request {
	return Request{Provider: ProviderStripe, AmountMinor: 1250, Currency: "gbp", IdempotencyKey: key}
}

func collectWithin(d time.Duration, req Request) Result {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return Collect(ctx, req)
}

func TestSim_ApproveDeclineCancel(t *testing.T) {
	defer SetBridge(nil)
	for _, c := range []struct {
		script, want, code string
	}{{"approve", StatusApproved, ""}, {"decline", StatusDeclined, "insufficient_funds"}, {"customer_cancel", StatusCancelled, ""}} {
		s := newSim(c.script)
		r := collectWithin(2*time.Second, simReq("k-"+c.script))
		if r.Status != c.want || r.DeclineCode != c.code {
			t.Errorf("%s: got %+v, want status %s code %q", c.script, r, c.want, c.code)
		}
		wantCharges := 0
		if c.script == "approve" {
			wantCharges = 1
			if r.ProviderTxnID == "" || r.Last4 != "4242" {
				t.Errorf("approved result must name the provider txn and last4: %+v", r)
			}
		}
		if s.charges != wantCharges {
			t.Errorf("%s: charges = %d, want %d", c.script, s.charges, wantCharges)
		}
	}
}

func TestSim_NoTapTimeoutIsPendingNeverDeclined(t *testing.T) {
	defer SetBridge(nil)
	s := newSim("no_tap")
	r := collectWithin(150*time.Millisecond, simReq("k-timeout"))
	if r.Status != StatusPending || r.Reason != ReasonTimeout {
		t.Fatalf("got %+v, want pending/timeout", r)
	}
	time.Sleep(20 * time.Millisecond)
	s.mu.Lock()
	n := len(s.cancels)
	s.mu.Unlock()
	if n != 1 || s.charges != 0 {
		t.Fatalf("expiry must cancel natively once (cancels=%d) and charge nothing (%d)", n, s.charges)
	}
}

func TestSim_CashierCancelReachesTheFlow(t *testing.T) {
	defer SetBridge(nil)
	newSim("no_tap")
	if CancelActive() {
		t.Fatal("nothing in flight: CancelActive must report false")
	}
	out := make(chan Result, 1)
	go func() { out <- collectWithin(3*time.Second, simReq("k-cancel")) }()
	deadline := time.Now().Add(time.Second)
	for !CancelActive() {
		if time.Now().After(deadline) {
			t.Fatal("CancelActive never saw the in-flight collect")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if r := <-out; r.Status != StatusCancelled {
		t.Fatalf("got %+v, want cancelled (the native verdict, not our guess)", r)
	}
	if CancelActive() {
		t.Fatal("the key must be cleared once Collect returned")
	}
}
