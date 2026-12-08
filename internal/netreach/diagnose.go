package netreach

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/universaltill/universal-till/internal/netaccess"
)

// DiagnoseResult names the failing network step (ADR-0226 amendment 2026-12-03, contract
// fiscal-sign-ask.md section fiscal.provider.status.ask). Provider-neutral:
// the caller picks the host.
type DiagnoseResult string

const (
	// DiagnoseOK: every step passed and a server answered over HTTPS.
	DiagnoseOK DiagnoseResult = "ok"
	// DiagnoseDNS: the name did not resolve.
	DiagnoseDNS DiagnoseResult = "dns"
	// DiagnoseConnect: TCP did not connect (refused, unreachable) or the
	// connection broke before an HTTP answer.
	DiagnoseConnect DiagnoseResult = "connect"
	// DiagnoseTLS: the TLS handshake or its full certificate verification failed.
	DiagnoseTLS DiagnoseResult = "tls"
	// DiagnoseTimeout: a step did not finish within its budget.
	DiagnoseTimeout DiagnoseResult = "timeout"
)

const (
	// DiagnoseStepTimeout is the budget of each step (DNS, TCP, TLS, HTTP).
	DiagnoseStepTimeout = 3 * time.Second
	diagnoseMinTLS      = tls.VersionTLS12
)

// DiagnoseOptions are the test seams; the zero value is production: port 443,
// the system resolver, the system roots, 3 s per step.
type DiagnoseOptions struct {
	Port        int
	Lookup      func(ctx context.Context, host string) ([]string, error)
	RootCAs     *x509.CertPool
	StepTimeout time.Duration
	// ServerNameOverride is a test seam only: the name the certificate is
	// verified against (default: the host).
	ServerNameOverride string
}

// Diagnose names the first failing step of reaching host over HTTPS: DNS
// resolve, TCP connect (443), TLS handshake with FULL verification (never
// skipped), then any HTTP response (HEAD /, any status counts, redirects are
// not followed, no proxy is used). It sends no credential and no body.
//
// The caller MUST pass only a host the signing plugin holds as a granted
// net: host; Diagnose itself does not decide that.
func Diagnose(ctx context.Context, host string, o DiagnoseOptions) DiagnoseResult {
	port, stepT := o.Port, o.StepTimeout
	if port == 0 {
		port = 443
	}
	if stepT <= 0 {
		stepT = DiagnoseStepTimeout
	}
	lookup := o.Lookup
	if lookup == nil {
		lookup = net.DefaultResolver.LookupHost
	}

	// 1. DNS.
	dctx, cancel := context.WithTimeout(ctx, stepT)
	addrs, err := lookup(dctx, host)
	cancel()
	if err != nil || len(addrs) == 0 {
		if isTimeout(err) {
			return DiagnoseTimeout
		}
		return DiagnoseDNS
	}

	// 2. TCP connect (never through a proxy: a direct dial). Every resolved
	// address is tried in order, each under its own step timeout, so a
	// dual-stack name with an unroutable first address (a AAAA record on a
	// till with no IPv6 route) still reaches its working one.
	var conn net.Conn
	var dialErr error
	for _, addr := range addrs {
		if ctx.Err() != nil {
			break
		}
		cctx, cancel := context.WithTimeout(ctx, stepT)
		c, err := netaccess.DialContext(stepT, 0)(cctx, "tcp", net.JoinHostPort(addr, strconv.Itoa(port)))
		cancel()
		if err == nil {
			conn = c
			break
		}
		dialErr = err
	}
	if conn == nil {
		if isTimeout(dialErr) || (dialErr == nil && isTimeout(ctx.Err())) {
			return DiagnoseTimeout
		}
		return DiagnoseConnect
	}
	defer conn.Close()

	// 3. TLS, full verification.
	name := host
	if o.ServerNameOverride != "" {
		name = o.ServerNameOverride
	}
	tc := tls.Client(conn, &tls.Config{ServerName: name, RootCAs: o.RootCAs, MinVersion: diagnoseMinTLS})
	_ = conn.SetDeadline(time.Now().Add(stepT))
	hctx, cancel := context.WithTimeout(ctx, stepT)
	err = tc.HandshakeContext(hctx)
	cancel()
	if err != nil {
		if isTimeout(err) {
			return DiagnoseTimeout
		}
		return DiagnoseTLS
	}

	// 4. Any HTTP response. A custom client over the already verified conn:
	// no proxy, no redirect.
	_ = conn.SetDeadline(time.Now().Add(stepT))
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://"+net.JoinHostPort(name, strconv.Itoa(port))+"/", nil)
	if err != nil {
		return DiagnoseConnect
	}
	req.Close = true
	if err := req.Write(tc); err != nil {
		if isTimeout(err) {
			return DiagnoseTimeout
		}
		return DiagnoseConnect
	}
	if _, err := http.ReadResponse(newBufReader(tc), req); err != nil {
		if isTimeout(err) {
			return DiagnoseTimeout
		}
		return DiagnoseConnect
	}
	return DiagnoseOK
}

func isTimeout(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func newBufReader(c net.Conn) *bufio.Reader { return bufio.NewReader(c) }
