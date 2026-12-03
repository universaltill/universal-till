package pages

import (
	"reflect"
	"testing"

	"github.com/universaltill/universal-till/internal/shopdetails"
)

// ut-docs#7717 / #7720: the main till's hook reports the city and the
// shop_details block under the wire names the ut-cloud deviceReport decodes
// (ADR-0238, architect §2.4): city, shop_details{sharing, notice_version,
// values{street,number,postcode,contact_name,phone,email,website}}. The
// notice gate and the stop switch are cloudsync's (checkin_v3_7717_test.go).
func TestCheckinHookReportsCityAndShopDetails(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	if err := dp.Settings.SetMany(ctx, map[string]string{
		shopdetails.KeyCity:          "  Leeds ",
		shopdetails.KeySharing:       shopdetails.SharingOn,
		shopdetails.KeyNoticeVersion: shopdetails.NoticeVersion,
		shopdetails.KeyStreet:        "Market Street",
		shopdetails.KeyWebsite:       "https://myshop.example",
	}); err != nil {
		t.Fatal(err)
	}
	extra := buildCloudHooks(dp, nil).DeviceExtra(ctx)
	if extra["city"] != "Leeds" {
		t.Errorf("city = %v, want Leeds", extra["city"])
	}
	want := map[string]any{"sharing": "on", "notice_version": shopdetails.NoticeVersion,
		"values": map[string]string{"street": "Market Street", "website": "https://myshop.example"}}
	if !reflect.DeepEqual(extra["shop_details"], want) {
		t.Errorf("shop_details = %#v, want %#v", extra["shop_details"], want)
	}
}

func TestCheckinHookOmitsRefusedCityAndUndecidedDetails(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	if err := dp.Settings.SetMany(ctx, map[string]string{
		shopdetails.KeyCity:   "Leeds‮sdeel",
		shopdetails.KeyStreet: "Market Street", // never decided: nothing is sent
	}); err != nil {
		t.Fatal(err)
	}
	extra := buildCloudHooks(dp, nil).DeviceExtra(ctx)
	for _, k := range []string{"city", "shop_details"} {
		if v, ok := extra[k]; ok {
			t.Errorf("%s = %v, want omitted", k, v)
		}
	}
}

// A joined till never reports the shop's city or details: the main till does.
func TestCheckinHookReplicaSendsNoCityOrDetails(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	if err := dp.Settings.SetMany(ctx, map[string]string{
		"sync.primary_url":     "https://main.example.lan",
		shopdetails.KeyCity:    "Leeds",
		shopdetails.KeySharing: shopdetails.SharingOn,
		shopdetails.KeyStreet:  "Market Street",
	}); err != nil {
		t.Fatal(err)
	}
	extra := buildCloudHooks(dp, nil).DeviceExtra(ctx)
	for _, k := range []string{"city", "shop_details"} {
		if v, ok := extra[k]; ok {
			t.Errorf("replica %s = %v, want omitted", k, v)
		}
	}
}
