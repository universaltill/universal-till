//go:build !wasip1

package plugin

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"testing"
)

// ut-docs#7470: ImportFile.OpenMember opens one member of a staged ZIP as
// its own import handle; FakeHost backs it with a real archive/zip.

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, body := range files {
		fw, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write([]byte(body))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestFakeHost_OpenMember_7470(t *testing.T) {
	h := NewFakeHost()
	inner := zipOf(t, map[string]string{"img/a.jpg": "JPEG"})
	h.ImportFiles[3] = zipOf(t, map[string]string{"backup.db": "SQLITE", "documents.zip": string(inner)})
	UseFakeHost(t, h)

	root := ImportFileHandle(3)
	m, err := root.OpenMember("backup.db")
	if err != nil {
		t.Fatalf("OpenMember: %v", err)
	}
	if n, err := m.Size(); err != nil || n != 6 {
		t.Fatalf("size = %d, %v", n, err)
	}
	if b, _ := io.ReadAll(m); string(b) != "SQLITE" {
		t.Fatalf("member = %q", b)
	}
	docs, err := root.OpenMember("documents.zip")
	if err != nil {
		t.Fatal(err)
	}
	photo, err := docs.OpenMember("img/a.jpg")
	if err != nil {
		t.Fatalf("nested OpenMember: %v", err)
	}
	if b, _ := io.ReadAll(photo); string(b) != "JPEG" {
		t.Fatalf("photo = %q", b)
	}
	if _, err := root.OpenMember("missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing member: %v, want ErrNotFound", err)
	}
	for _, bad := range []string{"../x", "/x", "a//b", "a/", "", "a\\b"} {
		if _, err := root.OpenMember(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("name %q: %v, want ErrInvalid", bad, err)
		}
	}
	if _, err := ImportFileHandle(99).OpenMember("backup.db"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown handle: %v, want ErrNotFound", err)
	}
	h.ImportFiles[40] = []byte("not a zip")
	if _, err := ImportFileHandle(40).OpenMember("x"); !errors.Is(err, ErrInvalid) {
		t.Errorf("non-zip parent: %v, want ErrInvalid", err)
	}
}

// Like the till, the file-rows import sandbox refuses it.
func TestFakeHost_OpenMemberDeniedInSandbox_7470(t *testing.T) {
	h := NewFakeHost()
	h.FileImport = true
	h.ImportFiles[3] = zipOf(t, map[string]string{"a": "b"})
	UseFakeHost(t, h)
	if _, err := ImportFileHandle(3).OpenMember("a"); !errors.Is(err, ErrDenied) {
		t.Fatalf("sandbox: %v, want ErrDenied", err)
	}
}
