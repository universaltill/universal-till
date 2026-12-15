package plugins

import (
	"context"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/secrets"
)

// ADR-0082 (ut-docs#1739): a manifest setting may declare `type: "secret"`
// so its value is masked on the settings page and sealed at rest regardless
// of the key's name. The only valid non-empty type today is "secret"; an
// unknown one fails at parse time with a clear message, the same way an
// unknown entry type does — not at persist time, and never silently.
func TestParseManifest_SettingTypeSecret(t *testing.T) {
	ok := `{"id":"t.p","name":"T","version":"1.0.0","runtime":"none",
		"settings":[{"key":"merchant_code","type":"secret"},{"key":"endpoint"}]}`
	m, err := ParseManifest(strings.NewReader(ok))
	if err != nil {
		t.Fatalf("type secret should be valid: %v", err)
	}
	if m.Settings[0].Type != SettingTypeSecret {
		t.Fatalf("Type = %q, want %q", m.Settings[0].Type, SettingTypeSecret)
	}
	if m.Settings[1].Type != "" {
		t.Fatalf("undeclared Type = %q, want empty", m.Settings[1].Type)
	}

	bad := `{"id":"t.p","name":"T","version":"1.0.0","runtime":"none",
		"settings":[{"key":"merchant_code","type":"password"}]}`
	_, err = ParseManifest(strings.NewReader(bad))
	if err == nil {
		t.Fatal("expected error for unknown setting type")
	}
	for _, want := range []string{"merchant_code", "password", "secret"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q should name the key, the bad type and the allowed type (%q)", err, want)
		}
	}
}

// Both the manifest declaration and the key-name heuristic make a setting
// secret; the manifest is the lookup table the settings page consults.
func TestManifest_SettingDeclaredSecret(t *testing.T) {
	m := &Manifest{Settings: []ManifestSetting{
		{Key: "merchant_code", Type: SettingTypeSecret},
		{Key: "endpoint"},
	}}
	if !m.SettingDeclaredSecret("merchant_code") {
		t.Fatal("merchant_code is declared secret")
	}
	if m.SettingDeclaredSecret("endpoint") {
		t.Fatal("endpoint is not declared secret")
	}
	if m.SettingDeclaredSecret("nope") {
		t.Fatal("an undeclared key is not declared secret")
	}
	var nilManifest *Manifest
	if nilManifest.SettingDeclaredSecret("merchant_code") {
		t.Fatal("nil manifest must be safe and report false")
	}
}

// plugins.IsSecretSettingKey is the name the settings page (and any other
// plugin-side caller) uses; it must be the very same rule internal/data
// seals on (secrets.IsSecretSettingKey), or a key could be masked in the UI
// yet stored in cleartext, or vice versa.
func TestIsSecretSettingKeyDelegatesToSecrets(t *testing.T) {
	for _, k := range []string{"stripe_secret_key", "sumup_api_key", "auth_value", "password", "key"} {
		if !IsSecretSettingKey(k) {
			t.Errorf("IsSecretSettingKey(%q) = false, want true", k)
		}
	}
	for _, k := range []string{"endpoint", "reader_id", "takeaway_rate_overrides"} {
		if IsSecretSettingKey(k) {
			t.Errorf("IsSecretSettingKey(%q) = true, want false", k)
		}
	}
}

// ut-docs#1737: ut-plugin-payment-stripe and ut-plugin-payment-sumup now
// declare `type: "secret"` explicitly on their credential settings, rather
// than relying solely on the IsSecretSettingKey name heuristic (both keys
// already matched it — see TestIsSecretSettingKeyDelegatesToSecrets — so
// this is a defense-in-depth/self-documentation change, not a behaviour
// change for these two keys). This test parses the real `settings` arrays
// shipped in each plugin's manifest.json (post ut-docs#1737) to prove they
// actually parse and declare what the plugin repos' own manifests claim —
// nothing before this exercised ParseManifest against these two real
// manifests' shape. sumup_affiliate_key is included: it also matches the
// name heuristic (ends in "_key") and is equally a credential, so it was
// declared alongside sumup_api_key even though the card's own text only
// named the latter.
func TestParseManifest_RealPaymentPluginSecretSettings(t *testing.T) {
	stripe := `{"id":"com.universaltill.payment-stripe","name":"Stripe Card Payments","version":"1.2.1","runtime":"wasm","entrypoint":"./bin/plugin.wasm","settings":[
		{"key":"stripe_secret_key","default_value":"","scope":"global","type":"secret"},
		{"key":"currency","default_value":"gbp","scope":"global"},
		{"key":"stripe_reader_id","default_value":"","scope":"register"}
	]}`
	m, err := ParseManifest(strings.NewReader(stripe))
	if err != nil {
		t.Fatalf("stripe manifest should parse: %v", err)
	}
	if !m.SettingDeclaredSecret("stripe_secret_key") {
		t.Error("stripe_secret_key should be declared secret")
	}
	for _, k := range []string{"currency", "stripe_reader_id"} {
		if m.SettingDeclaredSecret(k) {
			t.Errorf("%s should not be declared secret", k)
		}
	}

	sumup := `{"id":"com.universaltill.payment-sumup","name":"SumUp Card Payments","version":"1.1.1","runtime":"wasm","entrypoint":"./bin/plugin.wasm","settings":[
		{"key":"sumup_api_key","default_value":"","scope":"global","type":"secret"},
		{"key":"sumup_merchant_code","default_value":"","scope":"global"},
		{"key":"sumup_affiliate_key","default_value":"","scope":"global","type":"secret"},
		{"key":"currency","default_value":"eur","scope":"global"},
		{"key":"sumup_reader_id","default_value":"","scope":"register"}
	]}`
	m, err = ParseManifest(strings.NewReader(sumup))
	if err != nil {
		t.Fatalf("sumup manifest should parse: %v", err)
	}
	for _, k := range []string{"sumup_api_key", "sumup_affiliate_key"} {
		if !m.SettingDeclaredSecret(k) {
			t.Errorf("%s should be declared secret", k)
		}
	}
	for _, k := range []string{"sumup_merchant_code", "currency", "sumup_reader_id"} {
		if m.SettingDeclaredSecret(k) {
			t.Errorf("%s should not be declared secret", k)
		}
	}
}

// ut-plugin-tax-de 0.14.1 (ut-docs#7437) retypes fiskaly_api_key as
// `type: "secret"`. Its key name already sealed it at rest, so an upgrade
// must keep the stored sealed value untouched (not re-seed the default, not
// re-seal, not blank it).
func TestManifestUpgrade_TypedSecretKeepsStoredValue(t *testing.T) {
	db := setupTestDB(t)
	defer db.Close()
	ctx := context.Background()
	repo := data.NewPluginRepo(db)
	const pluginID = "com.test.taxde"
	const secretValue = `"fiskaly-live-key-canary-123"`

	old := &Manifest{ID: pluginID, Name: "T", Version: "0.14.0", Entrypoint: "./t", Runtime: "go",
		Settings: []ManifestSetting{{Key: "fiskaly_api_key", DefaultValue: ""}}}
	if err := PersistManifest(ctx, db, old, InstallOptions{SHA256: "h1", TrustLevel: "verified"}); err != nil {
		t.Fatalf("install 0.14.0: %v", err)
	}
	if err := repo.UpsertPluginSettingScoped(ctx, pluginID, "fiskaly_api_key", secretValue, "global", false); err != nil {
		t.Fatalf("store key: %v", err)
	}
	var sealedBefore string
	if err := db.QueryRowContext(ctx, `SELECT value_json FROM plugin_settings WHERE plugin_id = ? AND key = ?`, pluginID, "fiskaly_api_key").Scan(&sealedBefore); err != nil {
		t.Fatal(err)
	}
	if !secrets.IsSealed(sealedBefore) || strings.Contains(sealedBefore, "canary") {
		t.Fatalf("the key must be sealed by name before the upgrade, got %q", sealedBefore)
	}

	next := &Manifest{ID: pluginID, Name: "T", Version: "0.14.1", Entrypoint: "./t", Runtime: "go",
		Settings: []ManifestSetting{{Key: "fiskaly_api_key", Type: SettingTypeSecret, DefaultValue: ""}}}
	if err := PersistManifest(ctx, db, next, InstallOptions{SHA256: "h2", TrustLevel: "verified"}); err != nil {
		t.Fatalf("upgrade 0.14.1: %v", err)
	}

	var sealedAfter string
	var n int
	if err := db.QueryRowContext(ctx, `SELECT value_json FROM plugin_settings WHERE plugin_id = ? AND key = ?`, pluginID, "fiskaly_api_key").Scan(&sealedAfter); err != nil {
		t.Fatal(err)
	}
	if sealedAfter != sealedBefore {
		t.Fatalf("upgrade must leave the stored sealed value byte-identical: before %q after %q", sealedBefore, sealedAfter)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM plugin_settings WHERE plugin_id = ? AND key = ?`, pluginID, "fiskaly_api_key").Scan(&n); err != nil || n != 1 {
		t.Fatalf("want exactly one row, got %d err %v", n, err)
	}
	got, ok, err := repo.GetPluginSetting(ctx, pluginID, "fiskaly_api_key")
	if err != nil || !ok || got != secretValue {
		t.Fatalf("stored value must still open to %s, got %q ok=%v err=%v", secretValue, got, ok, err)
	}
}
