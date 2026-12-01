package plugindb

import (
	"database/sql"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openRaw(p string) (*sql.DB, error) { return sql.Open("sqlite", "file:"+p) }

func connPragma(t *testing.T, c *sql.Conn, name string) int {
	t.Helper()
	var v int
	if err := c.QueryRowContext(ctx, "PRAGMA "+name).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// ut-docs#7241 line a: import files open with cell_size_check and no mmap.
func TestOpenImportSetsCellSizeCheckAndNoMmap_7241(t *testing.T) {
	d, err := OpenImport(ctx, makeSQLite(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for name, want := range map[string]int{"cell_size_check": 1, "mmap_size": 0, "query_only": 1, "trusted_schema": 0} {
		if got := connPragma(t, d.conn, name); got != want {
			t.Errorf("PRAGMA %s = %d, want %d", name, got, want)
		}
	}
}

// corruptCellFile writes a one-table file whose first cell pointer on page 2
// points to the last two bytes of the page.
func corruptCellFile(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(makeSQLite(t))
	if err != nil {
		t.Fatal(err)
	}
	ps := int(binary.BigEndian.Uint16(b[16:18]))
	if ps == 1 {
		ps = 65536
	}
	if b[ps] != 0x0d {
		t.Fatalf("page 2 type = %#x, want leaf table 0x0d", b[ps])
	}
	binary.BigEndian.PutUint16(b[ps+8:ps+10], uint16(ps-2))
	p := filepath.Join(t.TempDir(), "corrupt.db")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// Passes without the pragma too (SQLite already catches this pointer);
// TestOpenImportSetsCellSizeCheckAndNoMmap_7241 is the discriminating test.
func TestOpenImportCorruptCellIsACleanError_7241(t *testing.T) {
	d, err := OpenImport(ctx, corruptCellFile(t))
	if err == nil {
		_, err = d.Query(ctx, `SELECT a FROM t`)
	}
	if err == nil || !strings.Contains(err.Error(), "malformed") {
		t.Fatalf("err = %v, want a malformed error", err)
	}
	if d != nil {
		if cerr := d.Close(); cerr != nil {
			t.Fatalf("Close = %v", cerr)
		}
	}
}

func TestLiveStoreDoesNotGetImportPragmas_7241(t *testing.T) {
	s := pragmaStore(t)
	if got := connPragma(t, s.conn, "cell_size_check"); got != 0 {
		t.Fatalf("live store cell_size_check = %d, want 0", got)
	}
}
