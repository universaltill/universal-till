package plugins

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/universaltill/universal-till/internal/db/plugindb"
)

// ut-docs#7240: retention that cannot be read fails closed.

func writeManifest(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func skipIfRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads a chmod 000 directory")
	}
}

func chmodDir(t *testing.T, d string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(d, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(d, 0o755) })
}

func TestRetentionFromTree_UnreadableFailsClosed(t *testing.T) {
	const id = "com.test.u"
	cases := map[string]func(t *testing.T, base string){
		"not json": func(t *testing.T, base string) {
			writeManifest(t, filepath.Join(base, id, "versions", "1.0.0"), `not json`)
		},
		"empty file": func(t *testing.T, base string) {
			writeManifest(t, filepath.Join(base, id, "versions", "1.0.0"), ``)
		},
		"symlinked manifest": func(t *testing.T, base string) {
			d := filepath.Join(base, id, "versions", "1.0.0")
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
			real := filepath.Join(t.TempDir(), "m.json")
			if err := os.WriteFile(real, []byte(`{"id":"`+id+`","retention":{"keep_years":6}}`), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, filepath.Join(d, "manifest.json")); err != nil {
				t.Skip("symlinks unavailable")
			}
		},
		"manifest.json is a directory": func(t *testing.T, base string) {
			if err := os.MkdirAll(filepath.Join(base, id, "versions", "1.0.0", "manifest.json"), 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"unreadable permissions": func(t *testing.T, base string) {
			if os.Geteuid() == 0 {
				t.Skip("root reads a chmod 000 file")
			}
			d := filepath.Join(base, id, "versions", "1.0.0")
			writeManifest(t, d, `{"id":"`+id+`"}`)
			if err := os.Chmod(filepath.Join(d, "manifest.json"), 0); err != nil {
				t.Fatal(err)
			}
		},
		"root is a symlink": func(t *testing.T, base string) {
			target := t.TempDir()
			writeManifest(t, filepath.Join(target, "versions", "1.0.0"), `{"id":"`+id+`"}`)
			if err := os.Symlink(target, filepath.Join(base, id)); err != nil {
				t.Skip("symlinks unavailable")
			}
		},
		"versions dir chmod 000": func(t *testing.T, base string) {
			skipIfRoot(t)
			writeManifest(t, filepath.Join(base, id, "1.0.0"), `{"id":"`+id+`"}`)
			writeManifest(t, filepath.Join(base, id, "versions", "0.9.0"), `{"id":"`+id+`","retention":{"keep_years":10}}`)
			chmodDir(t, filepath.Join(base, id, "versions"), 0)
		},
		"snapshot dir chmod 000": func(t *testing.T, base string) {
			skipIfRoot(t)
			writeManifest(t, filepath.Join(base, id, "1.0.0"), `{"id":"`+id+`"}`)
			writeManifest(t, filepath.Join(base, id, "versions", "0.9.0"), `{"id":"`+id+`","retention":{"keep_years":10}}`)
			chmodDir(t, filepath.Join(base, id, "versions", "0.9.0"), 0)
		},
		"live version dir chmod 000": func(t *testing.T, base string) {
			skipIfRoot(t)
			writeManifest(t, filepath.Join(base, id, "1.0.0"), `{"id":"`+id+`"}`)
			writeManifest(t, filepath.Join(base, id, "0.9.0"), `{"id":"`+id+`","retention":{"keep_years":10}}`)
			chmodDir(t, filepath.Join(base, id, "0.9.0"), 0)
		},
		"versions is a dangling symlink": func(t *testing.T, base string) {
			writeManifest(t, filepath.Join(base, id, "1.0.0"), `{"id":"`+id+`"}`)
			if err := os.Symlink(filepath.Join(base, "nowhere"), filepath.Join(base, id, "versions")); err != nil {
				t.Skip("symlinks unavailable")
			}
		},
		"tree missing": func(t *testing.T, base string) {},
		"tree empty": func(t *testing.T, base string) {
			if err := os.MkdirAll(filepath.Join(base, id), 0o755); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			setup(t, base)
			y, r, err := retentionFromTree(base, id, "")
			if !errors.Is(err, errRetentionUnreadable) {
				t.Fatalf("err = %v (years %d %q), want errRetentionUnreadable", err, y, r)
			}
		})
	}
}

func TestRetentionFromTree_NoRetentionBlockIsZero(t *testing.T) {
	base := t.TempDir()
	const id = "com.test.z"
	writeManifest(t, filepath.Join(base, id), `{"id":"com.test.z"}`)
	writeManifest(t, filepath.Join(base, id, "1.0.0"), `{"id":"com.test.z","retention":{"keep_years":0}}`)
	writeManifest(t, filepath.Join(base, id, "versions", "0.9.0"), `{"id":"com.test.z"}`)
	y, r, err := retentionFromTree(base, id, "")
	if err != nil || y != 0 || r != "" {
		t.Fatalf("got %d %q %v, want 0 \"\" nil", y, r, err)
	}
}

func TestRetentionFromTree_UnreadableSnapshotPoisonsLongest(t *testing.T) {
	base := t.TempDir()
	const id = "com.test.p"
	writeManifest(t, filepath.Join(base, id, "versions", "2.0.0"), `{"retention":{"keep_years":6,"reason_key":"b"}}`)
	writeManifest(t, filepath.Join(base, id, "versions", "1.0.0"), `not json`)
	if _, _, err := retentionFromTree(base, id, ""); !errors.Is(err, errRetentionUnreadable) {
		t.Fatalf("err = %v, want errRetentionUnreadable (an old snapshot may have declared longer)", err)
	}
}

func TestUninstallPluginTree_UnreadableManifestHoldsData(t *testing.T) {
	db := managerTestDB(t)
	ctx := context.Background()
	id := "com.test.corrupt"
	base, clk, root := lifecycleFixture(t, id, 0, "")
	seedInstalledPlugin(t, db, id, "CORRUPT", "1.0.0", "none", true)
	if err := os.WriteFile(filepath.Join(base, id, "versions", "1.0.0", "manifest.json"), []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := UninstallPluginTree(ctx, db, base, id); err != nil {
		t.Fatalf("uninstall must succeed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, id)); !os.IsNotExist(err) {
		t.Fatalf("code tree should be removed: %v", err)
	}
	if len(removedEntries(t, root)) != 1 {
		t.Fatal("data must be moved aside, not deleted")
	}
	clk.t = clk.t.AddDate(50, 0, 0)
	if err := DeletePluginDataNow(ctx, id); !errors.Is(err, plugindb.ErrRetentionUnknown) {
		t.Fatalf("DeletePluginDataNow = %v, want ErrRetentionUnknown", err)
	}
	if purged, err := PrunePluginData(); err != nil || len(purged) != 0 {
		t.Fatalf("prune purged %v, %v", purged, err)
	}
	if len(removedEntries(t, root)) != 1 {
		t.Fatal("data must survive")
	}
}

func TestPluginRetention_UnknownWhenUnreadable(t *testing.T) {
	base := t.TempDir()
	const id = "com.test.pr"
	writeManifest(t, filepath.Join(base, id, "versions", "1.0.0"), `not json`)
	y, r, unknown := PluginRetention(context.Background(), nil, base, id)
	if !unknown || y != 0 || r != "" {
		t.Fatalf("got %d %q %v, want unknown", y, r, unknown)
	}
	writeManifest(t, filepath.Join(base, id, "versions", "1.0.0"), `{"id":"com.test.pr"}`)
	if _, _, unknown := PluginRetention(context.Background(), nil, base, id); unknown {
		t.Fatal("readable manifest reported unknown")
	}
	if y, r, unknown := PluginRetention(context.Background(), nil, base, "../x"); y != 0 || r != "" || unknown {
		t.Fatal("invalid id must be 0,\"\",false")
	}
}

func TestRetentionFromTree_TempDirsAndStrayEntriesIgnored(t *testing.T) {
	base := t.TempDir()
	const id = "com.test.tmp"
	writeManifest(t, filepath.Join(base, id, "1.0.0"), `{"id":"com.test.tmp","retention":{"keep_years":3}}`)
	writeManifest(t, filepath.Join(base, id, "versions", "0.9.0"), `{"id":"com.test.tmp"}`)
	writeManifest(t, filepath.Join(base, id, ".restore-123"), `{"retention":`)
	writeManifest(t, filepath.Join(base, id, "versions", ".store-456"), `{"retention":`)
	if err := os.WriteFile(filepath.Join(base, id, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, id, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	y, _, err := retentionFromTree(base, id, "")
	if err != nil || y != 3 {
		t.Fatalf("got %d %v, want 3 nil", y, err)
	}
}
