package marketplace

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
)

// ADR-0215 amendment item 10 (ut-docs#6988, T1): a `test_only` listing is
// never shown on a release till, whichever spelling the gateway uses.
func TestListPlugins_HidesTestOnlyListings(t *testing.T) {
	withHostVersion(t, "0.9.4")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"plugins":[
			{"id":"a","name":"normal","version":"1.0.0"},
			{"id":"b","name":"snake","version":"1.0.0","test_only":true},
			{"id":"c","name":"camel","version":"1.0.0","testOnly":true},
			{"id":"d","name":"explicit false","version":"1.0.0","test_only":false}]}`))
	}))
	t.Cleanup(srv.Close)
	c := NewClient(&config.MarketplaceConfig{EndpointURL: srv.URL, APIVersion: "1.0.0", RequestTimeoutSec: 5})
	res, err := c.ListPlugins(context.Background(), &ListPluginsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range res.Plugins {
		got = append(got, p.ID)
	}
	if len(got) != 2 || got[0] != "a" || got[1] != "d" {
		t.Fatalf("listing = %v, want [a d]", got)
	}
}
