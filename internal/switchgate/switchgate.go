// Package switchgate lets the till replace a running part (a payment plugin)
// at a moment when no request that changes something is being served
// (ADR-0284). Requests count themselves in and out; the switch closes the
// gate only while nobody is inside, and new ones wait until it opens again.
package switchgate

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"
)

// MaxWait is how long a request waits at a closed gate before it goes on
// anyway: a till must never freeze because of an update.
const MaxWait = 20 * time.Second

// Gate is ready to use as its zero value. A nil *Gate lets everybody through
// and cannot be closed.
type Gate struct {
	mu     sync.Mutex
	inside int
	opened chan struct{} // non-nil while closed; closed when it opens
}

// Enter counts one request in, waiting at most max while the gate is closed.
// The caller must call the returned leave; calling it twice is harmless.
func (g *Gate) Enter(ctx context.Context, max time.Duration) (leave func()) {
	if g == nil {
		return func() {}
	}
	timer := time.NewTimer(max)
	defer timer.Stop()
	for waiting := true; ; {
		g.mu.Lock()
		if g.opened == nil || !waiting {
			g.inside++
			g.mu.Unlock()
			var once sync.Once
			return func() {
				once.Do(func() {
					g.mu.Lock()
					g.inside--
					g.mu.Unlock()
				})
			}
		}
		opened := g.opened
		g.mu.Unlock()
		select {
		case <-opened:
		case <-timer.C:
			waiting = false
		case <-ctx.Done():
			waiting = false // the handler sees the ended context itself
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
		defer g.Enter(r.Context(), MaxWait)()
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
