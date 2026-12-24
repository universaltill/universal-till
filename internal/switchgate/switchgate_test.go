package switchgate

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCloseOnlyWhenNobodyIsInside(t *testing.T) {
	var g Gate
	leave := g.Enter(context.Background(), time.Second)
	if _, ok := g.TryClose(); ok {
		t.Fatal("the gate closed while a request was inside")
	}
	leave()
	leave() // idempotent: a second leave must not count
	open, ok := g.TryClose()
	if !ok {
		t.Fatal("the gate did not close with nobody inside")
	}
	if _, ok := g.TryClose(); ok {
		t.Fatal("the gate closed twice")
	}
	open()
	open()
	if again, ok := g.TryClose(); !ok {
		t.Fatal("the gate did not close again after it was opened")
	} else {
		again()
	}
}

func TestEnterWaitsForTheSwitchThenGoesOn(t *testing.T) {
	var g Gate
	open, _ := g.TryClose()
	in := make(chan struct{})
	go func() { g.Enter(context.Background(), 10*time.Second); close(in) }()
	select {
	case <-in:
		t.Fatal("a request went in while the gate was closed")
	case <-time.After(50 * time.Millisecond):
	}
	open()
	select {
	case <-in:
	case <-time.After(5 * time.Second):
		t.Fatal("the waiting request never went on")
	}
	if _, ok := g.TryClose(); ok {
		t.Fatal("the request that waited is not counted as inside")
	}
}

// The till must never freeze, whatever the switch does.
func TestEnterNeverWaitsLongerThanItsLimit(t *testing.T) {
	var g Gate
	open, _ := g.TryClose()
	defer open()
	done := make(chan struct{})
	go func() { g.Enter(context.Background(), 20*time.Millisecond)(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a request hung at the gate")
	}
}

func TestMiddlewareCountsChangingRequestsOnly(t *testing.T) {
	for _, c := range []struct {
		method, path string
		counted      bool
	}{
		{http.MethodPost, "/api/refund", true},
		{http.MethodDelete, "/api/items/1", true},
		{http.MethodGet, "/api/pos/scan", true}, // these routes accept any method
		{http.MethodGet, "/", false},
		{http.MethodGet, "/api/sync/link", false}, // a stream that never ends
		{http.MethodHead, "/plugins", false},
	} {
		var g Gate
		var inside bool
		h := g.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			open, ok := g.TryClose()
			inside = !ok
			if ok {
				open()
			}
		}))
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(c.method, c.path, nil))
		if inside != c.counted {
			t.Errorf("%s %s counted = %v, want %v", c.method, c.path, inside, c.counted)
		}
		if open, ok := g.TryClose(); !ok {
			t.Errorf("%s %s is still counted after it ended", c.method, c.path)
		} else {
			open()
		}
	}
}

// A handler that panics must not keep the gate busy for good.
func TestMiddlewareLeavesOnPanic(t *testing.T) {
	var g Gate
	h := g.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	func() {
		defer func() { _ = recover() }()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/x", nil))
	}()
	if _, ok := g.TryClose(); !ok {
		t.Fatal("a panicked request is still counted as inside")
	}
}

func TestNilGate(t *testing.T) {
	var g *Gate
	g.Enter(context.Background(), time.Second)()
	if _, ok := g.TryClose(); ok {
		t.Fatal("a nil gate cannot be closed")
	}
	h := http.NotFoundHandler()
	if g.Middleware(h) == nil {
		t.Fatal("nil handler")
	}
}
