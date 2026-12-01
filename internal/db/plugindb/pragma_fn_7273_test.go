package plugindb

import (
	"errors"
	"strings"
	"testing"
)

func pragmaStore(t *testing.T) *Store {
	t.Helper()
	m, _ := newMgr(t)
	t.Cleanup(m.CloseAll)
	s, err := m.Open(ctx, "pfn", Options{Migrations: []Migration{{1, "init", `CREATE TABLE t(v TEXT);`}}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

var pragmaFnStatements = []string{
	`SELECT * FROM pragma_table_info('x')`,
	`SELECT * FROM PRAGMA_Table_Info('x')`,
	`SELECT * FROM "pragma_table_info"('x')`,
	`SELECT * FROM [pragma_index_list]('x')`,
	"SELECT * FROM `pragma_table_xinfo`('x')",
	`SELECT 1 /* c */ FROM/**/pragma_function_list`,
	`SELECT (SELECT count(*) FROM pragma_table_info('t'))`,
	`WITH c AS (SELECT * FROM pragma_table_info('t')) SELECT * FROM c`,
	`CREATE VIEW pv AS SELECT * FROM pragma_table_info('t')`,
}

// ut-docs#7273: every pragma_ table-valued function is refused in plugin SQL.
func TestPragmaTableFunctionsRefused_7273(t *testing.T) {
	s := pragmaStore(t)
	for _, q := range pragmaFnStatements {
		if _, err := s.Query(ctx, q); !errors.Is(err, ErrStatementRefused) {
			t.Errorf("Query(%q) err = %v, want ErrStatementRefused", q, err)
		}
		if _, err := s.Exec(ctx, q); !errors.Is(err, ErrStatementRefused) {
			t.Errorf("Exec(%q) err = %v, want ErrStatementRefused", q, err)
		}
	}
}

func TestSqliteMasterStillReadable_7273(t *testing.T) {
	s := pragmaStore(t)
	b, err := s.Query(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name='t'`)
	if err != nil || string(b) != `[{"name":"t"}]` {
		t.Fatalf("sqlite_master = %s, %v; want [{\"name\":\"t\"}]", b, err)
	}
}

func TestPragmaTextInArgsIsAllowed_7273(t *testing.T) {
	s := pragmaStore(t)
	n, err := s.Exec(ctx, `INSERT INTO t(v) VALUES(?)`, "pragma_table_info")
	if err != nil || n != 1 {
		t.Fatalf("insert = %d, %v; want 1 row", n, err)
	}
	b, err := s.Query(ctx, `SELECT v FROM t WHERE v = ?`, "pragma_table_info")
	if err != nil || string(b) != `[{"v":"pragma_table_info"}]` {
		t.Fatalf("select = %s, %v", b, err)
	}
	// Documented false positive: the bytes in the SQL text are refused.
	if _, err := s.Query(ctx, `SELECT 'pragma_x'`); !errors.Is(err, ErrStatementRefused) {
		t.Fatalf("literal in SQL text err = %v, want ErrStatementRefused", err)
	}
}

func TestMigrationWithPragmaFunctionFailsInstall_7273(t *testing.T) {
	m, _ := newMgr(t)
	defer m.CloseAll()
	m1 := Migration{1, "a", `CREATE TABLE a(x);`}
	m2 := Migration{2, "b", `CREATE TABLE b AS SELECT name FROM pragma_table_info('a');`}
	_, err := m.MigrateForInstall(ctx, "mig", "", "1.0.0", Options{Migrations: []Migration{m1, m2}})
	if !errors.Is(err, ErrStatementRefused) {
		t.Fatalf("MigrateForInstall err = %v, want ErrStatementRefused", err)
	}
	s, err := m.Open(ctx, "mig", Options{Migrations: []Migration{m1}})
	if err != nil {
		t.Fatal(err)
	}
	if got := appliedVersions(t, m, "mig"); len(got) != 1 || got[0] != 1 {
		t.Fatalf("applied = %v, want [1]", got)
	}
	b, err := s.Query(ctx, `SELECT name FROM sqlite_master WHERE name='b'`)
	if err != nil || string(b) != `[]` {
		t.Fatalf("table b exists: %s, %v", b, err)
	}
	// Comment false positive, pinned.
	if _, err := splitMigration("CREATE TABLE a(x); -- uses pragma_table_info\n"); !errors.Is(err, ErrStatementRefused) {
		t.Fatalf("splitMigration comment err = %v, want ErrStatementRefused", err)
	}
}

func TestImportQueryRefusesPragmaFunctions_7273(t *testing.T) {
	d, err := OpenImport(ctx, makeSQLite(t))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, q := range pragmaFnStatements[:4] {
		if _, err := d.Query(ctx, q); !errors.Is(err, ErrStatementRefused) {
			t.Errorf("import Query(%q) err = %v, want ErrStatementRefused", q, err)
		}
	}
}

// A view written by the import file's author hides the name from the statement
// text; trusted_schema=0 is the backstop.
func TestImportViewWithPragmaFunctionIsUnsafe_7273(t *testing.T) {
	p := makeSQLite(t)
	w, err := openRaw(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Exec(`CREATE VIEW v AS SELECT * FROM pragma_table_info('t')`); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	d, err := OpenImport(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	_, err = d.Query(ctx, `SELECT * FROM v`)
	if err == nil || !strings.Contains(err.Error(), "unsafe use of virtual table") {
		t.Fatalf("err = %v, want unsafe use of virtual table", err)
	}
}
