package enroll

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/logging"
)

// ut-docs#2730: before the fix the admin sync copied the main till's
// marketplace identity onto every replica, so every till heartbeat as the
// main till's device with the main till's token. These tests pin the
// replica's own-identity lifecycle.

const (
	mainDeviceID = "till-7547e9b4-main"
	pinnedKey    = "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd"
)

// seedCopiedReplica seeds kv the way a pre-fix replica looks after admin
// sync: the MAIN till's device id + registration marker + store token, and
// no own-identity marker.
func seedCopiedReplica(kv *fakeKV, primaryURL string) {
	for k, v := range map[string]string{
		"sync.primary_url":  primaryURL,
		"sync.bearer":       "replica-bearer",
		"sync.till_id":      "till-row-2",
		"sync.till_name":    "Back office",
		keyDeviceID:         mainDeviceID,
		keyDeviceRegistered: mainDeviceID,
		keyStoreID:          "store-abc",
		keyMerchantID:       "store-abc",
		keyToken:            "store-token",
		keyEnrolledAt:       "2026-09-03T17:16:22Z",
		keyPublicKey:        pinnedKey,
	} {
		_ = kv.Set(context.Background(), k, v)
	}
}

func fastRetries(t *testing.T) {
	t.Helper()
	oldDelays, oldInterval := replicaRetryDelays, vouchInterval
	replicaRetryDelays = []time.Duration{5 * time.Millisecond, 10 * time.Millisecond}
	vouchInterval = time.Hour
	t.Cleanup(func() { replicaRetryDelays, vouchInterval = oldDelays, oldInterval })
}

// fakePrimary serves POST /api/sync/cloud-device like a fixed main till.
// The first `fail` answers are failCode. leakToken makes it misbehave by
// adding a token to its answer (a buggy or hostile main till).
type fakePrimary struct {
	srv       *httptest.Server
	calls     atomic.Int32
	fail      int32
	failCode  int
	failBody  string // written with failCode; empty = no body
	leakToken bool
	// entitlement, when set, rides in the answer as the main till's
	// cached entitlement (ut-docs#2792).
	entitlement map[string]any
	// redeemCode, when set, rides in the answer as the cloud's one-time
	// redeem code for the replica (ADR-0116 D3).
	redeemCode string
	lastReqMu  sync.Mutex
	lastReq    map[string]string
}

func newFakePrimary(t *testing.T, fail int32, failCode int) *fakePrimary {
	t.Helper()
	p := &fakePrimary{fail: fail, failCode: failCode}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/sync/cloud-device", func(w http.ResponseWriter, r *http.Request) {
		n := p.calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer replica-bearer" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if n <= p.fail {
			w.WriteHeader(p.failCode)
			_, _ = w.Write([]byte(p.failBody))
			return
		}
		var req map[string]string
		_ = json.NewDecoder(r.Body).Decode(&req)
		p.lastReqMu.Lock()
		p.lastReq = req
		p.lastReqMu.Unlock()
		data := map[string]any{"store_id": "store-abc", "device_id": req["device_id"]}
		if p.leakToken {
			data["token"] = "leaked-store-token"
			data["merchant_token"] = "leaked-store-token"
		}
		if p.entitlement != nil {
			data["entitlement"] = p.entitlement
		}
		if p.redeemCode != "" {
			data["redeem_code"] = p.redeemCode
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	})
	p.srv = httptest.NewServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

// A replica carrying the main till's device id mints its own at boot,
// drops the copied registration markers, and records whose identity it is.
func TestInitReplicaWithCopiedIdentityMintsOwnDevice(t *testing.T) {
	resetState()
	kv := newFakeKV()
	seedCopiedReplica(kv, "http://127.0.0.1:1") // nothing listens: offline main till
	cfg := &config.Config{}                     // no marketplace endpoint: no network at all
	logging.ResetRecent()

	initForTest(t, cfg, kv)

	// ut-docs#2798: a successful self-repair is not a problem — it must not
	// reach the heartbeat's Problems ring (my.'s "Attention needed").
	for _, p := range logging.Recent() {
		if strings.Contains(p.Msg, "carried another till's cloud device identity") {
			t.Fatalf("self-repair logged as a problem: %+v", p)
		}
	}

	got := kv.get(keyDeviceID)
	if got == mainDeviceID || !strings.HasPrefix(got, "till-") {
		t.Fatalf("device_id = %q, want a freshly minted till-* distinct from the main till's", got)
	}
	if CurrentStatus().DeviceID != got || cfg.Marketplace.DeviceID != got {
		t.Fatalf("live device id not the repaired one: status=%q cfg=%q want %q", CurrentStatus().DeviceID, cfg.Marketplace.DeviceID, got)
	}
	if kv.get(keyDeviceTillID) != "till-row-2" {
		t.Fatalf("device_till_id = %q, want the replica's own sync.till_id", kv.get(keyDeviceTillID))
	}
	if kv.get(keyDeviceRegistered) != "" || kv.get(keyEnrolledAt) != "" {
		t.Fatalf("copied registration markers survived: registered=%q enrolled_at=%q", kv.get(keyDeviceRegistered), kv.get(keyEnrolledAt))
	}
	// A copy of the store token that already reached this replica stays
	// until the replica gets its own credential (redemption or rotation, see
	// replica.go's file comment): wiping it revokes nothing — the main
	// till's copy is the same credential — and would only cut this till off
	// the cloud.
	if kv.get(keyToken) != "store-token" {
		t.Fatalf("token=%q, want the legacy copy kept", kv.get(keyToken))
	}

	// Stable across restarts: the repair runs once.
	resetState()
	initForTest(t, &config.Config{}, kv)
	if again := kv.get(keyDeviceID); again != got {
		t.Fatalf("second boot re-minted the device id: %q -> %q", got, again)
	}
}

// The main till (no sync.primary_url) is never touched.
func TestInitMainTillIdentityUntouched(t *testing.T) {
	resetState()
	kv := newFakeKV()
	seedCopiedReplica(kv, "")
	initForTest(t, &config.Config{}, kv)
	if kv.get(keyDeviceID) != mainDeviceID || kv.get(keyDeviceRegistered) != mainDeviceID || kv.get(keyDeviceTillID) != "" {
		t.Fatalf("main till identity changed: id=%q registered=%q till=%q", kv.get(keyDeviceID), kv.get(keyDeviceRegistered), kv.get(keyDeviceTillID))
	}
}

// An operator-pinned device id (UT_MARKETPLACE_DEVICE_ID) is never replaced.
func TestInitReplicaExplicitDeviceIDNotRepaired(t *testing.T) {
	resetState()
	kv := newFakeKV()
	seedCopiedReplica(kv, "http://127.0.0.1:1")
	cfg := &config.Config{Marketplace: config.MarketplaceConfig{DeviceID: mainDeviceID}}
	initForTest(t, cfg, kv)
	if kv.get(keyDeviceID) != mainDeviceID {
		t.Fatalf("explicit device id replaced: %q", kv.get(keyDeviceID))
	}
}

// cloudRegisterCapture is a fake cloud serving /v1/stores/devices/register
// with the store token "store-token".
type cloudRegisterCapture struct {
	srv   *httptest.Server
	mu    sync.Mutex
	last  map[string]string
	calls atomic.Int32
}

func newFakeCloud(t *testing.T) *cloudRegisterCapture {
	t.Helper()
	c := &cloudRegisterCapture{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/stores/devices/register", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer store-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var req map[string]string
		_ = json.NewDecoder(r.Body).Decode(&req)
		c.mu.Lock()
		c.last = req
		c.mu.Unlock()
		c.calls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"device_count": 2}})
	})
	c.srv = httptest.NewServer(mux)
	t.Cleanup(c.srv.Close)
	return c
}

func (c *cloudRegisterCapture) lastReq() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.last
}

// The repaired replica asks the main till to vouch for its own device id;
// the main till's answer carries no credential and the replica's token
// state is untouched.
func TestReplicaIsVouchedForByMainTill(t *testing.T) {
	resetState()
	fastRetries(t)
	primary := newFakePrimary(t, 0, 0)
	kv := newFakeKV()
	seedCopiedReplica(kv, primary.srv.URL)
	cfg := &config.Config{Marketplace: config.MarketplaceConfig{EndpointURL: "http://127.0.0.1:1/api"}}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(func() { cancel(); wg.Wait() })

	Init(ctx, cfg, kv, &wg)

	own := kv.get(keyDeviceID)
	waitFor(t, "vouched registration", func() bool { return kv.get(keyDeviceRegistered) == own })
	primary.lastReqMu.Lock()
	sent := primary.lastReq
	primary.lastReqMu.Unlock()
	if sent["device_id"] != own || sent["version"] == "" {
		t.Fatalf("replica sent %v, want its own device id %q and its version", sent, own)
	}
	if _, has := sent["token"]; has {
		t.Fatal("replica sent a token to the main till")
	}
	if kv.get(keyToken) != "store-token" {
		t.Fatalf("token = %q, want the replica's token state untouched by a vouch", kv.get(keyToken))
	}
}

// Defence at the sink: even a main till that (buggy or hostile) puts a
// token in its answer never gets it persisted or made live on the replica.
func TestReplicaIgnoresTokenInVouchAnswer(t *testing.T) {
	resetState()
	fastRetries(t)
	primary := newFakePrimary(t, 0, 0)
	primary.leakToken = true
	kv := newFakeKV()
	for k, v := range map[string]string{
		"sync.primary_url": primary.srv.URL,
		"sync.bearer":      "replica-bearer",
		"sync.till_id":     "till-row-2",
		keyPublicKey:       pinnedKey,
	} {
		_ = kv.Set(context.Background(), k, v)
	}
	cfg := &config.Config{Marketplace: config.MarketplaceConfig{EndpointURL: "http://127.0.0.1:1/api"}}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(func() { cancel(); wg.Wait() })

	Init(ctx, cfg, kv, &wg)
	own := kv.get(keyDeviceID)
	waitFor(t, "vouched registration", func() bool { return kv.get(keyDeviceRegistered) == own })
	if tok := kv.get(keyToken); tok != "" {
		t.Fatalf("replica persisted a token from the main till: %q", tok)
	}
	if eff := Effective(cfg); eff.Marketplace.MerchantToken != "" {
		t.Fatalf("replica made a token from the main till live: %q", eff.Marketplace.MerchantToken)
	}
}

// Main till unreachable at boot: nothing panics, the till keeps working,
// and the vouch lands on a later retry.
func TestReplicaVouchRetriesWhileMainTillOffline(t *testing.T) {
	resetState()
	fastRetries(t)
	primary := newFakePrimary(t, 3, http.StatusServiceUnavailable)
	kv := newFakeKV()
	seedCopiedReplica(kv, primary.srv.URL)
	cfg := &config.Config{Marketplace: config.MarketplaceConfig{EndpointURL: "http://127.0.0.1:1/api"}}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(func() { cancel(); wg.Wait() })

	Init(ctx, cfg, kv, &wg)
	own := kv.get(keyDeviceID)
	waitFor(t, "vouch after retries", func() bool { return kv.get(keyDeviceRegistered) == own })
	if primary.calls.Load() < 4 {
		t.Fatalf("calls = %d, want ≥4 (3 failures then success)", primary.calls.Load())
	}
}

// Cancelling the context stops the loop even while the main till is down.
func TestReplicaVouchLoopStopsOnShutdown(t *testing.T) {
	resetState()
	fastRetries(t)
	kv := newFakeKV()
	seedCopiedReplica(kv, "http://127.0.0.1:1")
	cfg := &config.Config{Marketplace: config.MarketplaceConfig{EndpointURL: "http://127.0.0.1:1/api"}}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var wg sync.WaitGroup
	Init(ctx, cfg, kv, &wg)
	time.Sleep(30 * time.Millisecond)
	cancel()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("vouch loop did not exit on shutdown")
	}
}

// A pre-fix main till has no vouch endpoint (404, or 401 from its session
// middleware): a replica that already holds a (legacy) token registers its
// own device id under the store with it, so the cloud still sees two
// distinct devices.
func TestReplicaFallsBackToSelfRegistrationWithOldMainTill(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusUnauthorized} {
		t.Run(http.StatusText(code), func(t *testing.T) { testReplicaFallsBackWithOldMainTill(t, code) })
	}
}

func testReplicaFallsBackWithOldMainTill(t *testing.T, code int) {
	resetState()
	fastRetries(t)
	primary := newFakePrimary(t, 1000, code)
	cloud := newFakeCloud(t)
	kv := newFakeKV()
	seedCopiedReplica(kv, primary.srv.URL)
	cfg := &config.Config{Marketplace: config.MarketplaceConfig{EndpointURL: cloud.srv.URL + "/api"}}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(func() { cancel(); wg.Wait() })
	Init(ctx, cfg, kv, &wg)

	own := kv.get(keyDeviceID)
	waitFor(t, "self registration", func() bool { return kv.get(keyDeviceRegistered) == own })
	if got := cloud.lastReq(); got["device_id"] != own || got["till_id"] != "till-row-2" {
		t.Fatalf("cloud saw %v, want device %q for till till-row-2", got, own)
	}
}

// A replica never creates its own anonymous store: RegisterNow asks the
// main till to vouch instead of calling /stores/register.
func TestRegisterNowOnReplicaUsesMainTillNotAnonymousStore(t *testing.T) {
	resetState()
	fastRetries(t)
	srv, registerCalls := testMarketplace(t, 0)
	primary := newFakePrimary(t, 0, 0)
	kv := newFakeKV()
	for k, v := range map[string]string{
		"sync.primary_url": primary.srv.URL,
		"sync.bearer":      "replica-bearer",
		"sync.till_id":     "till-row-2",
		keyPublicKey:       pinnedKey,
	} {
		_ = kv.Set(context.Background(), k, v)
	}
	cfg := freshConfig(srv.URL)
	cfg.Marketplace.PublicKey = pinnedKey
	initForTest(t, &config.Config{}, kv) // identity only, no loop

	if _, err := RegisterNow(context.Background(), cfg, kv); err != nil {
		t.Fatalf("RegisterNow: %v", err)
	}
	if *registerCalls != 0 {
		t.Fatalf("replica created an anonymous store (%d /stores/register calls)", *registerCalls)
	}
	if own := kv.get(keyDeviceID); kv.get(keyDeviceRegistered) != own || primary.calls.Load() != 1 {
		t.Fatalf("device_registered=%q (own %q), main till asked %d times", kv.get(keyDeviceRegistered), own, primary.calls.Load())
	}
	if kv.get(keyToken) != "" {
		t.Fatalf("replica got a token: %q", kv.get(keyToken))
	}
}

// ut-docs#4272: the shop-name gate is for the anonymous store only. A
// replica with no shop name of its own (it joined a named main till) still
// asks its main till to vouch, and is never "awaiting a shop name".
func TestRegisterNowOnUnnamedReplicaStillAsksMainTill(t *testing.T) {
	resetState()
	fastRetries(t)
	srv, registerCalls := testMarketplace(t, 0)
	primary := newFakePrimary(t, 0, 0)
	kv := newFakeKV()
	for k, v := range map[string]string{
		"sync.primary_url":   primary.srv.URL,
		"sync.bearer":        "replica-bearer",
		"sync.till_id":       "till-row-2",
		keyPublicKey:         pinnedKey,
		StoreNameSettingsKey: "My Store",
	} {
		_ = kv.Set(context.Background(), k, v)
	}
	cfg := freshConfig(srv.URL)
	cfg.StoreName = "My Store"
	cfg.Marketplace.PublicKey = pinnedKey
	initForTest(t, &config.Config{}, kv) // identity only, no loop

	if AwaitingShopName(context.Background(), cfg, kv) {
		t.Fatal("AwaitingShopName = true on a replica")
	}
	if _, err := RegisterNow(context.Background(), cfg, kv); err != nil {
		t.Fatalf("RegisterNow: %v", err)
	}
	if *registerCalls != 0 {
		t.Fatalf("replica called /stores/register %d times", *registerCalls)
	}
	if primary.calls.Load() != 1 {
		t.Fatalf("main till asked %d times, want 1", primary.calls.Load())
	}
}

// --- main-till side: vouching for a replica ------------------------------

func mainTillCfg(endpoint string) *config.Config {
	return &config.Config{Marketplace: config.MarketplaceConfig{
		EndpointURL: endpoint + "/api", StoreID: "store-abc", MerchantToken: "store-token", DeviceID: mainDeviceID,
		PublicKey: pinnedKey, // no background signing-key loop
	}}
}

// ADR-0198 Amendment 2026-11-23 go-live precondition: the vouch carries the
// replica's TRUE role (from the main till's roster) as "role"; an empty or
// unknown role is omitted, never guessed.
func TestVouchForReplicaSendsTheReplicasTrueRole(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"additional", "additional"}, {"satellite", "satellite"}, {"kiosk", "kiosk"}, {"", ""}, {"admin", ""},
	} {
		resetState()
		cloud := newFakeCloud(t)
		cfg := mainTillCfg(cloud.srv.URL)
		kv := newFakeKV()
		_ = kv.Set(context.Background(), keyDeviceRegistered, mainDeviceID)
		initForTest(t, cfg, kv)
		if _, err := VouchForReplica(context.Background(), cfg, newFakeKV(), ReplicaRequest{TillID: "till-row-2", DeviceID: "till-replica", Role: tc.in}); err != nil {
			t.Fatalf("vouch %q: %v", tc.in, err)
		}
		got, has := cloud.lastReq()["role"]
		if tc.want == "" && has {
			t.Fatalf("role %q: sent role %v, want none", tc.in, got)
		}
		if tc.want != "" && got != tc.want {
			t.Fatalf("role %q: sent %v, want %q", tc.in, got, tc.want)
		}
	}
}

// The main till registers the replica's own device id (with the replica's
// name from the main till's records, its version and its sync till id)
// under the store with the store token it alone holds. What it returns has
// no credential in it at all.
func TestVouchForReplicaRegistersDeviceWithoutHandingOverToken(t *testing.T) {
	resetState()
	cloud := newFakeCloud(t)
	cfg := mainTillCfg(cloud.srv.URL)
	kv := newFakeKV()
	_ = kv.Set(context.Background(), keyDeviceRegistered, mainDeviceID) // no own-device registration racing the capture
	initForTest(t, cfg, kv)

	v, err := VouchForReplica(context.Background(), cfg, newNoticedKV(), ReplicaRequest{TillID: "till-row-2", DeviceID: "till-replica", DeviceName: "Back office", Version: "0.23.0"})
	if err != nil {
		t.Fatalf("vouch: %v", err)
	}
	if v.StoreID != "store-abc" || v.DeviceID != "till-replica" {
		t.Fatalf("vouch = %+v", v)
	}
	raw, _ := json.Marshal(v)
	if strings.Contains(string(raw), "store-token") {
		t.Fatalf("vouch answer carries the store token: %s", raw)
	}
	got := cloud.lastReq()
	if got["device_id"] != "till-replica" || got["device_name"] != "Back office" || got["version"] != "0.23.0" || got["till_id"] != "till-row-2" || got["store_id"] != "store-abc" {
		t.Fatalf("cloud register request = %v", got)
	}
	// The main till doesn't know the replica's platform; its own would be
	// wrong for the replica's row (ut-docs#4027).
	if p, has := got["platform"]; has {
		t.Fatalf("vouch sent platform %v for the replica", p)
	}
}

func TestVouchForReplicaRefusals(t *testing.T) {
	resetState()
	cloud := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(cloud.Close)

	// Not registered yet: nothing to vouch with.
	unreg := &config.Config{Marketplace: config.MarketplaceConfig{EndpointURL: cloud.URL + "/api"}}
	initForTest(t, unreg, newFakeKV())
	if _, err := VouchForReplica(context.Background(), unreg, newFakeKV(), ReplicaRequest{TillID: "t2", DeviceID: "till-x"}); !errors.Is(err, ErrNotRegistered) {
		t.Fatalf("unregistered main till: err = %v, want ErrNotRegistered", err)
	}

	resetState()
	cfg := mainTillCfg(cloud.URL)
	initForTest(t, cfg, newFakeKV())
	for _, req := range []ReplicaRequest{
		{TillID: "t2", DeviceID: mainDeviceID}, // a replica may not claim the main till's device
		{TillID: "t2", DeviceID: ""},
		{TillID: "", DeviceID: "till-x"},
		{TillID: "t2", DeviceID: strings.Repeat("x", 200)},
	} {
		if _, err := VouchForReplica(context.Background(), cfg, newFakeKV(), req); !errors.Is(err, ErrBadDeviceRequest) {
			t.Fatalf("request %+v: err = %v, want ErrBadDeviceRequest", req, err)
		}
	}
}

// ut-docs#2792: entitlement.* no longer rides the admin sync, and a
// post-#2730 replica has no store token to ask the cloud itself — so the
// main till relays its cache on the vouch answer and the replica stores it
// verbatim, the main till's last_confirmed_at included.
func TestReplicaWithoutTokenStoresMainTillsEntitlement(t *testing.T) {
	resetState()
	fastRetries(t)
	primary := newFakePrimary(t, 0, 0)
	primary.entitlement = map[string]any{
		"plan": "pro", "subscription_status": "active",
		"expires_at": "2026-12-31T00:00:00Z", "last_confirmed_at": "2026-09-20T10:00:00Z", // fixed-date:ok display-only expires_at (ADR-0060 §5), never compared to the clock
	}
	kv := newFakeKV()
	for k, v := range map[string]string{
		"sync.primary_url": primary.srv.URL,
		"sync.bearer":      "replica-bearer",
		"sync.till_id":     "till-row-2",
		keyPublicKey:       pinnedKey,
	} {
		_ = kv.Set(context.Background(), k, v)
	}
	cfg := &config.Config{Marketplace: config.MarketplaceConfig{EndpointURL: "http://127.0.0.1:1/api"}}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(func() { cancel(); wg.Wait() })

	Init(ctx, cfg, kv, &wg)
	waitFor(t, "relayed entitlement", func() bool { return kv.get("entitlement.last_confirmed_at") != "" })
	for k, want := range map[string]string{
		"entitlement.plan":                "pro",
		"entitlement.subscription_status": "active",
		"entitlement.expires_at":          "2026-12-31T00:00:00Z", // fixed-date:ok display-only expires_at (ADR-0060 §5), never compared to the clock
		"entitlement.last_confirmed_at":   "2026-09-20T10:00:00Z",
	} {
		if got := kv.get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}

// The relay's guards, driven directly so a wrong write can't hide behind
// loop timing: an invalid block and a relayed confirmation older than the
// one already held (e.g. the replica's own fresher check-in) keep the
// replica's cache.
func TestApplyRelayedEntitlementKeepsCache(t *testing.T) {
	valid := &entitlement.Cached{Plan: "pro", SubscriptionStatus: "active", LastConfirmedAt: "2026-09-20T10:00:00Z"}
	for name, c := range map[string]*entitlement.Cached{
		"invalid": {Plan: "platinum", SubscriptionStatus: "active", LastConfirmedAt: "2026-09-20T10:00:00Z"},
		"older":   {Plan: "pro", SubscriptionStatus: "active", LastConfirmedAt: "2026-09-19T10:00:00Z"},
	} {
		t.Run(name, func(t *testing.T) {
			kv := newFakeKV()
			_ = kv.Set(context.Background(), "entitlement.plan", "shop")
			_ = kv.Set(context.Background(), "entitlement.last_confirmed_at", "2026-09-19T12:00:00Z")
			applyRelayedEntitlement(context.Background(), kv, c)
			if got := kv.get("entitlement.plan"); got != "shop" {
				t.Fatalf("entitlement.plan = %q, want the replica's own cache kept", got)
			}
		})
	}
	// Control: a valid, newer block is applied.
	kv := newFakeKV()
	_ = kv.Set(context.Background(), "entitlement.last_confirmed_at", "2026-09-19T12:00:00Z")
	applyRelayedEntitlement(context.Background(), kv, valid)
	if kv.get("entitlement.plan") != "pro" || kv.get("entitlement.last_confirmed_at") != "2026-09-20T10:00:00Z" {
		t.Fatalf("a valid, newer relay was not applied: plan=%q confirmed=%q", kv.get("entitlement.plan"), kv.get("entitlement.last_confirmed_at"))
	}
}

// ut-docs#3990: a main till whose own shop the cloud refuses answers the
// replica 403 service_unavailable; the replica's RegisterNow error must say
// so (IsServiceRefused), not look like a network failure.
func TestRegisterNowOnReplicaCarriesMainTillsServiceRefusal(t *testing.T) {
	resetState()
	fastRetries(t)
	srv, _ := testMarketplace(t, 0)
	primary := newFakePrimary(t, 1, http.StatusForbidden)
	primary.failBody = `{"data":null,"error":"service_unavailable"}`
	kv := newFakeKV()
	for k, v := range map[string]string{
		"sync.primary_url": primary.srv.URL,
		"sync.bearer":      "replica-bearer",
		"sync.till_id":     "till-row-2",
		keyPublicKey:       pinnedKey,
	} {
		_ = kv.Set(context.Background(), k, v)
	}
	cfg := freshConfig(srv.URL)
	cfg.Marketplace.PublicKey = pinnedKey
	initForTest(t, &config.Config{}, kv)

	_, err := RegisterNow(context.Background(), cfg, kv)
	if !IsServiceRefused(err) {
		t.Fatalf("RegisterNow err = %v, want IsServiceRefused", err)
	}
}

// Any other main-till failure (here an older main till's 502) stays a
// generic error: only the explicit refusal code maps.
func TestRegisterNowOnReplicaOtherMainTillFailureIsNotRefusal(t *testing.T) {
	resetState()
	fastRetries(t)
	srv, _ := testMarketplace(t, 0)
	primary := newFakePrimary(t, 1, http.StatusBadGateway)
	primary.failBody = `{"data":null,"error":"cloud_unavailable"}`
	kv := newFakeKV()
	for k, v := range map[string]string{
		"sync.primary_url": primary.srv.URL,
		"sync.bearer":      "replica-bearer",
		keyPublicKey:       pinnedKey,
	} {
		_ = kv.Set(context.Background(), k, v)
	}
	cfg := freshConfig(srv.URL)
	cfg.Marketplace.PublicKey = pinnedKey
	initForTest(t, &config.Config{}, kv)

	_, err := RegisterNow(context.Background(), cfg, kv)
	if err == nil || IsServiceRefused(err) {
		t.Fatalf("RegisterNow err = %v, want a non-refusal error", err)
	}
}

// The main till's side: the cloud refusing its devices/register call is a
// typed refusal, so the LAN handler can relay it.
func TestVouchForReplicaReportsServiceRefusal(t *testing.T) {
	resetState()
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"data":null,"error":{"code":"service_unavailable","message":"not served"}}`))
	}))
	t.Cleanup(cloud.Close)
	initForTest(t, mainTillCfg(cloud.URL), newFakeKV())
	_, err := VouchForReplica(context.Background(), mainTillCfg(cloud.URL), newFakeKV(), ReplicaRequest{TillID: "till-row-2", DeviceID: "till-replica-1"})
	if !IsServiceRefused(err) {
		t.Fatalf("VouchForReplica err = %v, want IsServiceRefused", err)
	}
}

// ut-docs#3990: RegisterNow's two non-network failures are sentinels the
// Settings card can translate.
func TestRegisterNowNotConfiguredIsSentinel(t *testing.T) {
	resetState()
	_, err := RegisterNow(context.Background(), &config.Config{}, newFakeKV())
	if !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("err = %v, want ErrNotConfigured", err)
	}
}

func TestRegisterNowBusySlotIsSentinel(t *testing.T) {
	resetState()
	if !acquireAttempt(context.Background()) {
		t.Fatal("could not take the attempt slot")
	}
	defer releaseAttempt()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := RegisterNow(ctx, freshConfig("http://127.0.0.1:1"), newFakeKV())
	if !errors.Is(err, ErrAttemptBusy) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want ErrAttemptBusy wrapping DeadlineExceeded", err)
	}
}

// ut-docs#5162: a restored replica has no bearer until it joins again. That
// is a steady state, not a failure: the loop waits the longest delay and
// logs nothing.
func TestReplicaAttempt_UnpairedIsQuiet(t *testing.T) {
	logs := captureLog(t)
	kv := newFakeKV()
	_ = kv.Set(context.Background(), keySyncPrimaryURL, "http://192.168.1.5:8080") // bearer cleared by the restore check
	fastRetries(t)
	src := primarySource{kv: kv}
	wait, ok := replicaAttempt(context.Background(), config.MarketplaceConfig{}, kv, src, 0)
	if ok {
		t.Fatal("an unpaired replica cannot succeed")
	}
	if want := replicaRetryDelays[len(replicaRetryDelays)-1]; wait != want {
		t.Fatalf("wait = %v, want the longest backoff %v", wait, want)
	}
	if out := logs.String(); strings.Contains(out, "not a paired replica") || strings.Contains(out, "could not register") {
		t.Fatalf("an unpaired replica must not log each try:\n%s", out)
	}
}

// ut-docs#3532: the main till relays whether the store is claimed; the
// replica stores it so its chip and installs word a rejected credential
// the same way. A relay without the field leaves the replica's own value.
func TestReplicaStoresRelayedClaimed(t *testing.T) {
	resetState()
	fastRetries(t)
	primary := newFakePrimary(t, 0, 0)
	primary.entitlement = map[string]any{
		"plan": "local", "subscription_status": "none",
		"expires_at": "", "last_confirmed_at": "2026-09-20T10:00:00Z", "claimed": true, // fixed-date:ok relayed confirmation, only compared with another fixed value
	}
	kv := newFakeKV()
	for k, v := range map[string]string{
		"sync.primary_url": primary.srv.URL,
		"sync.bearer":      "replica-bearer",
		"sync.till_id":     "till-row-2",
		keyPublicKey:       pinnedKey,
	} {
		_ = kv.Set(context.Background(), k, v)
	}
	cfg := &config.Config{Marketplace: config.MarketplaceConfig{EndpointURL: "http://127.0.0.1:1/api"}}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(func() { cancel(); wg.Wait() })

	Init(ctx, cfg, kv, &wg)
	waitFor(t, "relayed entitlement", func() bool { return kv.get("entitlement.last_confirmed_at") != "" })
	if got := kv.get(entitlement.KeyStoreClaimed); got != "true" {
		t.Fatalf("entitlement.claimed = %q, want true", got)
	}
	if c, known := entitlement.StoreClaimed(context.Background(), kv); !known || !c {
		t.Fatalf("StoreClaimed on the replica = (%v, %v), want (true, true)", c, known)
	}
}

func TestRelayWithoutClaimedKeepsReplicaValue(t *testing.T) {
	kv := newFakeKV()
	_ = kv.Set(context.Background(), entitlement.KeyStoreClaimed, "true")
	_ = kv.Set(context.Background(), "entitlement.last_confirmed_at", "2026-09-19T12:00:00Z")                                                                  // fixed-date:ok compared only with another fixed value
	applyRelayedEntitlement(context.Background(), kv, &entitlement.Cached{Plan: "pro", SubscriptionStatus: "active", LastConfirmedAt: "2026-09-20T10:00:00Z"}) // fixed-date:ok compared only with another fixed value
	if kv.get("entitlement.plan") != "pro" {
		t.Fatal("control: the relay was not applied")
	}
	if got := kv.get(entitlement.KeyStoreClaimed); got != "true" {
		t.Fatalf("entitlement.claimed = %q, want the replica's own value kept", got)
	}
}

func TestOlderRelayedConfirmationDoesNotWriteClaimed(t *testing.T) {
	no := false
	kv := newFakeKV()
	_ = kv.Set(context.Background(), entitlement.KeyStoreClaimed, "true")
	_ = kv.Set(context.Background(), "entitlement.last_confirmed_at", "2026-09-19T12:00:00Z")                                                                                // fixed-date:ok compared only with another fixed value
	applyRelayedEntitlement(context.Background(), kv, &entitlement.Cached{Plan: "pro", SubscriptionStatus: "active", LastConfirmedAt: "2026-09-18T10:00:00Z", Claimed: &no}) // fixed-date:ok compared only with another fixed value
	if got := kv.get(entitlement.KeyStoreClaimed); got != "true" {
		t.Fatalf("entitlement.claimed = %q, an older relay must not overwrite it", got)
	}
}

// ut-docs#4238: a replica's tracking QR works only when its MAIN till hands
// the token on to the cloud, so the main till's own word decides, also when
// the replica's cache is fresher (it holds its own store token), and an older
// main till, which says nothing, switches it off.
func TestRelayedOrderTrackingPageFollowsTheMainTill(t *testing.T) {
	ctx := context.Background()
	kv := newFakeKV()
	_ = kv.Set(ctx, "entitlement.last_confirmed_at", "2026-09-19T12:00:00Z") // fixed-date:ok compared only with another fixed value
	relay := func(page bool) *entitlement.Cached {
		return &entitlement.Cached{Plan: "shop", SubscriptionStatus: "active", LastConfirmedAt: "2026-09-18T10:00:00Z", OrderTrackingPage: page} // fixed-date:ok compared only with another fixed value
	}
	applyRelayedEntitlement(ctx, kv, relay(true))
	if !entitlement.MainTillOrderTrackingPage(ctx, kv) {
		t.Fatal("the main till's order_tracking_page was not stored")
	}
	applyRelayedEntitlement(ctx, kv, relay(false))
	if entitlement.MainTillOrderTrackingPage(ctx, kv) {
		t.Fatal("a main till that stops vouching must switch the page off")
	}
}

// ut-docs#8924: the replica stores the main till's switch and test-shop value.
func TestApplyRelayedEntitlement_RealSigning(t *testing.T) {
	kv := newFakeKV()
	on, no := true, false
	applyRelayedEntitlement(context.Background(), kv, &entitlement.Cached{Plan: "local", SubscriptionStatus: "none", LastConfirmedAt: "2025-01-01T08:00:00Z", DEFiscalProduction: &on, TestShop: &no})
	if kv.get(entitlement.KeyDEFiscalProduction) != "true" || kv.get(entitlement.KeyTestShop) != "false" {
		t.Fatalf("stored %q / %q", kv.get(entitlement.KeyDEFiscalProduction), kv.get(entitlement.KeyTestShop))
	}
}
