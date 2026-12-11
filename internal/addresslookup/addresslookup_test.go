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
	c := newClient(&http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		base, base, 0)
	c.insecureTest = true
	return c
}

const nominatimN3 = `[{"lat":"51.5983","lon":"-0.1873","address":{"postcode":"N3 2SG","city":"London"}}]`

const photonN3 = `{"features":[
 {"properties":{"osm_key":"building","type":"house","street":"Station Road","housenumber":"180","city":"London","postcode":"N3 2SG"}},
 {"properties":{"osm_key":"building","type":"house","street":"Station Road","housenumber":"178","city":"London","postcode":"N3 2SG"}},
 {"properties":{"osm_key":"building","type":"house","street":"Station Road","housenumber":"178","city":"London","postcode":"N3 2SG"}},
 {"properties":{"osm_key":"building","type":"house","street":"Station Road","housenumber":"9","city":"London","postcode":"N3 2SG"}},
 {"properties":{"osm_key":"building","type":"house","street":"Station Road","housenumber":"142","city":"London","postcode":"N3 2JL"}},
 {"properties":{"osm_key":"highway","type":"street","name":"Lichfield Grove","city":"London","postcode":"N3 2JL"}}
]}`

func fake(t *testing.T, calls *atomic.Int32) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		if r.Header.Get("User-Agent") == "" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("headers: %v", r.Header)
		}
		switch r.URL.Path {
		case "/search":
			q := r.URL.Query()
			if q.Get("country") != "gb" || len(q) != 5 {
				t.Errorf("only country + postcode may be sent: %v", q)
			}
			if compactEq(q.Get("postalcode"), "N32SG") {
				w.Write([]byte(nominatimN3))
				return
			}
			w.Write([]byte("[]"))
		case "/reverse":
			w.Write([]byte(photonN3))
		default:
			w.WriteHeader(404)
		}
	}))
}

func compactEq(a, b string) bool { return compact(a) == compact(b) }

func TestLookupListsAddressesInThePostcode(t *testing.T) {
	srv := fake(t, nil)
	defer srv.Close()
	for _, typed := range []string{"n32sg", "N3 2SG", "n3 2sg", " N3  2SG "} {
		res, err := testClient(srv.URL).Lookup(context.Background(), "gb", typed)
		if err != nil {
			t.Fatalf("%q: %v", typed, err)
		}
		if res.Postcode != "N3 2SG" || !res.Exact {
			t.Fatalf("%q: postcode %q exact %v", typed, res.Postcode, res.Exact)
		}
		// Only rows carrying the postcode, de-duplicated, natural order: 9, 178, 180.
		var got []string
		for _, a := range res.Addresses {
			got = append(got, a.Number+" "+a.Street+", "+a.City+" "+a.Postcode)
		}
		want := "9 Station Road, London N3 2SG|178 Station Road, London N3 2SG|180 Station Road, London N3 2SG"
		if strings.Join(got, "|") != want {
			t.Fatalf("%q: rows = %v", typed, got)
		}
	}
}

func TestLookupNearbyStreetsWhenNoRowCarriesThePostcode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			w.Write([]byte(nominatimN3))
			return
		}
		w.Write([]byte(`{"features":[{"properties":{"osm_key":"highway","name":"Lichfield Grove","city":"London","postcode":"N3 2JL"}}]}`))
	}))
	defer srv.Close()
	res, err := testClient(srv.URL).Lookup(context.Background(), "GB", "N3 2SG")
	if err != nil || res.Exact || len(res.Addresses) != 1 || res.Addresses[0].Street != "Lichfield Grove" || res.Addresses[0].Postcode != "N3 2SG" || res.Addresses[0].Number != "" {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestLookupTownOnlyWhenPhotonFails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/search" {
			w.Write([]byte(nominatimN3))
			return
		}
		w.WriteHeader(502)
	}))
	defer srv.Close()
	res, err := testClient(srv.URL).Lookup(context.Background(), "GB", "N3 2SG")
	if err != nil || len(res.Addresses) != 1 || res.Addresses[0].City != "London" || res.Addresses[0].Street != "" {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestSecondSpellingIsTried(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/reverse" {
			w.Write([]byte(`{"features":[]}`))
			return
		}
		pc := r.URL.Query().Get("postalcode")
		seen = append(seen, pc)
		if pc == "K1A 0B1" {
			w.Write([]byte(`[{"lat":"45.4","lon":"-75.7","address":{"postcode":"K1A 0B1","city":"Ottawa"}}]`))
			return
		}
		w.Write([]byte("[]"))
	}))
	defer srv.Close()
	res, err := testClient(srv.URL).Lookup(context.Background(), "ca", "k1a  0b1")
	if err != nil || res.Postcode != "K1A 0B1" || strings.Join(seen, ",") != "K1A0B1,K1A 0B1" {
		t.Fatalf("%+v %v seen=%v", res, err, seen)
	}
}

func TestCacheAndSpacing(t *testing.T) {
	var calls atomic.Int32
	srv := fake(t, &calls)
	defer srv.Close()
	c := testClient(srv.URL)
	if _, err := c.Lookup(context.Background(), "GB", "N3 2SG"); err != nil {
		t.Fatal(err)
	}
	n := calls.Load()
	if _, err := c.Lookup(context.Background(), "GB", "n32sg"); err != nil || calls.Load() != n {
		t.Fatalf("a repeat of the same postcode must come from the cache (calls %d -> %d, err %v)", n, calls.Load(), err)
	}
	// Spacing: two requests to one host are at least gap apart.
	c2 := testClient(srv.URL)
	c2.gap = 150 * time.Millisecond
	start := time.Now()
	if _, err := c2.Lookup(context.Background(), "GB", "N3 2SG"); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 140*time.Millisecond {
		t.Fatalf("two calls to the same host took %v, want >= the gap", time.Since(start))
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
		{"not found", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("[]")) }, "DE", "00000", ErrNotFound},
		{"server error", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }, "DE", "54290", ErrUnavailable},
		{"rate limited", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) }, "DE", "54290", ErrUnavailable},
		{"bad json", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>")) }, "DE", "54290", ErrUnavailable},
		{"bad coordinates", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`[{"lat":"x","lon":"y","address":{}}]`)) }, "DE", "54290", ErrUnavailable},
		{"oversized", func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`[{"lat":"1","lon":"1","address":{"city":"` + strings.Repeat("a", 300<<10) + `"}}]`))
		}, "DE", "54290", ErrUnavailable},
		{"redirect refused", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "http://127.0.0.1:1/x", 302) }, "DE", "54290", ErrUnavailable},
		{"bad postcode", func(w http.ResponseWriter, r *http.Request) { t.Error("must not call") }, "DE", "../etc", ErrInvalid},
		{"unknown country", func(w http.ResponseWriter, r *http.Request) { t.Error("must not call") }, "ZZ", "54290", ErrUnsupported},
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
	if _, _, err := c.get(context.Background(), "http://nominatim.openstreetmap.org/search?q=x"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("plain http must be refused, got %v", err)
	}
	if c.insecureTest || !strings.HasPrefix(c.nominatimBase, "https://") || !strings.HasPrefix(c.photonBase, "https://") {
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
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("reached a private address") }))
	defer srv.Close()
	if _, _, err := New().get(context.Background(), srv.URL+"/x"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{"n32sg": "N32SG", " N3  2sg ": "N3 2SG", "75 001": "75 001", "k1a-0b1": "K1A-0B1"} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCleanDropsHiddenCharacters(t *testing.T) {
	if got := clean("Tri‮er\n", 80); got != "Trier" {
		t.Fatalf("%q", got)
	}
}
