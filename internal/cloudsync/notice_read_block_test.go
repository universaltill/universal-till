package cloudsync

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/noticeread"
)

// ut-docs#7716: the "I have read this" receipt rides the check-in as ONE
// block, only from a till that showed checkin-notice-v4. A till that showed
// only v3 keeps sending exactly the v3 keys (the fallback, release blocker).

func receiptSettings() map[string]string {
	return map[string]string{
		noticeread.KeyReadCheckinVersion: "checkin-notice-v4", noticeread.KeyReadDetailsVersion: "shop-details-notice-v1",
		noticeread.KeyReadScreenVersion: "notice-read-v1", noticeread.KeyReadLocale: "en",
		noticeread.KeyReadAt: "2031-03-04T10:00:00Z", noticeread.KeyReadSurface: "update_prompt", // fixed-date:ok stored string
		noticeread.KeyReadBy: "user-42", noticeread.KeyReadDeviceID: "till-x",
	}
}

var wantBlock = map[string]any{
	"checkin_notice_version": "checkin-notice-v4", "shop_details_notice_version": "shop-details-notice-v1",
	"screen_text_version": "notice-read-v1", "locale": "en", "read_at": "2031-03-04T10:00:00Z", // fixed-date:ok stored string
	"surface": "update_prompt", "actor_role": "manager",
}

func reportAt(t *testing.T, version string, extra map[string]string, hooks Hooks) map[string]any {
	t.Helper()
	db := testDB(t)
	s := data.NewSettingsRepo(db)
	seedSettings(t, s, noticeAt(version))
	seedSettings(t, s, receiptSettings())
	seedSettings(t, s, extra)
	return buildSyncRequest(context.Background(), testCfg(""), s, hooks).devices[0]
}

// T6: the V4 allow-list is V3 plus notice_read.
func TestMinimalKeysV4IsV3PlusNoticeRead(t *testing.T) {
	got := append([]string(nil), minimalKeysV4...)
	want := append(append([]string(nil), minimalKeysV3...), "notice_read")
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("V4 allow-list %v, want %v", got, want)
	}
}

func TestMinimalReport_V4CarriesTheSevenKeyBlock(t *testing.T) {
	withUnpaid(t, true)
	dev := reportAt(t, enroll.NoticeVersion, map[string]string{enroll.KeyAutoRegistered: "true", "till.name": "Front Counter"}, v3Hooks(sharedBlock))
	if !reflect.DeepEqual(dev["notice_read"], wantBlock) {
		t.Fatalf("notice_read = %#v, want %#v", dev["notice_read"], wantBlock)
	}
	for k := range dev {
		if !slicesContains(goldenMinimalDeviceKeys, k) && !slicesContains(goldenMinimalV3Extra, k) && k != "notice_read" {
			t.Errorf("v4 minimal report carries %q", k)
		}
	}
}

// T2 (release blocker): a v3 till keeps the v3 keys and gets no notice_read,
// even with a receipt present.
func TestMinimalReport_V3FallbackKeepsNamesNoReceipt(t *testing.T) {
	withUnpaid(t, true)
	dev := reportAt(t, enroll.NoticeVersionV3, map[string]string{enroll.KeyAutoRegistered: "true", "till.name": "Front Counter"}, v3Hooks(sharedBlock))
	want := map[string]any{"name": "Front Counter", "store_name": "Corner Shop", "city": "Leeds", "shop_details": sharedBlock}
	for k, v := range want {
		if !reflect.DeepEqual(dev[k], v) {
			t.Errorf("v3 till: %s = %#v, want %#v", k, dev[k], v)
		}
	}
	if _, has := dev["notice_read"]; has {
		t.Error("a v3 till sent notice_read")
	}
}

func TestFullReport_V3FallbackKeepsNamesNoReceipt(t *testing.T) {
	withUnpaid(t, false)
	dev := reportAt(t, enroll.NoticeVersionV3, map[string]string{"till.name": "Front Counter"}, v3Hooks(sharedBlock))
	for _, k := range []string{"name", "store_name", "city", "shop_details"} {
		if _, has := dev[k]; !has {
			t.Errorf("v3 full report lost %q", k)
		}
	}
	if _, has := dev["notice_read"]; has {
		t.Error("a v3 till sent notice_read")
	}
}

// T3: a v2 till is unchanged: v2 keys only.
func TestMinimalReport_V2UnchangedByReceipt(t *testing.T) {
	withUnpaid(t, true)
	dev := reportAt(t, enroll.NoticeVersionV2, map[string]string{enroll.KeyAutoRegistered: "true"}, v3Hooks(sharedBlock))
	for k := range dev {
		if !slicesContains(goldenMinimalDeviceKeys, k) {
			t.Errorf("v2 till carries %q", k)
		}
	}
}

func TestFullReport_V4BlockAndNeverTheWho(t *testing.T) {
	withUnpaid(t, false)
	dev := reportAt(t, enroll.NoticeVersion, nil, v3Hooks(sharedBlock))
	if !reflect.DeepEqual(dev["notice_read"], wantBlock) {
		t.Fatalf("full report notice_read = %#v", dev["notice_read"])
	}
	raw, err := json.Marshal(dev)
	if err != nil {
		t.Fatal(err)
	}
	blob := string(raw)
	for _, leak := range []string{"user-42", "read_by"} {
		if strings.Contains(blob, leak) {
			t.Errorf("report leaks %q: %s", leak, blob)
		}
	}
}

// The block waits while "Send usage facts" is off, for a stale pair, for a
// replica and when no receipt exists.
func TestNoticeReadBlock_Absent(t *testing.T) {
	for name, tc := range map[string]struct {
		extra  map[string]string
		unpaid bool
	}{
		"stopped, minimal": {map[string]string{enroll.KeyAutoRegistered: "true", enroll.KeyStopped: "true"}, true},
		"stopped, full":    {map[string]string{enroll.KeyStopped: "true"}, false},
		"stale pair":       {map[string]string{noticeread.KeyReadCheckinVersion: "checkin-notice-v3"}, false},
		"replica":          {map[string]string{"sync.primary_url": "http://main.local:8080"}, false},
		"no receipt":       {map[string]string{noticeread.KeyReadAt: ""}, false},
	} {
		t.Run(name, func(t *testing.T) {
			withUnpaid(t, tc.unpaid)
			dev := reportAt(t, enroll.NoticeVersion, tc.extra, v3Hooks(sharedBlock))
			if _, has := dev["notice_read"]; has {
				t.Errorf("notice_read sent: %v", dev["notice_read"])
			}
		})
	}
}
