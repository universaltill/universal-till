package netreach

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

// tlsServer is a local TLS server answering every request with the given
// status; its certificate is for example.test / 127.0.0.1.
func tlsServer(t *testing.T, status int) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return srv, pool
}

func portOf(t *testing.T, srv *httptest.Server) int {
	t.Helper()
	_, p, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(p)
	return n
}

// loopback resolves every name to 127.0.0.1.
func loopback(context.Context, string) ([]string, error) { return []string{"127.0.0.1"}, nil }

func TestDiagnose_AnyHTTPResponseIsOK(t *testing.T) {
	for _, status := range []int{200, 401, 500} {
		srv, pool := tlsServer(t, status)
		got := Diagnose(context.Background(), "example.com", DiagnoseOptions{Port: portOf(t, srv), Lookup: loopback, RootCAs: pool, ServerNameOverride: "example.com"})
		if got != DiagnoseOK {
			t.Fatalf("status %d: got %q, want %q", status, got, DiagnoseOK)
		}
	}
}

func TestDiagnose_UnresolvableIsDNS(t *testing.T) {
	lookup := func(context.Context, string) ([]string, error) {
		return nil, &net.DNSError{Err: "no such host", Name: "x.invalid", IsNotFound: true}
	}
	if got := Diagnose(context.Background(), "x.invalid", DiagnoseOptions{Lookup: lookup}); got != DiagnoseDNS {
		t.Fatalf("got %q, want %q", got, DiagnoseDNS)
	}
}

func TestDiagnose_ClosedPortIsConnect(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	if got := Diagnose(context.Background(), "example.com", DiagnoseOptions{Port: port, Lookup: loopback}); got != DiagnoseConnect {
		t.Fatalf("got %q, want %q", got, DiagnoseConnect)
	}
}

// Full verification is never skipped: a certificate the till does not trust
// is a tls failure, even though the server answers.
func TestDiagnose_UntrustedCertificateIsTLS(t *testing.T) {
	srv, _ := tlsServer(t, 200)
	got := Diagnose(context.Background(), "example.com", DiagnoseOptions{Port: portOf(t, srv), Lookup: loopback, RootCAs: x509.NewCertPool()})
	if got != DiagnoseTLS {
		t.Fatalf("got %q, want %q", got, DiagnoseTLS)
	}
}

// A certificate for another name is a tls failure too.
func TestDiagnose_WrongHostnameIsTLS(t *testing.T) {
	srv, pool := tlsServer(t, 200)
	got := Diagnose(context.Background(), "other.example", DiagnoseOptions{Port: portOf(t, srv), Lookup: loopback, RootCAs: pool})
	if got != DiagnoseTLS {
		t.Fatalf("got %q, want %q", got, DiagnoseTLS)
	}
}

// A server that accepts but never speaks TLS: the 3 s step budget is shortened
// by the test and the step is reported as timeout.
func TestDiagnose_SilentServerIsTimeout(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	got := Diagnose(context.Background(), "example.com", DiagnoseOptions{Port: l.Addr().(*net.TCPAddr).Port, Lookup: loopback, StepTimeout: 150 * time.Millisecond})
	if got != DiagnoseTimeout {
		t.Fatalf("got %q, want %q", got, DiagnoseTimeout)
	}
}

// No redirect is followed and no proxy is used: a 302 is "any HTTP response".
func TestDiagnose_RedirectIsNotFollowed(t *testing.T) {
	hits := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Redirect(w, r, "https://other.example/", http.StatusFound)
	}))
	defer srv.Close()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	got := Diagnose(context.Background(), "example.com", DiagnoseOptions{Port: portOf(t, srv), Lookup: loopback, RootCAs: pool, ServerNameOverride: "example.com"})
	if got != DiagnoseOK || hits != 1 {
		t.Fatalf("got %q after %d request(s), want %q after 1", got, hits, DiagnoseOK)
	}
}

func TestDiagnose_MinTLSVersionIs12(t *testing.T) {
	if diagnoseMinTLS != tls.VersionTLS12 {
		t.Fatalf("min TLS = %x, want TLS 1.2", diagnoseMinTLS)
	}
}

// A host whose first address does not answer but whose second does is
// reachable: diagnosis tries every resolved address before it says connect.
func TestDiagnose_TriesEveryResolvedAddressBeforeConnectFails(t *testing.T) {
	srv, pool := tlsServer(t, 200)
	// 127.0.0.2 has no listener on this port on most hosts; the real server is on 127.0.0.1.
	lookup := func(context.Context, string) ([]string, error) { return []string{"127.0.0.2", "127.0.0.1"}, nil }
	got := Diagnose(context.Background(), "example.com", DiagnoseOptions{Port: portOf(t, srv), Lookup: lookup, RootCAs: pool, ServerNameOverride: "example.com"})
	if got != DiagnoseOK {
		t.Fatalf("got %q, want %q", got, DiagnoseOK)
	}
}

func TestDiagnose_AllAddressesClosedIsConnect(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	lookup := func(context.Context, string) ([]string, error) { return []string{"127.0.0.1", "127.0.0.1"}, nil }
	if got := Diagnose(context.Background(), "example.com", DiagnoseOptions{Port: port, Lookup: lookup}); got != DiagnoseConnect {
		t.Fatalf("got %q, want %q", got, DiagnoseConnect)
	}
}
