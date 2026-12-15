package geolocate_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/geolocate"
)

// ut-docs#7722 (ADR-0238 d6): the till asks ut-cloud's reverse route with its
// own device credential. The position goes in the POST body and is neither
// kept nor put in an error.

func TestReverse_SendsBearerAndBodyAndMapsFields(t *testing.T) {
	var gotAuth, gotPath, gotQuery string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath, gotQuery = r.Header.Get("Authorization"), r.URL.Path, r.URL.RawQuery
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"label":"x","street":"Unter den Linden","house_number":"5","postcode":"10117","city":"Berlin","region":"Berlin","country_code":"DE"},"error":null}`))
	}))
	defer srv.Close()

	a, err := geolocate.Reverse(context.Background(), srv.Client(), srv.URL+"/api", "store-1", "tok-secret", 52.517, 13.3889, "de-DE")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/api/v1/stores/geo/reverse" || gotQuery != "" {
		t.Errorf("path %q query %q: the position must not be in the URL", gotPath, gotQuery)
	}
	if gotAuth != "Bearer tok-secret" {
		t.Errorf("auth = %q", gotAuth)
	}
	if gotBody["store_id"] != "store-1" || gotBody["lat"] != 52.517 || gotBody["lon"] != 13.3889 || gotBody["lang"] != "de-DE" {
		t.Errorf("body = %v", gotBody)
	}
	want := geolocate.Address{Street: "Unter den Linden", Number: "5", Postcode: "10117", City: "Berlin"}
	if *a != want {
		t.Errorf("address = %+v, want %+v", *a, want)
	}
}

func TestReverse_ErrorKinds(t *testing.T) {
	cases := []struct {
		status int
		code   string
		want   error
	}{
		{404, "geo_disabled", geolocate.ErrUnavailable},
		{404, "no_address", geolocate.ErrNoAddress},
		{429, "rate_limited", geolocate.ErrBusy},
		{401, "unauthorized", geolocate.ErrUnavailable},
		{403, "device_credential_required", geolocate.ErrUnavailable},
		{502, "geo_upstream", geolocate.ErrUnavailable},
		{503, "auth_unavailable", geolocate.ErrUnavailable},
		{400, "invalid_coordinates", geolocate.ErrUnavailable},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(`{"data":null,"error":{"code":"` + c.code + `","message":"m"}}`))
		}))
		_, err := geolocate.Reverse(context.Background(), srv.Client(), srv.URL+"/api", "s", "t", 1, 2, "en")
		srv.Close()
		if !errors.Is(err, c.want) {
			t.Errorf("%d %s → %v, want %v", c.status, c.code, err, c.want)
		}
	}
}

func TestReverse_ErrorsCarryNeitherTokenNorPosition(t *testing.T) {
	_, err := geolocate.Reverse(context.Background(), http.DefaultClient, "http://127.0.0.1:1/api", "s", "super-secret-token", 52.123456, 13.654321, "en")
	if !errors.Is(err, geolocate.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	for _, bad := range []string{"super-secret-token", "52.123456", "13.654321", "lat"} {
		if strings.Contains(err.Error(), bad) {
			t.Errorf("error leaks %q: %v", bad, err)
		}
	}
}

func TestReverse_RefusesBadAnswerAndEmptyCredentials(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`not json`))
	}))
	defer srv.Close()
	if _, err := geolocate.Reverse(context.Background(), srv.Client(), srv.URL+"/api", "s", "t", 1, 2, "en"); !errors.Is(err, geolocate.ErrUnavailable) {
		t.Errorf("bad json → %v", err)
	}
	if _, err := geolocate.Reverse(context.Background(), srv.Client(), "", "s", "t", 1, 2, "en"); !errors.Is(err, geolocate.ErrUnavailable) {
		t.Errorf("no endpoint → %v", err)
	}
	if _, err := geolocate.Reverse(context.Background(), srv.Client(), srv.URL+"/api", "s", "", 1, 2, "en"); !errors.Is(err, geolocate.ErrUnavailable) {
		t.Errorf("no token → %v", err)
	}
}

func TestReverse_TrimsAndBoundsAddressFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"street":"  Long ` + strings.Repeat("x", 500) + `","house_number":"5","postcode":"","city":"A"}}`))
	}))
	defer srv.Close()
	a, err := geolocate.Reverse(context.Background(), srv.Client(), srv.URL+"/api", "s", "t", 1, 2, "en")
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(a.Street)) > 200 || strings.HasPrefix(a.Street, " ") {
		t.Errorf("street not trimmed/bounded: %d runes", len([]rune(a.Street)))
	}
}
