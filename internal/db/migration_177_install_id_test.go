package db

import (
	"path/filepath"
	"regexp"
	"testing"
)

// ut-docs#7436 review round 5: 177 gives every installed plugin a random
// install id (made at install, gone at uninstall), so the cloud tells a
// reinstall from a save. A plugin installed before the update gets one at the
// first start after it.
func TestMigration177_InstallIDForExistingPlugins(t *testing.T) {
	// Everything below 177 (173 to 176 come from other pull requests).
	d, err := openRaw(filepath.Join(t.TempDir(), "pre177.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.migrateUpTo(176); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"com.example.a", "com.example.b"} {
		if _, err := d.DB.Exec(`INSERT INTO plugin_catalog(id,version,name,description,runtime,entrypoint,package_url,sha256,author,website,tags_json,is_deprecated,min_pos_version,api_version,published_at) VALUES(?,'1.0.0','N','d','none','','url','sha','a','w','[]',0,'0.0.0','1',datetime('now'))`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := d.DB.Exec(`INSERT INTO plugins(id,name,version,entrypoint) VALUES(?,'N','1.0.0','')`, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.migrateUpTo(177); err != nil {
		t.Fatalf("migrateUpTo(177): %v", err)
	}
	ids := map[string]bool{}
	rows, err := d.DB.Query(`SELECT install_id FROM plugins`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(v) {
			t.Fatalf("install id %q, want 32 hex characters", v)
		}
		ids[v] = true
	}
	if len(ids) != 2 {
		t.Fatalf("install ids %v, want two different ones", ids)
	}
}
