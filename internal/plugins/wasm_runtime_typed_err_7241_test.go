package plugins

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ut-docs#7241 line b: "module not loaded" is a typed error; nothing in
// production compares its text.

func TestHandleEventNotLoadedIsTyped_7241(t *testing.T) {
	ctx := context.Background()
	w := NewWasmRuntime(t.TempDir())
	t.Cleanup(func() { w.Close(ctx) })
	const id = "com.test.unloaded"
	_, err := w.HandleEvent(ctx, id, Event{ID: "e1", Type: "sale.completed", Timestamp: time.Now()})
	if !errors.Is(err, ErrModuleNotLoaded) {
		t.Fatalf("HandleEvent on an unknown plugin: errors.Is(err, ErrModuleNotLoaded) = false (err = %v)", err)
	}
	// The text stays what logs and older matchers saw.
	const wantText = "module not loaded: com.test.unloaded"
	if err.Error() != wantText {
		t.Fatalf("err text = %q, want %q", err.Error(), wantText)
	}
}

func TestNoProductionCodeMatchesNotLoadedText_7241(t *testing.T) {
	const internalRoot = "../../internal"
	var offenders []string
	files := 0
	err := filepath.WalkDir(internalRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		files++
		fset := token.NewFileSet()
		f, perr := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if perr != nil {
			return perr
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, _ := sel.X.(*ast.Ident)
			if pkg == nil || pkg.Name != "strings" {
				return true
			}
			for _, arg := range call.Args {
				if lit, ok := arg.(*ast.BasicLit); ok && lit.Kind == token.STRING && strings.Contains(lit.Value, "module not loaded") {
					offenders = append(offenders, fset.Position(call.Pos()).String())
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 100 {
		t.Fatalf("walked only %d production files under %s: the scan is broken", files, internalRoot)
	}
	const wantOffenders = 0
	if len(offenders) != wantOffenders {
		t.Fatalf("%d production call(s) compare the \"module not loaded\" text with a strings function, want %d (use errors.Is(err, ErrModuleNotLoaded)): %v",
			len(offenders), wantOffenders, offenders)
	}
}
