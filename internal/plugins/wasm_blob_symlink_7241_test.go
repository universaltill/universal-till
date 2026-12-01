//go:build !windows

package plugins

import (
	"os"
	"path/filepath"
	"testing"
)

// ut-docs#7241 line c: blobDir refuses a symlink at plugin-data/<id> or
// plugin-data/<id>/blobs: nothing is written, read, listed or deleted through
// it. The data root itself may be a link (another drive).

func linkBlobsDirTo(t *testing.T, f *blobFixture, id, target string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(f.root, "plugin-data", id), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, f.blobDir(id)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

func TestBlobPutRefusesSymlinkedBlobsDir_7241(t *testing.T) {
	f := newBlobFixture(t)
	const id = "com.test.blob.link"
	f.plugin(id, 0, "blob:own")
	target := t.TempDir()
	linkBlobsDirTo(t, f, id, target)
	r := f.run(id, seq(put("a.bin", "x"))...)
	if r[0].Code >= 0 {
		t.Fatalf("put_open through a symlinked blobs dir = %d, want a negative code", r[0].Code)
	}
	ents, _ := os.ReadDir(target)
	if len(ents) != 0 {
		t.Fatalf("target dir holds %d files, want 0", len(ents))
	}
}

func assertReadsRefused(t *testing.T, f *blobFixture, id, target string) {
	t.Helper()
	const secret = "secret-bytes"
	if err := os.WriteFile(filepath.Join(target, "a.bin"), []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	r := f.run(id,
		map[string]any{"op": "get_open", "name": "a.bin"},
		map[string]any{"op": "delete", "name": "a.bin"},
		map[string]any{"op": "list", "cap": 4096},
	)
	if r[0].Code >= 0 {
		t.Errorf("get_open = %d, want negative", r[0].Code)
	}
	if r[1].Code >= 0 {
		t.Errorf("delete = %d, want negative", r[1].Code)
	}
	if r[2].Code >= 0 {
		t.Errorf("list = %d, want negative (it must not list the link target)", r[2].Code)
	}
	got, err := os.ReadFile(filepath.Join(target, "a.bin"))
	if err != nil || string(got) != secret {
		t.Fatalf("target file after refused ops = %q, %v; want %q", got, err, secret)
	}
}

func TestBlobReadsRefuseSymlinkedBlobsDir_7241(t *testing.T) {
	f := newBlobFixture(t)
	const id = "com.test.blob.link2"
	f.plugin(id, 0, "blob:own")
	target := t.TempDir()
	linkBlobsDirTo(t, f, id, target)
	assertReadsRefused(t, f, id, target)
}

func TestBlobRefusesSymlinkedPluginDir_7241(t *testing.T) {
	f := newBlobFixture(t)
	const id = "com.test.blob.link3"
	f.plugin(id, 0, "blob:own")
	target := t.TempDir()
	if err := os.MkdirAll(filepath.Join(target, "blobs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, "plugin-data"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(f.root, "plugin-data", id)); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if r := f.run(id, seq(put("b.bin", "x"))...); r[0].Code >= 0 {
		t.Fatalf("put_open = %d, want negative", r[0].Code)
	}
	if ents, _ := os.ReadDir(filepath.Join(target, "blobs")); len(ents) != 0 {
		t.Fatalf("target holds %d files, want 0", len(ents))
	}
	assertReadsRefused(t, f, id, filepath.Join(target, "blobs"))
}

func TestBlobStoreUnderSymlinkedDataRootStillWorks_7241(t *testing.T) {
	f := newBlobFixture(t)
	const id = "com.test.blob.rootlink"
	f.plugin(id, 0, "blob:own")
	real := t.TempDir()
	if err := os.Symlink(real, filepath.Join(f.root, "plugin-data")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	r := f.run(id, seq(put("a.bin", "abc"), []map[string]any{{"op": "get_open", "name": "a.bin"}})...)
	if r[2].Code != 0 {
		t.Fatalf("commit = %d, want 0", r[2].Code)
	}
	got, err := os.ReadFile(filepath.Join(real, id, "blobs", "a.bin"))
	if err != nil || string(got) != "abc" {
		t.Fatalf("blob under linked root = %q, %v; want 3 bytes abc", got, err)
	}
	if r[3].Code < 0 {
		t.Fatalf("get_open = %d, want a handle", r[3].Code)
	}
}
