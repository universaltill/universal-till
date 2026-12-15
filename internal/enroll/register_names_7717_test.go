package enroll

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
)

// ut-docs#7717 (ADR-0238 d1, d4): every till sends its shop name and till
// name in the register, the automatic one included, but only after
// checkin-notice-v3 was shown (legal #7716 H1). A refused value is left out
// and the register goes on.

// autoRegisterBody runs the automatic loop once over kv and returns the one
// register body it sent.
func autoRegisterBody(t *testing.T, kv *fakeKV) map[string]any {
	t.Helper()
	rs := newRegisterServer(t, nil)
	cfg := loopFixture(t, rs, kv)
	fakeWaits(t, nil)
	autoRegisterLoop(t.Context(), cfg, kv)
	if len(rs.bodys) != 1 {
		t.Fatalf("register bodies = %d, want 1", len(rs.bodys))
	}
	return rs.bodys[0]
}

func TestAutoRegister_V3SendsShopAndTillName(t *testing.T) {
	kv := readyKV(t)
	_ = kv.Set(t.Context(), keyTillName, "Front Counter")
	body := autoRegisterBody(t, kv)
	if body["store_name"] != "Corner Shop" {
		t.Errorf("store_name = %v, want %q", body["store_name"], "Corner Shop")
	}
	if body["device_name"] != "Front Counter" {
		t.Errorf("device_name = %v, want %q", body["device_name"], "Front Counter")
	}
	if _, has := body["terms_version"]; has {
		t.Error("the automatic register sent terms_version")
	}
}

// A till that showed only v2 keeps registering (no fleet blackout) but sends
// no name until v3 is shown.
func TestAutoRegister_V2OnlySendsNoNames(t *testing.T) {
	kv := readyKV(t)
	_ = kv.Set(t.Context(), KeyNoticeVersion, NoticeVersionV2)
	_ = kv.Set(t.Context(), keyTillName, "Front Counter")
	body := autoRegisterBody(t, kv)
	for _, k := range []string{"store_name", "device_name"} {
		if _, has := body[k]; has {
			t.Errorf("a v2-notice till sent %q", k)
		}
	}
}

func TestAutoRegister_RefusedValuesAreLeftOut(t *testing.T) {
	cases := []struct {
		name, store, till string
		wantStore         any // nil = absent
		wantTill          any
	}{
		{"zwnj kept", "کافه‌من", "صندوق‌یک", "کافه‌من", "صندوق‌یک"},
		{"bidi shop name", "Shop‮gnp", "Front Counter", nil, "Front Counter"},
		{"bidi till name", "Corner Shop", "Till‮1", "Corner Shop", nil},
		{"empty till name", "Corner Shop", "", "Corner Shop", nil},
		{"till name over 60", "Corner Shop", "T23456789012345678901234567890123456789012345678901234567890X", "Corner Shop", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			kv := readyKV(t)
			_ = kv.Set(t.Context(), StoreNameSettingsKey, c.store)
			_ = kv.Set(t.Context(), keyTillName, c.till)
			body := autoRegisterBody(t, kv)
			if got := body["store_name"]; got != c.wantStore {
				t.Errorf("store_name = %#v, want %#v", got, c.wantStore)
			}
			if got := body["device_name"]; got != c.wantTill {
				t.Errorf("device_name = %#v, want %#v", got, c.wantTill)
			}
		})
	}
}

// H1: the lazy path (plugin install, TSE setup) before the notice was shown
// sends no name; after v3, it does.
func TestEnsureRegistered_NamesOnlyAfterV3(t *testing.T) {
	for _, v3 := range []bool{false, true} {
		rs := newRegisterServer(t, nil)
		cfg := &config.Config{}
		cfg.Marketplace.EndpointURL = rs.srv.URL + "/api"
		kv := newFakeKV()
		// Init without a loop of its own: the release version is set below.
		cfg.NeverRegister = true
		initForTest(t, cfg, kv)
		cfg.NeverRegister = false
		_ = kv.Set(t.Context(), StoreNameSettingsKey, "Cloud Cafe")
		_ = kv.Set(t.Context(), keyTillName, "Front Counter")
		// The guards need a reporting notice: v2 (pre-v3) or the current one.
		allowLazyRegister(t, kv, NoticeVersionV2)
		if v3 {
			_ = MarkNoticeShown(t.Context(), kv, time.Now())
		}
		EnsureRegistered(t.Context(), cfg, kv)
		if len(rs.bodys) != 1 {
			t.Fatalf("v3=%v: register bodies = %d, want 1", v3, len(rs.bodys))
		}
		_, hasStore := rs.bodys[0]["store_name"]
		_, hasTill := rs.bodys[0]["device_name"]
		if hasStore != v3 || hasTill != v3 {
			t.Errorf("v3=%v: store_name sent %v, device_name sent %v", v3, hasStore, hasTill)
		}
	}
}

// The v2 -> v3 move: a v2 till still passes the reporting guard (it keeps
// sending the v2 facts), NoticeShown means v3, and marking v3 keeps the v2
// evidence.
func TestNoticeV3Bookkeeping(t *testing.T) {
	if NoticeVersion != "checkin-notice-v4" {
		t.Fatalf("NoticeVersion = %q", NoticeVersion)
	}
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	base := func(v string) map[string]string {
		return map[string]string{keySetupCompleted: "true", KeyNoticeShownAt: "2025-01-01T00:00:00Z", KeyNoticeVersion: v} // fixed-date:ok stored string, never compared with the clock
	}
	setReleaseVersion(t, "0.37.0")
	for _, v := range []string{NoticeVersionV2, NoticeVersionV3, NoticeVersion} {
		if ok, why := reportingAllowedWith(&config.Config{}, get(base(v))); !ok {
			t.Errorf("%s: reporting refused (%s)", v, why)
		}
	}
	if ok, why := reportingAllowedWith(&config.Config{}, get(base("checkin-notice-v1"))); ok || why != ReasonNotice {
		t.Errorf("v1: allowed=%v why=%q, want ReasonNotice", ok, why)
	}

	ctx := context.Background()
	kv := newFakeKV()
	_ = kv.Set(ctx, KeyNoticeVersion, NoticeVersionV2)
	_ = kv.Set(ctx, KeyNoticeShownAt, "2025-01-01T00:00:00Z") // fixed-date:ok stored string
	if NoticeShown(ctx, kv) {
		t.Fatal("a v2 till counts as having shown v3 or v4")
	}
	now := time.Now().UTC().Truncate(time.Second)
	if err := MarkNoticeShown(ctx, kv, now); err != nil {
		t.Fatal(err)
	}
	if !NoticeShown(ctx, kv) || kv.get(KeyNoticeVersion) != NoticeVersion {
		t.Fatal("v4 not recorded")
	}
	if kv.get(KeyNoticeShownAt) != now.Format(time.RFC3339) {
		t.Errorf("shown-at = %q, want the v3 time", kv.get(KeyNoticeShownAt))
	}
	if kv.get(KeyNoticeShownV2At) != "2025-01-01T00:00:00Z" { // fixed-date:ok stored string
		t.Errorf("v2 evidence = %q, want kept", kv.get(KeyNoticeShownV2At))
	}
}

func TestCleanTillName(t *testing.T) {
	for in, want := range map[string]string{
		"  Front Counter ": "Front Counter",
		"":                 "",
		"Till‮1":           "",
		"Till\n1":          "",
		"صندوق‌یک":         "صندوق‌یک",
	} {
		if got := CleanTillName(in); got != want {
			t.Errorf("CleanTillName(%q) = %q, want %q", in, got, want)
		}
	}
}

// Legal #7716 H1 ("no name leaves before v3 in ANY register"): the two
// operator-initiated registers in Settings (Reconnect, Register as a new
// shop) send the shop and till name only once checkin-notice-v3 was shown.
func TestOperatorRegisters_NamesOnlyAfterV3(t *testing.T) {
	for _, v3 := range []bool{false, true} {
		for name, run := range map[string]func(cfg *config.Config, kv *fakeKV) error{
			"reconnect": func(cfg *config.Config, kv *fakeKV) error {
				_, err := Reconnect(context.Background(), cfg, kv)
				return err
			},
			"new shop": func(cfg *config.Config, kv *fakeKV) error {
				_, err := StartAsNewStore(context.Background(), cfg, kv)
				return err
			},
		} {
			t.Run(fmt.Sprintf("%s v3=%v", name, v3), func(t *testing.T) {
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
				_ = kv.Set(context.Background(), StoreNameSettingsKey, "Corner Shop")
				_ = kv.Set(context.Background(), keyTillName, "Front Counter")
				if v3 {
					_ = MarkNoticeShown(context.Background(), kv, time.Now())
				}
				_ = run(cfg, kv)
				if cloud.calls() == 0 {
					t.Fatal("no register call")
				}
				for i := 0; i < cloud.calls(); i++ {
					r := cloud.req(i)
					if (r.StoreName != "") != v3 || (r.DeviceName != "") != v3 {
						t.Errorf("call %d: store_name=%q device_name=%q, want names only after v3", i, r.StoreName, r.DeviceName)
					}
				}
			})
		}
	}
}

// ADR-0238 d5 (review 2026-12-02): "Send usage facts" off is the shop's
// objection, and checkin-notice-v3 says a stopped till "stops sending your
// shop name, till name and city". The automatic and lazy registers never run
// while stopped; the operator-initiated ones (Reconnect, Register as a new
// shop) still do, so they must leave both names out too. A shop with an
// account gets its names from the full report of its cloud features.
func TestOperatorRegisters_StoppedSendsNoNames(t *testing.T) {
	for name, run := range map[string]func(cfg *config.Config, kv *fakeKV) error{
		"reconnect": func(cfg *config.Config, kv *fakeKV) error {
			_, err := Reconnect(context.Background(), cfg, kv)
			return err
		},
		"new shop": func(cfg *config.Config, kv *fakeKV) error {
			_, err := StartAsNewStore(context.Background(), cfg, kv)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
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
			_ = kv.Set(context.Background(), StoreNameSettingsKey, "Corner Shop")
			_ = kv.Set(context.Background(), keyTillName, "Front Counter")
			_ = MarkNoticeShown(context.Background(), kv, time.Now())
			_ = kv.Set(context.Background(), KeyStopped, "true")
			_ = run(cfg, kv)
			if cloud.calls() == 0 {
				t.Fatal("no register call")
			}
			for i := 0; i < cloud.calls(); i++ {
				if r := cloud.req(i); r.StoreName != "" || r.DeviceName != "" {
					t.Errorf("call %d: a stopped till sent store_name=%q device_name=%q", i, r.StoreName, r.DeviceName)
				}
			}
		})
	}
}

// Legal #7716 H1 covers the second register endpoint too (review
// 2026-12-02): /v1/stores/devices/register carries a till name, the main
// till's own (registerDevice) or a joined till's that the main till vouches
// for (VouchForReplica). Before checkin-notice-v3 was shown on the sending
// till no real name goes out: the "Till" fallback does, and the till's first
// check-in after the notice names it.
func TestDeviceRegister_TillNameOnlyAfterV3(t *testing.T) {
	for _, v3 := range []bool{false, true} {
		want := "Till"
		if v3 {
			want = "Back office"
		}
		newKV := func() *fakeKV {
			if v3 {
				return newNoticedKV()
			}
			return newFakeKV()
		}
		t.Run(fmt.Sprintf("vouch v3=%v", v3), func(t *testing.T) {
			resetState()
			cloud := newFakeCloud(t)
			cfg := mainTillCfg(cloud.srv.URL)
			kv := newKV()
			_ = kv.Set(context.Background(), keyDeviceRegistered, mainDeviceID)
			initForTest(t, cfg, kv)
			if _, err := VouchForReplica(context.Background(), cfg, kv, ReplicaRequest{TillID: "till-row-2", DeviceID: "till-replica", DeviceName: "Back office"}); err != nil {
				t.Fatalf("vouch: %v", err)
			}
			if got := cloud.lastReq()["device_name"]; got != want {
				t.Errorf("vouched device_name = %q, want %q", got, want)
			}
		})
		t.Run(fmt.Sprintf("own device v3=%v", v3), func(t *testing.T) {
			resetState()
			cloud := newFakeCloud(t)
			kv := newKV()
			mu.Lock()
			cur.DeviceID = "dev-1"
			mu.Unlock()
			m := config.MarketplaceConfig{EndpointURL: cloud.srv.URL + "/api", StoreID: "store-1", MerchantToken: "store-token"}
			if err := registerDevice(context.Background(), m, "Back office", kv); err != nil {
				t.Fatalf("registerDevice: %v", err)
			}
			if got := cloud.lastReq()["device_name"]; got != want {
				t.Errorf("own device_name = %q, want %q", got, want)
			}
		})
	}
}
