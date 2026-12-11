package netreach

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/netaccess"
)

// The status-bar chip's tooltip and the bug-report bundle name WHY the last
// probe failed with a short closed code, never the URL, host, IP or the raw
// error text (which can carry any of them).

func TestClassifyReason(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"dns", &net.DNSError{Err: "no such host", Name: "secret.example"}, ReasonDNS},
		{"dns wrapped in url error", &url.Error{Op: "Get", URL: "https://secret.example/healthz", Err: &net.OpError{Op: "dial", Err: &net.DNSError{Err: "x", Name: "secret.example"}}}, ReasonDNS},
		{"deadline", context.DeadlineExceeded, ReasonTimeout},
		{"os deadline", os.ErrDeadlineExceeded, ReasonTimeout},
		{"refused", &net.OpError{Op: "dial", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}, ReasonRefused},
		{"no route", &net.OpError{Op: "dial", Err: syscall.ENETUNREACH}, ReasonNoRoute},
		{"tls unknown authority", x509.UnknownAuthorityError{}, ReasonTLS},
		{"tls alert text", errors.New("remote error: tls: handshake failure"), ReasonTLS},
		{"proxy", &net.OpError{Op: "proxyconnect", Err: errors.New("boom")}, ReasonProxy},
		{"demo refusal", netaccess.ErrDemoDenied, ReasonBlocked},
		{"other", errors.New("something odd 10.0.0.7"), ReasonOther},
	}
	for _, c := range cases {
		if got := classifyReason(c.err); got != c.want {
			t.Errorf("%s: classifyReason = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestMonitorRecordsReasonAndTime(t *testing.T) {
	clk := newClock()
	cl := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, &net.DNSError{Err: "no such host", Name: "h.example"}
	})}
	m := newTestMonitor(t, "https://cloud.example/api", clk, cl)
	if r, at := m.LastFailure(); r != "" || !at.IsZero() {
		t.Fatalf("before any probe: reason %q at %v, want empty", r, at)
	}
	m.Status()
	waitSettled(t, m, Unreachable)
	r, at := m.LastFailure()
	if r != "dns" {
		t.Errorf("reason = %q, want dns", r)
	}
	if !at.Equal(clk.Now()) {
		t.Errorf("checked at %v, want %v", at, clk.Now())
	}
}

func TestSuccessfulProbeClearsReason(t *testing.T) {
	clk := newClock()
	var fail atomic.Bool
	fail.Store(true)
	srv, _, _ := testServer(t, 200)
	cl := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if fail.Load() {
			return nil, errors.New("tls: bad certificate")
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	m := newTestMonitor(t, srv.URL, clk, cl)
	m.Status()
	waitSettled(t, m, Unreachable)
	if r, _ := m.LastFailure(); r != "tls" {
		t.Fatalf("reason = %q, want tls", r)
	}
	fail.Store(false)
	clk.Add(2 * DefaultTTL)
	m.Status()
	waitSettled(t, m, Reachable)
	if r, at := m.LastFailure(); r != "" || at.IsZero() {
		t.Errorf("after success: reason %q at %v, want empty reason and a probe time", r, at)
	}
}

func TestNilMonitorLastFailure(t *testing.T) {
	var m *Monitor
	if r, at := m.LastFailure(); r != "" || !at.IsZero() {
		t.Errorf("nil monitor: %q %v", r, at)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A probe cut off by shutdown says nothing about the network: no reason, no
// state change, and a later probe may still start (inFlight cleared).
func TestShutdownCutProbeRecordsNothing(t *testing.T) {
	clk := newClock()
	ctx, cancel := context.WithCancel(context.Background())
	cl := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		cancel()
		return nil, r.Context().Err()
	})}
	m := New(Options{Endpoint: "https://cloud.example/api", Ctx: ctx, Client: cl, Now: clk.Now, allowLoopback: true})
	m.Status()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, inFlight := m.snapshot(); !inFlight {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if st, inFlight := m.snapshot(); inFlight || st != Unknown {
		t.Fatalf("state %v inFlight %v, want Unknown and settled", st, inFlight)
	}
	if r, at := m.LastFailure(); r != "" || !at.IsZero() {
		t.Errorf("recorded reason %q at %v after a shutdown cut, want none", r, at)
	}
}
