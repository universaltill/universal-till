package pages

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
)

// ut-docs#8012: a till that has no store identity and cannot register by
// itself (a guard the operator cannot change, here a dev build) answers 409
// configuration, never a retryable 502 after calling the cloud.
func countingCloud(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestStoreDownload_NoStoreIdentityDevBuild_8012(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	srv, hits := countingCloud(t)
	mux, _ := newStoreAPIMux(t, config.MarketplaceConfig{EndpointURL: srv.URL, StoreID: config.DefaultStoreName})

	rec := postForm(mux, "/api/plugins/store/download", url.Values{"listing_id": {"lst-1"}, "accept_terms": {"on"}}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("download = %d, want 409 (%s)", rec.Code, rec.Body.String())
	}
	if ok, msg := storeRespOf(t, rec); ok || msg != "plugins.install.error.not_registered" {
		t.Fatalf("envelope wrong: success=%v msg=%q", ok, msg)
	}
	if hits.Load() != 0 {
		t.Fatalf("cloud hit %d times with no store identity", hits.Load())
	}
}

func TestInstallFromMarketplace_NoStoreIdentityDevBuild_8012(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	srv, hits := countingCloud(t)
	mux, d := newStoreAPIMux(t, config.MarketplaceConfig{EndpointURL: srv.URL, StoreID: config.DefaultStoreName})
	registerPluginAPI(mux, d)

	body, _ := json.Marshal(map[string]any{"listing_id": "lst-8012", "accept_terms": true})
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/install-from-marketplace", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"plugins.install.error.not_registered"`) {
		t.Fatalf("install = %d %s, want 409 not_registered", rec.Code, rec.Body.String())
	}
	if hits.Load() != 0 {
		t.Fatalf("cloud hit %d times with no store identity", hits.Load())
	}
}

func TestStoreDownload_RegisteredTillUnchanged_8012(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	srv, hits := countingCloud(t)
	mux, _ := newStoreAPIMux(t, config.MarketplaceConfig{EndpointURL: srv.URL, StoreID: "store-1", MerchantToken: "tok"})

	rec := postForm(mux, "/api/plugins/store/download", url.Values{"listing_id": {"lst-1"}, "accept_terms": {"on"}}, nil)
	if rec.Code == http.StatusConflict {
		t.Fatalf("registered till refused: %d %s", rec.Code, rec.Body.String())
	}
	if hits.Load() == 0 {
		t.Fatalf("registered till never reached the cloud (%d %s)", rec.Code, rec.Body.String())
	}
}
