package pages

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pos"
)

// Every Warn and Error line is shown in the back office's Problems list and sent
// to my. A payment warning with "amount 1200 EUR" for 12.00 tells the shop to
// pay back a hundred times too much (ut-docs#8997).

type problemAmount struct {
	minor      int64
	code, want string
}

var problemAmounts = []problemAmount{{1200, "EUR", "EUR 12.00"}, {1200, "JPY", "JPY 1,200"}, {12500, "BHD", "BHD 12.500"}}

func (a problemAmount) check(t *testing.T, what, text string) {
	t.Helper()
	found := false
	for _, p := range logging.Recent() {
		if !strings.Contains(p.Msg, text) {
			continue
		}
		found = true
		if raw := fmt.Sprintf("%d", a.minor); !strings.Contains(p.Msg, a.want) || strings.Contains(p.Msg, raw) {
			t.Errorf("%s, %d %s: want %q in: %s", what, a.minor, a.code, a.want, p.Msg)
		}
		if r := logging.Redact(p.Msg); !strings.Contains(r, a.want) {
			t.Errorf("%s: the log masks the amount: %s", what, r)
		}
	}
	if !found {
		t.Errorf("%s, %s: no problem with %q", what, a.code, text)
	}
}

func TestProblems_PaymentWarningsShowMoney(t *testing.T) {
	ctx := context.Background()
	for _, a := range problemAmounts {
		_, dp := newFiscalSignDeps(t)
		seedCardPluginWithAnswerFunc(t, dp, errors.New("terminal offline"), func(int) string { return journalApproved })
		amount := money.FromMinor(a.minor)

		logging.ResetRecent()
		warnUnknownLegs([]pos.UnknownLeg{{MethodID: "demopay", Currency: a.code, RequestID: "req-u", Amount: amount}}, "tender abandoned")
		a.check(t, "unknown outcome", "UNKNOWN outcome")

		leg := pos.CapturedLeg{MethodID: "demopay", Currency: a.code, RequestID: "req-c", Amount: amount, TransactionRef: "ch_1234"}
		reversePaymentLegs(ctx, dp, []pos.CapturedLeg{leg}, "tender abandoned")
		a.check(t, "failed reversal", "reversing captured payment FAILED")
		a.check(t, "reversal without a journal row", "is NOT journaled")

		warnRefundNoReturn(ctx, dp, data.LegEntry{RequestID: "refund:s1:demopay:x", State: data.LegCaptured, MethodID: "demopay", AmountMinor: a.minor, Currency: a.code}, fmt.Errorf("sale: %w", pos.PaymentsShortError{NetPaid: amount, Total: money.FromMinor(2 * a.minor)}))
		a.check(t, "refund without a return", "the return was not recorded")

		if err := legRepo(dp).Append(ctx, data.LegEntry{RequestID: "req-boot", State: data.LegAsked, MethodID: "demopay", AmountMinor: a.minor, Currency: a.code}); err != nil {
			t.Fatal(err)
		}
		ReconcilePaymentLegs(ctx, dp, time.Now().Add(time.Minute))
		a.check(t, "left by the last run", "by the last run")
	}
}

func TestProblems_ReplayAndCloudPriceShowMoney(t *testing.T) {
	for _, a := range problemAmounts {
		err := fmt.Errorf("sale: %w", pos.PaymentsShortError{NetPaid: money.FromMinor(a.minor), Total: money.FromMinor(2 * a.minor)})
		if got := errorTextWithMoney(err, a.code); !strings.Contains(got, "payments ("+a.want+")") {
			t.Errorf("replay: %s, want %s", got, a.want)
		}
	}
	over := fmt.Errorf("payment 1 (amount 5000, outstanding 1000): %w", pos.ErrVoucherOvertender)
	if got := errorTextWithMoney(over, "EUR"); strings.Contains(got, "5000") {
		t.Errorf("replay: %s", got)
	}
	if got := errorTextWithMoney(errors.New("disk full"), "EUR"); got != "disk full" {
		t.Errorf("another error changed: %s", got)
	}
}

// signedNoSaleText starts the one text that is fixed in the signing work and not
// here. Remove the exception once that is merged.
const signedNoSaleText = `"fiscal signing: %s %s (%d %s)`

// No Warn or Error line of the till may print minor units as they are.
func TestProblems_NoRawMinorUnitsInAWarning(t *testing.T) {
	levels := map[string]bool{"Warnf": true, "Errorf": true, "WarnProblemf": true, "ErrorProblemf": true}
	seen := 0
	_, self, _, _ := runtime.Caller(0)
	internal := filepath.Dir(filepath.Dir(self)) // TestMain changes the working directory
	err := filepath.WalkDir(internal, func(path string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if de.IsDir() && de.Name() == "testdata" {
			return filepath.SkipDir
		}
		if de.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !levels[sel.Sel.Name] || !isLoggerL(sel.X) {
				return true
			}
			seen++
			if lit, ok := call.Args[min(1, len(call.Args)-1)].(*ast.BasicLit); ok && strings.HasPrefix(lit.Value, signedNoSaleText) {
				return true
			}
			for _, arg := range call.Args {
				if name := rawMinor(arg); name != "" {
					t.Errorf("%s: %s is printed as minor units; use httpx.FormatMoneyCode", fset.Position(arg.Pos()), name)
				}
			}
			return true
		})
		return nil
	})
	if err != nil || seen < 100 {
		t.Fatalf("read %d warnings: %v", seen, err)
	}
}

func isLoggerL(x ast.Expr) bool {
	call, ok := x.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "L"
}

// rawMinor names the first amount in x that no FormatMoney function wraps.
func rawMinor(x ast.Expr) (name string) {
	ast.Inspect(x, func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.CallExpr:
			if s, ok := e.Fun.(*ast.SelectorExpr); ok && strings.HasPrefix(s.Sel.Name, "FormatMoney") {
				return false
			}
		case *ast.Ident:
			if e.Name == "Minor" || strings.HasSuffix(e.Name, "Minor") {
				name = e.Name
			}
		}
		return name == ""
	})
	return name
}

func TestCloudSetPrice_AnswersWithMoney(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	got, err := cloudSetPrice(t.Context(), dp, "itm1", 777)
	if want := "price set to " + httpx.FormatMoneyCode(777, ""); err != nil || got != want || !strings.Contains(got, "7.77") {
		t.Fatalf("answer = %q, %v; want %q", got, err, want)
	}
}
