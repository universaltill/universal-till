package plugins

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

// hostErrNotSent is a promise about money: no byte of the request left the
// till. Everything that is not proven stays the ordinary failure.
func TestHTTPNotSentOnlyWhenProven(t *testing.T) {
	opErr := func(errno syscall.Errno) error {
		return &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", errno)}
	}
	hangUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c, _, _ := w.(http.Hijacker).Hijack()
		_ = c.Close() // took the request, never answered
	}))
	defer hangUp.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://second.example.com/x", http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	real := func(url string) func(context.Context, string) (net.Conn, error) {
		return func(ctx context.Context, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "tcp", strings.TrimPrefix(url, "http://"))
		}
	}
	fail := func(errs ...error) func(context.Context, string) (net.Conn, error) {
		n := 0
		return func(context.Context, string) (net.Conn, error) {
			err := errs[min(n, len(errs)-1)]
			n++
			return nil, err
		}
	}
	for _, c := range []struct {
		name string
		url  string
		dns  error
		ips  []string
		dial func(context.Context, string) (net.Conn, error)
		want bool
	}{
		{name: "name does not resolve", dns: &net.DNSError{Err: "no such host", IsNotFound: true}, want: true},
		{name: "name server does not answer", dns: &net.DNSError{Err: "i/o timeout", IsTimeout: true}, want: true},
		{name: "connection refused", dial: fail(opErr(syscall.ECONNREFUSED)), want: true},
		{name: "no route to the network", dial: fail(opErr(syscall.ENETUNREACH)), want: true},
		{name: "no route to the host", dial: fail(opErr(syscall.EHOSTUNREACH)), want: true},
		{name: "both addresses refused", ips: []string{"93.184.216.34", "93.184.216.35"}, dial: fail(opErr(syscall.ECONNREFUSED)), want: true},
		{name: "connect timeout", dial: fail(opErr(syscall.ETIMEDOUT))},
		{name: "connection reset while connecting", dial: fail(opErr(syscall.ECONNRESET))},
		{name: "another error", dial: fail(errors.New("connection refused"))},
		{name: "sent, then hung up", dial: real(hangUp.URL)},
		{name: "TLS fails after connecting", url: "https://api.example.com/x", dial: real(hangUp.URL)},
		{name: "redirected, then the second host is unknown", dial: func(ctx context.Context, addr string) (net.Conn, error) {
			if strings.HasPrefix(addr, "93.184.216.99") {
				return nil, opErr(syscall.ECONNREFUSED)
			}
			return real(redirect.URL)(ctx, addr)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := &egressDialer{
				lookup: func(_ context.Context, host string) ([]net.IP, error) {
					if c.dns != nil {
						return nil, c.dns
					}
					if host == "second.example.com" {
						return []net.IP{net.ParseIP("93.184.216.99")}, nil
					}
					out := []net.IP{}
					for _, ip := range append(c.ips, "93.184.216.34") {
						out = append(out, net.ParseIP(ip))
					}
					return out, nil
				},
				dial:     func(ctx context.Context, _, addr string) (net.Conn, error) { return c.dial(ctx, addr) },
				localIPs: func() []net.IP { return nil },
				tillPort: func() int { return 0 },
			}
			client := newPluginHTTPClient(d, nil)
			client.CheckRedirect = nil // the permission check has its own tests
			url := c.url
			if url == "" {
				url = "http://api.example.com/x"
			}
			ctx, track := withDialTrack(context.Background())
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader("pay"))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(req)
			if err == nil {
				_ = resp.Body.Close()
				t.Fatal("setup: the call must fail")
			}
			if got := track.notSent(err); got != c.want {
				t.Errorf("notSent(%v) = %v, want %v", err, got, c.want)
			}
		})
	}
}

// Through a real guest: only a plugin that asks sees the new code.
func TestHTTPRequestReportsNotSentOnlyWhenAsked(t *testing.T) {
	guest := buildHostfnGuest(t)
	const id = "com.test.notsent"
	d := streamDB(t, id, "net:*")
	grantPerm(t, d, id, "storage")
	offline := &egressDialer{
		lookup: func(context.Context, string) ([]net.IP, error) {
			return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
		},
		localIPs: func() []net.IP { return nil },
		tillPort: func() int { return 0 },
	}
	w := NewWasmRuntime(t.TempDir())
	w.httpClient = newPluginHTTPClient(offline, nil)
	if err := w.load(context.Background(), id, "1.0.0", guest); err != nil {
		t.Fatalf("load: %v", err)
	}
	w.hasNet[id] = true
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for ask, want := range map[bool]float64{false: hostErrInternal, true: hostErrNotSent} {
		res := runGuestPayloadCtx(ctx, t, w, d, id, map[string]any{"url": "https://api.example.com/x", "report_not_sent": ask})
		if res["http_code"] != want {
			t.Errorf("asked %v: http_code = %v, want %v", ask, res["http_code"], want)
		}
	}
}
