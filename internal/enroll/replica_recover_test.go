package enroll

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
)

// ut-docs#7460, ADR-0222 approval item 5: a replica with no usable approval
// key asks its main till for a recover code, redeems it with the cloud and
// keeps its device identity. These tests pin the replica side.

// fakeMainTill serves POST /api/sync/cloud-device and records the bodies.
type fakeMainTill struct {
	srv    *httptest.Server
	asks   atomic.Int32
	status int
	answer map[string]any // data on 200; nil = the store and device asked about, plus code
	code   string

	mu   sync.Mutex
	last map[string]any
}

func newFakeMainTill(t *testing.T) *fakeMainTill {
	t.Helper()
	m := &fakeMainTill{status: http.StatusOK, code: rdmCode}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/sync/cloud-device", func(w http.ResponseWriter, r *http.Request) {
		m.asks.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		m.mu.Lock()
		m.last = body
		status, answer, code := m.status, m.answer, m.code
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status != http.StatusOK {
			_ = json.NewEncoder(w).Encode(map[string]any{"data": nil, "error": "recover_not_allowed"})
			return
		}
		if answer == nil {
			answer = map[string]any{"store_id": rdmStore, "device_id": body["device_id"]}
			if code != "" {
				answer["redeem_code"] = code
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": answer, "error": nil})
	})
	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

func (m *fakeMainTill) lastBody() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.last
}

// recoverReplica boots a replica that holds a (dead) credential of its own.
func recoverReplica(t *testing.T, main *fakeMainTill, cloud *fakeRedeemCloud) (*replicaRecoverer, *countingKV, *atomic.Int32, *time.Time) {
	t.Helper()
	resetState()
	t.Cleanup(resetState)
	kv := newCountingKV()
	for k, v := range map[string]string{
		keySyncPrimaryURL:   main.srv.URL,
		keySyncBearer:       "replica-bearer",
		keySyncTillID:       "till-row-2",
		keyDeviceID:         rdmReplica,
		keyDeviceTillID:     "till-row-2",
		keyDeviceRegistered: rdmReplica,
		keyStoreID:          rdmStore,
		keyMerchantID:       rdmStore,
		keyToken:            rotLegacy,
		keyPublicKey:        pinnedKey,
	} {
		_ = kv.fakeKV.Set(context.Background(), k, v)
	}
	initForTest(t, &config.Config{}, kv)
	recovered := &atomic.Int32{}
	now := time.Now()
	cfg := &config.Config{Marketplace: replicaMarket(cloud.srv.URL)}
	r := newReplicaRecoverer(ReplicaRecoverDeps{
		Cfg:         cfg,
		KV:          kv,
		Eligible:    func() bool { return true },
		OnRecovered: func(context.Context) { recovered.Add(1) },
		Now:         func() time.Time { return now },
		Pause:       func(context.Context, time.Duration) {},
	})
	return r, kv, recovered, &now
}

func TestReplicaRecover_HealsThroughMainTill(t *testing.T) {
	logs := captureLog(t)
	main, cloud := newFakeMainTill(t), newFakeRedeemCloud(t)
	r, kv, recovered, _ := recoverReplica(t, main, cloud)
	before := identitySnapshot(kv)

	r.attempt(context.Background())

	if got := main.lastBody()["recover"]; got != true {
		t.Fatalf("ask body recover = %v, want true", got)
	}
	if main.asks.Load() != 1 || cloud.calls.Load() != 1 {
		t.Fatalf("main till asked %d, cloud redeemed %d, want 1 and 1", main.asks.Load(), cloud.calls.Load())
	}
	after := identitySnapshot(kv)
	if after[keyToken] != rdmToken {
		t.Fatalf("token = %q, want the redeemed credential", after[keyToken])
	}
	for _, k := range []string{keyDeviceID, keyStoreID, keyDeviceRegistered, keyDeviceTillID} {
		if after[k] != before[k] {
			t.Fatalf("%s changed from %q to %q", k, before[k], after[k])
		}
	}
	if kv.setsOf(keyDeviceRegistered) != 0 || kv.setsOf(keyEnrolledAt) != 0 {
		t.Fatal("the recover path wrote a registration marker or enrolled_at")
	}
	if recovered.Load() != 1 {
		t.Fatalf("OnRecovered called %d times, want 1", recovered.Load())
	}
	out := logs.String()
	if n := strings.Count(out, "got its cloud credential back through the main till"); n != 1 {
		t.Fatalf("info line count = %d, want 1:\n%s", n, out)
	}
	assertNoSecretsLogged(t, logs)
	if strings.Contains(out, rotNew) {
		t.Fatal("token logged")
	}
}

func TestReplicaRecover_RefusalsWriteNothing(t *testing.T) {
	cases := map[string]func(main *fakeMainTill, cloud *fakeRedeemCloud){
		"no code":             func(m *fakeMainTill, _ *fakeRedeemCloud) { m.code = "" },
		"main till 403":       func(m *fakeMainTill, _ *fakeRedeemCloud) { m.status = http.StatusForbidden },
		"older main till 401": func(m *fakeMainTill, _ *fakeRedeemCloud) { m.status = http.StatusUnauthorized },
		"older main till 404": func(m *fakeMainTill, _ *fakeRedeemCloud) { m.status = http.StatusNotFound },
		"redeem refused": func(_ *fakeMainTill, c *fakeRedeemCloud) {
			c.status, c.errOut = http.StatusConflict, "already_redeemed"
		},
		"malformed code": func(m *fakeMainTill, _ *fakeRedeemCloud) { m.code = "bad code" },
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			logs := captureLog(t)
			main, cloud := newFakeMainTill(t), newFakeRedeemCloud(t)
			setup(main, cloud)
			r, kv, recovered, _ := recoverReplica(t, main, cloud)
			before := identitySnapshot(kv)
			sets := len(kv.sets)

			r.attempt(context.Background())

			if after := identitySnapshot(kv); !reflect.DeepEqual(before, after) {
				t.Fatalf("identity changed:\nbefore %v\nafter  %v", before, after)
			}
			if len(kv.sets) != sets {
				t.Fatalf("a setting was written on a refusal: %v", kv.sets)
			}
			if recovered.Load() != 0 {
				t.Fatal("OnRecovered called")
			}
			assertNoSecretsLogged(t, logs)
		})
	}
}

func TestReplicaRecover_MainTillUnreachable(t *testing.T) {
	main, cloud := newFakeMainTill(t), newFakeRedeemCloud(t)
	r, kv, recovered, _ := recoverReplica(t, main, cloud)
	main.srv.Close()
	before := identitySnapshot(kv)
	r.attempt(context.Background())
	if !reflect.DeepEqual(before, identitySnapshot(kv)) || recovered.Load() != 0 || cloud.calls.Load() != 0 {
		t.Fatal("an unreachable main till changed something")
	}
}

func TestReplicaRecover_WrongStoreOrDeviceInAnswer(t *testing.T) {
	for name, answer := range map[string]map[string]any{
		"other store":  {"store_id": "store-other", "device_id": rdmReplica, "redeem_code": rdmCode},
		"other device": {"store_id": rdmStore, "device_id": "till-sibling", "redeem_code": rdmCode},
		"empty store":  {"store_id": "", "device_id": rdmReplica, "redeem_code": rdmCode},
	} {
		t.Run(name, func(t *testing.T) {
			main, cloud := newFakeMainTill(t), newFakeRedeemCloud(t)
			main.answer = answer
			r, _, recovered, _ := recoverReplica(t, main, cloud)
			r.attempt(context.Background())
			if cloud.calls.Load() != 0 || recovered.Load() != 0 {
				t.Fatalf("redeemed an answer for %s", name)
			}
		})
	}
}

func TestReplicaRecover_AtMostOncePerHour(t *testing.T) {
	main, cloud := newFakeMainTill(t), newFakeRedeemCloud(t)
	main.code = "" // every ask is a "not this way"
	r, _, _, now := recoverReplica(t, main, cloud)
	for i := 0; i < 5; i++ {
		*now = now.Add(2 * time.Minute)
		r.attempt(context.Background())
	}
	if n := main.asks.Load(); n != 1 {
		t.Fatalf("asks in 10 minutes = %d, want 1", n)
	}
	*now = now.Add(61 * time.Minute)
	r.attempt(context.Background())
	if n := main.asks.Load(); n != 2 {
		t.Fatalf("asks after 61 minutes = %d, want 2", n)
	}
}

func TestReplicaRecover_NeverAsks(t *testing.T) {
	cases := map[string]func(t *testing.T, r *replicaRecoverer, kv *countingKV){
		"main or standalone till": func(_ *testing.T, _ *replicaRecoverer, kv *countingKV) {
			_ = kv.fakeKV.Set(context.Background(), keySyncPrimaryURL, "")
		},
		"no bearer": func(_ *testing.T, _ *replicaRecoverer, kv *countingKV) {
			_ = kv.fakeKV.Set(context.Background(), keySyncBearer, "")
		},
		"stopped": func(_ *testing.T, _ *replicaRecoverer, kv *countingKV) {
			_ = kv.fakeKV.Set(context.Background(), KeyStopped, "true")
		},
		"pinned token": func(_ *testing.T, _ *replicaRecoverer, _ *countingKV) {
			mu.Lock()
			tokenExplicit = true
			mu.Unlock()
		},
		"demo": func(_ *testing.T, r *replicaRecoverer, _ *countingKV) { r.d.Cfg.Demo = true },
		"not eligible": func(_ *testing.T, r *replicaRecoverer, _ *countingKV) {
			r.d.Eligible = func() bool { return false }
		},
		"no token": func(_ *testing.T, _ *replicaRecoverer, _ *countingKV) {
			mu.Lock()
			cur.Token = ""
			mu.Unlock()
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			main, cloud := newFakeMainTill(t), newFakeRedeemCloud(t)
			r, kv, _, _ := recoverReplica(t, main, cloud)
			setup(t, r, kv)
			r.attempt(context.Background())
			if main.asks.Load() != 0 {
				t.Fatalf("asked the main till %d times", main.asks.Load())
			}
		})
	}
}

// The loop is woken by kick and never blocks the caller (the heal engine).
func TestReplicaRecover_KickIsNonBlockingAndLoopStops(t *testing.T) {
	main, cloud := newFakeMainTill(t), newFakeRedeemCloud(t)
	r, _, recovered, _ := recoverReplica(t, main, cloud)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	kick := startReplicaRecoverer(ctx, r, &wg)
	for i := 0; i < 10; i++ {
		kick() // must never block, even with the loop busy
	}
	waitFor(t, "recovered", func() bool { return recovered.Load() == 1 })
	cancel()
	wg.Wait()
	if main.asks.Load() != 1 {
		t.Fatalf("asks = %d, want 1", main.asks.Load())
	}
}

// requestVouch without recover sends today's body byte for byte.
func TestRequestVouch_BodyUnchanged(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := new(strings.Builder)
		b := make([]byte, 512)
		n, _ := r.Body.Read(b)
		buf.Write(b[:n])
		got = buf.String()
		_, _ = w.Write([]byte(`{"data":{"store_id":"s","device_id":"d"}}`))
	}))
	defer srv.Close()
	kv := newFakeKV()
	_ = kv.Set(context.Background(), keySyncPrimaryURL, srv.URL)
	_ = kv.Set(context.Background(), keySyncBearer, "b")
	if _, err := (primarySource{kv: kv}).RequestVouch(context.Background(), "d", "1.0"); err != nil {
		t.Fatal(err)
	}
	if want := `{"device_id":"d","version":"1.0"}`; got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
}

func TestVouchForReplica_ForwardsRecoverFlag(t *testing.T) {
	var body map[string]any
	var plain bool
	for _, recover := range []bool{false, true} {
		resetState()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			if b["device_id"] == "till-replica" { // not the main till's own registration
				body = b
				_, plain = b["recover"]
			}
			_, _ = w.Write([]byte(registerAnswer(rdmCode)))
		}))
		cfg := mainTillCfg(srv.URL)
		kv := newFakeKV()
		_ = kv.Set(context.Background(), keyDeviceRegistered, mainDeviceID)
		initForTest(t, cfg, kv)
		_, err := VouchForReplica(context.Background(), cfg, newFakeKV(), ReplicaRequest{TillID: "till-row-2", DeviceID: "till-replica", DeviceName: "Back", Version: "0.23.0", Recover: recover})
		srv.Close()
		if err != nil {
			t.Fatal(err)
		}
		if recover && body["recover"] != true {
			t.Fatalf("cloud body lacks recover: %v", body)
		}
		if !recover && plain {
			t.Fatalf("a plain vouch sent a recover key: %v", body)
		}
	}
}
