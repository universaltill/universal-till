package enroll

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
)

// fakeKV is an in-memory Settings implementation.
type fakeKV struct {
	mu sync.Mutex
	m  map[string]string
}

func newFakeKV() *fakeKV { return &fakeKV{m: map[string]string{}} }

func (f *fakeKV) Get(_ context.Context, key string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.m[key]
	return v, ok, nil
}

func (f *fakeKV) Set(_ context.Context, key, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.m[key] = value
	return nil
}

// GetOrCreate mirrors data.SettingsRepo.GetOrCreate: the stored value if
// present, else defaultValue stored and returned.
func (f *fakeKV) GetOrCreate(_ context.Context, key, defaultValue string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if v, ok := f.m[key]; ok {
		return v, nil
	}
	f.m[key] = defaultValue
	return defaultValue, nil
}

func (f *fakeKV) get(key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.m[key]
}

// resetState clears the package-level identity between tests.
//
// Deliberately does NOT touch attemptSem. A drain here looks like harmless
// cleanup but isn't: a test's background loop goroutine can still be
// running — holding attemptSem mid critical-section — when resetState runs
// (e.g. from a cleanup registered before the loop's own cancel+wait).
// A non-blocking receive can't tell "stale token left behind" from
// "another goroutine's live token"; it drains either one. Stealing a live
// token lets a second goroutine wrongly believe it has exclusive access
// while the first is still running, and when the first later calls
// releaseAttempt, it drains the SECOND goroutine's token instead of
// releasing its own — leaving that goroutine's own release permanently
// blocked on an empty channel. (Found the hard way: this drain shipped
// once, in the ut-docs#1298 fix, and produced exactly that hang under
// `go test -race -count=5`.) acquireAttempt/releaseAttempt are always
// correctly paired in production code, so there is nothing for a resetState
// drain to legitimately clean up.
func resetState() {
	mu.Lock()
	cur = identity{}
	storeIDExplicit = false
	explicitConfigured = false
	displayStoreID = ""
	tokenExplicit = false
	deviceIDExplicit = false
	identityReplaced = false
	vouchedDevice = ""
	mu.Unlock()
	envPinWarned.Store(false)
	redeemPinWarned.Store(false)
	unsavedToken.Store(false)
	signingKeyHits.Store(0)
	resetApprovalReport()
	resetMoves()
}

// signingKeyHits counts testMarketplace's signing-key requests, so a test
// can prove a boot makes none (ADR-0148 audit item 3, ut-docs#3625).
var signingKeyHits atomic.Int32

// testMarketplace serves the register + signing-key endpoints the way the real
// marketplace mounts them: register under the /api base, signing-key on the
// sibling /ui path.
func testMarketplace(t *testing.T, failures int) (*httptest.Server, *int) {
	t.Helper()
	calls := new(int)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/stores/register", func(w http.ResponseWriter, r *http.Request) {
		*calls++
		if *calls <= failures {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		// any: the body now nests approval_key (ut-docs#5127).
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		devID, _ := req["device_id"].(string)
		if devID == "" {
			http.Error(w, "device_id required", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{
			"store_id":    "store-abc",
			"merchant_id": "store-abc",
			"device_id":   devID,
			"token":       "tok-123",
		}})
	})
	mux.HandleFunc("/api/v1/stores/devices/register", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{}})
	})
	mux.HandleFunc("/ui/api/signing-key", func(w http.ResponseWriter, _ *http.Request) {
		signingKeyHits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{
			"algorithm":      "ed25519",
			"public_key_hex": strings.Repeat("ab", 32),
		}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, calls
}

// seedEnrolledStore persists a main till that has a store identity but whose
// own device is not yet registered under it — the one case Init still starts
// its background loop for (needDevice).
func seedEnrolledStore(t *testing.T, kv Settings) {
	t.Helper()
	for k, v := range map[string]string{
		keyDeviceID:   "till-existing",
		keyStoreID:    "store-old",
		keyMerchantID: "store-old",
		keyToken:      "tok-old",
		keyPublicKey:  strings.Repeat("cd", 32),
	} {
		if err := kv.Set(context.Background(), k, v); err != nil {
			t.Fatalf("seed %s: %v", k, err)
		}
	}
}

// initForTest runs Init with a context cancelled at test cleanup and waits
// for any background registration loop to exit, so no goroutine outlives
// its test (ut-docs#3021). Cleanup runs before any t.Cleanup registered
// earlier in the same test (e.g. an httptest.Server's own Close), since
// testing.T runs cleanups LIFO — so the loop is always stopped before
// resources it might still be using are torn down.
func initForTest(t *testing.T, cfg *config.Config, kv Settings) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	Init(ctx, cfg, kv, &wg)
	t.Cleanup(func() {
		cancel()
		wg.Wait()
	})
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func freshConfig(endpoint string) *config.Config {
	return &config.Config{
		StoreName: "Corner Shop",
		Marketplace: config.MarketplaceConfig{
			EndpointURL: endpoint + "/api",
			StoreID:     "Corner Shop", // config default: falls back to the store name
		},
	}
}

// Registration is LAZY (multi-store / paid cloud are the paid tier): a fresh
// till boot mints a device id but must NOT create a store or fetch the
// signing key (ADR-0148 audit item 3, ut-docs#3625); the first plugin
// download/install (EnsureRegistered) does.
func TestInitFreshTillDoesNotRegisterStore(t *testing.T) {
	resetState()
	srv, calls := testMarketplace(t, 0)
	kv := newFakeKV()
	cfg := freshConfig(srv.URL)

	initForTest(t, cfg, kv)
	allowLazyRegister(t, kv, "")

	deviceID := kv.get(keyDeviceID)
	if !strings.HasPrefix(deviceID, "till-") {
		t.Fatalf("device_id = %q, want generated till-*", deviceID)
	}
	if cfg.Marketplace.DeviceID != deviceID {
		t.Fatalf("cfg.DeviceID = %q, want %q", cfg.Marketplace.DeviceID, deviceID)
	}

	// Neither the store nor the signing key is fetched at boot.
	time.Sleep(50 * time.Millisecond)
	if n := signingKeyHits.Load(); n != 0 {
		t.Fatalf("signing key fetched %d times at boot; it must be lazy", n)
	}
	if kv.get(keyPublicKey) != "" {
		t.Fatal("signing key persisted at boot")
	}
	if *calls != 0 {
		t.Fatalf("register called %d times at boot; registration must be lazy", *calls)
	}
	if kv.get(keyStoreID) != "" || kv.get(keyToken) != "" {
		t.Fatalf("store identity persisted at boot: %q/%q", kv.get(keyStoreID), kv.get(keyToken))
	}
	if CurrentStatus().Registered {
		t.Fatal("fresh till reports registered")
	}

	// First marketplace interaction: EnsureRegistered enrols and the live
	// identity reaches request handlers without a restart.
	eff := EnsureRegistered(context.Background(), cfg, kv)
	if *calls != 1 {
		t.Fatalf("register calls = %d, want 1", *calls)
	}
	if got := kv.get(keyStoreID); got != "store-abc" {
		t.Fatalf("persisted store_id = %q", got)
	}
	if eff.Marketplace.ClientID != "store-abc" || eff.Marketplace.StoreID != "store-abc" {
		t.Fatalf("effective identity = %q/%q, want store-abc", eff.Marketplace.ClientID, eff.Marketplace.StoreID)
	}
	if eff.Marketplace.MerchantToken != "tok-123" {
		t.Fatalf("effective merchant token = %q", eff.Marketplace.MerchantToken)
	}

	// Once registered, EnsureRegistered is a read-only pass-through.
	_ = EnsureRegistered(context.Background(), cfg, kv)
	if *calls != 1 {
		t.Fatalf("register calls after re-ensure = %d, want 1", *calls)
	}
	// The shared config was not mutated after startup (race-free handlers).
	if cfg.Marketplace.ClientID != "" {
		t.Fatalf("shared cfg mutated post-startup: ClientID = %q", cfg.Marketplace.ClientID)
	}
}

// Every marketplace mint REPLACES the store's claim code, so a second button
// click used to silently invalidate the code the operator was reading off the
// screen. Repeat calls inside the reuse window must return the SAME code
// without another mint; after the window a fresh code is minted.
func TestClaimCodeReusedWithinWindow(t *testing.T) {
	resetState()
	claimCodeCache.Lock()
	claimCodeCache.storeID, claimCodeCache.info, claimCodeCache.until = "", ClaimInfo{}, time.Time{}
	claimCodeCache.Unlock()

	mints := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/stores/claim-code", func(w http.ResponseWriter, r *http.Request) {
		mints++
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{
			"code":       map[int]string{1: "AAAA-1111", 2: "BBBB-2222"}[mints],
			"expires_at": time.Now().UTC().Add(15 * time.Minute).Format(time.RFC3339),
			"claim_path": "/ui/claim?store=store-abc",
		}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	cfg := &config.Config{Marketplace: config.MarketplaceConfig{
		EndpointURL:   srv.URL + "/api",
		StoreID:       "store-abc",
		MerchantToken: "tok-123",
	}}

	first, err := ClaimCode(context.Background(), cfg)
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	second, err := ClaimCode(context.Background(), cfg)
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if mints != 1 || first.Code != "AAAA-1111" || second.Code != "AAAA-1111" {
		t.Fatalf("repeat click should reuse the code: mints=%d first=%q second=%q", mints, first.Code, second.Code)
	}
	if !strings.Contains(first.ClaimURL, "/ui/claim?store=store-abc") {
		t.Fatalf("claim url = %q", first.ClaimURL)
	}

	// Window elapsed → a fresh code is minted.
	claimCodeCache.Lock()
	claimCodeCache.until = time.Now().Add(-time.Second)
	claimCodeCache.Unlock()
	third, err := ClaimCode(context.Background(), cfg)
	if err != nil {
		t.Fatalf("third: %v", err)
	}
	if mints != 2 || third.Code != "BBBB-2222" {
		t.Fatalf("expired window should re-mint: mints=%d third=%q", mints, third.Code)
	}
}

func TestInitAlreadyEnrolledSkipsRegistration(t *testing.T) {
	resetState()
	srv, calls := testMarketplace(t, 0)
	kv := newFakeKV()
	seed := map[string]string{
		keyDeviceID:   "till-existing",
		keyStoreID:    "store-old",
		keyMerchantID: "store-old",
		keyToken:      "tok-old",
		keyPublicKey:  strings.Repeat("cd", 32),
	}
	for k, v := range seed {
		_ = kv.Set(context.Background(), k, v)
	}
	cfg := freshConfig(srv.URL)

	initForTest(t, cfg, kv)

	if cfg.Marketplace.ClientID != "store-old" || cfg.Marketplace.StoreID != "store-old" {
		t.Fatalf("cfg not filled from persisted enrolment: %q/%q", cfg.Marketplace.ClientID, cfg.Marketplace.StoreID)
	}
	if cfg.Marketplace.DeviceID != "till-existing" {
		t.Fatalf("cfg.DeviceID = %q", cfg.Marketplace.DeviceID)
	}
	time.Sleep(50 * time.Millisecond)
	if *calls != 0 {
		t.Fatalf("register called %d times for an already-enrolled till", *calls)
	}
}

func TestInitExplicitConfigWinsAndSkipsEnrolment(t *testing.T) {
	resetState()
	srv, calls := testMarketplace(t, 0)
	kv := newFakeKV()
	cfg := freshConfig(srv.URL)
	cfg.Marketplace.ClientID = "merchant-1"
	cfg.Marketplace.StoreID = "store-1"
	cfg.Marketplace.DeviceID = "pos-device-1"
	cfg.Marketplace.PublicKey = strings.Repeat("ef", 32)
	t.Setenv("UT_MARKETPLACE_STORE_ID", "store-1")

	initForTest(t, cfg, kv)

	time.Sleep(50 * time.Millisecond)
	if *calls != 0 {
		t.Fatalf("register called %d times despite explicit config", *calls)
	}
	eff := Effective(cfg)
	if eff.Marketplace.ClientID != "merchant-1" || eff.Marketplace.StoreID != "store-1" {
		t.Fatalf("explicit identity overridden: %q/%q", eff.Marketplace.ClientID, eff.Marketplace.StoreID)
	}
	// The explicit device_id is adopted as this till's persistent one.
	if got := kv.get(keyDeviceID); got != "pos-device-1" {
		t.Fatalf("persisted device_id = %q, want pos-device-1", got)
	}
}

// TestCurrentStatusRegisteredForEnvPinnedStoreAndTokenNoClientID is
// ut-docs#3637: a till with an env-pinned store id + token but no client
// id already has a usable cloud identity — the sync loop and the
// check-plan handler both resolve Effective(cfg) to a non-empty endpoint/
// store/token and tick — but CurrentStatus().Registered (Settings' chip
// and the check-plan button's gate) used to check only explicitConfigured
// (client id) or a KV-persisted identity, missing this case entirely.
// Pre-seeding keyDeviceRegistered as this device's own id keeps Init from
// kicking off a background device-registration attempt, so the assertion
// below is checking Init's synchronous identity bookkeeping, not a race
// against that goroutine.
func TestCurrentStatusRegisteredForEnvPinnedStoreAndTokenNoClientID(t *testing.T) {
	resetState()
	srv, calls := testMarketplace(t, 0)
	kv := newFakeKV()
	seed := map[string]string{
		keyDeviceID:         "till-fixed",
		keyDeviceRegistered: "till-fixed",
	}
	for k, v := range seed {
		_ = kv.Set(context.Background(), k, v)
	}
	cfg := freshConfig(srv.URL)
	cfg.Marketplace.StoreID = "store-env"
	cfg.Marketplace.MerchantToken = "token-env"
	cfg.Marketplace.PublicKey = strings.Repeat("ab", 32)
	t.Setenv("UT_MARKETPLACE_STORE_ID", "store-env")

	initForTest(t, cfg, kv)

	if !HasCredentials(cfg) {
		t.Fatalf("HasCredentials = false for an env-pinned store id + token")
	}
	if got := CurrentStatus(); !got.Registered {
		t.Fatalf("CurrentStatus() = %+v, want Registered true for an env-pinned store id + token with no client id", got)
	}
	time.Sleep(50 * time.Millisecond)
	if *calls != 0 {
		t.Fatalf("register called %d times for an already-device-registered, env-pinned till", *calls)
	}
}

// TestHasCredentialsRequiresEndpoint: an env-pinned store id + token with
// no marketplace endpoint at all is not a usable cloud identity whatever
// credentialsReady says — Effective never derives EndpointURL from
// anything but cfg, so HasCredentials must check it independently.
func TestHasCredentialsRequiresEndpoint(t *testing.T) {
	resetState()
	kv := newFakeKV()
	cfg := &config.Config{
		StoreName: "Corner Shop",
		Marketplace: config.MarketplaceConfig{
			StoreID:       "store-env",
			MerchantToken: "token-env",
			PublicKey:     strings.Repeat("ab", 32),
		},
	}
	t.Setenv("UT_MARKETPLACE_STORE_ID", "store-env")

	initForTest(t, cfg, kv)

	if HasCredentials(cfg) {
		t.Fatalf("HasCredentials = true with no marketplace endpoint configured")
	}
}

// TestCredentialsCompleteNeedsAllThree: the already-resolved form of
// HasCredentials — call sites that go on to use m's endpoint/store/token
// guard on that same m, so it must reject any one field missing.
func TestCredentialsCompleteNeedsAllThree(t *testing.T) {
	full := config.MarketplaceConfig{EndpointURL: "https://m.example", StoreID: "s", MerchantToken: "t"}
	if !CredentialsComplete(full) {
		t.Fatalf("CredentialsComplete(%+v) = false, want true", full)
	}
	for _, clear := range []func(*config.MarketplaceConfig){
		func(m *config.MarketplaceConfig) { m.EndpointURL = "" },
		func(m *config.MarketplaceConfig) { m.StoreID = "" },
		func(m *config.MarketplaceConfig) { m.MerchantToken = "" },
	} {
		m := full
		clear(&m)
		if CredentialsComplete(m) {
			t.Fatalf("CredentialsComplete(%+v) = true, want false", m)
		}
	}
}

// Lazy registration retries per interaction: a failed attempt leaves the till
// unregistered and the next EnsureRegistered tries again.
func TestEnsureRegisteredRetriesAcrossAttempts(t *testing.T) {
	resetState()
	srv, calls := testMarketplace(t, 2) // first two register calls fail
	kv := newFakeKV()
	cfg := freshConfig(srv.URL)
	initForTest(t, cfg, kv)
	allowLazyRegister(t, kv, "")

	for i := 1; i <= 3; i++ {
		eff := EnsureRegistered(context.Background(), cfg, kv)
		if i < 3 && eff.Marketplace.MerchantToken != "" {
			t.Fatalf("attempt %d: unexpectedly registered", i)
		}
		if i == 3 && eff.Marketplace.MerchantToken != "tok-123" {
			t.Fatalf("attempt 3: not registered, token = %q", eff.Marketplace.MerchantToken)
		}
	}
	if *calls != 3 {
		t.Fatalf("register calls = %d, want 3", *calls)
	}
}

func TestInitKeylessExplicitTillFetchesSigningKeyOnlyWhenAsked(t *testing.T) {
	resetState()
	srv, calls := testMarketplace(t, 0)
	kv := newFakeKV()
	cfg := freshConfig(srv.URL)
	cfg.Marketplace.ClientID = "merchant-1" // explicit merchant, but no public key

	initForTest(t, cfg, kv)

	time.Sleep(50 * time.Millisecond)
	if n := signingKeyHits.Load(); n != 0 {
		t.Fatalf("signing key fetched %d times at boot; it must be lazy", n)
	}

	// The first plugin action fetches it; later ones reuse it.
	for i := 0; i < 2; i++ {
		if eff := EnsureSigningKey(context.Background(), cfg, kv); eff.Marketplace.PublicKey != strings.Repeat("ab", 32) {
			t.Fatalf("call %d: effective public key = %q", i, eff.Marketplace.PublicKey)
		}
	}
	if n := signingKeyHits.Load(); n != 1 {
		t.Fatalf("signing-key requests = %d, want 1", n)
	}
	if kv.get(keyPublicKey) != strings.Repeat("ab", 32) {
		t.Fatal("lazily fetched key not persisted")
	}
	if *calls != 0 {
		t.Fatalf("register called %d times despite explicit merchant", *calls)
	}
}

// EnsureSigningKey never calls out when the key is already known (operator
// pinned or persisted) or when no marketplace is configured, and a failed
// fetch returns a keyless config instead of an error — the verifier then
// refuses marketplace bundles as it always did without a key.
func TestEnsureSigningKeyNoCallWhenKnownOrUnconfigured(t *testing.T) {
	resetState()
	srv, _ := testMarketplace(t, 0)
	kv := newFakeKV()

	pinned := freshConfig(srv.URL)
	pinned.Marketplace.PublicKey = strings.Repeat("ef", 32)
	if got := EnsureSigningKey(context.Background(), pinned, kv).Marketplace.PublicKey; got != strings.Repeat("ef", 32) {
		t.Fatalf("pinned key replaced: %q", got)
	}
	noEndpoint := &config.Config{}
	if got := EnsureSigningKey(context.Background(), noEndpoint, kv).Marketplace.PublicKey; got != "" {
		t.Fatalf("key without a marketplace: %q", got)
	}
	if n := signingKeyHits.Load(); n != 0 {
		t.Fatalf("signing-key requests = %d, want 0", n)
	}

	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	t.Cleanup(down.Close)
	if got := EnsureSigningKey(context.Background(), freshConfig(down.URL), kv).Marketplace.PublicKey; got != "" {
		t.Fatalf("key after a failed fetch: %q", got)
	}
}

// Init's background registration loop must be genuinely joinable: wg.Wait()
// must NOT return while the loop is still in flight (a missing wg.Add would
// let Wait return immediately, vacuously "passing" without ever tracking the
// goroutine), and MUST return promptly once ctx is cancelled (a missing
// wg.Done, or a goroutine that ignores cancellation, would hang it forever).
// Both directions matter: this is what lets a caller (app.Run, at shutdown)
// safely assume nothing this goroutine touches is still live once Wait
// returns. Uses a handler that blocks until the request's own context is
// cancelled, so the fetch is provably still in flight until then, and a
// channel the handler closes on entry so the test knows the goroutine has
// genuinely reached the blocked call before asserting anything.
func TestInit_BackgroundLoopJoinsOnCancel(t *testing.T) {
	resetState()
	reqReceived := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/stores/devices/register", func(w http.ResponseWriter, r *http.Request) {
		// Drain the POST body first: net/http only watches for a client
		// disconnect (cancelling r.Context) once the body has been read.
		_, _ = io.Copy(io.Discard, r.Body)
		close(reqReceived)
		<-r.Context().Done() // never respond on its own — only ctx cancel ends this
	})
	srv := httptest.NewServer(mux)
	// CloseClientConnections before Close: the handler goroutine above is
	// parked on <-r.Context().Done(), which only fires once the underlying
	// connection is force-closed — without this, a FAILING run of this test
	// (e.g. the join regressing) leaves that handler blocked until the
	// client's own timeout, and srv.Close alone waits it out (~15s stall
	// before reporting the actual failure).
	t.Cleanup(srv.Close)
	t.Cleanup(srv.CloseClientConnections)

	kv := newFakeKV()
	seedEnrolledStore(t, kv)
	cfg := freshConfig(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var wg sync.WaitGroup

	Init(ctx, cfg, kv, &wg)

	select {
	case <-reqReceived:
	case <-time.After(2 * time.Second):
		t.Fatal("background loop never reached the device-register request")
	}

	waitDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(waitDone)
	}()

	// The request is still blocked server-side — wg.Wait() must NOT be done yet.
	select {
	case <-waitDone:
		t.Fatal("wg.Wait() returned while the background loop was still in flight — goroutine not tracked")
	case <-time.After(150 * time.Millisecond):
	}

	cancel()
	select {
	case <-waitDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Init's background loop did not exit within 2s of ctx cancel")
	}
}

// regionForCountry derives the region auto-sent at store registration from
// the shop's chosen country (store.country, ADR-0026 setup wizard). Only an
// exact ISO-3166 alpha-2 "DE" (case-insensitive, trimmed) maps to a region;
// everything else — including a 3-letter code, empty/garbage input, and
// unicode — sends none, with no panic. This is the fix for the first
// attempt's regionForLocale bug, which wrongly base-language-matched
// "de-AT"/"de-CH" too: a country code has no such ambiguity, and "DEU" must
// NOT match "DE".
func TestRegionForCountry(t *testing.T) {
	cases := []struct {
		country string
		want    string
	}{
		{"DE", "de"},
		{"de", "de"},   // case-insensitive
		{" DE ", "de"}, // trimmed
		{"GB", ""},
		{"", ""},
		{"DEU", ""}, // exact 2-letter code only, not a base/3-letter match
		{"---", ""}, // garbage input must not panic
		{"ドイツ", ""}, // unicode input must not panic
	}
	for _, c := range cases {
		if got := regionForCountry(c.country); got != c.want {
			t.Errorf("regionForCountry(%q) = %q, want %q", c.country, got, c.want)
		}
	}
}

// registerTestServer stands up a /v1/stores/register endpoint that captures
// the POSTed body and always succeeds, for the payload-assertion tests below.
func registerTestServer(t *testing.T, gotBody *map[string]any) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/stores/register", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(gotBody)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{
			"store_id": "store-abc", "merchant_id": "store-abc", "token": "tok-123",
		}})
	})
	mux.HandleFunc("/ui/api/signing-key", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{
			"algorithm": "ed25519", "public_key_hex": strings.Repeat("ab", 32),
		}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// register() must include "region":"de" in the POSTed payload when the
// shop's chosen country (settings key StoreCountrySettingsKey) is Germany,
// and must send byte-for-byte the same payload as before (no region key at
// all) for a non-German or unset country — this is a new field appearing
// only for a country that maps to a region, never a behavioural change for
// anyone else.
func TestRegisterSendsRegionForGermanCountry(t *testing.T) {
	resetState()
	var gotBody map[string]any
	srv := registerTestServer(t, &gotBody)

	kv := newFakeKV()
	if err := kv.Set(context.Background(), StoreCountrySettingsKey, "DE"); err != nil {
		t.Fatalf("seed country: %v", err)
	}
	m := config.MarketplaceConfig{EndpointURL: srv.URL + "/api"}
	if err := register(context.Background(), m, "Corner Shop", kv, ""); err != nil {
		t.Fatalf("register: %v", err)
	}
	if _, ok := gotBody["region"]; !ok {
		t.Fatalf("payload missing region for DE country: %#v", gotBody)
	}
	if got := gotBody["region"]; got != "de" {
		t.Fatalf("region = %v, want \"de\"", got)
	}
}

// The shop's country is also sent as an ISO 3166-1 alpha-2 "country" so the
// cloud can refuse enrolment for countries it does not serve (ut-docs#3849).
func TestRegisterSendsCountryNormalised(t *testing.T) {
	cases := []struct {
		name, seed, wantCountry, wantRegion string
	}{
		{"lowercase gb", "gb", "GB", ""},
		{"padded de", " de ", "DE", "de"},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			resetState()
			var gotBody map[string]any
			srv := registerTestServer(t, &gotBody)
			kv := newFakeKV()
			if err := kv.Set(context.Background(), StoreCountrySettingsKey, c.seed); err != nil {
				t.Fatalf("seed country: %v", err)
			}
			m := config.MarketplaceConfig{EndpointURL: srv.URL + "/api"}
			if err := register(context.Background(), m, "Corner Shop", kv, ""); err != nil {
				t.Fatalf("register: %v", err)
			}
			if got := gotBody["country"]; got != c.wantCountry {
				t.Fatalf("country = %v, want %q (payload %#v)", got, c.wantCountry, gotBody)
			}
			if c.wantRegion == "" {
				if _, ok := gotBody["region"]; ok {
					t.Fatalf("unexpected region: %#v", gotBody)
				}
			} else if got := gotBody["region"]; got != c.wantRegion {
				t.Fatalf("region = %v, want %q", got, c.wantRegion)
			}
		})
	}
}

func TestRegisterOmitsCountryWhenUnsetOrInvalid(t *testing.T) {
	cases := []struct {
		name    string
		seed    bool
		country string
	}{
		{"unset", false, ""},
		{"empty", true, ""},
		{"three letters", true, "DEU"},
		{"digit", true, "1A"},
		{"unicode", true, "Ü1"},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			resetState()
			var gotBody map[string]any
			srv := registerTestServer(t, &gotBody)
			kv := newFakeKV()
			if c.seed {
				if err := kv.Set(context.Background(), StoreCountrySettingsKey, c.country); err != nil {
					t.Fatalf("seed country: %v", err)
				}
			}
			m := config.MarketplaceConfig{EndpointURL: srv.URL + "/api"}
			if err := register(context.Background(), m, "Corner Shop", kv, ""); err != nil {
				t.Fatalf("register: %v", err)
			}
			if _, ok := gotBody["country"]; ok {
				t.Fatalf("payload has country for %q: %#v", c.country, gotBody)
			}
		})
	}
}

func TestCountryCode(t *testing.T) {
	for in, want := range map[string]string{
		"GB": "GB", "gb": "GB", " de ": "DE", "": "", "  ": "", "D": "",
		"DEU": "", "1A": "", "Ü1": "", "ÜÜ": "", "G-": "",
	} {
		if got := countryCode(in); got != want {
			t.Errorf("countryCode(%q) = %q, want %q", in, got, want)
		}
	}
}

// A non-German country, and an unset country, must both produce the exact
// same payload as before this change: no "region" key present at all.
func TestRegisterOmitsRegionForNonGermanCountry(t *testing.T) {
	cases := []struct {
		name    string
		seed    bool
		country string
	}{
		{"GB", true, "GB"},
		{"unset", false, ""},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			resetState()
			var gotBody map[string]any
			srv := registerTestServer(t, &gotBody)

			kv := newFakeKV()
			if c.seed {
				if err := kv.Set(context.Background(), StoreCountrySettingsKey, c.country); err != nil {
					t.Fatalf("seed country: %v", err)
				}
			}
			m := config.MarketplaceConfig{EndpointURL: srv.URL + "/api"}
			if err := register(context.Background(), m, "Corner Shop", kv, ""); err != nil {
				t.Fatalf("register: %v", err)
			}
			if _, ok := gotBody["region"]; ok {
				t.Fatalf("payload has region for country case %q, want none: %#v", c.name, gotBody)
			}
		})
	}
}

// register() must send the owner-typed till.name as device_name (ut-docs#3019)
// instead of leaving the field out entirely (which made ut-cloud default the
// store's first device to "Till 1").
func TestRegisterSendsDeviceNameFromTillName(t *testing.T) {
	resetState()
	var gotBody map[string]any
	srv := registerTestServer(t, &gotBody)

	kv := newNoticedKV() // ADR-0238: names ride a register only after notice v3
	if err := kv.Set(context.Background(), keyTillName, "Front Counter"); err != nil {
		t.Fatalf("seed till.name: %v", err)
	}
	m := config.MarketplaceConfig{EndpointURL: srv.URL + "/api"}
	if err := register(context.Background(), m, "Corner Shop", kv, ""); err != nil {
		t.Fatalf("register: %v", err)
	}
	if got := gotBody["device_name"]; got != "Front Counter" {
		t.Fatalf("device_name = %v, want %q", got, "Front Counter")
	}
}

// ut-docs#4836: anonymous registration writes store_id and token but is NOT
// a my. shop pairing, so it must leave paired_at unset (the join banner
// stays on for a standalone till).
func TestRegisterAnonymousDoesNotSetPairedAt(t *testing.T) {
	resetState()
	var gotBody map[string]any
	srv := registerTestServer(t, &gotBody)
	kv := newFakeKV()
	m := config.MarketplaceConfig{EndpointURL: srv.URL + "/api"}
	if err := register(context.Background(), m, "Corner Shop", kv, ""); err != nil {
		t.Fatalf("register: %v", err)
	}
	if kv.get(keyStoreID) == "" || kv.get(keyToken) == "" {
		t.Fatalf("precondition: register should store identity, store=%q token=%q", kv.get(keyStoreID), kv.get(keyToken))
	}
	if got := kv.get(keyPairedAt); got != "" {
		t.Fatalf("paired_at = %q after anonymous registration, want unset", got)
	}
}

// RegisterNow must read the shop's chosen country from settings (via
// register()) so a German till's marketplace registration carries region
// "de" with no extra setup step for the shop owner.
func TestRegisterNowSendsRegionFromConfiguredCountry(t *testing.T) {
	resetState()
	var gotBody map[string]any
	srv := registerTestServer(t, &gotBody)

	kv := newFakeKV()
	if err := kv.Set(context.Background(), StoreCountrySettingsKey, "DE"); err != nil {
		t.Fatalf("seed country: %v", err)
	}
	cfg := freshConfig(srv.URL)

	if _, err := RegisterNow(context.Background(), cfg, kv); err != nil {
		t.Fatalf("RegisterNow: %v", err)
	}
	if got := gotBody["region"]; got != "de" {
		t.Fatalf("region = %v, want \"de\"", got)
	}
}

// Init's device-registration path (a main/standalone till already enrolled
// with the store, whose own device isn't registered as a fleet member yet)
// must post the owner-typed till.name as device_name (ut-docs#3019), not
// the "sync.till_name" it read before the fix (which only a replica join
// ever writes, so a main till always sent "").
func TestInitRegistersDeviceWithTillName(t *testing.T) {
	resetState()
	var gotBody map[string]any
	bodyReceived := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/stores/devices/register", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		close(bodyReceived)
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	kv := newNoticedKV() // the till name leaves only after checkin-notice-v3 (ADR-0238 d4)
	for k, v := range map[string]string{
		keyDeviceID:   "till-existing",
		keyStoreID:    "store-old",
		keyMerchantID: "store-old",
		keyToken:      "tok-old",
		keyPublicKey:  strings.Repeat("cd", 32),
		keyTillName:   "Front Counter",
		// keyDeviceRegistered deliberately absent/different, so Init sees
		// this device as not-yet-registered under the store (needDevice).
	} {
		if err := kv.Set(context.Background(), k, v); err != nil {
			t.Fatalf("seed %s: %v", k, err)
		}
	}
	cfg := freshConfig(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(func() { cancel(); wg.Wait() })

	Init(ctx, cfg, kv, &wg)

	select {
	case <-bodyReceived:
	case <-time.After(2 * time.Second):
		t.Fatal("Init never registered this device under the store")
	}
	if got := gotBody["device_name"]; got != "Front Counter" {
		t.Fatalf("device_name = %v, want %q", got, "Front Counter")
	}
}

func TestFetchSigningKeyRejectsBadKey(t *testing.T) {
	resetState()
	mux := http.NewServeMux()
	mux.HandleFunc("/ui/api/signing-key", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{
			"algorithm":      "ed25519",
			"public_key_hex": "not-hex",
		}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	kv := newFakeKV()
	if err := fetchSigningKey(context.Background(), srv.URL+"/api", kv); err == nil {
		t.Fatal("fetchSigningKey accepted an invalid key")
	}
	if kv.get(keyPublicKey) != "" {
		t.Fatal("invalid key was persisted")
	}
}

// RegisterNow must never block past its caller's own context deadline
// waiting for the registration-attempt slot (ut-docs#1298). Three callers
// (setup_page.go's autoRegisterForSetup, setup_base_plugins.go,
// setup_tse.go) bound a single attempt with a short context.WithTimeout
// (5s in practice) expecting that to cap the worst case — but if the
// background loop already holds the slot around its own ~15s-bounded
// signing-key fetch on a black-holed network, a caller queuing behind a
// plain mutex would wait out that fetch first, roughly quadrupling its
// intended bound. This holds the slot for far longer than the caller's
// deadline and asserts RegisterNow gives up promptly instead of blocking
// until the slot frees.
func TestRegisterNowRespectsCallerContextWhenAttemptSlotHeld(t *testing.T) {
	resetState()
	if !acquireAttempt(context.Background()) {
		t.Fatal("failed to seed the held attempt slot")
	}
	// Release from a timer, not from t.Cleanup: against the pre-fix plain
	// sync.Mutex, RegisterNow would block on the lock for this entire
	// delay, so this makes that regression fail fast (~1s, with the real
	// assertion message below) instead of hanging until the package's
	// 10-minute test timeout with no diagnostic — t.Cleanup only runs
	// after the (still-blocked) test function itself returns, which never
	// happens on its own against the old code.
	go func() {
		time.Sleep(600 * time.Millisecond) // comfortably past the 500ms assertion bound below
		releaseAttempt()
	}()

	cfg := freshConfig("http://example.invalid") // never dialed: ctx expires before acquire
	kv := newFakeKV()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	start := time.Now()
	status, err := RegisterNow(ctx, cfg, kv)
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("RegisterNow succeeded while the attempt slot was held — expected it to give up")
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("RegisterNow blocked past its caller's context deadline: took %v", elapsed)
	}
	if status.Registered {
		t.Fatalf("status reports registered after a give-up attempt: %+v", status)
	}
}

// The background loop (run, started by Init) must still eventually
// acquire the attempt slot once it frees — the fix must not turn its
// effectively-blocking wait into a give-up, only make it interruptible by
// ctx. Holds the slot so Init's loop (which must register this device
// under its store) starts out queued behind it, then confirms the loop's
// registration completes once the slot is released. Exercises run()
// itself, not RegisterNow — a prior version of this test called
// EnsureRegistered directly and never invoked Init at all, so it silently
// tested nothing about the background loop (0% coverage on run(), per an
// independent review of ut-docs#1298).
func TestBackgroundLoopStillAcquiresAttemptSlotOnceFree(t *testing.T) {
	resetState()
	srv, _ := testMarketplace(t, 0)
	kv := newFakeKV()
	seedEnrolledStore(t, kv)
	cfg := freshConfig(srv.URL)

	if !acquireAttempt(context.Background()) {
		t.Fatal("failed to seed the held attempt slot")
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		releaseAttempt()
	}()

	initForTest(t, cfg, kv)
	waitFor(t, "device registered", func() bool { return kv.get(keyDeviceRegistered) == "till-existing" })
}

// The other half of ut-docs#1298's fix to run(): acquireAttempt(ctx) must
// itself observe cancellation while genuinely queued waiting for the slot
// (not just while an in-flight HTTP call is cancelled — that path is
// already covered by TestInit_BackgroundLoopJoinsOnCancel). Holds the slot
// for the whole test so Init's loop can never acquire it, confirms the
// loop is still running (wg.Wait hasn't returned) while queued, then
// cancels ctx and confirms it exits promptly instead of waiting out the
// held slot.
func TestBackgroundLoopExitsPromptlyWhenCancelledWhileQueuedOnAttemptSlot(t *testing.T) {
	resetState()
	if !acquireAttempt(context.Background()) {
		t.Fatal("failed to seed the held attempt slot")
	}
	defer releaseAttempt() // single goroutine, released after this test's own assertions

	srv, _ := testMarketplace(t, 0)
	kv := newFakeKV()
	seedEnrolledStore(t, kv) // device not yet registered -> Init's loop runs
	cfg := freshConfig(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var wg sync.WaitGroup

	Init(ctx, cfg, kv, &wg)

	waitDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(waitDone)
	}()

	// The slot is held for the whole test, so the loop can only be queued
	// on acquireAttempt right now — wg.Wait() must NOT be done yet.
	select {
	case <-waitDone:
		t.Fatal("wg.Wait() returned while the loop should still be queued on the held attempt slot")
	case <-time.After(150 * time.Millisecond):
	}

	cancel()
	select {
	case <-waitDone:
	case <-time.After(2 * time.Second):
		t.Fatal("run() did not exit promptly after ctx cancel while queued on the attempt slot")
	}
}

// TestInitWritesExplicitFlagsUnderMu pins ut-docs#3021: Init must write
// storeIDExplicit/tokenExplicit under mu, because a background loop (or any
// Effective caller) reads them under mu.RLock concurrently. Only the race
// detector sees this, so it proves something only under `go test -race`
// (CI runs this package that way).
func TestInitWritesExplicitFlagsUnderMu(t *testing.T) {
	resetState()
	t.Cleanup(resetState)
	// A store id in cur plus a token copy make Effective read both flags
	// (it short-circuits past them otherwise).
	mu.Lock()
	cur.StoreID = "store-1"
	mu.Unlock()
	probe := func() {
		cfg := &config.Config{}
		cfg.Marketplace.MerchantToken = "startup-copy"
		_ = Effective(cfg)
	}
	stop := make(chan struct{})
	started := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		probe()
		close(started)
		for {
			select {
			case <-stop:
				return
			default:
				probe()
			}
		}
	}()
	<-started // the reader is running before Init writes
	for i := 0; i < 20; i++ {
		cfg := &config.Config{}
		cfg.Marketplace.ClientID = "merchant-pinned" // explicit: no background loop
		cfg.Marketplace.MerchantToken = "pinned-token"
		kv := newFakeKV()
		kv.m[keyStoreID] = "store-1"
		initForTest(t, cfg, kv)
	}
	close(stop)
	<-done
}

// ut-docs#2802, #3307: register() sends discovery.ReportedTillID — the
// joined till's sync.till_id, else a kept cloud id, else this till's own LAN id.
func TestRegisterSendsTillID(t *testing.T) {
	for name, tc := range map[string]struct {
		seed map[string]string
		want string // "" = the minted LAN id
	}{
		"set":           {seed: map[string]string{keySyncTillID: "till-abc", "till_identity.cloud_id": "kept-id"}, want: "till-abc"},
		"kept cloud id": {seed: map[string]string{keySyncTillID: "  ", "till_identity.cloud_id": "kept-id"}, want: "kept-id"},
		"unset":         {seed: map[string]string{}},
		"whitespace":    {seed: map[string]string{keySyncTillID: "  "}},
	} {
		t.Run(name, func(t *testing.T) {
			resetState()
			var gotBody map[string]any
			srv := registerTestServer(t, &gotBody)
			kv := newFakeKV()
			for k, v := range tc.seed {
				kv.m[k] = v
			}
			m := config.MarketplaceConfig{EndpointURL: srv.URL + "/api"}
			if err := register(context.Background(), m, "Corner Shop", kv, ""); err != nil {
				t.Fatalf("register: %v", err)
			}
			want := tc.want
			if want == "" {
				want = kv.get("lan_discovery.till_id")
				if want == "" {
					t.Fatal("expected the LAN id minted through discovery.TillID")
				}
			}
			if got := gotBody["till_id"]; got != want {
				t.Fatalf("till_id = %v, want %q", got, want)
			}
			// ut-docs#4027: the platform the heartbeat reports, so the
			// cloud's re-pair retire guard engages at registration.
			if got := gotBody["platform"]; got != runtime.GOOS+"/"+runtime.GOARCH {
				t.Fatalf("platform = %v, want %q", got, runtime.GOOS+"/"+runtime.GOARCH)
			}
		})
	}
}

// ut-docs#3307: a main till registering its own device under its store sends
// the same resolved id as the heartbeat and /stores/register.
func TestRegisterDeviceSendsReportedTillID(t *testing.T) {
	for name, tc := range map[string]struct {
		seed map[string]string
		want string // "" = the minted LAN id
	}{
		"sync.till_id":  {seed: map[string]string{keySyncTillID: "till-abc"}, want: "till-abc"},
		"kept cloud id": {seed: map[string]string{"till_identity.cloud_id": "kept-id"}, want: "kept-id"},
		"neither":       {seed: map[string]string{}},
	} {
		t.Run(name, func(t *testing.T) {
			resetState()
			var gotBody map[string]any
			mux := http.NewServeMux()
			mux.HandleFunc("/api/v1/stores/devices/register", func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewDecoder(r.Body).Decode(&gotBody)
				w.WriteHeader(http.StatusOK)
			})
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)
			kv := newFakeKV()
			for k, v := range tc.seed {
				kv.m[k] = v
			}
			mu.Lock()
			cur.DeviceID = "dev-1"
			mu.Unlock()
			m := config.MarketplaceConfig{EndpointURL: srv.URL + "/api", StoreID: "store-1", MerchantToken: "tok"}
			if err := registerDevice(context.Background(), m, "Front", kv); err != nil {
				t.Fatalf("registerDevice: %v", err)
			}
			want := tc.want
			if want == "" {
				want = kv.get("lan_discovery.till_id")
				if want == "" {
					t.Fatal("expected the LAN id minted through discovery.TillID")
				}
			}
			if got := gotBody["till_id"]; got != want {
				t.Fatalf("till_id = %v, want %q", got, want)
			}
			// ut-docs#4027: the platform the heartbeat reports, so the
			// cloud's re-pair retire guard engages at registration.
			if got := gotBody["platform"]; got != runtime.GOOS+"/"+runtime.GOARCH {
				t.Fatalf("platform = %v, want %q", got, runtime.GOOS+"/"+runtime.GOARCH)
			}
		})
	}
}

// EnsureSigningKey is bounded by lazyKeyTimeout: on a black-holed network a
// file import must not wait out the 15 s client timeout (review of
// ut-docs#3625). The handler never answers on its own.
func TestEnsureSigningKeyBoundedByLazyTimeout(t *testing.T) {
	resetState()
	old := lazyKeyTimeout
	lazyKeyTimeout = 100 * time.Millisecond
	t.Cleanup(func() { lazyKeyTimeout = old })
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(srv.CloseClientConnections)

	start := time.Now()
	eff := EnsureSigningKey(context.Background(), freshConfig(srv.URL), newFakeKV())
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("EnsureSigningKey took %v, want about lazyKeyTimeout", elapsed)
	}
	if eff.Marketplace.PublicKey != "" {
		t.Fatalf("key after a timed-out fetch: %q", eff.Marketplace.PublicKey)
	}
}

// ut-docs#3861: a refused registration is a typed error, so the Settings
// card can show a translated message instead of the cloud's raw JSON.
func refusingMarketplace(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/stores/register", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestRegisterNowRefusalIsTypedAndKeepsLogText(t *testing.T) {
	resetState()
	body := `{"data":null,"error":{"code":"service_unavailable","message":"not here"}}`
	srv := refusingMarketplace(t, http.StatusForbidden, body)
	_, err := RegisterNow(context.Background(), freshConfig(srv.URL), newFakeKV())
	var he *RegisterHTTPError
	if !errors.As(err, &he) {
		t.Fatalf("err = %v, want *RegisterHTTPError", err)
	}
	if he.Status != 403 || he.Code != "service_unavailable" {
		t.Fatalf("got status=%d code=%q", he.Status, he.Code)
	}
	if want := "register returned 403: " + body; err.Error() != want {
		t.Fatalf("Error() = %q, want %q", err.Error(), want)
	}
	if !IsServiceRefused(err) {
		t.Fatal("IsServiceRefused = false for a 403 service_unavailable")
	}
}

func TestIsServiceRefused(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"403 service_unavailable", &RegisterHTTPError{Status: 403, Code: "service_unavailable"}, true},
		{"wrapped", fmt.Errorf("outer: %w", &RegisterHTTPError{Status: 403, Code: "service_unavailable"}), true},
		{"403 other code", &RegisterHTTPError{Status: 403, Code: "forbidden"}, false},
		{"500 service_unavailable", &RegisterHTTPError{Status: 500, Code: "service_unavailable"}, false},
		{"403 no code", &RegisterHTTPError{Status: 403}, false},
		{"plain error", errors.New("register returned 403: service_unavailable"), false},
	}
	for _, c := range cases {
		if got := IsServiceRefused(c.err); got != c.want {
			t.Errorf("%s: IsServiceRefused = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestRegisterRefusalCodeParsing(t *testing.T) {
	cases := []struct {
		name, body, wantCode string
		status               int
		refused              bool
	}{
		{"envelope", `{"data":null,"error":{"code":"service_unavailable","message":"x"}}`, "service_unavailable", 403, true},
		{"other code", `{"error":{"code":"forbidden"}}`, "forbidden", 403, false},
		{"500 json", `{"error":{"code":"internal"}}`, "internal", 500, false},
		{"not json", `service_unavailable`, "", 403, false},
		{"truncated json", `{"error":{"code":"service_unav`, "", 403, false},
		{"empty", ``, "", 403, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resetState()
			srv := refusingMarketplace(t, c.status, c.body)
			m := config.MarketplaceConfig{EndpointURL: srv.URL + "/api"}
			err := register(context.Background(), m, "Shop", newFakeKV(), "")
			var he *RegisterHTTPError
			if !errors.As(err, &he) {
				t.Fatalf("err = %v, want *RegisterHTTPError", err)
			}
			if he.Code != c.wantCode || he.Status != c.status {
				t.Fatalf("status=%d code=%q, want %d %q", he.Status, he.Code, c.status, c.wantCode)
			}
			if IsServiceRefused(err) != c.refused {
				t.Fatalf("IsServiceRefused = %v, want %v", !c.refused, c.refused)
			}
		})
	}
}

// ut-docs#5127: while registration is held, EnsureRegistered never calls the
// cloud; after the release it registers as before.
func TestEnsureRegisteredHonoursHoldRegistration(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/stores/register") {
			hits.Add(1)
		}
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	defer srv.Close()
	cfg := &config.Config{}
	cfg.Marketplace.EndpointURL = srv.URL
	kv := newFakeKV()
	initForTest(t, cfg, kv)
	_ = kv.Set(t.Context(), StoreNameSettingsKey, "Cloud Cafe")
	allowLazyRegister(t, kv, "")

	HoldRegistration()
	t.Cleanup(ReleaseRegistration)
	if !RegistrationHeld() {
		t.Fatal("RegistrationHeld = false after HoldRegistration")
	}
	EnsureRegistered(t.Context(), cfg, kv)
	if n := hits.Load(); n != 0 {
		t.Fatalf("register called %d times while held", n)
	}
	ReleaseRegistration()
	EnsureRegistered(t.Context(), cfg, kv)
	if n := hits.Load(); n != 1 {
		t.Fatalf("register called %d times after release, want 1", n)
	}
}

// ut-docs#8012: the store-NAME fallback is not a store identity.
func TestHasStoreIdentity_8012(t *testing.T) {
	resetState()
	srv, _ := testMarketplace(t, 0)
	cfg := freshConfig(srv.URL)
	cfg.Marketplace.StoreID = config.DefaultStoreName
	t.Setenv("UT_MARKETPLACE_STORE_ID", "")
	initForTest(t, cfg, newFakeKV())
	if HasStoreIdentity() {
		t.Fatal("default store name counted as a store identity")
	}
	t.Setenv("UT_MARKETPLACE_STORE_ID", "store-1")
	initForTest(t, cfg, newFakeKV())
	if !HasStoreIdentity() {
		t.Fatal("env-pinned store id not counted")
	}
}
