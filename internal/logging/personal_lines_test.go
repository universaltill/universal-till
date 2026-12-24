package logging

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A WARN or ERROR line leaves the till: it is kept in the Problems ring, and
// a bug report carries that ring to our support staff and to a shop's partner
// (ut-docs#8773). So such a line must not be given a gift voucher number, a
// voucher balance, a staff login name, a till's name, a device id or a raw
// request path or URL. MaskVoucher and MaskPath are the allowed ways to name a
// voucher or a path; name a till by its id.
//
// The check reads argument names, so it finds the ordinary spelling of the
// mistake, not every one; MaskLine and the report build are the net behind it.
func TestProblemLinesCarryNoPersonalValues(t *testing.T) {
	for _, root := range []string{"..", filepath.Join("..", "..", "cmd")} {
		for _, v := range personalLogArgs(t, root) {
			t.Errorf("%s", v)
		}
	}
}

func TestPersonalLogArgsCatchesPlantedCalls(t *testing.T) {
	src := `package p
func f() {
	logging.L().Warnf("a %s", till.Name)
	logging.L().Errorf("b %q", username)
	log.Warnf("c %q", deviceID)
	logging.L().WarnProblemf(k, "d %s", money.FromMinor(v.BalanceMinor))
	logging.L().Errorf("e %s", in.VoucherID)
	logging.L().Errorf("f %s", r.URL.Path)
	logging.L().Errorf("g voucher %s", id)
	logging.L().Errorf("ok %s %s %s", till.ID, logging.MaskVoucher(in.VoucherID), logging.MaskPath(r.URL.Path))
	logging.L().Infof("ok %s", till.Name)
	logging.L().Errorf("ok item %s", id)
	logging.L().Errorf("ok %d", len(username))
	logging.L().Errorf("h %s", r.RequestURI)
	logging.L().Errorf("i %s", r.URL.String())
	logging.L().Errorf("j %s", r.URL)
	d.log.Warnf("k %s", till.Name)
	s.Logger.Errorf("l %s", username)
	logging.L().Errorf("ok %t %s", username == "", logging.MaskPath(r.RequestURI))
	logging.L().Errorf("ok %s", tillName) // personal-log: allow a fixed word, never a shop's text
	// personal-log: allow the same, on the line above
	logging.L().Errorf("ok %s", tillName)
	logging.L().Errorf("m %s", tillName) // personal-log: allow
}`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	got := personalArgsIn(fset, file)
	if len(got) != 13 {
		t.Fatalf("found %d planted calls, want 13:\n%s", len(got), strings.Join(got, "\n"))
	}
}

func personalLogArgs(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	files := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		files++
		out = append(out, personalArgsIn(fset, file)...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 {
		t.Fatalf("no Go file found under %s", root)
	}
	return out
}

var (
	problemMethods = map[string]bool{"Warnf": true, "WarnProblemf": true, "Errorf": true, "Fatalf": true}
	loggerNames    = map[string]bool{"log": true, "logger": true, "l": true, "lg": true}
	// Compared in lower case.
	personalNames = map[string]bool{
		"username": true, "displayname": true, "voucherid": true, "vouchercode": true,
		"balanceminor": true, "holderlabel": true, "deviceid": true, "tillname": true,
	}
	voucherLine = regexp.MustCompile(`(?i)voucher`)
	// What a voucher's number is called where the line itself says "voucher".
	voucherLineNames = map[string]bool{"id": true, "number": true, "code": true, "vid": true}
)

// allowRe is the escape for a call the check misreads. The reason is required.
var allowRe = regexp.MustCompile(`^//\s*personal-log: allow \S+`)

func personalArgsIn(fset *token.FileSet, file *ast.File) []string {
	var out []string
	allowed := map[int]bool{}
	for _, g := range file.Comments {
		for _, c := range g.List {
			if allowRe.MatchString(c.Text) {
				line := fset.Position(c.Pos()).Line
				allowed[line], allowed[line+1] = true, true
			}
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !problemMethods[sel.Sel.Name] || !isLogger(sel.X) || allowed[fset.Position(call.Pos()).Line] {
			return true
		}
		aboutVoucher := false
		for _, a := range call.Args {
			if lit, ok := a.(*ast.BasicLit); ok && lit.Kind == token.STRING && voucherLine.MatchString(lit.Value) {
				aboutVoucher = true
			}
		}
		for _, a := range call.Args {
			if name := personalArg(a, aboutVoucher); name != "" {
				out = append(out, fset.Position(call.Pos()).String()+": the line is given "+name)
			}
		}
		return true
	})
	return out
}

func isLogger(x ast.Expr) bool {
	switch x := x.(type) {
	case *ast.CallExpr: // logging.L() or L()
		switch f := x.Fun.(type) {
		case *ast.SelectorExpr:
			return f.Sel.Name == "L"
		case *ast.Ident:
			return f.Name == "L"
		}
	case *ast.Ident:
		return loggerNames[x.Name]
	case *ast.SelectorExpr: // a field: d.log, s.Logger
		return loggerNames[strings.ToLower(x.Sel.Name)]
	}
	return false
}

func personalArg(a ast.Expr, aboutVoucher bool) string {
	found := ""
	ast.Inspect(a, func(n ast.Node) bool {
		if found != "" {
			return false
		}
		switch x := n.(type) {
		case *ast.BinaryExpr: // a comparison logs true or false, not the value
			switch x.Op {
			case token.EQL, token.NEQ, token.LSS, token.GTR, token.LEQ, token.GEQ:
				return false
			}
		case *ast.CallExpr:
			switch f := x.Fun.(type) {
			case *ast.Ident:
				return f.Name != "len" && f.Name != "MaskVoucher" && f.Name != "MaskPath"
			case *ast.SelectorExpr:
				return f.Sel.Name != "MaskVoucher" && f.Sel.Name != "MaskPath"
			}
		case *ast.SelectorExpr:
			owner := ""
			switch o := x.X.(type) {
			case *ast.Ident:
				owner = o.Name
			case *ast.SelectorExpr:
				owner = o.Sel.Name
			}
			name := x.Sel.Name
			switch {
			case personalNames[strings.ToLower(name)],
				strings.EqualFold(owner, "till") && name == "Name",
				owner == "URL" && (name == "Path" || name == "String"),
				name == "URL" && (owner == "r" || owner == "req"),
				name == "RequestURI",
				aboutVoucher && name == "Code":
				found = owner + "." + name
			}
			return false
		case *ast.Ident:
			if personalNames[strings.ToLower(x.Name)] || aboutVoucher && voucherLineNames[x.Name] {
				found = x.Name
			}
		}
		return true
	})
	return found
}
