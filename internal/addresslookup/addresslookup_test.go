package addresslookup

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testClient(base string) *Client {
	return &Client{http: &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		zipBase: base, insecureTest: true}
}

func TestLookupZip(t *testing.T) {
	var path atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path.Store(r.URL.Path)
		if r.URL.RawQuery != "" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("only the path may carry data: %q", r.URL.String())
		}
		w.Write([]byte(`{"places":[{"place name":"Trier","state":"Rheinland-Pfalz"},{"place name":"Trier","state":"x"},{"place name":"Konz","state":"y"}]}`))
	}))
	defer srv.Close()
	got, err := testClient(srv.URL).Lookup(context.Background(), "de", " 54290 ")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].City != "Trier" || got[0].Region != "Rheinland-Pfalz" || got[1].City != "Konz" {
		t.Fatalf("got %+v", got)
	}
	if path.Load() != "/de/54290" {
		t.Fatalf("path %v", path.Load())
	}
}

// A full postcode the service does not know is retried once with its first
// block (no country-specific rule).
func TestLookupRetriesFirstBlock(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path != "/gb/M1" {
			w.WriteHeader(404)
			w.Write([]byte("{}"))
			return
		}
		w.Write([]byte(`{"places":[{"place name":"Manchester","state":"England"}]}`))
	}))
	defer srv.Close()
	got, err := testClient(srv.URL).Lookup(context.Background(), "GB", "m1 1ae")
	if err != nil || len(got) != 1 || got[0].City != "Manchester" {
		t.Fatalf("%+v %v", got, err)
	}
	if strings.Join(paths, ",") != "/gb/M1 1AE,/gb/M1" && strings.Join(paths, ",") != "/gb/M1%201AE,/gb/M1" {
		t.Fatalf("paths %v", paths)
	}
}

func TestLookupErrors(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		handler http.HandlerFunc
		country string
		pc      string
		want    error
	}{
		{"not found", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) }, "DE", "00000", ErrNotFound},
		{"server error", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }, "DE", "54290", ErrUnavailable},
		{"bad json", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>")) }, "DE", "54290", ErrUnavailable},
		{"empty places", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"places":[]}`)) }, "DE", "54290", ErrNotFound},
		{"oversized", func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"places":[{"place name":"` + strings.Repeat("a", 40<<10) + `"}]}`))
		}, "DE", "54290", ErrUnavailable},
		{"redirect refused", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "http://127.0.0.1:1/x", 302) }, "DE", "54290", ErrUnavailable},
		{"bad postcode", func(w http.ResponseWriter, r *http.Request) { t.Error("must not call") }, "DE", "../etc", ErrInvalid},
		{"unsupported", func(w http.ResponseWriter, r *http.Request) { t.Error("must not call") }, "ZZ", "54290", ErrUnsupported},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(c.handler)
			defer srv.Close()
			_, err := testClient(srv.URL).Lookup(ctx, c.country, c.pc)
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}
}

func TestTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(400 * time.Millisecond) }))
	defer srv.Close()
	c := testClient(srv.URL)
	c.http.Timeout = 50 * time.Millisecond
	if _, err := c.Lookup(context.Background(), "DE", "54290"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestNonHTTPSRefusedInProduction(t *testing.T) {
	c := New()
	if _, _, err := c.get(context.Background(), "http://api.postcodes.io/postcodes/M11AE"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("plain http must be refused, got %v", err)
	}
	if c.insecureTest || !strings.HasPrefix(c.zipBase, "https://") {
		t.Fatal("production bases must be https")
	}
}

func TestPrivateAddressesRefused(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.1.2.3", "192.168.0.9", "172.16.0.1", "169.254.169.254", "::1", "fe80::1", "0.0.0.0", "fc00::1", "224.0.0.1"} {
		if publicIP(net.ParseIP(s)) {
			t.Errorf("%s must be refused", s)
		}
	}
	if !publicIP(net.ParseIP("8.8.8.8")) || !publicIP(net.ParseIP("2606:4700::1111")) {
		t.Error("public addresses must pass")
	}
	if err := refusePrivate("tcp", "127.0.0.1:443", nil); err == nil {
		t.Error("dial control must refuse loopback")
	}
	// End to end: the production client cannot reach a loopback server.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("reached a private address") }))
	defer srv.Close()
	c := New()
	if _, _, err := c.get(context.Background(), srv.URL+"/x"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestCleanDropsHiddenCharacters(t *testing.T) {
	if got := clean("Tri‮er\n", 80); got != "Trier" {
		t.Fatalf("%q", got)
	}
}
