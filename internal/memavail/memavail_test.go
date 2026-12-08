package memavail

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAvailableFrom(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "meminfo")
	if err := os.WriteFile(good, []byte("MemTotal:  8000000 kB\nMemAvailable:    65536 kB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v, ok := AvailableFrom(good); !ok || v != 64<<20 {
		t.Fatalf("AvailableFrom = %d,%v want 67108864,true", v, ok)
	}
	if _, ok := AvailableFrom(filepath.Join(dir, "missing")); ok {
		t.Fatal("missing file must be ok=false")
	}
	bad := filepath.Join(dir, "bad")
	if err := os.WriteFile(bad, []byte("MemAvailable: lots kB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := AvailableFrom(bad); ok {
		t.Fatal("unparseable value must be ok=false")
	}
}
