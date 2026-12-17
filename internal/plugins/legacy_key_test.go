package plugins

import (
	"context"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
)

// Manifest `legacy_key`: a one-time copy of a core settings key into the
// plugin's own setting. Provider-neutral: the second provider here ("demo")
// needs no core change.

const legacyDemoKey = "payments.demo.credential_source"

func legacyManifest(id, def, legacy string) *Manifest {
	m := paymentManifest(id, "demo")
	m.Settings = []ManifestSetting{{Key: "credential_source", LegacyKey: legacy}}
	if def != "" {
		m.Settings[0].DefaultValue = def
	}
	return m
}

func setCore(t *testing.T, d *db.DB, key, val string) {
	t.Helper()
	if _, err := d.DB.Exec(`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, datetime('now')) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, val); err != nil {
		t.Fatal(err)
	}
}

func pluginVal(t *testing.T, d *db.DB, id string) string {
	t.Helper()
	v, _, err := data.NewPluginRepo(d.DB).GetPluginSetting(context.Background(), id, "credential_source")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestLegacyKey_CopiedOnceNeverOverwritten(t *testing.T) {
	d := openRealDB(t)
	ctx := context.Background()
	setCore(t, d, legacyDemoKey, "app")
	m := legacyManifest("com.example.demo", "", legacyDemoKey)
	if err := PersistManifest(ctx, d.DB, m, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := pluginVal(t, d, m.ID); got != `"app"` {
		t.Fatalf("plugin setting = %q, want copied \"app\"", got)
	}
	// the operator changes the plugin setting; the core key is still "app":
	// an update must not copy again.
	if err := data.NewPluginRepo(d.DB).UpsertPluginSettingScoped(ctx, m.ID, "credential_source", `"own"`, "global", false); err != nil {
		t.Fatal(err)
	}
	if err := PersistManifest(ctx, d.DB, m, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := pluginVal(t, d, m.ID); got != `"own"` {
		t.Fatalf("a set value was overwritten: %q", got)
	}
	var core string
	if err := d.DB.QueryRow(`SELECT value FROM settings WHERE key = ?`, legacyDemoKey).Scan(&core); err != nil || core != "app" {
		t.Fatalf("the core key must stay: %q %v", core, err)
	}
}

func TestLegacyKey_DefaultCountsAsUnset_UnsetLegacyDoesNothing(t *testing.T) {
	d := openRealDB(t)
	ctx := context.Background()
	a := legacyManifest("com.example.demoa", "own", legacyDemoKey)
	if err := PersistManifest(ctx, d.DB, a, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := pluginVal(t, d, a.ID); got != `"own"` {
		t.Fatalf("no legacy value: plugin keeps its default, got %q", got)
	}
	setCore(t, d, legacyDemoKey, "app")
	a.Version = "1.0.1"
	if err := PersistManifest(ctx, d.DB, a, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := pluginVal(t, d, a.ID); got != `"app"` {
		t.Fatalf("a never-edited default is replaced by the legacy value, got %q", got)
	}
}

func TestLegacyKey_OnlyDeclaredKeysAreRead(t *testing.T) {
	d := openRealDB(t)
	setCore(t, d, legacyDemoKey, "app")
	m := legacyManifest("com.example.demob", "", "")
	if err := PersistManifest(context.Background(), d.DB, m, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := pluginVal(t, d, m.ID); got == `"app"` {
		t.Fatalf("a setting without legacy_key must not read any core key")
	}
}

func TestLegacyKey_Validation(t *testing.T) {
	for _, key := range []string{"payments.demo.api_key", "payments.demo.secret", "auth.pin_token", "Payments", "a..b", "payments.demo/x", "../x"} {
		if err := validateLegacyKeys(legacyManifest("x", "", key)); err == nil {
			t.Errorf("legacy_key %q must be refused", key)
		}
	}
	sec := legacyManifest("x", "", legacyDemoKey)
	sec.Settings[0].Type = SettingTypeSecret
	if err := validateLegacyKeys(sec); err == nil || !strings.Contains(err.Error(), "secret") {
		t.Errorf("a secret setting must refuse legacy_key, got %v", err)
	}
	if err := validateLegacyKeys(legacyManifest("x", "", legacyDemoKey)); err != nil {
		t.Errorf("plain key refused: %v", err)
	}
}

func TestLegacyKey_OnlyOnVersionChange_UpdateCopiesReinstallDoesNot(t *testing.T) {
	d := openRealDB(t)
	ctx := context.Background()
	repo := data.NewPluginRepo(d.DB)
	// 1.11.0 installed before the plugin declared legacy_key; the shop used the core key.
	old := legacyManifest("com.example.demov", "", "")
	old.Version = "1.11.0"
	if err := PersistManifest(ctx, d.DB, old, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	setCore(t, d, legacyDemoKey, "app")
	upd := legacyManifest("com.example.demov", "", legacyDemoKey)
	upd.Version = "1.12.0"
	if err := PersistManifest(ctx, d.DB, upd, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := pluginVal(t, d, upd.ID); got != `"app"` {
		t.Fatalf("update 1.11.0 -> 1.12.0 must copy, got %q", got)
	}
	// the shop switches the plugin back to its own key; a reinstall of 1.12.0 must not repeat.
	if err := repo.UpsertPluginSettingScoped(ctx, upd.ID, "credential_source", `""`, "global", false); err != nil {
		t.Fatal(err)
	}
	if err := PersistManifest(ctx, d.DB, upd, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := pluginVal(t, d, upd.ID); got != `""` {
		t.Fatalf("a reinstall of the same version must not copy again, got %q", got)
	}
	// rollback to 1.11.0 deletes nothing of what the plugin or core holds.
	if err := repo.UpsertPluginSettingScoped(ctx, upd.ID, "credential_source", `"own"`, "global", false); err != nil {
		t.Fatal(err)
	}
	if err := PersistManifest(ctx, d.DB, old, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	var core string
	if err := d.DB.QueryRow(`SELECT value FROM settings WHERE key = ?`, legacyDemoKey).Scan(&core); err != nil || core != "app" {
		t.Fatalf("core key lost: %q %v", core, err)
	}
}

func TestMigrateSettings_RenameBeyondLegacyKey(t *testing.T) {
	d := openRealDB(t)
	ctx := context.Background()
	setCore(t, d, "payments.demo.mode", "live")
	m := paymentManifest("com.example.demom", "demo")
	m.Settings = []ManifestSetting{{Key: "account_mode"}}
	m.MigrateSettings = []ManifestSettingMigration{{From: "payments.demo.mode", To: "account_mode", Once: true}}
	if err := PersistManifest(ctx, d.DB, m, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	v, _, _ := data.NewPluginRepo(d.DB).GetPluginSetting(ctx, m.ID, "account_mode")
	if v != `"live"` {
		t.Fatalf("migrate_settings did not copy: %q", v)
	}
	bad := paymentManifest("x", "demo")
	bad.Settings = []ManifestSetting{{Key: "k"}}
	for _, mg := range []ManifestSettingMigration{
		{From: "payments.demo.mode", To: "k"},                // once missing
		{From: "payments.demo.mode", To: "nope", Once: true}, // undeclared target
		{From: "payments.demo.api_key", To: "k", Once: true}, // secret source
	} {
		bad.MigrateSettings = []ManifestSettingMigration{mg}
		if validateLegacyKeys(bad) == nil {
			t.Errorf("%+v must be refused", mg)
		}
	}
}
