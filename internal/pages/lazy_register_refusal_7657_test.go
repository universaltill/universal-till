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

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/enroll"
)

// ut-docs#7657: the plugin install / store download register the till lazily
// through the ADR-0200 honesty guards. When "Send usage facts" is off the
// operator is told why (409), and the cloud is never called.
func asRelease(t *testing.T) {
	t.Helper()
	old := buildinfo.Version
	buildinfo.Version = "0.37.0"
	t.Cleanup(func() { buildinfo.Version = old })
}

func TestInstallFromMarketplace_UsageFactsOffSaysSo_7657(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	asRelease(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	mux, d := newStoreAPIMux(t, config.MarketplaceConfig{EndpointURL: srv.URL})
	registerPluginAPI(mux, d)
	if err := d.Settings.Set(t.Context(), enroll.KeyStopped, "true"); err != nil {
		t.Fatal(err)
	}

	body, _ := json.Marshal(map[string]any{"listing_id": "lst-stopped", "accept_terms": true})
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/install-from-marketplace", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"plugins.install.error.usage_facts_off"`) {
		t.Fatalf("install = %d %s, want 409 usage_facts_off", rec.Code, rec.Body.String())
	}
	if hits.Load() != 0 {
		t.Fatalf("cloud hit %d times while usage facts are off", hits.Load())
	}
}

func TestStoreDownload_UsageFactsOffSaysSo_7657(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	asRelease(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	mux, d := newStoreAPIMux(t, config.MarketplaceConfig{EndpointURL: srv.URL})
	if err := d.Settings.Set(t.Context(), enroll.KeyStopped, "true"); err != nil {
		t.Fatal(err)
	}

	rec := postForm(mux, "/api/plugins/store/download", url.Values{"listing_id": {"lst-1"}, "accept_terms": {"on"}}, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("download = %d, want 409 (%s)", rec.Code, rec.Body.String())
	}
	if ok, msg := storeRespOf(t, rec); ok || msg != "plugins.install.error.usage_facts_off" {
		t.Fatalf("download envelope wrong: success=%v msg=%q", ok, msg)
	}
	if hits.Load() != 0 {
		t.Fatalf("cloud hit %d times while usage facts are off", hits.Load())
	}
}

// Stop switch off and setup done, but the "What this till tells us" notice was
// never shown: the operator is sent to read it (409 notice_pending), and the
// cloud is never called.
func TestInstallFromMarketplace_NoticePendingSaysSo_7657(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	asRelease(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	mux, d := newStoreAPIMux(t, config.MarketplaceConfig{EndpointURL: srv.URL})
	registerPluginAPI(mux, d)
	if err := d.Settings.Set(t.Context(), "setup.completed", "true"); err != nil {
		t.Fatal(err)
	}

	body, _ := json.Marshal(map[string]any{"listing_id": "lst-notice", "accept_terms": true})
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/install-from-marketplace", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"plugins.install.error.notice_pending"`) {
		t.Fatalf("install = %d %s, want 409 notice_pending", rec.Code, rec.Body.String())
	}
	if hits.Load() != 0 {
		t.Fatalf("cloud hit %d times before the notice was shown", hits.Load())
	}
}
