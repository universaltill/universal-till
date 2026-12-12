package addresslookup

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type fakeOSM struct{ calls int }

func (f *fakeOSM) Lookup(context.Context, string, string) (Result, error) {
	f.calls++
	return Result{Postcode: "OSM 1", Addresses: []Address{{Street: "OSM Street"}}}, nil
}

func cloudServer(t *testing.T, status int, body string, seen *struct{ body, auth string }) *CloudClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if seen != nil {
			seen.body, seen.auth = string(b), r.Header.Get("Authorization")
		}
		if r.URL.Path != "/api/v1/stores/address-lookup" || r.Method != http.MethodPost {
			t.Errorf("request %s %s, want POST /api/v1/stores/address-lookup", r.Method, r.URL.Path)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &CloudClient{HTTP: &http.Client{Timeout: 2 * time.Second}, Endpoint: srv.URL + "/api", StoreID: "store-1", Token: "secret-token-xyz"}
}

const okBody = `{"data":{"rows":[{"street":"St. Faiths Lane","building":"92","town":"Norwich","postcode":"NR1 1NE","region":"Norfolk","country":"GB"},{"street":"Rue de la Paix","building":"","town":"Paris","postcode":"75002","country":"FR"}],"attribution":"Address data: Postcoder (Allies Computing Ltd)","source":"postcoder"},"error":null}`

func TestCloud_Rows200MapToAddressesAndBodyIsExactlyStoreCountryPostcode(t *testing.T) {
	var seen struct{ body, auth string }
	c := cloudServer(t, 200, okBody, &seen)
	res, err := c.Lookup(context.Background(), "GB", "nr1 1ne")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Addresses) != 2 || res.Addresses[0] != (Address{Street: "St. Faiths Lane", Number: "92", City: "Norwich", Postcode: "NR1 1NE", Region: "Norfolk", Country: "GB"}) || res.Addresses[1].Number != "" {
		t.Fatalf("addresses = %+v", res.Addresses)
	}
	if res.Postcode != "NR1 1NE" || !res.Exact || res.Source != "postcoder" || res.Attribution != "Address data: Postcoder (Allies Computing Ltd)" {
		t.Fatalf("result = %+v", res)
	}
	if seen.body != `{"country":"GB","postcode":"nr1 1ne","store_id":"store-1"}` {
		t.Fatalf("request body = %s, want only store_id, country, postcode", seen.body)
	}
	if seen.auth != "Bearer secret-token-xyz" || strings.Contains(seen.body, "secret-token-xyz") {
		t.Fatalf("token must travel only in the header (auth=%q)", seen.auth)
	}
}

func TestCloud_ErrorTable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   error
	}{
		{"invalid_request", 400, `{"data":null,"error":{"code":"invalid_request"}}`, ErrInvalid},
		{"postcode_not_found", 404, `{"data":null,"error":{"code":"postcode_not_found"}}`, ErrNotFound},
		{"rate_limited", 429, `{"data":null,"error":{"code":"rate_limited"}}`, ErrBusy},
		{"unauthorized", 401, `{"data":null,"error":{"code":"unauthorized"}}`, ErrFallback},
		{"device_credential_required", 403, `{"data":null,"error":{"code":"device_credential_required"}}`, ErrFallback},
		{"no_provider", 404, `{"data":null,"error":{"code":"no_provider"}}`, ErrFallback},
		{"lookup_disabled", 404, `{"data":null,"error":{"code":"lookup_disabled"}}`, ErrFallback},
		{"daily_cap", 429, `{"data":null,"error":{"code":"daily_cap"}}`, ErrFallback},
		{"lookup_upstream", 502, `{"data":null,"error":{"code":"lookup_upstream"}}`, ErrFallback},
		{"empty rows on 200", 200, `{"data":{"rows":[]},"error":null}`, ErrFallback},
		{"garbage", 200, `not json`, ErrFallback},
	} {
		_, err := cloudServer(t, tc.status, tc.body, nil).Lookup(context.Background(), "GB", "N3 2SG")
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestChain_FallsBackOnlyWhenTheCloudHasNoAnswer(t *testing.T) {
	osm := &fakeOSM{}
	ch := Chain{Cloud: cloudServer(t, 404, `{"data":null,"error":{"code":"no_provider"}}`, nil), OSM: osm}
	res, err := ch.Lookup(context.Background(), "GB", "N3 2SG")
	if err != nil || osm.calls != 1 || res.Addresses[0].Street != "OSM Street" {
		t.Fatalf("no_provider: res=%+v err=%v osm calls=%d, want the OSM answer", res, err, osm.calls)
	}
	if !res.Fallback {
		t.Error("an OSM-only answer must be flagged Fallback so the page can say the full list needs the address service")
	}
	osm.calls = 0
	ch.Cloud = cloudServer(t, 404, `{"data":null,"error":{"code":"postcode_not_found"}}`, nil)
	if _, err = ch.Lookup(context.Background(), "FR", "00000"); !errors.Is(err, ErrNotFound) || osm.calls != 0 {
		t.Fatalf("postcode_not_found: err=%v osm calls=%d, want ErrNotFound and no OSM call", err, osm.calls)
	}
	ch.Cloud = &CloudClient{} // no credential: straight to OSM
	if _, err = ch.Lookup(context.Background(), "GB", "N3 2SG"); err != nil || osm.calls != 1 {
		t.Fatalf("no credential: err=%v osm calls=%d", err, osm.calls)
	}
}

func TestCloud_ErrorsNeverCarryTheURLOrTheToken(t *testing.T) {
	c := &CloudClient{HTTP: &http.Client{Timeout: time.Second}, Endpoint: "http://127.0.0.1:1/api", StoreID: "s", Token: "secret-token-xyz"}
	_, err := c.Lookup(context.Background(), "GB", "N3 2SG")
	if !errors.Is(err, ErrFallback) || strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(err.Error(), "secret-token-xyz") {
		t.Fatalf("err = %v, want a bare fallback", err)
	}
}

const searchBody = `{"data":{"rows":[{"line":"92 St. Faiths Lane, Norwich NR1 1NE","street":"St. Faiths Lane","number":"92","city":"Norwich","postcode":"NR1 1NE","country":"GB"}],"attribution":"Address data: Postcoder"},"error":null}`

func TestCloud_SearchSendsModeSearchAndMapsRows(t *testing.T) {
	var seen struct{ body, auth string }
	c := cloudServer(t, 200, searchBody, &seen)
	res, err := c.Search(context.Background(), "GB", " 92 st faiths ")
	if err != nil {
		t.Fatal(err)
	}
	if seen.body != `{"country":"GB","mode":"search","q":"92 st faiths","store_id":"store-1"}` {
		t.Fatalf("request body = %s", seen.body)
	}
	if len(res.Addresses) != 1 || res.Addresses[0].Line != "92 St. Faiths Lane, Norwich NR1 1NE" || res.Addresses[0].Number != "92" || res.Addresses[0].City != "Norwich" {
		t.Fatalf("rows = %+v", res.Addresses)
	}
	if _, err := c.Search(context.Background(), "GB", "ab"); !errors.Is(err, ErrInvalid) {
		t.Errorf("two characters = %v, want ErrInvalid before any request", err)
	}
	empty := cloudServer(t, 200, `{"data":{"rows":[]},"error":null}`, nil)
	if _, err := empty.Search(context.Background(), "GB", "zzzz"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a search matching nothing = %v, want ErrNotFound (a normal answer)", err)
	}
}

func TestChainSearch_FallsBackToOSMOnlyForPostcodes(t *testing.T) {
	osm := &fakeOSM{}
	ch := Chain{Cloud: cloudServer(t, 404, `{"data":null,"error":{"code":"no_provider"}}`, nil), OSM: osm}
	res, err := ch.Search(context.Background(), "GB", "N3 2SG")
	if err != nil || osm.calls != 1 || !res.Fallback {
		t.Fatalf("postcode text: res=%+v err=%v osm calls=%d, want the OSM answer flagged fallback", res, err, osm.calls)
	}
	osm.calls = 0
	if _, err = ch.Search(context.Background(), "GB", "124 Station Road"); !errors.Is(err, ErrNotFound) || osm.calls != 0 {
		t.Fatalf("street text: err=%v osm calls=%d, want not found and no OSM type-ahead", err, osm.calls)
	}
	ch.Cloud = &CloudClient{} // offline / no credential
	if _, err = ch.Search(context.Background(), "GB", "N3 2SG"); err != nil {
		t.Fatalf("no credential: %v", err)
	}
}

func TestCloud_RowsWithStandardFieldsAreMapped(t *testing.T) {
	c := cloudServer(t, 200, `{"data":{"rows":[{"line1":"Flat 3, 122A Station Road","line2":"Barnet","line3":"x","line4":"y","city":"London","postcode":"N3 2SG","region":"Greater London","country":"gb"}]},"error":null}`, nil)
	res, err := c.Lookup(context.Background(), "GB", "N3 2SG")
	if err != nil {
		t.Fatal(err)
	}
	a := res.Addresses[0]
	if a.Line1 != "Flat 3, 122A Station Road" || a.Line2 != "Barnet" || a.Line3 != "x" || a.Line4 != "y" || a.City != "London" || a.Region != "Greater London" || a.Country != "GB" {
		t.Fatalf("row = %+v", a)
	}
}

func TestFillStandard_Line1FromStreetAndNumberBothWaysAndSplitFromLine1(t *testing.T) {
	a := Address{Street: "Station Road", Number: "124"}
	a.FillStandard(false, "gb")
	if a.Line1 != "124 Station Road" || a.Country != "GB" {
		t.Fatalf("number first = %+v", a)
	}
	b := Address{Street: "Hauptstrasse", Number: "12"}
	b.FillStandard(true, "DE")
	if b.Line1 != "Hauptstrasse 12" {
		t.Fatalf("number after = %q", b.Line1)
	}
	c := Address{Line1: "122A Station Road"}
	c.FillStandard(false, "GB")
	if c.Number != "122A" || c.Street != "Station Road" {
		t.Fatalf("split = %+v", c)
	}
	d := Address{Line1: "Rue de Rivoli"}
	d.FillStandard(false, "FR")
	if d.Number != "" || d.Street != "Rue de Rivoli" {
		t.Fatalf("street only = %+v", d)
	}
}

const photonSearchBody = `{"features":[
 {"properties":{"name":"Station Road","street":"Station Road","housenumber":"180","city":"London","state":"England","postcode":"N3 2SG","countrycode":"GB"}},
 {"properties":{"name":"Station Road","street":"Station Road","housenumber":"180","city":"London","postcode":"N3 2SG","countrycode":"GB"}},
 {"properties":{"name":"Station Road","city":"Paris","countrycode":"FR"}},
 {"properties":{"name":"Station Road","city":"Barnet","postcode":"EN5 1QA","countrycode":"GB"}}]}`

func TestClientSearch_PhotonFreeTextMappedToStandardShapeAndSendsOnlyTheTypedText(t *testing.T) {
	var got url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api" {
			t.Errorf("path %s", r.URL.Path)
		}
		got = r.URL.Query()
		_, _ = w.Write([]byte(photonSearchBody))
	}))
	defer srv.Close()
	c := testClient(srv.URL)
	res, err := c.Search(context.Background(), "gb", "Flat 1, 180 Station Road")
	if err != nil {
		t.Fatal(err)
	}
	if got.Get("q") != "Flat 1, 180 Station Road" || got.Get("limit") == "" || got.Get("lat") != "" || got.Get("lon") != "" {
		t.Fatalf("sent %v, want the typed text and limits only", got)
	}
	if len(res.Addresses) != 2 || !res.Searched || !res.Fallback {
		t.Fatalf("rows = %+v (want 2: the repeat and the French row dropped)", res.Addresses)
	}
	a := res.Addresses[0]
	if a.Line1 != "180 Station Road" || a.City != "London" || a.Region != "England" || a.Postcode != "N3 2SG" || a.Country != "GB" {
		t.Fatalf("row 0 = %+v", a)
	}
	if b := res.Addresses[1]; b.Line1 != "Station Road" || b.City != "Barnet" {
		t.Fatalf("street-only row = %+v", b)
	}
}

func TestClientSearch_OneInFlightAndShortTextRefused(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		_, _ = w.Write([]byte(`{"features":[]}`))
	}))
	defer srv.Close()
	c := testClient(srv.URL)
	if _, err := c.Search(context.Background(), "GB", "ab"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("2 chars err = %v", err)
	}
	done := make(chan error, 1)
	go func() { _, err := c.Search(context.Background(), "GB", "Station Road"); done <- err }()
	time.Sleep(100 * time.Millisecond)
	if _, err := c.Search(context.Background(), "GB", "Station Road 2"); !errors.Is(err, ErrBusy) {
		t.Fatalf("second request err = %v, want ErrBusy", err)
	}
	close(release)
	if err := <-done; !errors.Is(err, ErrNotFound) {
		t.Fatalf("first err = %v", err)
	}
}

func TestChainSearch_OldCloudRefusingSearchModeFallsToPhoton(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(photonSearchBody)) }))
	defer srv.Close()
	for name, cc := range map[string]*CloudClient{
		"old cloud, invalid_request": cloudServer(t, 400, `{"data":null,"error":{"code":"invalid_request"}}`, nil),
		"rate limited":               cloudServer(t, 429, `{"data":null,"error":{"code":"rate_limited"}}`, nil),
		"offline":                    {},
	} {
		res, err := Chain{Cloud: cc, OSM: testClient(srv.URL)}.Search(context.Background(), "GB", "180 Station Road")
		if err != nil || len(res.Addresses) == 0 || !res.Fallback {
			t.Errorf("%s: res=%+v err=%v, want the Photon rows", name, res, err)
		}
	}
}
