package plugins

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/universaltill/universal-till/internal/db/plugindb"
)

// ut-docs#7273: the real host functions refuse pragma_ table functions.
func TestDBHostFunctionsRefusePragmaFunctions_7273(t *testing.T) {
	f := newDBFixture(t)
	hs := f.plugin("com.test.db.pragmafn", true, "db:own")
	ctx := context.Background()
	mustExec(t, f.exec(ctx, hs, "CREATE TABLE t(a)", ""), 0)

	n, _ := f.query(ctx, hs, "SELECT * FROM pragma_table_info('t')", "", dbDstCap)
	if n != hostErrInvalid {
		t.Fatalf("db_query = %d, want %d", n, hostErrInvalid)
	}
	if got := f.lastError(hs); got != "plugindb: statement refused" {
		t.Fatalf("db_error = %q, want %q", got, "plugindb: statement refused")
	}
	mustExec(t, f.exec(ctx, hs, "CREATE VIEW pv AS SELECT * FROM pragma_table_info('t')", ""), hostErrInvalid)

	h := stageImportDB(t, hs.pluginID, 1)
	ih := hostDBOpenImport(withHostState(ctx, hs), h)
	if ih < 0 {
		t.Fatalf("db_open_import = %d", ih)
	}
	if n, _ := f.queryH(ctx, hs, ih, "SELECT * FROM pragma_table_info('items')"); n != hostErrInvalid {
		t.Fatalf("db_query_h = %d, want %d", n, hostErrInvalid)
	}
	hs.dbev.imports.closeAll()
}

// stageCorruptImportDB stages a real SQLite file whose items table has a cell
// pointer set to the last two bytes of its page.
func stageCorruptImportDB(t *testing.T, pluginID string) int32 {
	t.Helper()
	srcRoot := t.TempDir()
	m := plugindb.NewManager(srcRoot, nil)
	st, err := m.Open(context.Background(), "src", plugindb.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Exec(context.Background(), "CREATE TABLE items(id INTEGER PRIMARY KEY, name TEXT)"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Exec(context.Background(), "INSERT INTO items(name) VALUES ('a')"); err != nil {
		t.Fatal(err)
	}
	rp, err := st.Query(context.Background(), "SELECT rootpage AS r FROM sqlite_master WHERE name='items'")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct{ R int }
	if err := json.Unmarshal(rp, &rows); err != nil || len(rows) != 1 {
		t.Fatalf("rootpage = %s, %v", rp, err)
	}
	dest := filepath.Join(t.TempDir(), "corrupt.db")
	if err := plugindb.SnapshotFile(context.Background(), filepath.Join(srcRoot, "src", plugindb.DBFileName), dest); err != nil {
		t.Fatal(err)
	}
	m.CloseAll()
	b, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	ps := int(binary.BigEndian.Uint16(b[16:18]))
	if ps == 1 {
		ps = 65536
	}
	off := (rows[0].R - 1) * ps
	if b[off] != 0x0d {
		t.Fatalf("root page type = %#x, want 0x0d", b[off])
	}
	binary.BigEndian.PutUint16(b[off+8:off+10], uint16(ps-2))
	if err := os.WriteFile(dest, b, 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := OpenImportFile(pluginID, dest)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { CloseImportFile(pluginID, h) })
	return h
}

// ut-docs#7241 line a: a corrupt import page is an error code, not a panic,
// and does not poison the event.
func TestDBOpenImportCorruptFileReturnsErrorCode_7241(t *testing.T) {
	f := newDBFixture(t)
	hs := f.plugin("com.test.db.corrupt", true, "db:own")
	ctx := context.Background()
	mustExec(t, f.exec(ctx, hs, "CREATE TABLE t(a)", ""), 0)
	mustExec(t, f.exec(ctx, hs, "INSERT INTO t(a) VALUES (1)", ""), 1)

	h := stageCorruptImportDB(t, hs.pluginID)
	ih := hostDBOpenImport(withHostState(ctx, hs), h)
	got := ih
	if ih >= 0 {
		got, _ = f.queryH(ctx, hs, ih, "SELECT name FROM items")
	}
	if got != hostErrInternal {
		t.Fatalf("corrupt import = %d, want %d", got, hostErrInternal)
	}
	if e := f.lastError(hs); e == "" {
		t.Fatal("db_error is empty")
	}
	if n, out := f.query(ctx, hs, "SELECT a FROM t", "", dbDstCap); n <= 0 || out != `[{"a":1}]` {
		t.Fatalf("own store after corrupt import = %d %q (%s)", n, out, fmt.Sprint(f.lastError(hs)))
	}
	hs.dbev.imports.closeAll()
}
