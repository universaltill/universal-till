package cloudsync

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

// ut-docs#7717 / #7720 (ADR-0238 d1, d4, d5): the check-in carries the shop
// name, till name, role, city and shop details, from every till, but only
// once checkin-notice-v3 was shown (legal #7716 H1/H3), and the stop switch
// strips the values while still delivering a pending withdrawal.

// goldenMinimalV3Extra is what v3 adds to the minimal allow-list.
var goldenMinimalV3Extra = []string{"city", "name", "role", "shop_details", "store_name"}

func TestMinimalAllowListsAreVersioned(t *testing.T) {
	v2 := append([]string(nil), minimalKeysV2...)
	sort.Strings(v2)
	want2 := removeKey(append([]string(nil), goldenMinimalDeviceKeys...), "health")
	sort.Strings(want2)
	if !reflect.DeepEqual(v2, want2) {
		t.Fatalf("V2 allow-list %v, want the shipped %v", v2, want2)
	}
	v3 := append([]string(nil), minimalKeysV3...)
	sort.Strings(v3)
	want3 := append(append([]string(nil), want2...), goldenMinimalV3Extra...)
	sort.Strings(want3)
	if !reflect.DeepEqual(v3, want3) {
		t.Fatalf("V3 allow-list %v, want %v", v3, want3)
	}
}

// v3Hooks is a main till's DeviceExtra with every new key set.
func v3Hooks(shop map[string]any) Hooks {
	return Hooks{DeviceExtra: func(context.Context) map[string]any {
		m := fatHooks().DeviceExtra(context.Background())
		m["city"] = "Leeds"
		if shop != nil {
			m["shop_details"] = shop
		}
		return m
	}}
}

var sharedBlock = map[string]any{"sharing": "on", "notice_version": shopdetails.NoticeVersion,
	"values": map[string]string{"street": "Market Street"}}
var withdrawBlock = map[string]any{"sharing": "off", "notice_version": shopdetails.NoticeVersion}

func seedSettings(t *testing.T, s *data.SettingsRepo, kv map[string]string) {
	t.Helper()
	if err := s.SetMany(context.Background(), kv); err != nil {
		t.Fatal(err)
	}
}

func noticeAt(version string) map[string]string {
	return map[string]string{
		"setup.completed":       "true",
		enroll.KeyNoticeShownAt: time.Now().UTC().Format(time.RFC3339),
		enroll.KeyNoticeVersion: version,
	}
}

func withUnpaid(t *testing.T, unpaid bool) {
	t.Helper()
	prev := syncAllowedFn
	syncAllowedFn = func(context.Context, entitlement.Reader) bool { return !unpaid }
	t.Cleanup(func() { syncAllowedFn = prev })
}

func TestMinimalReport_V2SendsExactlyV2Keys(t *testing.T) {
	withUnpaid(t, true)
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	seedSettings(t, s, noticeAt(enroll.NoticeVersionV2))
	seedSettings(t, s, map[string]string{enroll.KeyAutoRegistered: "true", "till.name": "Front Counter"})
	dev := buildSyncRequest(context.Background(), testCfg(""), s, v3Hooks(sharedBlock)).devices[0]
	for k := range dev {
		if !slicesContains(goldenMinimalDeviceKeys, k) {
			t.Errorf("a v2 till's minimal report carries %q", k)
		}
	}
}

func TestMinimalReport_V3AddsNamesRoleCityDetails(t *testing.T) {
	withUnpaid(t, true)
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	seedSettings(t, s, noticeAt(enroll.NoticeVersion))
	seedSettings(t, s, map[string]string{enroll.KeyAutoRegistered: "true", "till.name": "Front Counter"})
	dev := buildSyncRequest(context.Background(), testCfg(""), s, v3Hooks(sharedBlock)).devices[0]
	want := map[string]any{"name": "Front Counter", "store_name": "Corner Shop", "role": "primary", "city": "Leeds", "shop_details": sharedBlock}
	for k, v := range want {
		if !reflect.DeepEqual(dev[k], v) {
			t.Errorf("%s = %#v, want %#v", k, dev[k], v)
		}
	}
	for k := range dev {
		if !slicesContains(goldenMinimalDeviceKeys, k) && !slicesContains(goldenMinimalV3Extra, k) {
			t.Errorf("v3 minimal report carries %q", k)
		}
	}
}

// The "Till" fallback is never reported as a real name in a minimal report.
func TestMinimalReport_V3NoFallbackName(t *testing.T) {
	withUnpaid(t, true)
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	seedSettings(t, s, noticeAt(enroll.NoticeVersion))
	seedSettings(t, s, map[string]string{enroll.KeyAutoRegistered: "true"})
	dev := buildSyncRequest(context.Background(), testCfg(""), s, v3Hooks(nil)).devices[0]
	if v, has := dev["name"]; has {
		t.Fatalf("minimal report sent the fallback name %v", v)
	}
}

func TestStoppedV3_NoValuesButWithdrawalKept(t *testing.T) {
	for _, tc := range []struct {
		name  string
		block map[string]any
		want  any // nil = absent
	}{
		{"withdrawal pending", withdrawBlock, withdrawBlock},
		{"sharing on", sharedBlock, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withUnpaid(t, true)
			db := testDB(t)
			s := data.NewSettingsRepo(db)
			seedSettings(t, s, noticeAt(enroll.NoticeVersion))
			seedSettings(t, s, map[string]string{enroll.KeyAutoRegistered: "true", enroll.KeyStopped: "true", "till.name": "Front Counter"})
			dev := buildSyncRequest(context.Background(), testCfg(""), s, v3Hooks(tc.block)).devices[0]
			for _, k := range []string{"name", "store_name", "city"} {
				if v, has := dev[k]; has {
					t.Errorf("stopped till sent %s=%v", k, v)
				}
			}
			got, has := dev["shop_details"]
			if tc.want == nil {
				if has {
					t.Fatalf("stopped till sent shop_details %v", got)
				}
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("shop_details = %#v, want %#v", got, tc.want)
			}
		})
	}
}

// H3: a paid or claimed till's full report carries no name, city or shop
// details before v3 either.
func TestFullReport_NamesOnlyAfterV3(t *testing.T) {
	for _, v3 := range []bool{false, true} {
		withUnpaid(t, false)
		db := testDB(t)
		s := data.NewSettingsRepo(db)
		version := enroll.NoticeVersionV2
		if v3 {
			version = enroll.NoticeVersion
		}
		seedSettings(t, s, noticeAt(version))
		seedSettings(t, s, map[string]string{"till.name": "Front Counter"})
		dev := buildSyncRequest(context.Background(), testCfg(""), s, v3Hooks(sharedBlock)).devices[0]
		if _, has := dev["users"]; !has {
			t.Fatalf("v3=%v: not a full report: %v", v3, dev)
		}
		for _, k := range []string{"name", "store_name", "city", "shop_details"} {
			if _, has := dev[k]; has != v3 {
				t.Errorf("v3=%v: %s present=%v", v3, k, has)
			}
		}
	}
}

// A claimed till that switched "Send usage facts" off keeps its names (cloud
// features need them) but sends no city and no shared values.
func TestFullReport_StoppedStripsCityAndValues(t *testing.T) {
	withUnpaid(t, false)
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	seedSettings(t, s, noticeAt(enroll.NoticeVersion))
	seedSettings(t, s, map[string]string{"till.name": "Front Counter", enroll.KeyStopped: "true"})
	dev := buildSyncRequest(context.Background(), testCfg(""), s, v3Hooks(sharedBlock)).devices[0]
	if _, has := dev["city"]; has {
		t.Error("stopped till sent city")
	}
	if _, has := dev["shop_details"]; has {
		t.Error("stopped till sent shared values")
	}
	if dev["store_name"] != "Corner Shop" || dev["name"] != "Front Counter" {
		t.Errorf("claimed till names = %v / %v, want kept", dev["store_name"], dev["name"])
	}
}

// A 2xx/402 answer to a POST that carried the withdrawal clears the pending
// mark; a failed POST keeps it.
func TestWithdrawalAckClearsPending(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   string
	}{{http.StatusPaymentRequired, ""}, {http.StatusInternalServerError, "true"}} {
		useRealSyncGate(t)
		resetTillAuth(t)
		pinOperatorNow(t, startupDay)
		pinVersion(t, "0.30.20")
		srv, got := captureServer(t, tc.status)
		db := testDB(t)
		s := data.NewSettingsRepo(db)
		seedSettings(t, s, noticeAt(enroll.NoticeVersion))
		seedSettings(t, s, map[string]string{
			enroll.KeyAutoRegistered: "true", enroll.KeyStopped: "true",
			shopdetails.KeySharing: shopdetails.SharingOff, shopdetails.KeyWithdrawPending: "true",
		})
		prev := operatorDeadlineNS.Load()
		OpenOperatorWindow(2 * time.Minute)
		_, _ = tick(context.Background(), testCfg(srv.URL), db, v3Hooks(withdrawBlock))
		operatorDeadlineNS.Store(prev)
		bodies := got()
		if len(bodies) == 0 {
			t.Fatalf("status %d: no POST", tc.status)
		}
		var req struct {
			Devices []map[string]any `json:"devices"`
		}
		_ = json.Unmarshal(bodies[0], &req)
		if !shopdetails.IsWithdrawal(req.Devices[0]["shop_details"]) {
			t.Fatalf("status %d: POST carried no withdrawal: %v", tc.status, req.Devices[0]["shop_details"])
		}
		if v, _, _ := s.Get(context.Background(), shopdetails.KeyWithdrawPending); v != tc.want {
			t.Errorf("status %d: withdraw_pending = %q, want %q", tc.status, v, tc.want)
		}
	}
}

func slicesContains(xs []string, k string) bool {
	for _, x := range xs {
		if x == k {
			return true
		}
	}
	return false
}

// H3 also covers the shop name inside the full report's till_settings block
// (store.name is a read-only reported registry key): gone before v3, kept
// after.
func TestFullReport_TillSettingsShopNameOnlyAfterV3(t *testing.T) {
	for _, v3 := range []bool{false, true} {
		withUnpaid(t, false)
		db := testDB(t)
		s := data.NewSettingsRepo(db)
		version := enroll.NoticeVersionV2
		if v3 {
			version = enroll.NoticeVersion
		}
		seedSettings(t, s, noticeAt(version))
		hooks := Hooks{DeviceExtra: func(context.Context) map[string]any {
			return map[string]any{"till_settings": map[string]string{"store.name": "Corner Shop", "store.currency": "GBP"}}
		}}
		dev := buildSyncRequest(context.Background(), testCfg(""), s, hooks).devices[0]
		ts, _ := dev["till_settings"].(map[string]string)
		if _, has := ts["store.name"]; has != v3 {
			t.Errorf("v3=%v: till_settings store.name present=%v", v3, has)
		}
		if ts["store.currency"] != "GBP" {
			t.Errorf("v3=%v: another till setting was dropped: %v", v3, ts)
		}
	}
}
