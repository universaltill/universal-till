package keypull

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/directivekey"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pluginsecretapply"
)

const (
	stripeID  = "com.universaltill.payment-stripe"
	stripeKey = "stripe_secret_key"
	sumupID   = "com.universaltill.payment-sumup"
	sumupKey  = "sumup_api_key"
	testStore = "store-ext-1"
	// a made-up value, not a real key
	fakeValue = "rk_test_NOT_A_REAL_KEY_0001"
)

type row struct {
	ver    int64
	origin string
	value  string
}

// memSettings is the Settings + Local seam over a map.
type memSettings struct {
	mu   sync.Mutex
	rows map[string]*row
}

func (m *memSettings) k(p, k string) string { return p + "|" + k }
func (m *memSettings) LocalMeta(_ context.Context, p, k string) (int64, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.rows[m.k(p, k)]; r != nil {
		return r.ver, r.origin, nil
	}
	return 0, "", nil
}
func (m *memSettings) Save(_ context.Context, p string, ws []pluginsecretapply.Write, ver int64) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, w := range ws {
		var v string
		_ = json.Unmarshal([]byte(w.ValueJSON), &v)
		m.rows[m.k(p, w.Key)] = &row{ver: ver, origin: "cloud", value: v}
		out = append(out, w.Key)
	}
	return out, nil
}
func (m *memSettings) Value(_ context.Context, p, k string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.rows[m.k(p, k)]; r != nil && r.value != "" {
		return r.value, true, nil
	}
	return "", false, nil
}
func (m *memSettings) get(p, k string) *row {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.rows[m.k(p, k)]; r != nil {
		c := *r
		return &c
	}
	return nil
}

type env struct {
	t      *testing.T
	keys   *directivekey.Store
	set    *memSettings
	cloud  *httptest.Server
	handle func(w http.ResponseWriter, r *http.Request, body map[string]any)
	reqs   []string
	auth   []string
	now    time.Time
	c      *Client
	paid   bool
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, set: &memSettings{rows: map[string]*row{}}, now: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC), paid: true}
	e.keys = directivekey.NewAt(filepath.Join(t.TempDir(), "secrets", "directive-x25519.key"))
	if e.keys.Report() == nil {
		t.Fatal("no test keypair")
	}
	e.cloud = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		e.reqs = append(e.reqs, r.URL.Path)
		e.auth = append(e.auth, r.Header.Get("Authorization"))
		e.handle(w, r, body)
	}))
	t.Cleanup(e.cloud.Close)
	decl := pluginsecretapply.Declared{Installed: true, Settings: map[string]pluginsecretapply.Decl{
		stripeKey:             {Type: plugins.SettingTypeSecret, Scope: "global"},
		sumupKey:              {Type: plugins.SettingTypeSecret, Scope: "global"},
		"sumup_merchant_code": {Type: plugins.SettingTypeText, Scope: "global"},
	}}
	ap := &pluginsecretapply.Applier{Keys: e.keys, Settings: e.set, StoreID: func() string { return testStore },
		Manifest: pluginsecretapply.ManifestFunc(func(context.Context, string) (pluginsecretapply.Declared, error) { return decl, nil })}
	e.c = New(Config{
		Target:      func(context.Context) (string, string, bool) { return e.cloud.URL, "device-credential", true },
		Applier:     ap,
		Local:       e.set,
		Paid:        func(context.Context) bool { return e.paid },
		UploadOptIn: func(context.Context) bool { return false },
		Now:         func() time.Time { return e.now },
		// The installed plugins' declared secrets (pages derives them from
		// the verified manifests; core compiles in no list).
		Wanted: []Wanted{{PluginID: stripeID, SettingKey: stripeKey}, {PluginID: sumupID, SettingKey: sumupKey}},
	})
	return e
}

func (e *env) seal(pluginID, key, pullID string, ver int64, value string, aux map[string]string, baseVer int64) string {
	e.t.Helper()
	rep := e.keys.Report()
	pub, err := directivekey.ParsePublic(rep["kid"], rep["public_key"])
	if err != nil {
		e.t.Fatal(err)
	}
	pt, _ := json.Marshal(map[string]any{"v": 2, "kind": "secret", "op": "set", "ver": ver, "base_ver": baseVer, "value": value, "aux": aux})
	s, err := directivekey.SealTo(pub, pluginsecretapply.Info, strings.Join([]string{testStore, pullID, "set_plugin_secret", pluginID, key}, "\n"), pt)
	if err != nil {
		e.t.Fatal(err)
	}
	return s
}

func pullAnswer(items ...map[string]any) []byte {
	b, _ := json.Marshal(map[string]any{"data": map[string]any{"items": items}})
	return b
}

func TestPullAppliesAStripeKeyAsACloudWrite(t *testing.T) {
	e := newEnv(t)
	e.handle = func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		var items []map[string]any
		for _, it := range body["items"].([]any) {
			m := it.(map[string]any)
			if m["plugin_id"] == stripeID {
				items = append(items, map[string]any{"plugin_id": stripeID, "setting_key": stripeKey, "status": "set", "ver": 2, "pull_id": "pull-1",
					"secret_sealed": e.seal(stripeID, stripeKey, "pull-1", 2, fakeValue, nil, 0)})
			} else {
				items = append(items, map[string]any{"plugin_id": m["plugin_id"], "setting_key": m["setting_key"], "status": "not_set", "ver": 0})
			}
		}
		_, _ = w.Write(pullAnswer(items...))
	}
	e.c.Pull(context.Background(), TriggerStart)
	got := e.set.get(stripeID, stripeKey)
	if got == nil || got.value != fakeValue || got.ver != 2 || got.origin != "cloud" {
		t.Fatalf("stored = %+v", got)
	}
	if e.auth[0] != "Bearer device-credential" || e.reqs[0] != "/v1/stores/plugin-secrets/pull" {
		t.Fatalf("request = %v %v", e.reqs, e.auth)
	}
	if e.c.Status(stripeID, stripeKey) != StatusApplied || e.c.Status(sumupID, sumupKey) != StatusNotSet {
		t.Fatalf("chips = %q %q", e.c.Status(stripeID, stripeKey), e.c.Status(sumupID, sumupKey))
	}
}

func TestPullAppliesSumUpWithItsMerchantCode(t *testing.T) {
	e := newEnv(t)
	e.handle = func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		_, _ = w.Write(pullAnswer(map[string]any{"plugin_id": sumupID, "setting_key": sumupKey, "status": "set", "ver": 3, "pull_id": "p9",
			"secret_sealed": e.seal(sumupID, sumupKey, "p9", 3, "sup_sk_NOT_REAL", map[string]string{"sumup_merchant_code": "MABC1234"}, 0)}))
	}
	e.c.Pull(context.Background(), TriggerStart)
	if g := e.set.get(sumupID, sumupKey); g == nil || g.value != "sup_sk_NOT_REAL" || g.ver != 3 {
		t.Fatalf("key = %+v", g)
	}
	if g := e.set.get(sumupID, "sumup_merchant_code"); g == nil || g.value != "MABC1234" {
		t.Fatalf("merchant code = %+v", g)
	}
}

func TestPullASwappedBlobIsRefusedAndWritesNothing(t *testing.T) {
	e := newEnv(t)
	e.handle = func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		// sealed for another pull id: the AAD does not match
		_, _ = w.Write(pullAnswer(map[string]any{"plugin_id": stripeID, "setting_key": stripeKey, "status": "set", "ver": 2, "pull_id": "pull-A",
			"secret_sealed": e.seal(stripeID, stripeKey, "pull-B", 2, fakeValue, nil, 0)}))
	}
	e.c.Pull(context.Background(), TriggerStart)
	if e.set.get(stripeID, stripeKey) != nil || e.c.Status(stripeID, stripeKey) != StatusRefused {
		t.Fatalf("stored=%v chip=%q", e.set.get(stripeID, stripeKey), e.c.Status(stripeID, stripeKey))
	}
}

func TestPullRevokedClearsTheSetting(t *testing.T) {
	e := newEnv(t)
	e.set.rows[e.set.k(stripeID, stripeKey)] = &row{ver: 2, origin: "cloud", value: fakeValue}
	e.handle = func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		_, _ = w.Write(pullAnswer(map[string]any{"plugin_id": stripeID, "setting_key": stripeKey, "status": "revoked", "ver": 3}))
	}
	e.c.Pull(context.Background(), TriggerStart)
	if g := e.set.get(stripeID, stripeKey); g == nil || g.value != "" || g.ver != 3 {
		t.Fatalf("after revoke = %+v", g)
	}
	if e.c.Status(stripeID, stripeKey) != StatusRevoked {
		t.Fatalf("chip %q", e.c.Status(stripeID, stripeKey))
	}
}

func TestPullNoneAndNotSetChangeNothing(t *testing.T) {
	e := newEnv(t)
	e.set.rows[e.set.k(stripeID, stripeKey)] = &row{ver: 2, origin: "cloud", value: fakeValue}
	e.handle = func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		_, _ = w.Write(pullAnswer(
			map[string]any{"plugin_id": stripeID, "setting_key": stripeKey, "status": "none", "ver": 2},
			map[string]any{"plugin_id": sumupID, "setting_key": sumupKey, "status": "not_set", "ver": 0}))
	}
	e.c.Pull(context.Background(), TriggerStart)
	if g := e.set.get(stripeID, stripeKey); g.value != fakeValue || g.ver != 2 {
		t.Fatalf("changed: %+v", g)
	}
	if e.set.get(sumupID, sumupKey) != nil {
		t.Fatal("not_set wrote a row")
	}
	// have_ver of the held key travels as the till's own version
	if e.c.Status(stripeID, stripeKey) != StatusUpToDate {
		t.Fatalf("chip %q", e.c.Status(stripeID, stripeKey))
	}
}

func TestPullQuietNoOpOn404And402NoRetryStorm(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		chip   string
	}{{404, "not_enabled", StatusNotEnabled}, {402, "plan_required", StatusPlanRequired}} {
		e := newEnv(t)
		e.handle = func(w http.ResponseWriter, r *http.Request, body map[string]any) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(`{"error":{"code":"` + tc.code + `"}}`))
		}
		e.c.Pull(context.Background(), TriggerStart)
		e.now = e.now.Add(30 * time.Minute)
		e.c.Pull(context.Background(), TriggerDecline)
		e.c.Pull(context.Background(), TriggerCheckIn)
		if len(e.reqs) != 1 {
			t.Fatalf("%s: %d requests, want 1 (no retry storm)", tc.code, len(e.reqs))
		}
		if e.c.Status(stripeID, stripeKey) != tc.chip {
			t.Fatalf("%s chip = %q", tc.code, e.c.Status(stripeID, stripeKey))
		}
	}
}

func TestPullHonoursRetryAfterOn429(t *testing.T) {
	e := newEnv(t)
	e.handle = func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(429)
		_, _ = w.Write([]byte(`{"error":{"code":"rate_limited"}}`))
	}
	e.c.Pull(context.Background(), TriggerStart)
	e.now = e.now.Add(100 * time.Second)
	e.c.Pull(context.Background(), TriggerStart)
	if len(e.reqs) != 1 {
		t.Fatalf("asked again inside Retry-After: %d", len(e.reqs))
	}
	e.now = e.now.Add(30 * time.Second)
	e.c.Pull(context.Background(), TriggerStart)
	if len(e.reqs) != 2 {
		t.Fatalf("did not ask after Retry-After: %d", len(e.reqs))
	}
	if e.c.Status(stripeID, stripeKey) != StatusRateLimited {
		t.Fatalf("chip %q", e.c.Status(stripeID, stripeKey))
	}
}

func TestPullFreeShopNeverCallsTheCloud(t *testing.T) {
	e := newEnv(t)
	e.paid = false
	e.handle = func(http.ResponseWriter, *http.Request, map[string]any) { t.Fatal("called") }
	e.c.Pull(context.Background(), TriggerStart)
}

func TestPullThrottlesCheckInAndDeclineTriggers(t *testing.T) {
	e := newEnv(t)
	e.handle = func(w http.ResponseWriter, r *http.Request, body map[string]any) { _, _ = w.Write(pullAnswer()) }
	e.c.Pull(context.Background(), TriggerCheckIn)
	e.c.Pull(context.Background(), TriggerCheckIn)
	e.now = e.now.Add(time.Minute)
	e.c.Pull(context.Background(), TriggerDecline)
	if len(e.reqs) != 2 { // check-in once; the decline trigger has its own gap
		t.Fatalf("requests = %d", len(e.reqs))
	}
	e.c.Pull(context.Background(), TriggerDecline)
	if len(e.reqs) != 2 {
		t.Fatalf("decline not throttled: %d", len(e.reqs))
	}
}

func TestPullRefusesAnInsecureEndpoint(t *testing.T) {
	e := newEnv(t)
	e.c.cfg.Target = func(context.Context) (string, string, bool) { return "http://cloud.example.com", "cred", true }
	e.handle = func(http.ResponseWriter, *http.Request, map[string]any) { t.Fatal("called") }
	e.c.Pull(context.Background(), TriggerStart)
	if e.c.Status(stripeID, stripeKey) != StatusNotEnrolled {
		t.Fatalf("chip %q", e.c.Status(stripeID, stripeKey))
	}
}

func TestUploadSendsATypedKeyAndNeverEchoesIt(t *testing.T) {
	e := newEnv(t)
	e.set.rows[e.set.k(stripeID, stripeKey)] = &row{ver: 1, origin: "till", value: fakeValue}
	var sent map[string]any
	e.handle = func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		if strings.HasSuffix(r.URL.Path, "/pull") {
			// the till asks first (names only): the cloud is on and holds no key
			if strings.Contains(fmt.Sprint(body), fakeValue) {
				t.Error("the pull carried the key")
			}
			_, _ = w.Write(pullAnswer(map[string]any{"plugin_id": stripeID, "setting_key": stripeKey, "status": "not_set", "ver": 0}))
			return
		}
		sent = body
		_, _ = w.Write([]byte(`{"data":{"plugin_id":"` + stripeID + `","setting_key":"` + stripeKey + `","ver":2,"state":"waiting"}}`))
	}
	e.c.Upload(context.Background(), stripeID, stripeKey)
	if len(e.reqs) != 2 || e.reqs[1] != "/v1/stores/plugin-secrets/upload" || sent["value"] != fakeValue || sent["setting_key"] != stripeKey || sent["ver"] != float64(1) {
		t.Fatalf("upload = %v %v", e.reqs, sent)
	}
	if e.c.Status(stripeID, stripeKey) != StatusUploaded {
		t.Fatalf("chip %q", e.c.Status(stripeID, stripeKey))
	}
	if strings.Contains(e.c.Status(stripeID, stripeKey), fakeValue) {
		t.Fatal("value in chip")
	}
}

func TestUploadFreeShopNeedsTheOptIn(t *testing.T) {
	e := newEnv(t)
	e.paid = false
	e.set.rows[e.set.k(stripeID, stripeKey)] = &row{ver: 1, origin: "till", value: fakeValue}
	e.handle = func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		_, _ = w.Write([]byte(`{"data":{"ver":1,"state":"waiting"}}`))
	}
	e.c.Upload(context.Background(), stripeID, stripeKey)
	if len(e.reqs) != 0 {
		t.Fatal("a free shop uploaded without opting in")
	}
	e.c.cfg.UploadOptIn = func(context.Context) bool { return true }
	e.c.Upload(context.Background(), stripeID, stripeKey)
	if len(e.reqs) != 1 {
		t.Fatalf("opt-in did not upload: %d", len(e.reqs))
	}
}

func TestUploadSkipsACloudOriginKeyAndAStaleAnswerKeepsTheTillKey(t *testing.T) {
	e := newEnv(t)
	e.set.rows[e.set.k(stripeID, stripeKey)] = &row{ver: 4, origin: "cloud", value: fakeValue}
	e.handle = func(http.ResponseWriter, *http.Request, map[string]any) { t.Fatal("uploaded a cloud-origin key") }
	e.c.Upload(context.Background(), stripeID, stripeKey)

	e2 := newEnv(t)
	e2.set.rows[e2.set.k(stripeID, stripeKey)] = &row{ver: 1, origin: "till", value: fakeValue}
	e2.handle = func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		if strings.HasSuffix(r.URL.Path, "/pull") {
			_, _ = w.Write(pullAnswer(map[string]any{"plugin_id": stripeID, "setting_key": stripeKey, "status": "none", "ver": 4}))
			return
		}
		w.WriteHeader(409)
		_, _ = w.Write([]byte(`{"error":{"code":"stale_version"},"data":{"ver":4}}`))
	}
	e2.c.Upload(context.Background(), stripeID, stripeKey)
	if g := e2.set.get(stripeID, stripeKey); g.value != fakeValue || g.origin != "till" {
		t.Fatalf("till key touched: %+v", g)
	}
	if e2.c.Status(stripeID, stripeKey) != StatusNewerInCloud {
		t.Fatalf("chip %q", e2.c.Status(stripeID, stripeKey))
	}
}

func TestPullNotSetUploadsAKeyTypedBeforeTheCloudHadOne(t *testing.T) {
	e := newEnv(t)
	e.set.rows[e.set.k(stripeID, stripeKey)] = &row{ver: 1, origin: "till", value: fakeValue}
	e.handle = func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		if strings.HasSuffix(r.URL.Path, "/pull") {
			_, _ = w.Write(pullAnswer(map[string]any{"plugin_id": stripeID, "setting_key": stripeKey, "status": "not_set", "ver": 0}))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"ver":1,"state":"waiting"}}`))
	}
	e.c.Pull(context.Background(), TriggerStart)
	if len(e.reqs) != 2 || !strings.HasSuffix(e.reqs[1], "/upload") {
		t.Fatalf("requests = %v", e.reqs)
	}
}

func TestNoValueOrBlobInStatusOrLogsSurface(t *testing.T) {
	e := newEnv(t)
	e.handle = func(w http.ResponseWriter, r *http.Request, body map[string]any) {
		_, _ = w.Write(pullAnswer(map[string]any{"plugin_id": stripeID, "setting_key": stripeKey, "status": "set", "ver": 2, "pull_id": "p",
			"secret_sealed": e.seal(stripeID, stripeKey, "p", 2, fakeValue, nil, 0)}))
	}
	e.c.Pull(context.Background(), TriggerStart)
	for _, s := range e.c.Statuses() {
		if strings.Contains(s, fakeValue) || len(s) > 24 {
			t.Fatalf("status %q", s)
		}
	}
}

// Review 2026-12-13: the switch ships OFF until Legal signs (ADR-0258). While
// the cloud says not_enabled (or the plan is not paid there), a key typed on
// the till never leaves it: no request carries the value, not even one the
// cloud would refuse.
func TestUploadNeverSendsTheKeyWhileTheCloudIsOff(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{{404, "not_enabled"}, {402, "plan_required"}} {
		e := newEnv(t)
		e.set.rows[e.set.k(stripeID, stripeKey)] = &row{ver: 1, origin: "till", value: fakeValue}
		e.handle = func(w http.ResponseWriter, r *http.Request, body map[string]any) {
			if strings.Contains(fmt.Sprint(body), fakeValue) || strings.HasSuffix(r.URL.Path, "/upload") {
				t.Errorf("%s: the key left the till (%s)", tc.code, r.URL.Path)
			}
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(`{"error":{"code":"` + tc.code + `"}}`))
		}
		e.c.Upload(context.Background(), stripeID, stripeKey)
		e.c.Upload(context.Background(), stripeID, stripeKey)
		if len(e.reqs) != 1 || !strings.HasSuffix(e.reqs[0], "/pull") {
			t.Fatalf("%s: requests = %v, want one pull and no upload", tc.code, e.reqs)
		}
	}
}
