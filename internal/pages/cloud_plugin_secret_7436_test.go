package pages

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/pluginsecretapply"
)

// ut-docs#7436 slice 2: a replica now holds a directive key, but
// set_plugin_secret is a main-till type: the hook refuses before it opens
// the seal or touches a plugin setting.
func TestCloudSetPluginSecret_RefusedOnReplicaWithKey(t *testing.T) {
	e := newUserDirectiveEnv(t)
	setReplica(t, e.dp)
	hooks := buildCloudHooks(e.dp, nil)
	if _, ok := hooks.DeviceExtra(t.Context())["directive_key"]; !ok {
		t.Fatal("replica has no key; the premise of this test is gone")
	}
	if _, err := os.Stat(paths.Data("secrets", "directive-x25519.key")); err != nil {
		t.Fatal(err)
	}
	var rows int
	count := func() int {
		if err := e.dp.Db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM plugin_settings`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	// A well-formed seal to the replica's own key (the shared vector's
	// recipient key is the one newUserDirectiveEnv installed), so the only
	// thing that can refuse it is the primary gate: without it the apply
	// would go on and fail with plugin_not_installed instead.
	raw, rerr := os.ReadFile(filepath.Join("internal", "pluginsecretapply", "testdata", "plugin-secret-v1.json"))
	if rerr != nil {
		t.Fatal(rerr)
	}
	var v vectorFile
	if rerr := json.Unmarshal(raw, &v); rerr != nil {
		t.Fatal(rerr)
	}
	c := v.CasesV2.Cases[0]
	e.dp.Cfg.Marketplace.StoreID = v.StoreID
	before := count()
	msg, err := hooks.SetPluginSecret(t.Context(), cloudsync.PluginSecretDirective{
		DirectiveID: c.DirectiveID, Type: v.Type, PluginID: c.PluginID,
		SettingKey: c.SettingKey, Ver: 3, SecretSealed: c.SecretSealed,
	})
	if err == nil || err.Error() != pluginsecretapply.ReasonNotAllowed {
		t.Fatalf("replica result = %q, %v; want the not_allowed refusal", msg, err)
	}
	if count() != before {
		t.Fatal("a replica wrote a plugin setting")
	}
}
