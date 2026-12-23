package reportlib

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	if _, ok, _ := storedDef(ctx, r.lib.Defs, "shop", "a"); ok {
		t.Fatal("a was removed from the answer and must leave the till")
	}
	if b, ok, _ := storedDef(ctx, r.lib.Defs, "shop", "b"); !ok || b.Version != 2 {
		t.Fatalf("b = %+v %v", b, ok)
	}
}

func keptRig(t *testing.T) rig {
	t.Helper()
	r := newRig(t)
	d, _ := reportspec.DecodeDefinition(feedDef("kept", 1, "all"))
	if err := Ingest(context.Background(), r.lib.Defs, "shop", []reportspec.Definition{d}); err != nil {
		t.Fatal(err)
	}
	return r
}

func assertKept(t *testing.T, r rig) {
	t.Helper()
	if _, ok, _ := storedDef(context.Background(), r.lib.Defs, "shop", "kept"); !ok {
		t.Fatal("the cache must survive")
	}
}

// 404: the cloud's dynamic_reports_enabled switch is off for this shop.
func TestFeed_404KeepsCache(t *testing.T) {
	r := keptRig(t)
	var hits int32
	srv := feedServer(t, http.StatusNotFound, nil, &hits)
	f := Feed{URL: srv.URL, Token: "tok", Client: srv.Client(), Defs: r.lib.Defs, Settings: data.NewSettingsRepo(r.d.DB)}
	if _, err := f.Sync(context.Background()); err != nil {
		t.Fatalf("404 is not an error: %v", err)
	}
	assertKept(t, r)
}

// 403 plan_required: a lapsed shop keeps its list (it shows Needs plan).
func TestFeed_403KeepsCache(t *testing.T) {
	r := keptRig(t)
	var hits int32
	srv := feedServer(t, http.StatusForbidden, nil, &hits)
	f := Feed{URL: srv.URL, Token: "tok", Client: srv.Client(), Defs: r.lib.Defs, Settings: data.NewSettingsRepo(r.d.DB)}
	if _, err := f.Sync(context.Background()); err != nil {
		t.Fatalf("403 is not an error: %v", err)
	}
	assertKept(t, r)
}

// A server error or no network keeps the cache too; it is an error for the log.
func TestFeed_FailureKeepsCache(t *testing.T) {
	r := keptRig(t)
	ctx := context.Background()
	var hits int32
	srv := feedServer(t, http.StatusInternalServerError, nil, &hits)
	f := Feed{URL: srv.URL, Token: "tok", Client: srv.Client(), Defs: r.lib.Defs, Settings: data.NewSettingsRepo(r.d.DB)}
	if _, err := f.Sync(ctx); err == nil {
		t.Fatal("a 500 is an error for the log")
	}
	f = Feed{URL: "http://127.0.0.1:1", Token: "tok", Client: http.DefaultClient, Defs: r.lib.Defs, Settings: data.NewSettingsRepo(r.d.DB)}
	if _, err := f.Sync(ctx); err == nil {
		t.Fatal("an unreachable cloud is an error for the log")
	}
	assertKept(t, r)
}

// ADR-0280 §3.3: no local switch; a successful answer (200 or 304) records
// when the reports were last brought up to date.
func TestFeed_RecordsLastSuccess(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	settings := data.NewSettingsRepo(r.d.DB)
	var hits int32
	srv := feedServer(t, http.StatusOK, FeedAnswer{}, &hits)
	f := Feed{URL: srv.URL, Token: "tok", Client: srv.Client(), Defs: r.lib.Defs, Settings: settings,
		Now: func() time.Time { return r.now }}
	if _, err := f.Sync(ctx); err != nil || hits != 1 {
		t.Fatalf("sync: %v hits %d", err, hits)
	}
	if v, _, _ := settings.Get(ctx, KeyFeedSyncedAt); v != r.now.UTC().Format(time.RFC3339) {
		t.Fatalf("synced at = %q", v)
	}
}

// fakeHost is the till's plugin installer as the feed sees it.
type fakeHost struct {
	installed map[string]string // plugin id -> version
	failOn    map[string]bool   // listing ids whose install fails
	installs  []string
	removed   []string
}

func (h *fakeHost) InstalledVersion(_ context.Context, pluginID string) (string, bool, error) {
	v, ok := h.installed[pluginID]
	return v, ok, nil
}

func (h *fakeHost) Install(_ context.Context, p FeedPlugin) error {
	h.installs = append(h.installs, p.ListingID+"@"+p.Version)
	if h.failOn[p.ListingID] {
		return errors.New("download failed")
	}
	h.installed[p.PluginID] = p.Version
	return nil
}

func (h *fakeHost) Uninstall(_ context.Context, pluginID string) error {
	h.removed = append(h.removed, pluginID)
	delete(h.installed, pluginID)
	return nil
}

func syncWith(t *testing.T, r rig, host *fakeHost, plugins []FeedPlugin) error {
	t.Helper()
	var hits int32
	srv := feedServer(t, http.StatusOK, FeedAnswer{Plugins: plugins}, &hits)
	settings := data.NewSettingsRepo(r.d.DB)
	_ = settings.Set(context.Background(), KeyFeedETag, "")
	f := Feed{URL: srv.URL, Token: "tok", Client: srv.Client(), Defs: r.lib.Defs, Settings: settings, Host: host}
	_, err := f.Sync(context.Background())
	return err
}

func TestFeed_AutoPlugins_Installs(t *testing.T) {
	r := newRig(t)
	host := &fakeHost{installed: map[string]string{}}
	var want []FeedPlugin
	for i := 0; i < 7; i++ {
		id := fmt.Sprintf("com.universaltill.report.r%d", i)
		want = append(want, FeedPlugin{ListingID: fmt.Sprintf("l%d", i), PluginID: id, Version: "1.0.0"})
	}
	if err := syncWith(t, r, host, want); err != nil {
		t.Fatal(err)
	}
	if len(host.installs) != 5 {
		t.Fatalf("installs per tick = %v, want at most 5", host.installs)
	}
	// The rest come on the next tick, even when the answer is a 304.
	var hits int32
	srv := feedServer(t, http.StatusOK, FeedAnswer{Plugins: want}, &hits)
	f := Feed{URL: srv.URL, Token: "tok", Client: srv.Client(), Defs: r.lib.Defs, Settings: data.NewSettingsRepo(r.d.DB), Host: host}
	if _, err := f.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Sync(context.Background()); err != nil { // 304
		t.Fatal(err)
	}
	if len(host.installed) != 7 || len(host.installs) != 7 {
		t.Fatalf("installed %v after three ticks (installs %v)", host.installed, host.installs)
	}
	// A new version is installed over the old one.
	want[0].Version = "1.1.0"
	if err := syncWith(t, r, host, want); err != nil {
		t.Fatal(err)
	}
	if host.installed[want[0].PluginID] != "1.1.0" {
		t.Fatalf("upgrade: %v", host.installed)
	}
}

func TestFeed_AutoPlugins_UninstallsDropped(t *testing.T) {
	r := newRig(t)
	host := &fakeHost{installed: map[string]string{}}
	a := FeedPlugin{ListingID: "la", PluginID: "com.universaltill.report.a", Version: "1.0.0"}
	b := FeedPlugin{ListingID: "lb", PluginID: "com.universaltill.report.b", Version: "1.0.0"}
	if err := syncWith(t, r, host, []FeedPlugin{a, b}); err != nil {
		t.Fatal(err)
	}
	if err := syncWith(t, r, host, []FeedPlugin{b}); err != nil {
		t.Fatal(err)
	}
	if len(host.removed) != 1 || host.removed[0] != a.PluginID {
		t.Fatalf("removed %v, want only %s", host.removed, a.PluginID)
	}
}

func TestFeed_AutoPlugins_LeavesShopInstalled(t *testing.T) {
	r := newRig(t)
	own := "com.universaltill.report.own"
	host := &fakeHost{installed: map[string]string{own: "0.9.0"}}
	p := FeedPlugin{ListingID: "lo", PluginID: own, Version: "1.0.0"}
	if err := syncWith(t, r, host, []FeedPlugin{p}); err != nil {
		t.Fatal(err)
	}
	if err := syncWith(t, r, host, nil); err != nil {
		t.Fatal(err)
	}
	if len(host.installs) != 0 || len(host.removed) != 0 || host.installed[own] != "0.9.0" {
		t.Fatalf("a plugin the shop installed itself was touched: installs %v removed %v", host.installs, host.removed)
	}
}

func TestFeed_AutoPlugins_FailureDoesNotFailTick(t *testing.T) {
	r := newRig(t)
	host := &fakeHost{installed: map[string]string{}, failOn: map[string]bool{"lbad": true}}
	bad := FeedPlugin{ListingID: "lbad", PluginID: "com.universaltill.report.bad", Version: "1.0.0"}
	good := FeedPlugin{ListingID: "lgood", PluginID: "com.universaltill.report.good", Version: "1.0.0"}
	if err := syncWith(t, r, host, []FeedPlugin{bad, good}); err != nil {
		t.Fatalf("a failed install must not fail the sync: %v", err)
	}
	if host.installed[good.PluginID] != "1.0.0" {
		t.Fatal("the other plugin is still installed")
	}
	host.failOn = nil
	if err := syncWith(t, r, host, []FeedPlugin{bad, good}); err != nil {
		t.Fatal(err)
	}
	if host.installed[bad.PluginID] != "1.0.0" {
		t.Fatal("a failed install is retried on the next tick")
	}
}

// The feed never names a plugin that is not a report plugin id (defence: a
// bad answer cannot make the till uninstall something else).
func TestFeed_AutoPlugins_RefusesBadIDs(t *testing.T) {
	r := newRig(t)
	host := &fakeHost{installed: map[string]string{}}
	if err := syncWith(t, r, host, []FeedPlugin{{ListingID: "", PluginID: "x", Version: "1.0.0"}, {ListingID: "l", PluginID: "../etc", Version: "1"}}); err != nil {
		t.Fatal(err)
	}
	if len(host.installs) != 0 {
		t.Fatalf("installs %v", host.installs)
	}
}

type replicaHost struct{ *fakeHost }

func (replicaHost) AutoInstallAllowed(context.Context) bool { return false }

// An additional till never installs from the feed (its main till's plugins
// reach it through the plugin sync).
func TestFeed_AutoPlugins_SkippedWhenHostSaysNo(t *testing.T) {
	r := newRig(t)
	inner := &fakeHost{installed: map[string]string{}}
	var hits int32
	srv := feedServer(t, http.StatusOK, FeedAnswer{Plugins: []FeedPlugin{{ListingID: "l", PluginID: "com.universaltill.report.a", Version: "1.0.0"}}}, &hits)
	f := Feed{URL: srv.URL, Token: "tok", Client: srv.Client(), Defs: r.lib.Defs, Settings: data.NewSettingsRepo(r.d.DB), Host: replicaHost{inner}}
	if _, err := f.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(inner.installs) != 0 {
		t.Fatalf("installs %v", inner.installs)
	}
}

// storedDef finds one stored definition (the repo lists; only tests look one up).
func storedDef(ctx context.Context, repo *data.ReportDefinitionsRepo, source, id string) (data.ReportDefinition, bool, error) {
	all, err := repo.List(ctx)
	for _, d := range all {
		if d.Source == source && d.ID == id {
			return d, true, err
		}
	}
	return data.ReportDefinition{}, false, err
}
