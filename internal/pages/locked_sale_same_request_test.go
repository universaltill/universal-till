package pages

import (
	"strings"
	"testing"
)

// Review 2026-12-24 (High): on a sale locked by an unknown payment, a retry
// with a typed reference has the same tender signature but a new request id.
// It must be refused before any plugin is asked, so the customer cannot be
// charged twice, and it must not free the sale.
func TestTender_LockedSaleRefusesAChangedReference(t *testing.T) {
	for _, answer := range []string{`{"provider":"demopay","outcome":"approved"}`, "REALDECLINE"} {
		t.Run(answer, func(t *testing.T) {
			mux, dp := newFiscalSignDeps(t)
			refunds, authIDs := seedCardPluginWithAnswerFunc(t, dp, nil, func(n int) string {
				if n == 1 {
					return "UNKNOWN"
				}
				return answer
			})
			if _, err := dp.Engine.Scan("ABC"); err != nil {
				t.Fatal(err)
			}
			postTender(t, mux, `{"payments":[{"method":"demopay","amount":120}]}`)
			lock := dp.Engine.TenderLock()

			rec := postTender(t, mux, `{"payments":[{"method":"demopay","amount":120,"reference":"TYPED-1"}]}`)
			if n := len(authIDs()); n != 1 {
				t.Fatalf("the changed request reached the plugin: %d calls %v", n, authIDs())
			}
			if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 {
				t.Fatalf("sales = %d", n)
			}
			if dp.Engine.TenderLock() != lock || lock == "" {
				t.Fatal("the sale was freed")
			}
			if !strings.Contains(rec.Body.String(), "same reference") {
				t.Fatalf("want the same-reference message, got %s", rec.Body.String())
			}
			if len(refunds()) != 0 {
				t.Fatal("something was refunded")
			}
			// The same request still settles it.
			postTender(t, mux, `{"payments":[{"method":"demopay","amount":120}]}`)
			if ids := authIDs(); len(ids) != 2 || ids[0] != ids[1] {
				t.Fatalf("ids = %v", ids)
			}
		})
	}
}

// Review 2026-12-24 (Medium): split payment, leg 1 captured, leg 2 unknown.
// On the retry leg 1 is refused: leg 2 was never asked again, so the sale
// stays locked, nothing is refunded and the cashier is told it may have been
// charged.
func TestTender_LockedSplitStaysLockedWhileALegIsUnknown(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	refunds, authIDs := seedCardPluginWithAnswerFunc(t, dp, nil, func(n int) string {
		switch n {
		case 2:
			return "UNKNOWN"
		case 3:
			return "REALDECLINE"
		}
		return `{"provider":"demopay","outcome":"approved"}`
	})
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	body := `{"payments":[{"method":"demopay","amount":60},{"method":"demopay","amount":60}]}`
	postTender(t, mux, body)
	lock := dp.Engine.TenderLock()
	rec := postTender(t, mux, body)
	if dp.Engine.TenderLock() != lock || lock == "" {
		t.Fatal("the sale was freed with leg 2 still unknown")
	}
	if n := len(refunds()); n != 0 {
		t.Fatalf("refunds = %d, want none while leg 2 is unknown", n)
	}
	if !strings.Contains(rec.Body.String(), unknownOutcomeToast) {
		t.Fatalf("want the may-have-been-charged toast: %s", rec.Body.String())
	}
	// A leg before the unknown one that keeps refusing is a loop: the toast
	// names the way out (a manager, then New sale).
	if b := rec.Body.String(); !strings.Contains(b, "a manager") || !strings.Contains(b, "New sale") {
		t.Fatalf("the toast does not name the manager and New sale: %s", b)
	}
	if ids := authIDs(); len(ids) != 3 {
		t.Fatalf("ids = %v", ids)
	}
}

// Three legs: 0 captured, 1 captured, 2 unknown. On the retry leg 1 is refused
// while leg 2 is still unknown: the sale stays locked and leg 0 is not
// refunded (the captured legs stay with the locked sale).
func TestTender_LockedThreeLegsKeepsLegZeroWhenLegOneDeclines(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	refunds, authIDs := seedCardPluginWithAnswerFunc(t, dp, nil, func(n int) string {
		switch n {
		case 3:
			return "UNKNOWN"
		case 5:
			return "REALDECLINE" // the retry's leg 1
		}
		return `{"provider":"demopay","outcome":"approved"}`
	})
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	three := `{"payments":[{"method":"demopay","amount":40},{"method":"demopay","amount":40},{"method":"demopay","amount":40}]}`
	postTender(t, mux, three)
	lock := dp.Engine.TenderLock()
	postTender(t, mux, three)
	if lock == "" || dp.Engine.TenderLock() != lock {
		t.Fatal("the sale was freed")
	}
	if got := refunds(); len(got) != 0 {
		t.Fatalf("leg 0 was refunded: %+v (ids %v)", got, authIDs())
	}
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 {
		t.Fatalf("sales = %d", n)
	}
}
