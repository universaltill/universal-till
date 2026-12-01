package plugins

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// ut-docs#7230: the store a guest's db_exec/db_query opens carries the
// manifest's retention.keep_years into plugindb.Options, so a retention
// (fiscal) plugin's database runs synchronous=FULL (2) and every other
// plugin stays NORMAL (1). Plugin SQL can no longer read pragmas (pragma_
// table functions are refused, ut-docs#7273), so this asserts the hand-over:
// the options the open path builds, after a real db_exec. The synchronous
// value per KeepYears is pinned in plugindb/durability_7230_test.go.
func TestDBOpenPathAppliesRetentionDurability_7230(t *testing.T) {
	f := newDBFixture(t)
	install := func(id, retention string) *hostState {
		t.Helper()
		dir := filepath.Join(f.root, "plugins", id, "1.0.0")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		manifest := fmt.Sprintf(`{"id":%q,"name":"t","version":"1.0.0","entrypoint":"./plugin.wasm","runtime":"wasm","db":{"migrations":"migrations"}%s}`, id, retention)
		if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o600); err != nil {
			t.Fatal(err)
		}
		seedPlugin(t, f.db, id)
		grantPerm(t, f.db, id, "db:own")
		return &hostState{pluginID: id, db: f.db}
	}
	ctx := context.Background()
	for _, tc := range []struct {
		id, retention string
		want          int
	}{
		{"com.test.db.fiscal", `,"retention":{"keep_years":10}`, 10},
		{"com.test.db.plain", ``, 0},
	} {
		hs := install(tc.id, tc.retention)
		mustExec(t, f.exec(ctx, hs, "CREATE TABLE t(id INTEGER PRIMARY KEY)", ""), 0)
		if o := hs.dbOptions(); o.KeepYears != tc.want || !o.NoMigrate {
			t.Errorf("%s: dbOptions KeepYears = %d NoMigrate = %v, want %d true", tc.id, o.KeepYears, o.NoMigrate, tc.want)
		}
	}
}
