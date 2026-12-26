package plugins

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A call that got any connection, also one the egress dialer did not open
// (an HTTP/2 connection of another call), is never "not sent" (review 2026-12-24).
func TestDialTrack_AnyConnectionCounts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()
	var d net.Dialer
	client := &http.Client{Transport: &http.Transport{DialContext: d.DialContext}} // never calls markConnected
	ctx, track := withDialTrack(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !track.connected.Load() {
		t.Fatal("a call that got a connection is not marked connected")
	}
}
