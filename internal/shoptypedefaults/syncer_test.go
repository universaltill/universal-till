package shoptypedefaults

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/settings"
)

type fakeCloud struct {
	mu       sync.Mutex
	status   int // fetch: when set, answered instead
	snapshot string
	posts    [][]ChangeRow
	postCode int // when set, answered for POST
	postBody string
	fetches  int
	n304     int
	seen     map[string]bool
}

func newCloud(t *testing.T) (*fakeCloud, *httptest.Server) {
	f := &fakeCloud{seen: map[string]bool{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/v1/stores/shop-type-defaults") && r.Method == http.MethodGet:
			f.fetches++
			if f.status != 0 {
				w.WriteHeader(f.status)
				_, _ = w.Write([]byte(`{"data":null,"error":{"code":"not_enabled","message":"x"}}`))
				return
			}
			etag := `"` + f.snapshot[:12] + `"`
			if r.Header.Get("If-None-Match") == etag {
				f.n304++
				w.WriteHeader(304)
				return
			}
			w.Header().Set("ETag", etag)
			_, _ = w.Write([]byte(`{"data":` + f.snapshot + `,"error":null}`))
		case strings.HasSuffix(r.URL.Path, "/v1/stores/setting-changes") && r.Method == http.MethodPost:
			if f.postCode != 0 {
				w.WriteHeader(f.postCode)
				_, _ = w.Write([]byte(f.postBody))
				return
			}
			var body struct {
				StoreID string      `json:"store_id"`
				Rows    []ChangeRow `json:"rows"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.StoreID != "store-1" {
				w.WriteHeader(400)
				return
			}
			f.posts = append(f.posts, body.Rows)
			acc, dup := 0, 0
			for _, row := range body.Rows {
				if f.seen[row.EntryID] {
					dup++
				} else {
					f.seen[row.EntryID] = true
					acc++
				}
			}
			_, _ = w.Write([]byte(`{"data":{"accepted":` + itoa(acc) + `,"duplicate":` + itoa(dup) + `,"expired":0},"error":null}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

const snapRetail = `{"version":"3f9a3f9a3f9a3f9a","types":[
 {"key":"retail","defaults":[
  {"kind":"seed","key":"sale.browsing_mode","value":"category_tabs","version":2},
  {"kind":"seed","key":"payment.default_method","value":"cash","version":1},
  {"kind":"menu","key":"/tables","value":"advanced","version":1}]},
 {"key":"made_up_type","defaults":[{"kind":"seed","key":"sale.browsing_mode","value":"strip_overflow","version":1}]}]}`

func rig(t *testing.T, srv *httptest.Server) (*Syncer, *settings.Store, *data.SettingsRepo) {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	st := settings.NewStore(d.DB)
	s := &Syncer{Store: st, Paid: func(context.Context) bool { return true },
		Conn: func() *Client {
			return &Client{HTTP: srv.Client(), Endpoint: srv.URL + "/api", StoreID: "store-1", Token: "tok"}
		}}
	return s, st, data.NewSettingsRepo(d.DB)
}

func TestPull_StoresWhitelistedSeedsRevalidatedAndUsesETag(t *testing.T) {
	f, srv := newCloud(t)
	f.snapshot = snapRetail
	s, st, repo := rig(t, srv)
	ctx := context.Background()
	_ = st.Set(ctx, data.ShopTypeKey, "retail")
	s.Step(ctx)
	got, _ := st.ShopTypeDefaults(ctx, "retail")
	if got["sale.browsing_mode"] != "category_tabs" {
		t.Fatalf("defaults = %v", got)
	}
	if _, ok := got["payment.default_method"]; ok {
		t.Fatal("a denied-family key from the cloud must be re-validated away")
	}
	if v, _, _ := repo.EffectiveValue(ctx, "sale.browsing_mode"); v != "category_tabs" {
		t.Fatalf("effective = %q", v)
	}
	if e, _, _ := st.Get(ctx, EtagKey); e == "" {
		t.Fatal("the ETag is stored")
	}
	// Not due yet: nothing is asked. Due again: a conditional GET answers 304.
	s.Step(ctx)
	if f.fetches != 1 {
		t.Fatalf("fetches = %d", f.fetches)
	}
	s.nextPull = time.Time{}
	s.Step(ctx)
	if f.fetches != 2 || f.n304 != 1 {
		t.Fatalf("fetches=%d 304s=%d, want a conditional GET answered 304", f.fetches, f.n304)
	}
}

func TestPull_ChangedDefaultReachesARunningShopOnlyWhereThereIsNoOwnOverride(t *testing.T) {
	f, srv := newCloud(t)
	s, st, _ := rig(t, srv)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// A running retail shop: type applied once (baseline), one setting overridden by the shop.
	must(st.SeedShopTypeDefaults(ctx))
	must(st.SetMany(ctx, map[string]string{
		data.ShopTypeKey:         "retail",
		"shop.template_applied":  `{"id":"retail","version":1,"seeded":{"sale.browsing_mode":"strip_overflow","sale.order_type_prompt":"off"},"at":"2026-12-01T00:00:00Z"}`,
		"sale.browsing_mode":     "strip_overflow",
		"sale.order_type_prompt": "off",
	}))
	must(st.Set(ctx, "sale.order_type_prompt", "top")) // the shop's own choice: becomes an override
	f.snapshot = `{"version":"aaaaaaaaaaaaaaaa","types":[{"key":"retail","defaults":[
	  {"kind":"seed","key":"sale.browsing_mode","value":"category_tabs","version":2},
	  {"kind":"seed","key":"sale.order_type_prompt","value":"at_pay","version":2}]}]}`
	s.Step(ctx)
	if v, _, _ := st.Get(ctx, "sale.browsing_mode"); v != "category_tabs" {
		t.Fatalf("no override: the new default reaches the running shop, got %q", v)
	}
	if v, _, _ := st.Get(ctx, "sale.order_type_prompt"); v != "top" {
		t.Fatalf("the shop's own override wins, got %q", v)
	}
	rows, _ := st.ChangeLogSince(ctx, time.Now().Add(-time.Hour), 50)
	found := false
	for _, r := range rows {
		if r.Key == "sale.browsing_mode" && r.NewValue == "category_tabs" && r.Origin == data.OriginAdmin {
			found = true
		}
	}
	if !found {
		t.Fatalf("the propagated change is in the history with origin admin: %+v", rows)
	}
	// It did not turn into an override (the baseline moved with it).
	if doc, _, _ := st.Get(ctx, "shop.overrides"); strings.Contains(doc, "sale.browsing_mode") {
		t.Fatalf("a propagated default must not become an override: %s", doc)
	}
}

func TestPull_FeatureOffIsQuiet_KeepsCacheAndBacksOffSixHours(t *testing.T) {
	f, srv := newCloud(t)
	s, st, _ := rig(t, srv)
	ctx := context.Background()
	_ = st.SeedShopTypeDefaults(ctx)
	f.status = http.StatusNotFound
	s.Step(ctx)
	if f.fetches != 1 || s.nextPull.Sub(time.Now()) < 5*time.Hour {
		t.Fatalf("404 not_enabled: one request and the next in ~6 h, got %v", s.nextPull.Sub(time.Now()))
	}
	if got, _ := st.ShopTypeDefaults(ctx, "service"); got["pos.allow_negative_inventory"] != "true" {
		t.Fatal("the code seed and the cache are untouched")
	}
	f.status = http.StatusServiceUnavailable
	s.nextPull = time.Time{}
	s.Step(ctx)
	if s.pullFails != 1 || s.nextPull.Sub(time.Now()) > 6*time.Minute {
		t.Fatalf("a 503 backs off from 5 min, got fails=%d wait=%v", s.pullFails, s.nextPull.Sub(time.Now()))
	}
}

func TestPush_PaidMainTillSendsHistoryOldestFirstIdempotentlyAndFreeShopsDoNot(t *testing.T) {
	f, srv := newCloud(t)
	s, st, _ := rig(t, srv)
	ctx := data.WithChange(context.Background(), data.ChangeContext{Source: data.ChangeSourceUser, ActorRole: "manager", ActorRef: "u-17"})
	if err := st.Set(ctx, "sale.browsing_mode", "category_tabs"); err != nil {
		t.Fatal(err)
	}
	if err := st.Set(ctx, "payment.default_method", "card"); err != nil { // redacted family
		t.Fatal(err)
	}
	// A free shop: nothing leaves the till.
	s.Paid = func(context.Context) bool { return false }
	s.Step(ctx)
	if len(f.posts) != 0 {
		t.Fatal("a free shop uploads nothing")
	}
	s.Paid = func(context.Context) bool { return true }
	s.Step(ctx)
	if len(f.posts) != 1 || len(f.posts[0]) < 2 {
		t.Fatalf("posts = %v", f.posts)
	}
	var plain, red *ChangeRow
	for i := range f.posts[0] {
		r := &f.posts[0][i]
		switch r.SettingKey {
		case "sale.browsing_mode":
			plain = r
		case "payment.default_method":
			red = r
		}
	}
	if plain == nil || plain.New != `"category_tabs"` || plain.Source != "till" || plain.Detail != "user" || plain.Actor != "manager" || plain.Redacted {
		t.Fatalf("plain row = %+v", plain)
	}
	if red == nil || !red.Redacted || red.New != "" || red.Old != "" {
		t.Fatalf("a private value is sent as 'changed' only: %+v", red)
	}
	// Sent rows are marked: the next step sends nothing; a re-run is idempotent anyway.
	s.nextPush = time.Time{}
	s.Step(ctx)
	if len(f.posts) != 1 {
		t.Fatalf("rows already sent are not sent again: %d posts", len(f.posts))
	}
	rows, _ := st.ChangeLogToUpload(ctx, time.Now(), 10)
	if len(rows) != 0 {
		t.Fatal("everything is marked sent")
	}
}

func TestPush_AnAdditionalTillNeverUploads_AndBackoffOn402And503(t *testing.T) {
	f, srv := newCloud(t)
	s, st, _ := rig(t, srv)
	ctx := data.WithChange(context.Background(), data.ChangeContext{Source: data.ChangeSourceUser, ActorRole: "manager"})
	_ = st.Set(ctx, "sale.browsing_mode", "category_tabs")
	f.postCode, f.postBody = 402, `{"data":null,"error":{"code":"subscription_inactive","message":"x"}}`
	s.Step(ctx)
	if w := s.nextPush.Sub(time.Now()); w < 50*time.Minute {
		t.Fatalf("402: no retry until the plan changes (~1 h), got %v", w)
	}
	rows, _ := st.ChangeLogToUpload(ctx, time.Now(), 10)
	if len(rows) == 0 {
		t.Fatal("a refused batch stays owed")
	}
	f.postCode, f.postBody = 503, `{"data":null,"error":{"code":"setting_changes_unavailable","message":"x"}}`
	s.nextPush = time.Time{}
	s.Step(ctx)
	if s.pushFails != 1 || s.nextPush.Sub(time.Now()) > 6*time.Minute {
		t.Fatalf("503 backs off from 5 min: fails=%d wait=%v", s.pushFails, s.nextPush.Sub(time.Now()))
	}
	// A replica (additional till: it has a primary url) never uploads.
	f.postCode = 0
	_ = st.Set(ctx, "sync.primary_url", "http://main.local:8080")
	s.nextPush = time.Time{}
	s.Step(ctx)
	if len(f.posts) != 0 {
		t.Fatal("only the main till uploads")
	}
}

func TestStep_NoCredentialOrBusyTillAsksNothing(t *testing.T) {
	f, srv := newCloud(t)
	f.snapshot = snapRetail
	s, _, _ := rig(t, srv)
	s.Idle = func() bool { return false }
	s.Step(context.Background())
	if f.fetches != 0 {
		t.Fatal("a busy till is not asked")
	}
	s.Idle = nil
	s.Conn = func() *Client { return nil }
	s.Step(context.Background())
	if f.fetches != 0 {
		t.Fatal("no credential, no request")
	}
}

// ut-docs#9076: an unedited cloud row (version 1, the copy of an earlier till's
// matrix) is not an admin's change, so it never moves a running shop: a new
// cafe keeps the value its own template gave it. A staff edit (version 2 up)
// still reaches it.
func TestPull_UneditedCloudSeedNeverMovesARunningShop(t *testing.T) {
	f, srv := newCloud(t)
	s, st, _ := rig(t, srv)
	ctx := context.Background()
	if err := st.SeedShopTypeDefaults(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.SetMany(ctx, map[string]string{
		data.ShopTypeKey:               "cafe",
		"shop.template_applied":        `{"id":"cafe","version":1,"seeded":{"pos.allow_negative_inventory":"true"},"at":"2026-12-01T00:00:00Z"}`,
		"pos.allow_negative_inventory": "true",
	}); err != nil {
		t.Fatal(err)
	}
	f.snapshot = `{"version":"aaaaaaaaaaaaaaaa","types":[{"key":"cafe","defaults":[{"kind":"seed","key":"pos.allow_negative_inventory","value":"false","version":1}]}]}`
	again := func() {
		t.Helper()
		_ = st.Set(ctx, EtagKey, "") // the fake's ETag is the same for every snapshot
		s.nextPull = time.Time{}
		s.Step(ctx)
	}
	again()
	if f.fetches != 1 {
		t.Fatalf("fetches = %d", f.fetches)
	}
	if v, _, _ := st.Get(ctx, "pos.allow_negative_inventory"); v != "true" {
		t.Fatalf("an unedited cloud seed moved a running cafe to %q", v)
	}
	f.snapshot = `{"version":"bbbbbbbbbbbbbbbb","types":[{"key":"cafe","defaults":[{"kind":"seed","key":"pos.allow_negative_inventory","value":"true","version":2}]}]}`
	again()
	f.snapshot = `{"version":"cccccccccccccccc","types":[{"key":"cafe","defaults":[{"kind":"seed","key":"pos.allow_negative_inventory","value":"false","version":3}]}]}`
	again()
	if v, _, _ := st.Get(ctx, "pos.allow_negative_inventory"); v != "false" {
		t.Fatalf("a staff edit did not reach the shop: %q", v)
	}
}

// ut-docs#9076: an existing cafe that never set the value is not switched when
// the cloud's row goes away or is corrected, whatever the row's version was.
func TestPull_RemovedOrCorrectedRowNeverSwitchesARunningShop(t *testing.T) {
	row := func(value, version string) string {
		return `{"kind":"seed","key":"pos.allow_negative_inventory","value":"` + value + `","version":` + version + `},`
	}
	snap := func(rows string) string {
		return `{"version":"aaaaaaaaaaaaaaaa","types":[{"key":"cafe","defaults":[` + rows + `{"kind":"seed","key":"sale.browsing_mode","value":"strip_overflow","version":1}]}]}`
	}
	for name, pulls := range map[string][]string{
		"unedited row removed":          {row("false", "1"), ""},
		"edited row removed":            {row("false", "2"), ""},
		"removed, then added again":     {row("false", "2"), "", row("true", "1")},
		"unedited row corrected":        {row("false", "1"), row("true", "1")},
		"first edit to the built-in":    {row("false", "1"), row("true", "2")},
		"no row at all, then a v1 true": {"", row("true", "1")},
	} {
		t.Run(name, func(t *testing.T) {
			f, srv := newCloud(t)
			s, st, _ := rig(t, srv)
			ctx := context.Background()
			if err := st.SetMany(ctx, map[string]string{
				data.ShopTypeKey:        "cafe",
				"shop.template_applied": `{"id":"cafe","version":1,"seeded":{"sale.browsing_mode":"strip_overflow"},"at":"2026-12-01T00:00:00Z"}`,
				"sale.browsing_mode":    "strip_overflow",
			}); err != nil {
				t.Fatal(err)
			}
			for i, r := range pulls {
				if err := st.SeedShopTypeDefaults(ctx); err != nil { // a boot in between
					t.Fatal(err)
				}
				f.snapshot = snap(r)
				_ = st.Set(ctx, EtagKey, "") // the fake's ETag is the same for every snapshot
				s.nextPull = time.Time{}
				s.Step(ctx)
				if f.fetches != i+1 {
					t.Fatalf("fetches = %d", f.fetches)
				}
				if v, _, _ := st.Get(ctx, "pos.allow_negative_inventory"); v == "true" {
					t.Fatalf("pull %d switched an existing cafe on", i+1)
				}
			}
		})
	}
}
