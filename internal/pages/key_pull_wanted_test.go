package pages

import (
	"testing"

	"github.com/universaltill/universal-till/internal/keypull"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Owner ruling 2026-12-16: core names no provider. The paid-shop key pull asks
// for the global secret settings that installed PAYMENT plugins declare in
// their verified manifests; other plugin types, per-till secrets and
// non-secret settings are never asked for (nor uploaded).
func TestKeyPullWanted_FromPaymentPluginManifests(t *testing.T) {
	mans := map[string]*plugins.Manifest{
		"com.example.pay": {ID: "com.example.pay", CanonicalType: "payment", Settings: []plugins.ManifestSetting{
			{Key: "api_key", Type: plugins.SettingTypeSecret, Scope: "global"},
			{Key: "merchant_code", Type: plugins.SettingTypeText, Scope: "global"},
			{Key: "till_pin", Type: plugins.SettingTypeSecret, Scope: "register"},
		}},
		"com.example.pay2": {ID: "com.example.pay2", CanonicalType: "payment", Settings: []plugins.ManifestSetting{
			{Key: "secret_key", Type: plugins.SettingTypeSecret}, // scope "" = global
		}},
		"com.example.ai": {ID: "com.example.ai", CanonicalType: "integration", Settings: []plugins.ManifestSetting{
			{Key: "api_key", Type: plugins.SettingTypeSecret, Scope: "global"},
		}},
	}
	got := keyPullWantedFrom([]string{"com.example.ai", "com.example.gone", "com.example.pay", "com.example.pay2"},
		func(id string) *plugins.Manifest { return mans[id] })
	want := []keypull.Wanted{{PluginID: "com.example.pay", SettingKey: "api_key"}, {PluginID: "com.example.pay2", SettingKey: "secret_key"}}
	if len(got) != len(want) {
		t.Fatalf("wanted = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("wanted = %v, want %v", got, want)
		}
	}
}
