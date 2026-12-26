package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
)

// A locked sale holds a payment of unknown outcome. A retry that could not ask
// one of its legs says nothing about that payment, so it must not free the
// sale, refund a leg or spend the request ids: the next Pay would charge the
// unknown leg a second time, and a cash payment would charge the customer twice.

const (
	oneCardTender = `{"payments":[{"method":"demopay","amount":120}]}`
	twoCardTender = `{"payments":[{"method":"demopay","amount":60},{"method":"demopay","amount":60}]}`
	journalToast  = "could not record the card payment safely"
)

func TestTender_LockedRetryWithAFailingJournalStaysLocked(t *testing.T) {
	const (
		noInsert   = `CREATE TRIGGER no_leg BEFORE INSERT ON payment_leg_journal BEGIN SELECT RAISE(ABORT, 'disk'); END`
		insertBack = `DROP TRIGGER no_leg`
		noTable    = `ALTER TABLE payment_leg_journal RENAME TO away`
		tableBack  = `ALTER TABLE away RENAME TO payment_leg_journal`
	)
	for _, tc := range []struct {
		name, body, fail, mend string
		unknown                int // the authorize call that answers unknown
		calls                  int // authorize calls after the failed retry
	}{
		{"one card", oneCardTender, noInsert, insertBack, 1, 1},
		// a captured leg needs no new row, so only the unknown leg 1 is refused
		{"split, leg 1 not recorded", twoCardTender, noInsert, insertBack, 2, 3},
		{"split, leg 0 not recorded", twoCardTender, noTable, tableBack, 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux, dp := newFiscalSignDeps(t)
			refunds, authIDs := seedCardPluginWithAnswerFunc(t, dp, nil, func(n int) string {
				if n == tc.unknown {
					return "UNKNOWN"
				}
				return journalApproved
			})
			scan(t, dp)
			postTender(t, mux, tc.body)
			lock, attempt := dp.Engine.TenderLock(), dp.Engine.TenderAttemptID()
			if lock == "" {
				t.Fatal("setup: the sale is not locked")
			}
			if _, err := dp.Db.Exec(tc.fail); err != nil {
				t.Fatal(err)
			}

			rec := postTender(t, mux, tc.body)
			if n := len(authIDs()); n != tc.calls {
				t.Fatalf("authorize calls = %d, want %d", n, tc.calls)
			}
			if dp.Engine.TenderLock() != lock || !dp.Engine.TenderAttemptIs(attempt) {
				t.Errorf("the sale was freed: lock %q, want %q", dp.Engine.TenderLock(), lock)
			}
			if got := refunds(); len(got) != 0 {
				t.Errorf("refunded while a payment is unknown: %+v", got)
			}
			if b := rec.Body.String(); !strings.Contains(b, unknownOutcomeToast) || strings.Contains(b, journalToast) {
				t.Errorf("want the may-have-been-charged toast: %s", b)
			}
			if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 {
				t.Errorf("sales = %d", n)
			}

			// The journal works again: the same requests settle the sale.
			if _, err := dp.Db.Exec(tc.mend); err != nil {
				t.Fatal(err)
			}
			postTender(t, mux, tc.body)
			ids := map[string]bool{}
			for _, id := range authIDs() {
				ids[id] = true
			}
			if want := strings.Count(tc.body, "demopay"); len(ids) != want {
				t.Errorf("%d different request ids for %d payments: %v", len(ids), want, authIDs())
			}
			if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 1 || len(refunds()) != 0 || dp.Engine.TenderLock() != "" {
				t.Errorf("not settled: sales %d, refunds %d, lock %q", n, len(refunds()), dp.Engine.TenderLock())
			}
		})
	}
}

// Unchanged: on a first try nothing is unknown, so a leg the till cannot record
// returns the earlier leg and leaves the sale free.
func TestTender_FirstTryWithAFailingJournalFreesTheSale(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	refunds, authIDs := seedCardPluginWithAnswerFunc(t, dp, nil, func(int) string { return journalApproved })
	scan(t, dp)
	if _, err := dp.Db.Exec(`CREATE TRIGGER no_leg BEFORE INSERT ON payment_leg_journal WHEN NEW.request_id LIKE '%:1:%' BEGIN SELECT RAISE(ABORT, 'disk'); END`); err != nil {
		t.Fatal(err)
	}
	rec := postTender(t, mux, twoCardTender)
	if len(authIDs()) != 1 || len(refunds()) != 1 || dp.Engine.TenderLock() != "" {
		t.Fatalf("calls %d, refunds %d, lock %q; want 1, 1 and free", len(authIDs()), len(refunds()), dp.Engine.TenderLock())
	}
	if !strings.Contains(rec.Body.String(), journalToast) {
		t.Fatalf("want the journal toast: %s", rec.Body.String())
	}
}

// tapThenUnknownCard locks the sale on [tapstripe 60 confirmed, demopay 60
// unknown]. again repeats the tender; card counts the demopay calls.
func (e *tapEnv) tapThenUnknownCard(t *testing.T) (again func() *httptest.ResponseRecorder, refunds func() []map[string]any, card func() []string) {
	t.Helper()
	e.broker.setStatus(piStatus("succeeded", 60))
	refunds, card = seedCardPluginWithAnswerFunc(t, e.dp, nil, func(n int) string {
		if n == 1 {
			return "UNKNOWN"
		}
		return approvedDemoLeg
	})
	again = func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/pos/tender", strings.NewReader(tenderBody(leg("tapstripe", 60, ""), leg("demopay", 60, ""))))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		e.mux.ServeHTTP(rec, auth.WithUser(req, e.cashier))
		return rec
	}
	rec := again()
	p := e.dp.Engine.PendingTender()
	if e.dp.Engine.TenderLock() == "" || len(p.Captured) != 1 || len(p.Unknown) != 1 {
		t.Fatalf("setup: want one captured and one unknown leg: %+v %s", p, rec.Body.String())
	}
	return again, refunds, card
}

// The tap leg answers "not started" or "cancelled" on the retry, before the
// unknown card leg is asked again: that settles the tap only.
func TestTender_LockedRetryWhoseTapDoesNotRunStaysLocked(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, e *tapEnv)
	}{
		{"not started", func(t *testing.T, e *tapEnv) {
			// a manager stamped the tap "charged, no sale": it is never asked again
			if _, _, err := data.NewPaymentAttemptRepo(e.dp.Db).MarkChargedNoSale(context.Background(), e.lastBinding(t).AttemptKey); err != nil {
				t.Fatal(err)
			}
		}},
		{"cancelled", func(t *testing.T, e *tapEnv) {
			// the attempt row is gone, so the plugin is asked again
			if _, err := e.dp.Db.Exec(`DELETE FROM payment_attempts`); err != nil {
				t.Fatal(err)
			}
			e.noRow = true
			e.plugin.answer = func(int) string { return "DECLINE:cancelled" }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := tapRig(t)
			again, refunds, card := e.tapThenUnknownCard(t)
			lock, attempt := e.dp.Engine.TenderLock(), e.dp.Engine.TenderAttemptID()
			tc.prepare(t, e)
			rec := again()
			if n := len(card()); n != 1 {
				t.Fatalf("setup: the card leg was asked again (%d calls)", n)
			}
			if e.dp.Engine.TenderLock() != lock || !e.dp.Engine.TenderAttemptIs(attempt) {
				t.Errorf("the sale was freed with the card payment unknown: lock %q", e.dp.Engine.TenderLock())
			}
			if p := e.dp.Engine.PendingTender(); len(p.Unknown) != 1 || len(p.Captured) != 1 {
				t.Errorf("the open payments were lost: %+v", p)
			}
			if len(refunds()) != 0 || e.sales(t) != 0 {
				t.Errorf("refunds %d, sales %d", len(refunds()), e.sales(t))
			}
			e.wantText(t, rec, "pos.toast.payment_outcome_unknown")
		})
	}
}

// Unchanged: when the tap itself was the unknown payment and the provider now
// confirms it was not paid, nothing is open any more and the sale is free.
func TestTender_LockedTapConfirmedNotPaidFreesTheSale(t *testing.T) {
	for answer, key := range map[string]string{"START_FAILED": "tap.start_failed", "DECLINE:cancelled": "pos.toast.tap_payment_cancelled"} {
		t.Run(answer, func(t *testing.T) {
			e := tapRig(t)
			e.pending(t)
			e.plugin.answer = func(int) string { return answer }
			e.broker.setStatus(piStatus("requires_payment_method", 0))
			rec := e.tender(t)
			if e.dp.Engine.TenderLock() != "" || e.sales(t) != 0 {
				t.Fatalf("lock %q, sales %d", e.dp.Engine.TenderLock(), e.sales(t))
			}
			e.wantText(t, rec, key)
		})
	}
}
