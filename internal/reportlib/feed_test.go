package reportlib

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/reportspec"
)

const feedSpec = `{"dataset":"sales_staff","measures":["net_sales_minor"],"group_by":["staff"],"window":{"preset":"today"},"sort":{"by":"net_sales_minor","desc":true},"limit":10,"chart":"bar"}`

func feedDef(id string, version int, plans string) []byte {
	return []byte(`{"id":"` + id + `","version":` + string(rune('0'+version)) + `,"title":"T ` + id + `","description":"","plans":"` + plans + `","shop_types":["all"],"catalogue_version":1,"spec":` + feedSpec + `}`)
}

func shopEntry(def []byte) FeedEntry {
	sum := sha256.Sum256(def)
	return FeedEntry{Source: "shop", Definition: def, SHA256: hex.EncodeToString(sum[:])}
}

func feedServer(t *testing.T, status int, body any, hits *int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(hits, 1)
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": body, "error": nil})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Design §3.3: the feed carries only the shop's own reports, each checked
// by its SHA-256 over the till's authenticated link; a bad hash or an invalid
// definition is dropped, a newer catalogue is listed but not run, and the
// etag makes the next fetch a no-op.
func TestFeed_VerifiesAndApplies(t *testing.T) {
	r := newRig(t)
	r.seedStaffDay(t)
	r.setPlan(t, "local_plus")
	good := shopEntry(feedDef("own_report", 1, "local_plus"))
	badShop := FeedEntry{Source: "shop", Definition: feedDef("bad_shop", 1, "all"), SHA256: strings.Repeat("0", 64)}
	invalid := shopEntry([]byte(strings.Replace(string(feedDef("invalid", 1, "all")), `"limit":10`, `"limit":0`, 1)))
	future := shopEntry([]byte(`{"id":"future","version":1,"title":"F","description":"","plans":"all","shop_types":["all"],"catalogue_version":7,"spec":{"dataset":"x"}}`))
	var hits int32
	srv := feedServer(t, http.StatusOK, FeedAnswer{Definitions: []FeedEntry{good, badShop, invalid, future}}, &hits)

	f := Feed{URL: srv.URL, Token: "tok", Client: srv.Client(), Defs: r.lib.Defs, Settings: data.NewSettingsRepo(r.d.DB)}
	n, err := f.Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("applied %d, want own_report and future", n)
	}
	es, _ := r.lib.List(context.Background())
	if e := entry(t, es, "own_report"); e.Status != StatusRunnable || e.Source != "shop" || e.Key() != "shop:own_report" {
		t.Fatalf("own_report %+v", e)
	}
	if e := entry(t, es, "future"); e.Status != StatusNeedsUpdate {
		t.Fatalf("future %+v", e)
	}
	for _, e := range es {
		if e.Def.ID == "invalid" || e.Def.ID == "bad_shop" {
			t.Fatalf("%s must be dropped", e.Def.ID)
		}
	}
	if n, err := f.Sync(context.Background()); err != nil || n != 0 {
		t.Fatalf("304: %d %v", n, err)
	}
	if hits != 2 {
		t.Fatalf("hits %d", hits)
	}
}

// Design §3.3/§9: signed content comes only through report plugins; any
// source but "shop" in the feed is dropped, even with a valid signature.
func TestFeed_IgnoresSignedSources(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	var entries []map[string]any
	for _, src := range []string{"staff", "public", "builtin", "plugin"} {
		def := feedDef("from_"+src, 1, "all")
		sum := sha256.Sum256(def)
		entries = append(entries, map[string]any{"source": src, "definition": json.RawMessage(def),
			"sha256": hex.EncodeToString(sum[:]), "signature": hex.EncodeToString(ed25519.Sign(priv, def))})
	}
	var hits int32
	srv := feedServer(t, http.StatusOK, map[string]any{"definitions": entries}, &hits)
	f := Feed{URL: srv.URL, Token: "tok", Client: srv.Client(), Defs: r.lib.Defs, Settings: data.NewSettingsRepo(r.d.DB)}
	if n, err := f.Sync(ctx); err != nil || n != 0 {
		t.Fatalf("signed sources: %d %v", n, err)
	}
	rows, _ := r.lib.Defs.List(ctx)
	for _, row := range rows {
		if row.Source != "builtin" || row.ID != "sales_by_staff" {
			t.Fatalf("feed stored %s:%s", row.Source, row.ID)
		}
	}
}

// Design §3.3: the answer is the full set; a report the shop removed in my.
// leaves the till on the next answer.
func TestFeed_ReplacesShopSet(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	settings := data.NewSettingsRepo(r.d.DB)
	for i, ans := range []FeedAnswer{
		{Definitions: []FeedEntry{shopEntry(feedDef("a", 1, "local_plus")), shopEntry(feedDef("b", 1, "local_plus"))}},
		{Definitions: []FeedEntry{shopEntry(feedDef("b", 2, "local_plus"))}},
	} {
		var hits int32
		srv := feedServer(t, http.StatusOK, ans, &hits)
		_ = settings.Set(ctx, KeyFeedETag, "")
		f := Feed{URL: srv.URL, Token: "tok", Client: srv.Client(), Defs: r.lib.Defs, Settings: settings}
		if _, err := f.Sync(ctx); err != nil {
			t.Fatalf("answer %d: %v", i, err)
		}
	}
	if _, ok, _ := r.lib.Defs.Get(ctx, "shop", "a"); ok {
		t.Fatal("a was removed from the answer and must leave the till")
	}
	if b, ok, _ := r.lib.Defs.Get(ctx, "shop", "b"); !ok || b.Version != 2 {
		t.Fatalf("b = %+v %v", b, ok)
	}
}

// A cloud without the feed (404), an error or no network keeps the cache.
func TestFeed_FailureKeepsCache(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	d, _ := reportspec.DecodeDefinition(feedDef("kept", 1, "all"))
	if err := Ingest(ctx, r.lib.Defs, "shop", []reportspec.Definition{d}); err != nil {
		t.Fatal(err)
	}
	var hits int32
	for _, st := range []int{http.StatusNotFound, http.StatusForbidden, http.StatusInternalServerError} {
		srv := feedServer(t, st, nil, &hits)
		f := Feed{URL: srv.URL, Token: "tok", Client: srv.Client(), Defs: r.lib.Defs, Settings: data.NewSettingsRepo(r.d.DB)}
		_, _ = f.Sync(ctx)
	}
	f := Feed{URL: "http://127.0.0.1:1", Token: "tok", Client: http.DefaultClient, Defs: r.lib.Defs, Settings: data.NewSettingsRepo(r.d.DB)}
	if _, err := f.Sync(ctx); err == nil {
		t.Fatal("an unreachable cloud is an error for the log")
	}
	if _, ok, _ := r.lib.Defs.Get(ctx, "shop", "kept"); !ok {
		t.Fatal("the cache must survive a failed fetch")
	}
}

// Dark by default (ADR-0230 spirit): nothing is fetched unless the till's
// reports.cloud_feed setting is "on".
func TestFeed_OffByDefault(t *testing.T) {
	r := newRig(t)
	var hits int32
	srv := feedServer(t, http.StatusOK, FeedAnswer{}, &hits)
	settings := data.NewSettingsRepo(r.d.DB)
	f := Feed{URL: srv.URL, Token: "tok", Client: srv.Client(), Defs: r.lib.Defs, Settings: settings}
	if n, err := f.SyncIfEnabled(context.Background()); err != nil || n != 0 || hits != 0 {
		t.Fatalf("off: %d %v hits %d", n, err, hits)
	}
	_ = settings.Set(context.Background(), KeyCloudFeed, "on")
	if _, err := f.SyncIfEnabled(context.Background()); err != nil || hits != 1 {
		t.Fatalf("on: %v hits %d", err, hits)
	}
}
