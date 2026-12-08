package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/enroll"
)

// ut-docs#7996: a marketplace that has no file for the listing's version
// answers the artifact GET with 404 bundle_unavailable; the store download
// says so (its own key, 404) instead of "press Download again", and the
// download is not retried.
func TestStoreDownload_BundleUnavailableReturnsOwnKey(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, d := newStoreAPIMux(t, config.MarketplaceConfig{})

	var artifactHits atomic.Int32
	cm := http.NewServeMux()
	cm.HandleFunc("POST /api/v1/stores/register", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"data":{"store_id":"store-t","merchant_id":"m-t","token":"tok-t"}}`))
	})
	cm.HandleFunc("POST /api/v1/stores/terms", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"store_id":"store-t","terms_version":"` + enroll.TermsVersion + `","terms_locale":"en","accepted_at":"2026-10-22T10:00:00Z"}}`))
	})
	var srv *httptest.Server
	cm.HandleFunc("POST /api/v1/downloads/tokens", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"token":"tok-dl","bundle_url":"` + srv.URL + `/api/v1/downloads/artifact/tok-dl?release_id=r1","release_id":"r1","version":"1.0.0","checksum_sha256":"` + strings.Repeat("0", 64) + `","signature":"sig","expires_at":"2099-01-01T00:00:00Z"},"error":null}`))
	})
	cm.HandleFunc("GET /api/v1/downloads/artifact/{token}", func(w http.ResponseWriter, r *http.Request) {
		artifactHits.Add(1)
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"data":null,"error":{"code":"bundle_unavailable","message":"no file"}}`))
	})
	cm.HandleFunc("POST /api/v1/downloads/{id}/ack", func(w http.ResponseWriter, r *http.Request) {})
	srv = httptest.NewServer(cm)
	t.Cleanup(srv.Close)

	enroll.Init(t.Context(), &config.Config{}, d.Settings, &sync.WaitGroup{})
	t.Cleanup(func() { enroll.Init(context.Background(), &config.Config{}, newMemKV(), &sync.WaitGroup{}) })
	d.Cfg.Marketplace.EndpointURL = srv.URL + "/api"
	d.Cfg.Marketplace.PublicKey = strings.Repeat("ab", 32)
	nameShop(t, d)
	if _, err := enroll.RegisterNow(t.Context(), d.Cfg, d.Settings); err != nil {
		t.Fatalf("seed registration: %v", err)
	}

	rec := postForm(mux, "/api/plugins/store/download", url.Values{"listing_id": {"lst-1"}}, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("download = %d, want 404 (%s)", rec.Code, rec.Body.String())
	}
	if ok, msg := storeRespOf(t, rec); ok || msg != "plugins.install.error.bundle_unavailable" {
		t.Fatalf("envelope ok=%v msg=%q, want the bundle_unavailable key", ok, msg)
	}
	if n := artifactHits.Load(); n != 1 {
		t.Fatalf("artifact hit %d times, want 1 (a permanent answer is not retried)", n)
	}
}
