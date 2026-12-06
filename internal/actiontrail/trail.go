// Package actiontrail keeps a small in-memory ring of the last requests the
// till served (page, route pattern, status, duration), so a bug report can
// show what led to the problem (ut-docs#7792, ADR-0242 d1). It never holds a
// path value, query, body, header, cookie or user id: only the route pattern.
package actiontrail

import (
	"sync"
	"time"
)

// Cap is how many entries the ring keeps.
const Cap = 50

// Entry is one served request.
type Entry struct {
	At          time.Time `json:"at"`
	Method      string    `json:"method"`
	Route       string    `json:"route"`
	Kind        string    `json:"kind"` // "page" | "call"
	Status      int       `json:"status"`
	DurMS       int64     `json:"dur_ms"`
	Trigger     string    `json:"trigger,omitempty"`
	TriggerName string    `json:"trigger_name,omitempty"`
	LAN         bool      `json:"lan,omitempty"`
}

// Ring is a fixed-size, mutex-guarded ring of entries.
type Ring struct {
	mu   sync.Mutex
	buf  [Cap]Entry
	next int
	n    int
}

// Record adds an entry, dropping the oldest when full.
func (r *Ring) Record(e Entry) {
	r.mu.Lock()
	r.buf[r.next] = e
	r.next = (r.next + 1) % Cap
	if r.n < Cap {
		r.n++
	}
	r.mu.Unlock()
}

// Snapshot returns a copy of the entries, oldest first.
func (r *Ring) Snapshot() []Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Entry, 0, r.n)
	start := (r.next - r.n + Cap) % Cap
	for i := 0; i < r.n; i++ {
		out = append(out, r.buf[(start+i)%Cap])
	}
	return out
}

var (
	defMu sync.RWMutex
	def   = &Ring{}
)

func current() *Ring {
	defMu.RLock()
	defer defMu.RUnlock()
	return def
}

// Record adds an entry to the default (process-wide) ring.
func Record(e Entry) { current().Record(e) }

// Snapshot copies the default ring, oldest first.
func Snapshot() []Entry { return current().Snapshot() }

// ResetForTest empties the default ring.
func ResetForTest() {
	defMu.Lock()
	def = &Ring{}
	defMu.Unlock()
}

// SwapDefaultForTest installs r as the default ring and returns a restore func.
func SwapDefaultForTest(r *Ring) (restore func()) {
	defMu.Lock()
	prev := def
	def = r
	defMu.Unlock()
	return func() {
		defMu.Lock()
		def = prev
		defMu.Unlock()
	}
}
