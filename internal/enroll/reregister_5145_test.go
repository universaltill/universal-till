package enroll

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/approvalkey"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/discovery"
)

// ut-docs#5145: the cloud asks a keyed device to prove its approval key
// (409 key_required + challenge) before it re-issues the credential.

type regReq struct {
	StoreName     string `json:"store_name"`
	DeviceName    string `json:"device_name"`
	DeviceID      string `json:"device_id"`
	ExpectStoreID string `json:"expect_store_id"`
	ApprovalKey   *struct {
		PublicKey  string `json:"public_key"`
		Reregister *struct {
			Challenge string `json:"challenge"`
			Sig       string `json:"sig"`
		} `json:"reregister"`
	} `json:"approval_key"`
}

// scriptedCloud answers register by calling script with the 1-based call
// number and the decoded request; it records every request.
type scriptedCloud struct {
	mu      sync.Mutex
	reqs    []regReq
	reports []approvalReportReq // POST /v1/stores/devices/approval-key, answered 404
	srv     *httptest.Server
}

// approvalReportReq is one background approval-key report the cloud received.
type approvalReportReq struct {
	auth string
	body []byte
}

func newScriptedCloud(t *testing.T, script func(n int, r regReq, w http.ResponseWriter)) *scriptedCloud {
	t.Helper()
	c := &scriptedCloud{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/stores/register", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var req regReq
		_ = json.Unmarshal(b, &req)
		c.mu.Lock()
		c.reqs = append(c.reqs, req)
		n := len(c.reqs)
		c.mu.Unlock()
		script(n, req, w)
	})
	// Recorded, then answered 404 (a final "ignored" for the report loop),
	// exactly what every test saw before this handler existed.
	mux.HandleFunc("/api/v1/stores/devices/approval-key", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.reports = append(c.reports, approvalReportReq{auth: r.Header.Get("Authorization"), body: b})
		c.mu.Unlock()
		http.NotFound(w, r)
	})
	mux.HandleFunc("/ui/api/signing-key", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"algorithm": "ed25519", "public_key_hex": strings.Repeat("ab", 32)}})
	})
	c.srv = httptest.NewServer(mux)
	t.Cleanup(c.srv.Close)
	return c
}

func (c *scriptedCloud) calls() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.reqs) }
func (c *scriptedCloud) req(i int) regReq {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reqs[i]
}

func writeCode(w http.ResponseWriter, status int, code string, data map[string]any) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "error": map[string]any{"code": code, "message": "x"}})
}

func writeOK(w http.ResponseWriter, token string) {
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"store_id": "store-abc", "merchant_id": "store-abc", "token": token}})
}

// proofVerifies: the request carries a re-register proof for challenge by the
// request's own key, over the shared message.
func proofVerifies(t *testing.T, r regReq, challenge string) bool {
	t.Helper()
	if r.ApprovalKey == nil || r.ApprovalKey.Reregister == nil || r.ApprovalKey.Reregister.Challenge != challenge {
		return false
	}
	pub, err := base64.RawURLEncoding.DecodeString(r.ApprovalKey.PublicKey)
	if err != nil {
		return false
	}
	sig, err := base64.RawURLEncoding.DecodeString(r.ApprovalKey.Reregister.Sig)
	if err != nil {
		return false
	}
	msg, err := approvalkey.ReregisterMessage(r.DeviceID, r.ApprovalKey.PublicKey, challenge)
	return err == nil && ed25519.Verify(pub, msg, sig)
}

// Test 20: one signed retry carrying the cloud's challenge; a second refusal
// sets device_register_key_refused, makes no third call, silences the lazy
// path, and a 200 clears it.
func TestRegisterAnswersKeyRequiredWithExactlyOneSignedRetry(t *testing.T) {
	resetState()
	cloud := newScriptedCloud(t, func(n int, r regReq, w http.ResponseWriter) {
		if r.ApprovalKey == nil || r.ApprovalKey.Reregister == nil {
			writeCode(w, 409, "key_required", map[string]any{"challenge": "chal-1"})
			return
		}
		if !proofVerifies(t, r, "chal-1") {
			writeCode(w, 409, "key_required", map[string]any{"challenge": "chal-2"})
			return
		}
		writeOK(w, "tok-new")
	})
	kv := newFakeKV()
	cfg := freshConfig(cloud.srv.URL)
	initForTest(t, cfg, kv)
	if _, err := RegisterNow(context.Background(), cfg, kv); err != nil {
		t.Fatalf("RegisterNow: %v", err)
	}
	if cloud.calls() != 2 {
		t.Fatalf("calls = %d, want exactly 2 (plain, then one signed retry)", cloud.calls())
	}
	if kv.get(keyToken) != "tok-new" || !CurrentStatus().Registered {
		t.Fatalf("token not stored: %q", kv.get(keyToken))
	}
}

func TestRegisterSecondKeyRequiredIsRefusedAndQuietsTheLazyPath(t *testing.T) {
	resetState()
	mode := "refuse"
	cloud := newScriptedCloud(t, func(n int, r regReq, w http.ResponseWriter) {
		if mode == "ok" {
			writeOK(w, "tok-new")
			return
		}
		writeCode(w, 409, "key_required", map[string]any{"challenge": fmt.Sprintf("chal-%d", n)})
	})
	kv := newFakeKV()
	cfg := freshConfig(cloud.srv.URL)
	initForTest(t, cfg, kv)
	allowLazyRegister(t, kv, "")
	_, err := RegisterNow(context.Background(), cfg, kv)
	if !IsKeyRefused(err) {
		t.Fatalf("err = %v, want key refused", err)
	}
	if cloud.calls() != 2 {
		t.Fatalf("calls = %d, want 2 and no third", cloud.calls())
	}
	if _, err := time.Parse(time.RFC3339, kv.get(keyRegisterKeyRefused)); err != nil {
		t.Fatalf("device_register_key_refused = %q: %v", kv.get(keyRegisterKeyRefused), err)
	}
	if KeyRefusedAt(context.Background(), kv).IsZero() {
		t.Fatal("KeyRefusedAt zero")
	}
	for i := 0; i < 3; i++ {
		EnsureRegistered(context.Background(), cfg, kv)
	}
	if cloud.calls() != 2 {
		t.Fatalf("lazy path called the cloud %d more times after a key refusal", cloud.calls()-2)
	}
	// An explicit operator registration still tries, and a 200 clears the mark.
	mode = "ok"
	if _, err := RegisterNow(context.Background(), cfg, kv); err != nil {
		t.Fatal(err)
	}
	if kv.get(keyRegisterKeyRefused) != "" || !KeyRefusedAt(context.Background(), kv).IsZero() {
		t.Fatalf("mark survived a 200: %q", kv.get(keyRegisterKeyRefused))
	}
}

// A key_required with no (or an empty) challenge is a contract problem: the
// till says "update", signs nothing, retries nothing.
func TestRegisterKeyRequiredWithoutChallengeIsUpdateNeeded(t *testing.T) {
	resetState()
	for name, data := range map[string]map[string]any{"none": nil, "empty": {"challenge": ""}, "newline": {"challenge": "a\nb"},
		"over max length": {"challenge": strings.Repeat("c", maxChallengeLen+1)}} {
		t.Run(name, func(t *testing.T) {
			resetState()
			cloud := newScriptedCloud(t, func(_ int, _ regReq, w http.ResponseWriter) { writeCode(w, 409, "key_required", data) })
			kv := newFakeKV()
			cfg := freshConfig(cloud.srv.URL)
			initForTest(t, cfg, kv)
			_, err := RegisterNow(context.Background(), cfg, kv)
			if !IsUpdateNeeded(err) || cloud.calls() != 1 {
				t.Fatalf("err = %v calls = %d", err, cloud.calls())
			}
		})
	}
}

func registeredTill(t *testing.T, cloudURL string, kv *fakeKV) *config.Config {
	t.Helper()
	ctx := context.Background()
	for k, v := range map[string]string{keyStoreID: "store-abc", keyMerchantID: "store-abc", keyToken: "tok-old", keyDeviceID: "till-dev-1", keyDeviceRegistered: "till-dev-1"} {
		_ = kv.Set(ctx, k, v)
	}
	cfg := freshConfig(cloudURL)
	initForTest(t, cfg, kv)
	if !CurrentStatus().Registered {
		t.Fatal("till not registered")
	}
	return cfg
}

// Test 21.
func TestReconnectSendsExpectStoreIDAndReplacesTheTokenInPlace(t *testing.T) {
	resetState()
	cloud := newScriptedCloud(t, func(_ int, r regReq, w http.ResponseWriter) {
		if r.ApprovalKey == nil || r.ApprovalKey.Reregister == nil {
			writeCode(w, 409, "key_required", map[string]any{"challenge": "chal-1"})
			return
		}
		if !proofVerifies(t, r, "chal-1") {
			writeCode(w, 409, "key_required", map[string]any{"challenge": "chal-2"})
			return
		}
		writeOK(w, "tok-new")
	})
	kv := newFakeKV()
	cfg := registeredTill(t, cloud.srv.URL, kv)
	if _, err := Reconnect(context.Background(), cfg, kv); err != nil {
		t.Fatalf("Reconnect: %v", err)
	}
	for i := 0; i < cloud.calls(); i++ {
		if got := cloud.req(i).ExpectStoreID; got != "store-abc" {
			t.Fatalf("call %d expect_store_id = %q", i, got)
		}
		if cloud.req(i).DeviceID != "till-dev-1" {
			t.Fatalf("device id changed: %q", cloud.req(i).DeviceID)
		}
	}
	if kv.get(keyToken) != "tok-new" || kv.get(keyDeviceID) != "till-dev-1" || kv.get(keyStoreID) != "store-abc" {
		t.Fatalf("token/device/store = %q/%q/%q", kv.get(keyToken), kv.get(keyDeviceID), kv.get(keyStoreID))
	}
}

func TestReconnectRefusalsLeaveTheTillExactlyAsItWas(t *testing.T) {
	for name, tc := range map[string]struct {
		answer func(w http.ResponseWriter)
		check  func(error) bool
	}{
		"key_required twice": {func(w http.ResponseWriter) { writeCode(w, 409, "key_required", map[string]any{"challenge": "c"}) }, IsKeyRefused},
		"store_not_reusable": {func(w http.ResponseWriter) { writeCode(w, 409, "store_not_reusable", nil) }, IsStoreNotReusable},
		"429":                {func(w http.ResponseWriter) { writeCode(w, 429, "rate_limited", nil) }, IsRateLimited},
		"device_live": {func(w http.ResponseWriter) {
			writeCode(w, 409, "device_live", map[string]any{"usable_from": time.Now().Add(5 * time.Hour).UTC().Format(time.RFC3339)})
		}, func(err error) bool { _, ok := IsDeviceLive(err); return ok }},
	} {
		t.Run(name, func(t *testing.T) {
			resetState()
			cloud := newScriptedCloud(t, func(_ int, _ regReq, w http.ResponseWriter) { tc.answer(w) })
			kv := newFakeKV()
			cfg := registeredTill(t, cloud.srv.URL, kv)
			_, err := Reconnect(context.Background(), cfg, kv)
			if err == nil || !tc.check(err) {
				t.Fatalf("err = %v", err)
			}
			if kv.get(keyToken) != "tok-old" || kv.get(keyStoreID) != "store-abc" || kv.get(keyDeviceID) != "till-dev-1" || !CurrentStatus().Registered {
				t.Fatalf("till changed: token=%q store=%q device=%q registered=%v", kv.get(keyToken), kv.get(keyStoreID), kv.get(keyDeviceID), CurrentStatus().Registered)
			}
		})
	}
}

// Fable review M1 (2026-11-16): a Reconnect whose 2xx names a DIFFERENT shop
// (a cloud that ignored expect_store_id: an older build, or a failed device
// lookup) must not move the till into it. Nothing is persisted.
func TestReconnectRefusesAnAnswerForAnotherShop(t *testing.T) {
	resetState()
	cloud := newScriptedCloud(t, func(_ int, _ regReq, w http.ResponseWriter) {
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"store_id": "store-OTHER", "merchant_id": "store-OTHER", "token": "tok-other"}})
	})
	kv := newFakeKV()
	cfg := registeredTill(t, cloud.srv.URL, kv)
	_, err := Reconnect(context.Background(), cfg, kv)
	if err == nil || !IsReconnectOtherShop(err) || IsStoreNotReusable(err) || IsServerError(err) {
		t.Fatalf("err = %v, want the other-shop sentinel and not store_not_reusable", err)
	}
	if kv.get(keyToken) != "tok-old" || kv.get(keyStoreID) != "store-abc" || CurrentStatus().StoreID == "store-OTHER" {
		t.Fatalf("till moved: token=%q store=%q status=%q", kv.get(keyToken), kv.get(keyStoreID), CurrentStatus().StoreID)
	}
}

func TestReconnectNeedsARegisteredMainTill(t *testing.T) {
	resetState()
	cloud := newScriptedCloud(t, func(_ int, _ regReq, w http.ResponseWriter) { writeOK(w, "x") })
	kv := newFakeKV()
	cfg := freshConfig(cloud.srv.URL)
	initForTest(t, cfg, kv)
	if _, err := Reconnect(context.Background(), cfg, kv); !errors.Is(err, ErrReconnectUnavailable) {
		t.Fatalf("not registered: %v", err)
	}
	resetState()
	kv2 := newFakeKV()
	cfg2 := registeredTill(t, cloud.srv.URL, kv2)
	_ = kv2.Set(context.Background(), keySyncPrimaryURL, "http://main.local")
	if _, err := Reconnect(context.Background(), cfg2, kv2); !errors.Is(err, ErrReconnectUnavailable) {
		t.Fatalf("replica: %v", err)
	}
	if cloud.calls() != 0 {
		t.Fatalf("calls = %d", cloud.calls())
	}
}

// Test 24: the register goes out under a fresh device id; only on its 2xx is
// the old identity wiped and the new one saved (ut-docs#6424).
func TestStartAsNewStoreWipesIdentityThenRegistersFirstTime(t *testing.T) {
	resetState()
	cloud := newScriptedCloud(t, func(_ int, _ regReq, w http.ResponseWriter) { writeOK(w, "tok-fresh") })
	kv := newFakeKV()
	cfg := registeredTill(t, cloud.srv.URL, kv)
	for k, v := range map[string]string{
		keyRegisterKeyRefused:   time.Now().UTC().Format(time.RFC3339),
		keyRegisterBlockedUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		keyRegisterRearms:       "2",
		keyInUseElsewhere:       time.Now().UTC().Format(time.RFC3339),
	} {
		_ = kv.Set(context.Background(), k, v)
	}
	if _, err := StartAsNewStore(context.Background(), cfg, kv); err != nil {
		t.Fatalf("StartAsNewStore: %v", err)
	}
	if kv.get(keyRegisterBlockedUntil) != "" || kv.get(keyRegisterRearms) != "" || kv.get(keyInUseElsewhere) != "" {
		t.Fatalf("lock-out not cleared: %q %q %q", kv.get(keyRegisterBlockedUntil), kv.get(keyRegisterRearms), kv.get(keyInUseElsewhere))
	}
	if st := CurrentStatus(); !st.Registered || st.DeviceID != kv.get(keyDeviceID) || st.StoreID != "store-abc" {
		t.Fatalf("status = %+v", st)
	}
	r := cloud.req(0)
	if r.DeviceID == "till-dev-1" || !strings.HasPrefix(r.DeviceID, "till-") || r.ExpectStoreID != "" {
		t.Fatalf("register body: device %q expect %q", r.DeviceID, r.ExpectStoreID)
	}
	if kv.get(keyDeviceID) != r.DeviceID || kv.get(keyToken) != "tok-fresh" || kv.get(keyRegisterKeyRefused) != "" {
		t.Fatalf("state: device %q token %q refused %q", kv.get(keyDeviceID), kv.get(keyToken), kv.get(keyRegisterKeyRefused))
	}
}

// ut-docs#6424 (L4 review L5): the approval-key report kicked after a new-shop
// 2xx goes out as the NEW identity: the new shop's bearer and store, and a
// proof of possession over the new device id, never the old one.
func TestStartAsNewStoreReportsTheApprovalKeyUnderTheNewDeviceID(t *testing.T) {
	resetState()
	resetApprovalReport()
	t.Cleanup(func() { resetApprovalReport(); resetState() })
	cloud := newScriptedCloud(t, func(_ int, _ regReq, w http.ResponseWriter) { writeOK(w, "tok-fresh") })
	kv := newFakeKV()
	cfg := registeredTill(t, cloud.srv.URL, kv)
	if _, err := StartAsNewStore(context.Background(), cfg, kv); err != nil {
		t.Fatalf("StartAsNewStore: %v", err)
	}
	newDevice := cloud.req(0).DeviceID
	if newDevice == "" || newDevice == "till-dev-1" {
		t.Fatalf("register went out as %q", newDevice)
	}
	var fresh []approvalReportReq
	deadline := time.Now().Add(5 * time.Second)
	for {
		cloud.mu.Lock()
		fresh = fresh[:0]
		for _, rep := range cloud.reports {
			if rep.auth == "Bearer tok-fresh" {
				fresh = append(fresh, rep)
			}
		}
		cloud.mu.Unlock()
		if len(fresh) > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Init's report for the old identity re-reads the live identity on each
	// attempt, so a late attempt may also go out as the new device: check
	// every report under the new credential, never count them (review L1/L2).
	if len(fresh) == 0 {
		t.Fatal("no approval-key report under the new credential")
	}
	for i, rep := range fresh {
		var body struct {
			StoreID     string          `json:"store_id"`
			ApprovalKey approvalKeyWire `json:"approval_key"`
		}
		if err := json.Unmarshal(rep.body, &body); err != nil {
			t.Fatalf("report %d body: %v (%s)", i, err, rep.body)
		}
		if body.StoreID != "store-abc" {
			t.Fatalf("report %d store_id = %q", i, body.StoreID)
		}
		k := body.ApprovalKey
		pub, err := base64.RawURLEncoding.DecodeString(k.PublicKey)
		if err != nil || len(pub) != ed25519.PublicKeySize || k.KID != approvalkey.KID(pub) {
			t.Fatalf("report %d key/kid: %v", i, err)
		}
		sig, err := base64.RawURLEncoding.DecodeString(k.Pop)
		if err != nil {
			t.Fatal(err)
		}
		if !ed25519.Verify(pub, approvalkey.PopMessage(newDevice, "store-abc", k.PublicKey), sig) {
			t.Fatalf("report %d: the proof does not verify over the new device id %q", i, newDevice)
		}
		if ed25519.Verify(pub, approvalkey.PopMessage("till-dev-1", "store-abc", k.PublicKey), sig) {
			t.Fatalf("report %d: the proof verifies over the OLD device id", i)
		}
	}
}

// ut-docs#6424 (L4): "Register as a new shop" asks the cloud first. Whatever
// the cloud's answer or the network does short of a 2xx, the old identity is
// byte-identical afterwards and the off-site backup key is kept.
func TestStartAsNewStoreRefusalLeavesTheOldIdentity(t *testing.T) {
	for name, tc := range map[string]struct {
		h      func(n int, r regReq, w http.ResponseWriter)
		closed bool
		cancel bool
	}{
		"503": {h: func(_ int, _ regReq, w http.ResponseWriter) { http.Error(w, "down", 503) }},
		"500": {h: func(_ int, _ regReq, w http.ResponseWriter) { http.Error(w, "boom", 500) }},
		"key_required x2": {h: func(_ int, _ regReq, w http.ResponseWriter) {
			writeCode(w, 409, "key_required", map[string]any{"challenge": "c"})
		}},
		"429": {h: func(_ int, _ regReq, w http.ResponseWriter) { writeCode(w, 429, "rate_limited", nil) }},
		"400": {h: func(_ int, _ regReq, w http.ResponseWriter) { writeCode(w, 400, "bad_request", nil) }},
		"200 missing token": {h: func(_ int, _ regReq, w http.ResponseWriter) {
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"data":{}}`))
		}},
		"200 undecodable": {h: func(_ int, _ regReq, w http.ResponseWriter) {
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`not json`))
		}},
		"connection refused": {closed: true},
		"ctx cancelled":      {cancel: true},
	} {
		t.Run(name, func(t *testing.T) {
			resetState()
			var left []string
			OnStoreLeft = func(old string) { left = append(left, old) }
			t.Cleanup(func() { OnStoreLeft = nil })
			block := make(chan struct{})
			h := tc.h
			if tc.cancel {
				h = func(_ int, _ regReq, _ http.ResponseWriter) { <-block }
			}
			cloud := newScriptedCloud(t, func(n int, r regReq, w http.ResponseWriter) {
				if h != nil {
					h(n, r, w)
				}
			})
			t.Cleanup(func() { close(block) })
			kv := newFakeKV()
			cfg := registeredTill(t, cloud.srv.URL, kv)
			if tc.closed {
				cloud.srv.Close()
			}
			ctx := context.Background()
			for k, v := range map[string]string{
				keyRegisterBlockedUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
				keyRegisterKeyRefused:   time.Now().UTC().Format(time.RFC3339),
				keyRegisterRearms:       "2",
				keyInUseElsewhere:       time.Now().UTC().Format(time.RFC3339),
				keyPairedAt:             "2020-01-01T00:00:00Z",
			} {
				_ = kv.Set(ctx, k, v)
			}
			kv.m[keyStoreID] = "st_old"
			// The LAN till id is minted on first read; not part of the cloud identity.
			_, _ = discovery.ReportedTillID(ctx, kv)
			before := map[string]string{}
			for k, v := range kv.m {
				before[k] = v
			}
			statusBefore := CurrentStatus()
			if tc.cancel {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				time.AfterFunc(100*time.Millisecond, cancel)
			}
			_, err := StartAsNewStore(ctx, cfg, kv)
			if err == nil {
				t.Fatal("want the register failure")
			}
			if !reflect.DeepEqual(kv.m, before) {
				t.Fatalf("kv changed:\n before %v\n after  %v", before, kv.m)
			}
			if got := CurrentStatus(); got != statusBefore {
				t.Fatalf("status changed: %+v -> %+v", statusBefore, got)
			}
			if len(left) != 0 {
				t.Fatalf("OnStoreLeft called: %v", left)
			}
		})
	}
}

// ut-docs#6424 AC6: no real shop name -> refused before any HTTP call.
func TestStartAsNewStoreUnnamedShopCallsNothing(t *testing.T) {
	resetState()
	cloud := newScriptedCloud(t, func(_ int, _ regReq, w http.ResponseWriter) { writeOK(w, "x") })
	kv := newFakeKV()
	cfg := registeredTill(t, cloud.srv.URL, kv)
	cfg.StoreName = ""
	_ = kv.Set(context.Background(), StoreNameSettingsKey, "")
	before := map[string]string{}
	for k, v := range kv.m {
		before[k] = v
	}
	if _, err := StartAsNewStore(context.Background(), cfg, kv); !errors.Is(err, ErrStoreUnnamed) {
		t.Fatalf("err = %v, want ErrStoreUnnamed", err)
	}
	if cloud.calls() != 0 || !reflect.DeepEqual(kv.m, before) {
		t.Fatalf("calls=%d, kv changed=%v", cloud.calls(), !reflect.DeepEqual(kv.m, before))
	}
}

// ut-docs#6424 AC8: a caller that finds the slot busy waits for it, and gives
// up with ErrAttemptBusy without any register call.
func TestStartAsNewStoreWaitsForTheSlot(t *testing.T) {
	resetState()
	cloud := newScriptedCloud(t, func(_ int, _ regReq, w http.ResponseWriter) { writeOK(w, "x") })
	kv := newFakeKV()
	cfg := registeredTill(t, cloud.srv.URL, kv)
	if !acquireAttempt(context.Background()) {
		t.Fatal("slot not free")
	}
	defer releaseAttempt()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := StartAsNewStore(ctx, cfg, kv); !errors.Is(err, ErrAttemptBusy) {
		t.Fatalf("err = %v, want ErrAttemptBusy", err)
	}
	if cloud.calls() != 0 || kv.get(keyToken) != "tok-old" {
		t.Fatalf("calls=%d token=%q", cloud.calls(), kv.get(keyToken))
	}
}

// ut-docs#6424 AC8 (L4): the slot is held while the 2xx is answered, so no
// other attempt can start before the identity is committed.
func TestStartAsNewStoreHoldsTheSlotThroughTheCommit(t *testing.T) {
	resetState()
	var gotSlot atomic.Bool
	cloud := newScriptedCloud(t, func(_ int, _ regReq, w http.ResponseWriter) {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		if acquireAttempt(ctx) {
			gotSlot.Store(true)
			releaseAttempt()
		}
		writeOK(w, "tok-fresh")
	})
	kv := newFakeKV()
	cfg := registeredTill(t, cloud.srv.URL, kv)
	if _, err := StartAsNewStore(context.Background(), cfg, kv); err != nil {
		t.Fatal(err)
	}
	if gotSlot.Load() {
		t.Fatal("another attempt got the slot while the register was in flight")
	}
	if !acquireAttempt(context.Background()) {
		t.Fatal("slot not released afterwards")
	}
	releaseAttempt()
}

// ut-docs#6424 (L2): the gate is checked again once the slot is ours. A till
// that changed while it waited (here it became a replica; the ADR-0222 recover
// heals a lock-out the same way) is not moved to a new shop.
func TestStartAsNewStoreRechecksTheGateAfterTheSlot(t *testing.T) {
	resetState()
	cloud := newScriptedCloud(t, func(_ int, _ regReq, w http.ResponseWriter) { writeOK(w, "x") })
	kv := newFakeKV()
	cfg := registeredTill(t, cloud.srv.URL, kv)
	if !acquireAttempt(context.Background()) {
		t.Fatal("slot not free")
	}
	done := make(chan error, 1)
	go func() { _, err := StartAsNewStore(context.Background(), cfg, kv); done <- err }()
	time.Sleep(100 * time.Millisecond) // past the early gate, waiting on the slot
	_ = kv.Set(context.Background(), keySyncPrimaryURL, "http://main.local")
	releaseAttempt()
	if err := <-done; !errors.Is(err, ErrReconnectUnavailable) {
		t.Fatalf("err = %v, want ErrReconnectUnavailable", err)
	}
	if cloud.calls() != 0 || kv.get(keyToken) != "tok-old" {
		t.Fatalf("calls=%d token=%q", cloud.calls(), kv.get(keyToken))
	}
}

// ut-docs#6424 (L1): a 2xx whose follow-up key fetch fails is reported as
// ErrNewShopKeyLater, with the new shop adopted.
func TestStartAsNewStoreKeyFetchFailureIsReportedAsAdopted(t *testing.T) {
	resetState()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/stores/register", func(w http.ResponseWriter, _ *http.Request) { writeOK(w, "tok-fresh") })
	mux.HandleFunc("/ui/api/signing-key", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "down", 500) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	kv := newFakeKV()
	cfg := registeredTill(t, srv.URL, kv)
	_, err := StartAsNewStore(context.Background(), cfg, kv)
	if !errors.Is(err, ErrNewShopKeyLater) {
		t.Fatalf("err = %v, want ErrNewShopKeyLater", err)
	}
	if kv.get(keyToken) != "tok-fresh" || kv.get(keyDeviceID) == "till-dev-1" {
		t.Fatalf("not adopted: token %q device %q", kv.get(keyToken), kv.get(keyDeviceID))
	}
}

// ut-docs#6424 (L5): once the 2xx is read the commit never depends on ctx. The
// handler cancels the caller's ctx while answering; the answer is still
// adopted (the client may or may not see the cancel before the body is read,
// so this pins the post-read half only when the 2xx got through).
func TestStartAsNewStoreCommitsAfterTheCallerGoesAway(t *testing.T) {
	resetState()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cloud := newScriptedCloud(t, func(_ int, _ regReq, w http.ResponseWriter) {
		writeOK(w, "tok-fresh")
		cancel()
	})
	kv := newFakeKV()
	cfg := registeredTill(t, cloud.srv.URL, kv)
	_, err := StartAsNewStore(ctx, cfg, kv)
	if err != nil {
		// The cancel beat the body read: the whole thing must then be undone.
		if kv.get(keyToken) != "tok-old" {
			t.Fatalf("half-adopted after %v: token %q", err, kv.get(keyToken))
		}
		return
	}
	if kv.get(keyToken) != "tok-fresh" {
		t.Fatalf("not committed: token %q", kv.get(keyToken))
	}
}

func TestStartAsNewStoreRefusesAReplica(t *testing.T) {
	resetState()
	cloud := newScriptedCloud(t, func(_ int, _ regReq, w http.ResponseWriter) { writeOK(w, "x") })
	kv := newFakeKV()
	cfg := registeredTill(t, cloud.srv.URL, kv)
	_ = kv.Set(context.Background(), keySyncPrimaryURL, "http://main.local")
	if _, err := StartAsNewStore(context.Background(), cfg, kv); !errors.Is(err, ErrReconnectUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if kv.get(keyToken) != "tok-old" || cloud.calls() != 0 {
		t.Fatal("a refused call changed the till")
	}
}

// Test 25 (L3 + 429).
func TestDeviceLiveUsableFromIsCappedAndPastKeepsTheBackoff(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		usable   time.Time
		min, max time.Duration
	}{
		"far future capped":  {time.Now().Add(100000 * time.Hour), 72 * time.Hour, 73*time.Hour + time.Minute},
		"past keeps 1 h":     {time.Now().Add(-5 * time.Hour), 59 * time.Minute, 61 * time.Minute},
		"within cap as sent": {time.Now().Add(30 * time.Hour), 29 * time.Hour, 31 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			kv := newFakeKV()
			noteRegisterOutcome(ctx, kv, newRegisterHTTPError(409, deviceLiveBody(tc.usable.UTC().Format(time.RFC3339))))
			got, _ := time.Parse(time.RFC3339, kv.get(keyRegisterBlockedUntil))
			if d := time.Until(got); d < tc.min || d > tc.max {
				t.Fatalf("blocked for %v, want %v..%v", d, tc.min, tc.max)
			}
		})
	}
}

func TestRateLimitedSetsNoBlock(t *testing.T) {
	kv := newFakeKV()
	err := newRegisterHTTPError(429, `{"error":{"code":"rate_limited"}}`)
	if !IsRateLimited(err) || IsRateLimited(errors.New("x")) {
		t.Fatal("IsRateLimited")
	}
	noteRegisterOutcome(context.Background(), kv, err)
	if kv.get(keyRegisterBlockedUntil) != "" || kv.get(keyRegisterKeyRefused) != "" {
		t.Fatal("a 429 must not set a block")
	}
}

// ut-docs#5145 (v2 M5): an unnamed shop is reconnected under its blank name,
// never renamed after its own store id.
func TestReconnectDoesNotNameAnUnnamedShopAfterItsID(t *testing.T) {
	resetState()
	cloud := newScriptedCloud(t, func(_ int, r regReq, w http.ResponseWriter) {
		if r.ApprovalKey == nil || r.ApprovalKey.Reregister == nil {
			writeCode(w, 409, "key_required", map[string]any{"challenge": "chal-1"})
			return
		}
		writeOK(w, "tok-new")
	})
	kv := newFakeKV()
	cfg := registeredTill(t, cloud.srv.URL, kv)
	cfg.StoreName = ""
	_ = kv.Set(context.Background(), StoreNameSettingsKey, "")
	if _, err := Reconnect(context.Background(), cfg, kv); err != nil {
		t.Fatalf("Reconnect: %v", err)
	}
	for i := 0; i < cloud.calls(); i++ {
		if got := cloud.req(i).StoreName; got != "" {
			t.Fatalf("call %d store_name = %q, want blank", i, got)
		}
	}
}

// ut-docs#6612: "Register as a new shop" leaves the old shop for good, so the
// old shop's off-site backup key file goes (ADR-0199 D2), but only once the
// cloud accepted the new shop (ut-docs#6424).
func TestStartAsNewStoreReportsTheLeftShop(t *testing.T) {
	for _, tc := range []struct {
		name string
		h    func(int, regReq, http.ResponseWriter)
		want []string
	}{
		{"register ok", func(_ int, _ regReq, w http.ResponseWriter) { writeOK(w, "tok-fresh") }, []string{"st_old"}},
		{"register fails", func(_ int, _ regReq, w http.ResponseWriter) { http.Error(w, "boom", 500) }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetState()
			var left []string
			OnStoreLeft = func(old string) { left = append(left, old) }
			t.Cleanup(func() { OnStoreLeft = nil })
			cloud := newScriptedCloud(t, tc.h)
			kv := newFakeKV()
			cfg := registeredTill(t, cloud.srv.URL, kv)
			kv.m[keyStoreID] = "st_old"
			_, _ = StartAsNewStore(context.Background(), cfg, kv)
			if !reflect.DeepEqual(left, tc.want) {
				t.Fatalf("left shops = %v, want %v", left, tc.want)
			}
		})
	}
}

// ut-docs#6424 (L5): a 5xx is the cloud answering; a transport error and the
// other-shop sentinel are not.
func TestIsServerError(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"500":        {&RegisterHTTPError{Status: 500}, true},
		"503":        {&RegisterHTTPError{Status: 503}, true},
		"wrapped":    {fmt.Errorf("x: %w", &RegisterHTTPError{Status: 502}), true},
		"409":        {&RegisterHTTPError{Status: 409}, false},
		"429":        {&RegisterHTTPError{Status: 429}, false},
		"other shop": {ErrReconnectOtherShop, false},
		"url error":  {&url.Error{Op: "Post", URL: "http://x", Err: errors.New("refused")}, false},
	} {
		if got := IsServerError(tc.err); got != tc.want {
			t.Errorf("%s: IsServerError = %v, want %v", name, got, tc.want)
		}
	}
}

// T4 / AC10 (ut-docs#7097): a copied data folder keeps the device live, so the
// block is re-armed again and again. After 3 re-arms the till says "in use on
// two machines" and stops re-arming; success clears it.
func TestDeviceLiveRearmsAreBoundedThenInUseElsewhere(t *testing.T) {
	setReleaseVersion(t, "0.37.0")
	resetState()
	ctx := context.Background()
	kv := readyKV(t)
	live := newRegisterHTTPError(409, deviceLiveBody(time.Now().Add(2*time.Hour).UTC().Format(time.RFC3339)))
	for i := 1; i <= 3; i++ {
		noteRegisterOutcome(ctx, kv, live)
		if InUseElsewhere(ctx, kv) {
			t.Fatalf("after %d refusals: in use elsewhere already, want from the 4th", i)
		}
	}
	noteRegisterOutcome(ctx, kv, live)
	if !InUseElsewhere(ctx, kv) {
		t.Fatal("after 4 device_live refusals: not in use elsewhere")
	}
	if ok, why := AutoRegisterAllowed(ctx, &config.Config{}, kv); ok || why != ReasonHeld {
		t.Fatalf("in use elsewhere: allowed=%v why=%q, want held", ok, why)
	}
	noteRegisterOutcome(ctx, kv, nil)
	if InUseElsewhere(ctx, kv) || kv.get(keyRegisterRearms) != "" {
		t.Fatal("a successful register must clear the in-use state and the counter")
	}
}

// The key-refused hold is re-evaluated once a day instead of silent for ever.
func TestKeyRefusedHoldExpiresAfterADay(t *testing.T) {
	ctx := context.Background()
	kv := newFakeKV()
	_ = kv.Set(ctx, keyRegisterKeyRefused, time.Now().Add(-25*time.Hour).UTC().Format(time.RFC3339))
	if keyRefusedHolds(ctx, kv) {
		t.Fatal("a 25 h old refusal still holds")
	}
	_ = kv.Set(ctx, keyRegisterKeyRefused, time.Now().Add(-23*time.Hour).UTC().Format(time.RFC3339))
	if !keyRefusedHolds(ctx, kv) {
		t.Fatal("a 23 h old refusal no longer holds")
	}
}
