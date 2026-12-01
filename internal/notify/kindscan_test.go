package notify

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Guard 2 (kind-literal scan, ut-docs#6386): outside internal/notify, every
// notify.Item literal names its Kind with a notify.Kind* constant and every
// Resolve(ctx, kind, key) call passes one, never a string literal. A free-text
// kind would otherwise reach Raise and only fail at run time.

func isKindConst(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == "notify" && strings.HasPrefix(sel.Sel.Name, "Kind")
}

// scanKindLiterals returns "file:line: message" for each offence in src.
func scanKindLiterals(filename, src string) []string {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return []string{filename + ": parse: " + err.Error()}
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.CompositeLit:
			sel, ok := v.Type.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Item" {
				break
			}
			if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "notify" {
				break
			}
			found := false
			for _, el := range v.Elts {
				kv, ok := el.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Kind" {
					found = true
					if !isKindConst(kv.Value) {
						out = append(out, fset.Position(kv.Pos()).String()+": notify.Item Kind must be a notify.Kind* constant")
					}
				}
			}
			if !found {
				out = append(out, fset.Position(v.Pos()).String()+": notify.Item without a Kind")
			}
		case *ast.CallExpr:
			sel, ok := v.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Resolve" || len(v.Args) != 3 {
				break
			}
			if a, ok := v.Args[0].(*ast.Ident); !ok || !strings.Contains(strings.ToLower(a.Name), "ctx") {
				if c, ok := v.Args[0].(*ast.CallExpr); !ok || !strings.HasSuffix(exprString(c.Fun), "Context") {
					break
				}
			}
			if !isKindConst(v.Args[1]) {
				out = append(out, fset.Position(v.Pos()).String()+": Resolve must pass a notify.Kind* constant")
			}
		}
		return true
	})
	return out
}

func exprString(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.SelectorExpr:
		return exprString(v.X) + "." + v.Sel.Name
	case *ast.Ident:
		return v.Name
	}
	return ""
}

func TestKindLiteralScan_RepoIsClean(t *testing.T) {
	root := filepath.Join("..", "..")
	var problems []string
	for _, dir := range []string{"internal", "cmd"} {
		_ = filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if strings.HasSuffix(filepath.ToSlash(p), "internal/notify") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return nil
			}
			if !strings.Contains(string(b), "notify.") {
				return nil
			}
			problems = append(problems, scanKindLiterals(p, string(b))...)
			return nil
		})
	}
	if len(problems) > 0 {
		t.Fatalf("kind literals:\n%s", strings.Join(problems, "\n"))
	}
}

func TestKindLiteralScan_FlagsAStringKind(t *testing.T) {
	bad := `package x
import "notify"
func f(ctx context.Context, n notify.Notifier) {
	_, _ = n.Raise(ctx, notify.Item{Kind: "x.y", Key: "k"})
	_ = n.Resolve(ctx, "x.y", "")
	_, _ = n.Raise(ctx, notify.Item{Key: "k"})
	_, _ = n.Raise(ctx, notify.Item{Kind: notify.KindUpdateAvailable, Key: "k"})
	_ = n.Resolve(ctx, notify.KindUpdateAvailable, "")
}`
	got := scanKindLiterals("x.go", bad)
	if len(got) != 3 {
		t.Fatalf("offences = %d (%v), want 3: string Kind, string Resolve, missing Kind", len(got), got)
	}
}
