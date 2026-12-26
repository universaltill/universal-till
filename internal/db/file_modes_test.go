//go:build !windows

package db

import (
	"os"
	"path/filepath"
	"testing"
)

// The database and its backups are readable by the till's own OS user only,
// on a new and on an existing install.
func TestDatabaseAndBackupsAreOwnerOnly(t *testing.T) {
	for _, old := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
		if old {
			if err := os.MkdirAll(filepath.Join(filepath.Dir(path), "backups"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		d, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		snap, err := Snapshot(d.DB, path)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{path, path + "-wal", path + "-shm", snap, filepath.Dir(snap)} {
			fi, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm()&0o077 != 0 {
				t.Errorf("existing install %v: %s is %v, want owner only", old, filepath.Base(p), fi.Mode().Perm())
			}
		}
		_ = d.Close()
	}
}
