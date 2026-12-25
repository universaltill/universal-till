// Package switchgate lets the till replace a running part (a payment plugin)
// at a moment when no request that changes something is being served
// (ADR-0287). Requests count themselves in and out; the switch closes the
// gate only while nobody is inside, and new ones wait until it opens again.
package switchgate

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"
)

// MaxWait is how long a request waits at a closed gate. Then it is refused
// (Refuse), never run while the switch still runs (ADR-0287 review M2): the
// till never freezes and never takes a payment half-way through a switch.
const MaxWait = 20 * time.Second

// Gate is ready to use as its zero value. A nil *Gate lets everybody through
// and cannot be closed.
type Gate struct {
	// Wait overrides MaxWait for the middleware (0 = MaxWait).
	Wait time.Duration
	// Refuse answers a request that waited Wait and found the gate still
	// closed. nil = a plain 503.
	Refuse func(http.ResponseWriter, *http.Request)

	mu     sync.Mutex
	inside int
	opened chan struct{} // non-nil while closed; closed when it opens
}

// Closed reports whether a switch holds the gate closed now.
func (g *Gate) Closed() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.opened != nil
}

// Enter counts one request in, waiting at most max while the gate is closed.
// ok=false: the gate was still closed at max (or ctx ended); the request is
// not inside and must not run. The caller always calls leave; calling it
// twice is harmless.
func (g *Gate) Enter(ctx context.Context, max time.Duration) (leave func(), ok bool) {
	if g == nil {
		return func() {}, true
	}
	timer := time.NewTimer(max)
	defer timer.Stop()
	for {
		g.mu.Lock()
		if g.opened == nil {
			g.inside++
			g.mu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					g.mu.Lock()
					g.inside--
					g.mu.Unlock()
				})
			}, true
		}
		opened := g.opened
		g.mu.Unlock()
		select {
		case <-opened:
		case <-timer.C:
			return func() {}, false
		case <-ctx.Done():
			return func() {}, false
		}
	}
}

// TryClose closes the gate when nobody is inside and it is not closed yet.
// The caller must call open; calling it twice is harmless.
func (g *Gate) TryClose() (open func(), ok bool) {
	if g == nil {
		return nil, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.inside > 0 || g.opened != nil {
		return nil, false
	}
	opened := make(chan struct{})
	g.opened = opened
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			g.opened = nil
			g.mu.Unlock()
			close(opened)
		})
	}, true
}

// Middleware counts every request that may change something.
func (g *Gate) Middleware(next http.Handler) http.Handler {
	if g == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !changes(r) {
			next.ServeHTTP(w, r)
			return
		}
		wait := g.Wait
		if wait <= 0 {
			wait = MaxWait
		}
		leave, ok := g.Enter(r.Context(), wait)
		defer leave()
		if !ok {
			if g.Refuse != nil {
				g.Refuse(w, r)
			} else {
				http.Error(w, "a payment plugin is updating, try again in a moment", http.StatusServiceUnavailable)
			}
			return
		}
		next.ServeHTTP(w, r)
	})
}

// changes: every method but the reading ones, and all of /api/pos/, whose
// basket routes accept any method.
func changes(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return strings.HasPrefix(r.URL.Path, "/api/pos/")
	}
	return true
}
