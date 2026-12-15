package pages

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/shopdetails"
)

// ut-docs#7725: the save_shop_details hook (a my. edit of the shop details).

func TestCloudSaveShopDetails_AppliesUnchangedFieldsKeepsTheTillsOwn(t *testing.T) {
	_, dp := customersRig(t)
	ctx := context.Background()
	setSetting(t, dp, shopdetails.KeySharing, shopdetails.SharingOn)
	setSetting(t, dp, shopdetails.KeyCloudProfile, `{"rev":4,"values":{"phone":"+44 161 000 0000","website":"https://old.example"}}`)
	setSetting(t, dp, shopdetails.SettingKey("phone"), "+44 161 000 0000")
	setSetting(t, dp, shopdetails.SettingKey("website"), "https://mine.example")
	msg, err := cloudSaveShopDetails(ctx, dp, 4, map[string]string{"phone": "+44 161 111 1111", "website": "https://cloud.example"})
	if err != nil {
		t.Fatal(err)
	}
	var res struct{ Applied, Kept []string }
	_ = json.Unmarshal([]byte(msg), &res)
	if strings.Join(res.Applied, ",") != "phone" || strings.Join(res.Kept, ",") != "website" {
		t.Fatalf("result = %s, want applied [phone] kept [website]", msg)
	}
	if got, _, _ := dp.Settings.Get(ctx, shopdetails.SettingKey("phone")); got != "+44 161 111 1111" {
		t.Errorf("phone = %q, want the requested number", got)
	}
	if got, _, _ := dp.Settings.Get(ctx, shopdetails.SettingKey("website")); got != "https://mine.example" {
		t.Errorf("website = %q, the till's own value must win", got)
	}
	if strings.Contains(msg, "111 1111") {
		t.Error("the result must name fields, never values")
	}
}

func TestCloudSaveShopDetails_RefusesStaleNotSharedAndAdditionalTill(t *testing.T) {
	_, dp := customersRig(t)
	ctx := context.Background()
	setSetting(t, dp, shopdetails.KeyCloudProfile, `{"rev":5,"values":{}}`)
	var re *cloudsync.ReasonError
	if _, err := cloudSaveShopDetails(ctx, dp, 5, map[string]string{"city": "Leeds"}); !asReason(err, &re) || re.Key != "details_not_shared" {
		t.Fatalf("sharing undecided on a free shop: err=%v, want details_not_shared", err)
	}
	setSetting(t, dp, shopdetails.KeySharing, shopdetails.SharingOn)
	if _, err := cloudSaveShopDetails(ctx, dp, 4, map[string]string{"city": "Leeds"}); !asReason(err, &re) || re.Key != cloudsync.ReasonSettingStale {
		t.Fatalf("base_rev 4 vs stored 5: err=%v, want stale_version", err)
	}
	setSetting(t, dp, "sync.primary_url", "http://main.local:8080")
	if _, err := cloudSaveShopDetails(ctx, dp, 5, map[string]string{"city": "Leeds"}); !asReason(err, &re) || re.Key != "main_till_only" {
		t.Fatalf("additional till: err=%v, want main_till_only", err)
	}
}

func asReason(err error, target **cloudsync.ReasonError) bool {
	re, ok := err.(*cloudsync.ReasonError)
	if ok {
		*target = re
	}
	return ok
}
