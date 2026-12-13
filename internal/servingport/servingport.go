// Package servingport remembers the port the till is really listening on, so
// anything that tells another device where to find this till (the mDNS record,
// the pairing code) can read it instead of the configured address.
package servingport

import (
	"net"
	"strconv"
	"sync/atomic"
)

// DefaultPort is the till's usual port, used when nothing is bound yet.
const DefaultPort = 8080

var serving atomic.Int32

// Set records the port the till is really listening on (after any fallback
// bind: a busy configured port falls back to another).
func Set(addr string) {
	_, ps, err := net.SplitHostPort(addr)
	if err != nil {
		return
	}
	if p, err := strconv.Atoi(ps); err == nil && p >= 1024 && p <= 65535 {
		serving.Store(int32(p))
	}
}

// Serving is the port set by Set, or 0 before the listener is bound.
func Serving() int { return int(serving.Load()) }
