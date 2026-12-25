package plugins

import (
	"context"
	"errors"
	"net"
	"runtime"
	"slices"
	"sync/atomic"
	"syscall"
)

// dialTrack records whether one plugin HTTP call ever got a connection. It is
// set by egressDialer.DialContext, the only place a plugin's HTTP dials, and
// covers every address and every redirect hop of the call. (Connections are
// never reused between calls and there is no proxy, see newPluginHTTPClient.)
type dialTrack struct{ connected atomic.Bool }

type dialTrackKey struct{}

func withDialTrack(ctx context.Context) (context.Context, *dialTrack) {
	t := &dialTrack{}
	return context.WithValue(ctx, dialTrackKey{}, t), t
}

func markConnected(ctx context.Context) {
	if t, ok := ctx.Value(dialTrackKey{}).(*dialTrack); ok {
		t.connected.Store(true)
	}
}

// notSent reports that the failed call PROVABLY sent no byte: no connection was
// ever opened, and the reason is one of three that rule it out. A payment
// plugin tells the till "no money moved" on the strength of it, so anything else
// (a connect timeout, a cancelled call, an error it does not know) is false.
func (t *dialTrack) notSent(err error) bool {
	if t.connected.Load() {
		return false
	}
	var dns *net.DNSError
	return errors.As(err, &dns) || isNoConnection(err)
}

// isNoConnection: connection refused, network unreachable, host unreachable.
// Windows reports them under its own socket error numbers.
func isNoConnection(err error) bool {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return false
	}
	if runtime.GOOS == "windows" {
		return slices.Contains([]syscall.Errno{10061, 10051, 10065}, errno)
	}
	return errno == syscall.ECONNREFUSED || errno == syscall.ENETUNREACH || errno == syscall.EHOSTUNREACH
}
