package plugins

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEveryInitInTestsClosesItsManager guards ut-docs#7901: plugins.Init
// starts WasmRuntime.startIdleSweep, a goroutine on the runtime's own
// context (not the ctx passed to Init), so t.Context() does not stop it. A
// test that never calls Close leaks it, and the leaked sweep's time.Now()
// races other tests' time.Local writes under `go test -race`.
//
// Every function (declaration or literal) in a repo *_test.go file that
// assigns the result of plugins.Init(...) (Init(...) inside package plugins)
// must contain a `<var>.Close(` call, normally
// `t.Cleanup(func() { <var>.Close(context.Background()) })` right after the
// error check. A helper that returns the manager closes it itself with
// t.Cleanup. Reviewed exception: same-line `// plugin-close:allow <reason>`
// on the Init line.
func TestEveryInitInTestsClosesItsManager(t *testing.T) {
	root := repoRootFor7901(t)
	var bad []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".claude", "vendor", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		bad = append(bad, initWithoutClose7901(path, src)...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bad {
		t.Error(b)
	}
}

// TestInitClosedGuardBites proves the checker itself flags a leak, accepts a
// close, and honours the reviewed exception.
func TestInitClosedGuardBites(t *testing.T) {
	const leak = `package x
import "testing"
func TestA(t *testing.T) {
	pm, err := plugins.Init(ctx, cfg, db)
	_ = pm; _ = err
}
`
	if got := initWithoutClose7901("a_test.go", []byte(leak)); len(got) != 1 {
		t.Fatalf("leak not flagged: %v", got)
	}
	const closed = `package x
func TestA(t *testing.T) {
	pm, err := plugins.Init(ctx, cfg, db)
	t.Cleanup(func() { pm.Close(context.Background()) })
}
`
	if got := initWithoutClose7901("a_test.go", []byte(closed)); len(got) != 0 {
		t.Fatalf("closed flagged: %v", got)
	}
	const allowed = `package x
func TestA(t *testing.T) {
	pm, err := plugins.Init(ctx, cfg, db) // plugin-close:allow handed to the server under test
}
`
	if got := initWithoutClose7901("a_test.go", []byte(allowed)); len(got) != 0 {
		t.Fatalf("allowed flagged: %v", got)
	}
	const inPkg = `package plugins
func TestA(t *testing.T) {
	m, err := Init(ctx, cfg, db)
}
`
	if got := initWithoutClose7901("a_test.go", []byte(inPkg)); len(got) != 1 {
		t.Fatalf("in-package leak not flagged: %v", got)
	}
}

func repoRootFor7901(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above " + dir)
		}
		dir = parent
	}
}

func initWithoutClose7901(path string, src []byte) []string {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.ParseComments)
	if err != nil {
		return []string{fmt.Sprintf("%s: parse error: %v", path, err)}
	}
	lines := strings.Split(string(src), "\n")
	inPkg := f.Name.Name == "plugins"

	isInit := func(e ast.Expr) bool {
		call, ok := e.(*ast.CallExpr)
		if !ok {
			return false
		}
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			id, ok := fn.X.(*ast.Ident)
			return ok && id.Name == "plugins" && fn.Sel.Name == "Init"
		case *ast.Ident:
			return inPkg && fn.Name == "Init"
		}
		return false
	}
	hasClose := func(body *ast.BlockStmt, name string) bool {
		found := false
		ast.Inspect(body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Close" {
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == name {
						found = true
					}
				}
			}
			return !found
		})
		return found
	}

	var out []string
	var check func(body *ast.BlockStmt)
	check = func(body *ast.BlockStmt) {
		if body == nil {
			return
		}
		// Walk this function's statements; nested function literals are
		// checked on their own, so Init in them is judged against them.
		ast.Inspect(body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncLit:
				check(n.Body)
				return false
			case *ast.AssignStmt:
				if len(n.Rhs) != 1 || !isInit(n.Rhs[0]) {
					return true
				}
				pos := fset.Position(n.Pos())
				if pos.Line-1 < len(lines) && strings.Contains(lines[pos.Line-1], "plugin-close:allow") {
					return true
				}
				name := "_"
				if id, ok := n.Lhs[0].(*ast.Ident); ok {
					name = id.Name
				}
				if name == "_" || !hasClose(body, name) {
					out = append(out, fmt.Sprintf("%s:%d: plugins.Init result %q is never closed in this function. "+
						"Fix: right after the error check add `t.Cleanup(func() { %s.Close(context.Background()) })` "+
						"(a helper that returns the manager closes it itself); reviewed exception: same-line "+
						"`// plugin-close:allow <reason>` (ut-docs#7901: the leaked idle-sweep goroutine races under -race)",
						pos.Filename, pos.Line, name, nameOr(name)))
				}
			}
			return true
		})
	}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok {
			check(fd.Body)
		}
	}
	return out
}

func nameOr(n string) string {
	if n == "_" {
		return "pm"
	}
	return n
}
