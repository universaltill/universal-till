package devicepay

import (
	"encoding/json"
	"sync"
	"testing"
	"time"
)

// repeatBridge is the native side as the engine behaves for one key
// (ut-docs#7093 review R2): the FIRST collect of a key waits for the card (or
// a cancel); a repeat of the same key while it is live is answered at once
// with pending (TapToPayEngine rule 1b, "outcome_unknown").
type repeatBridge struct {
	mu      sync.Mutex
	live    map[string]chan struct{}
	cancels []string
}

func (b *repeatBridge) Collect(reqJSON string) string {
	var req Request
	_ = json.Unmarshal([]byte(reqJSON), &req)
	b.mu.Lock()
	if _, dup := b.live[req.IdempotencyKey]; dup {
		b.mu.Unlock()
		return `{"status":"pending","reason":"outcome_unknown"}`
	}
	ch := make(chan struct{})
	b.live[req.IdempotencyKey] = ch
	b.mu.Unlock()
	<-ch
	return `{"status":"cancelled"}`
}

func (b *repeatBridge) Cancel(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cancels = append(b.cancels, key)
	if ch, ok := b.live[key]; ok {
		close(ch)
		delete(b.live, key)
	}
}
func (b *repeatBridge) Capabilities() string        { return `{}` }
func (b *repeatBridge) Setup(string) string         { return `{"ok":true}` }
func (b *repeatBridge) ShowEducation(string) string { return `{"ok":true}` }

func (b *repeatBridge) isLive(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.live[key]
	return ok
}

// A same-key repeat ("Check again", a retry) that returns while the first
// collect is still waiting for the card must not make the cashier's Cancel a
// silent no-op: the first collect is still in flight.
func TestCancelActive_SameKeyRepeatKeepsTheLiveCollectCancellable(t *testing.T) {
	b := &repeatBridge{live: map[string]chan struct{}{}}
	SetBridge(b)
	defer SetBridge(nil)

	first := make(chan Result, 1)
	go func() { first <- collectWithin(5*time.Second, simReq("k-repeat")) }()
	deadline := time.Now().Add(2 * time.Second)
	for !b.isLive("k-repeat") {
		if time.Now().After(deadline) {
			t.Fatal("the first collect never reached the bridge")
		}
		time.Sleep(2 * time.Millisecond)
	}

	if r := collectWithin(time.Second, simReq("k-repeat")); r.Status != StatusPending {
		t.Fatalf("repeat of a live key = %+v, want pending", r)
	}

	if !CancelActive() {
		t.Fatal("CancelActive reported nothing in flight while the first collect of the key is still waiting")
	}
	select {
	case r := <-first:
		if r.Status != StatusCancelled {
			t.Fatalf("first collect = %+v, want the native cancelled verdict", r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the cancel never reached the live collect")
	}
	if CancelActive() {
		t.Fatal("nothing is in flight any more: CancelActive must report false")
	}
}

// ut-docs#8118: the till-restart gate asks whether any collect is in flight.
func TestCollectActive(t *testing.T) {
	if CollectActive() {
		t.Fatal("CollectActive with no collect")
	}
	done := markActive("k")
	done2 := markActive("k")
	if !CollectActive() {
		t.Fatal("CollectActive must be true while a collect runs")
	}
	done()
	if !CollectActive() {
		t.Fatal("still one collect for the key")
	}
	done2()
	if CollectActive() {
		t.Fatal("CollectActive after every collect returned")
	}
}
