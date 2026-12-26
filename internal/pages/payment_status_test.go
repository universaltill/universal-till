package pages

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#6577 (ADR-0201 §3, amendment 2026-12-24): payment.<key>.status
// settles a payment whose outcome the till does not know. Only a verdict the
// provider confirmed closes anything.

const payDemo120 = `{"payments":[{"method":"demopay","amount":120}]}`

func TestPaymentStatus_ParseVerdict(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"approved", `{"outcome":"approved","amount":120}`, "approved"},
		{"approved, tip apart", `{"outcome":"approved","amount":120,"tip_amount":15}`, "approved"},
		{"approved without an amount", `{"outcome":"approved"}`, "pending"},
		{"approved for another amount", `{"outcome":"approved","amount":119}`, "pending"},
		{"approved with a text amount", `{"outcome":"approved","amount":"120"}`, "pending"},
		{"declined", `{"outcome":"declined"}`, "declined"},
		{"cancelled", `{"outcome":"cancelled"}`, "cancelled"},
		// Independent review H3: the same codes that keep a locked sale locked when
		// .authorize says them prove nothing here either (ADR-0261).
		{"declined with a card's code", `{"outcome":"declined","decline_code":"card_declined"}`, "declined"},
		{"cancelled with its code", `{"outcome":"cancelled","decline_code":"cancelled"}`, "cancelled"},
		{"declined, no reason known", `{"outcome":"declined","decline_code":"payment_failed"}`, "pending"},
		{"cancelled after a timeout", `{"outcome":"cancelled","decline_code":"reader_timeout"}`, "pending"},
		{"declined with an unknown code", `{"outcome":"declined","decline_code":"some_new_word"}`, "pending"},
		{"declined, not charged is proven", `{"outcome":"declined","decline_code":"payment_failed","not_charged":true}`, "declined"},
		{"not_charged as text proves nothing", `{"outcome":"declined","decline_code":"payment_failed","not_charged":"true"}`, "pending"},
		{"outcome_unknown is never an end", `{"outcome":"declined","decline_code":"outcome_unknown","not_charged":true}`, "pending"},
		{"not found", `{"outcome":"not_found"}`, "not_found"},
		{"pending", `{"outcome":"pending"}`, "pending"},
		{"another word", `{"outcome":"paid","amount":120}`, "pending"},
		{"empty", ``, "pending"},
		{"not json", `nope`, "pending"},
	} {
		if got := parsePaymentVerdict([]byte(c.in), 120).Status; got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// The question carries what the authorize carried: amount includes the tip.
func TestPaymentStatus_AsksWithTheTipOfTheAuthorize(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	seedCardPluginWithAnswerFunc(t, dp, nil, func(int) string { return journalApproved })
	seam := addSeamHooks(t, dp, map[string]seamAnswer{"status": seamSays(`{"outcome":"pending"}`)})
	if err := legRepo(dp).Append(context.Background(), data.LegEntry{RequestID: "t", State: data.LegAsked, MethodID: "demopay", AmountMinor: 120, TipMinor: 20, Currency: "EUR"}); err != nil {
		t.Fatal(err)
	}
	ReconcilePaymentLegs(context.Background(), dp, time.Now().Add(time.Minute))
	if q := seam.of("status"); len(q) != 1 || q[0]["tip"] != float64(20) || q[0]["amount"] != float64(120) {
		t.Fatalf("status calls = %+v", q)
	}
}

// While the customer is at the card machine the till shows where the payment
// is. The answer is display only: it never ends the tender.
func TestCardProgress_ShowsWhereThePaymentIs(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	registerCardCancel(mux, dp)
	get := func() string {
		req := httptest.NewRequest(http.MethodGet, "/api/pay/card/progress", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return strings.TrimSpace(rec.Body.String())
	}
	if body := get(); body != `{"data":{"poll":false,"progress":""},"error":null}` {
		t.Fatalf("nothing in flight: %s", body)
	}
	answer := ""
	var bodies []string
	seedCardPluginWithAnswerFunc(t, dp, nil, func(int) string {
		for _, a := range []string{`{"outcome":"pending","progress":"not_on_machine"}`, `{"outcome":"pending","progress":"on_machine"}`,
			`{"outcome":"pending","progress":"cancelling"}`, `{"outcome":"pending","progress":"<b>x"}`, `{"outcome":"approved","amount":120}`, ``} {
			answer = a
			bodies = append(bodies, get())
		}
		return `{"outcome":"approved","transaction_ref":"r"}`
	})
	seam := addSeamHooks(t, dp, map[string]seamAnswer{"status": func(map[string]any) (string, error) {
		if answer == "" {
			return "", errSeamDown
		}
		return answer, nil
	}})
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	postTender(t, mux, payDemo120)
	for i, want := range []string{"not_on_machine", "on_machine", "cancelling", "", "", ""} {
		if w := `{"data":{"poll":true,"progress":"` + want + `"},"error":null}`; bodies[i] != w {
			t.Errorf("answer %d: %s, want %s", i, bodies[i], w)
		}
	}
	q := seam.of("status")
	if len(q) != 6 || q[0]["amount"] != float64(120) || q[0]["authorize_request_id"] == "" {
		t.Fatalf("status calls = %+v", q)
	}
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 1 {
		t.Fatalf("sales = %d", n)
	}
}

func TestCardProgress_SignedOutIs401(t *testing.T) {
	mux, dp := authRig(t)
	registerCardCancel(mux, dp)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/pay/card/progress", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("signed out = %d, want 401", rec.Code)
	}
}

// Late approval: the call was stopped, the card was charged. One status look
// finishes the sale with the provider's reference and tip, no second charge.
func TestTender_UnknownThenStatusApprovedFinishesTheSale(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	refunds, authIDs := seedCardPluginWithAnswerFunc(t, dp, nil, func(int) string { return "UNKNOWN" })
	seam := addSeamHooks(t, dp, map[string]seamAnswer{"status": seamSays(`{"outcome":"approved","amount":120,"transaction_ref":"ref-late","tip_amount":15}`)})
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTender(t, mux, payDemo120)
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 1 {
		t.Fatalf("sales = %d, want 1: %s", n, rec.Body.String())
	}
	if n := countRows(t, dp, "SELECT COUNT(*) FROM payments WHERE trace_id = 'ref-late' AND amount = 135 AND tip_amount = 15"); n != 1 {
		t.Fatal("the payment row must carry the status answer's reference and tip")
	}
	q := seam.of("status")
	if len(q) != 1 || len(authIDs()) != 1 || q[0]["authorize_request_id"] != authIDs()[0] || q[0]["kind"] != "authorize" || q[0]["amount"] != float64(120) {
		t.Fatalf("status calls = %+v, authorize ids = %v", q, authIDs())
	}
	if len(refunds()) != 0 {
		t.Fatal("nothing to send back")
	}
}

func TestTender_UnknownThenStatusDeclinedFreesTheSale(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	seedCardPluginWithAnswerFunc(t, dp, nil, func(int) string { return "UNKNOWN" })
	addSeamHooks(t, dp, map[string]seamAnswer{"status": seamSays(`{"outcome":"cancelled"}`)})
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTender(t, mux, payDemo120)
	if strings.Contains(rec.Body.String(), unknownOutcomeToast) || dp.Engine.TenderLock() != "" {
		t.Fatalf("a confirmed cancel is not unknown: %s", rec.Body.String())
	}
	if n := countRows(t, dp, "SELECT COUNT(*) FROM payment_leg_journal WHERE state = 'declined'"); n != 1 {
		t.Fatalf("declined rows = %d, want 1", n)
	}
}

// While the provider cannot say, the sale stays locked and the machine is
// never asked for a second payment; the answer, when it comes, settles it.
func TestTender_LockedRetryAsksStatusNotTheMachine(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	_, authIDs := seedCardPluginWithAnswerFunc(t, dp, nil, func(int) string { return "UNKNOWN" })
	answer := `{"outcome":"pending"}`
	seam := addSeamHooks(t, dp, map[string]seamAnswer{"status": func(map[string]any) (string, error) {
		if answer == "" {
			return "", errSeamDown
		}
		return answer, nil
	}})
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	postTender(t, mux, payDemo120)
	answer = "" // the provider cannot be reached
	rec := postTender(t, mux, payDemo120)
	if !strings.Contains(rec.Body.String(), unknownOutcomeToast) || dp.Engine.TenderLock() == "" {
		t.Fatalf("no answer keeps the sale locked: %s", rec.Body.String())
	}
	if n := len(authIDs()); n != 1 {
		t.Fatalf("the machine was asked %d times, want once", n)
	}
	answer = `{"outcome":"approved","amount":120,"transaction_ref":"ref-1"}`
	postTender(t, mux, payDemo120)
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 1 || len(authIDs()) != 1 {
		t.Fatalf("sales = %d, authorize calls = %d, want 1 and 1", n, len(authIDs()))
	}
	if n := countRows(t, dp, "SELECT COUNT(*) FROM payment_leg_journal WHERE state = 'settled'"); n != 1 {
		t.Fatalf("settled legs = %d, want 1", n)
	}
	if got := len(seam.of("status")); got != 3 {
		t.Fatalf("status calls = %d, want 3", got)
	}
}

// The provider has no such payment: the same request may go to the machine.
func TestTender_LockedRetryNotFoundAsksTheMachineAgainWithTheSameID(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	_, authIDs := seedCardPluginWithAnswerFunc(t, dp, nil, func(n int) string {
		if n == 1 {
			return "UNKNOWN"
		}
		return `{"outcome":"approved","transaction_ref":"ref-2"}`
	})
	addSeamHooks(t, dp, map[string]seamAnswer{"status": seamSays(`{"outcome":"not_found"}`)})
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTender(t, mux, payDemo120)
	if !strings.Contains(rec.Body.String(), unknownOutcomeToast) {
		t.Fatalf("right after the call not_found may only be early: it stays unknown: %s", rec.Body.String())
	}
	postTender(t, mux, payDemo120)
	ids := authIDs()
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 1 || len(ids) != 2 || ids[0] != ids[1] {
		t.Fatalf("sales = %d, authorize ids = %v, want one sale and the same id twice", n, ids)
	}
}

// Restart in the middle of a leg.
func TestLegReconcile_StatusSettlesWhatTheLastRunLeftOpen(t *testing.T) {
	for _, c := range []struct {
		name, answer      string
		states            []string
		wantState, reason string
	}{
		// The customer may have left with the goods, or paid on another till: only
		// a manager sends money back (independent review H4).
		{"unknown, was approved: a manager decides", `{"outcome":"approved","amount":135,"transaction_ref":"ref-x"}`, []string{data.LegAsked, data.LegUnknown}, data.LegWarned, data.LegReasonRestart},
		{"asked, was approved: a manager decides", `{"outcome":"approved","amount":135}`, []string{data.LegAsked}, data.LegWarned, data.LegReasonRestart},
		{"declined for a reason that proves nothing", `{"outcome":"declined","decline_code":"payment_failed"}`, []string{data.LegAsked, data.LegUnknown}, data.LegWarned, data.LegReasonRestart},
		{"declined", `{"outcome":"declined"}`, []string{data.LegAsked, data.LegUnknown}, data.LegDeclined, data.LegReasonStatusChecked},
		{"pending", `{"outcome":"pending"}`, []string{data.LegAsked, data.LegUnknown}, data.LegWarned, data.LegReasonRestart},
		{"not found: a manager decides", `{"outcome":"not_found"}`, []string{data.LegAsked}, data.LegWarned, data.LegReasonRestart},
		{"another amount", `{"outcome":"approved","amount":100}`, []string{data.LegAsked}, data.LegWarned, data.LegReasonRestart},
		{"reversal had started: never looked up", `{"outcome":"approved","amount":135}`, []string{data.LegAsked, data.LegCaptured, data.LegReversing}, data.LegWarned, data.LegReasonRestart},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, dp := newFiscalSignDeps(t)
			refunds, _ := seedCardPluginWithAnswerFunc(t, dp, nil, func(int) string { return journalApproved })
			addSeamHooks(t, dp, map[string]seamAnswer{"status": seamSays(c.answer)})
			seedLeg(t, dp, "att:0:s", c.states...)
			cutoff := time.Now().Add(time.Minute)
			ReconcilePaymentLegs(context.Background(), dp, cutoff)
			ReconcilePaymentLegs(context.Background(), dp, cutoff) // a second start changes nothing
			last, _, _ := legRepo(dp).Latest(context.Background(), "att:0:s")
			if last.State != c.wantState || last.Reason != c.reason {
				t.Fatalf("leg = %s/%q, want %s/%q", last.State, last.Reason, c.wantState, c.reason)
			}
			if got := refunds(); len(got) != 0 {
				t.Fatalf("a restart sent money back: %+v", got)
			}
		})
	}
}

// The provider's tip came on top of what the till asked for.
func TestLegCheck_ApprovedSendsTheReaderTipBackToo(t *testing.T) {
	e := legRig(t)
	addSeamHooksFor(t, e.dp, "p.card", "cardpay", map[string]seamAnswer{"status": seamSays(`{"outcome":"approved","amount":120,"tip_amount":30,"transaction_ref":"ref-t"}`)})
	if err := legRepo(e.dp).Append(context.Background(), data.LegEntry{RequestID: "t", State: data.LegAsked, MethodID: "cardpay", AmountMinor: 120, Currency: "EUR"}); err != nil {
		t.Fatal(err)
	}
	ReconcilePaymentLegs(context.Background(), e.dp, time.Now().Add(time.Minute))
	if got := e.card.refundCalls(); len(got) != 0 {
		t.Fatalf("a restart sent money back: %+v", got)
	}
	wantFmt(t, e.checkLeg(t, e.manager, "t", dataAPITestManagerPIN), "pay.attention.check_returned")
	got := e.card.refundCalls()
	if len(got) != 1 || got[0]["amount"] != float64(150) {
		t.Fatalf("reversal = %+v, want 150 (120 + 30 tip)", got)
	}
}

func (e *legEnv) checkLeg(t *testing.T, u auth.User, id, pin string) *httptest.ResponseRecorder {
	t.Helper()
	f := url.Values{"request_id": {id}}
	if pin != "" {
		f.Set("override_pin", pin)
	}
	return e.do(t, u, http.MethodPost, "/api/pay/legs/check", f)
}

// A manager's Check asks the provider about a payment a restart left open.
func TestLegCheck_SettlesByTheProvidersAnswer(t *testing.T) {
	for _, c := range []struct {
		name, answer, flash string
		down                bool
		wantLast            string
		refunds             int
	}{
		{"it was paid: sent back", `{"outcome":"approved","amount":135,"transaction_ref":"ref-1"}`, "pay.attention.check_returned", false, data.LegReversed, 1},
		{"not paid", `{"outcome":"declined"}`, "pay.attention.check_not_charged", false, data.LegDeclined, 0},
		{"still open", `{"outcome":"pending"}`, "pay.attention.check_unknown", false, data.LegWarned, 0},
		{"no such payment is for the manager to judge", `{"outcome":"not_found"}`, "pay.attention.check_not_found", false, data.LegWarned, 0},
		{"provider down", ``, "pay.attention.check_unknown", true, data.LegWarned, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := legRig(t)
			addSeamHooksFor(t, e.dp, "p.card", "cardpay", map[string]seamAnswer{"status": func(map[string]any) (string, error) {
				if c.down {
					return "", errSeamDown
				}
				return c.answer, nil
			}})
			e.seedWarned(t, "att:0:c")
			if frag := e.fragment(t, e.manager); !strings.Contains(frag.Body.String(), "/api/pay/legs/check") {
				t.Fatalf("the row must offer Check: %s", frag.Body.String())
			}
			e.wantElevationPrompt(t, e.checkLeg(t, e.manager, "att:0:c", ""))
			rec := e.checkLeg(t, e.manager, "att:0:c", dataAPITestManagerPIN)
			wantFmt(t, rec, c.flash)
			if last := e.last(t, "att:0:c"); last.State != c.wantLast {
				t.Fatalf("leg = %s, want %s", last.State, c.wantLast)
			}
			if n := len(e.card.refundCalls()); n != c.refunds {
				t.Fatalf("refunds = %d, want %d", n, c.refunds)
			}
			if a := e.audit(t, "payment_leg_check"); len(a) != 1 || a[0]["manager_id"] != e.manager.ID {
				t.Fatalf("audit = %+v", a)
			}
			// A second Check can never send the money back twice.
			e.checkLeg(t, e.manager, "att:0:c", dataAPITestManagerPIN)
			if n := len(e.card.refundCalls()); n != c.refunds {
				t.Fatalf("after a second Check: refunds = %d, want %d", n, c.refunds)
			}
		})
	}
}

func TestLegCheck_OnlyWhereTheAnswerCanBeUsed(t *testing.T) {
	e := legRig(t)
	approved := seamSays(`{"outcome":"approved","amount":135}`)
	e.seedWarned(t, "nohook")
	if strings.Contains(e.fragment(t, e.manager).Body.String(), "/api/pay/legs/check") {
		t.Fatal("a plugin without .status offers no Check")
	}
	seam := addSeamHooksFor(t, e.dp, "p.card", "cardpay", map[string]seamAnswer{"status": approved})
	// Crashed while the money was going back: the provider may already have paid
	// it out, and "approved" would not say so.
	e.seed(t, "rev", "cardpay", data.LegAsked, data.LegCaptured, data.LegReversing, data.LegWarned)
	rec := e.checkLeg(t, e.manager, "rev", dataAPITestManagerPIN)
	if rec.Code != http.StatusConflict || len(seam.of("status")) != 0 || len(e.card.refundCalls()) != 0 {
		t.Fatalf("a leg whose reversal had started: code %d, status calls %d, refunds %d", rec.Code, len(seam.of("status")), len(e.card.refundCalls()))
	}
	if rec := e.checkLeg(t, e.cashier, "nohook", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier = %d, want 403", rec.Code)
	}
}

func (e *legEnv) seedWarned(t *testing.T, id string) {
	t.Helper()
	for _, s := range []string{data.LegAsked, data.LegUnknown, data.LegWarned} {
		le := data.LegEntry{RequestID: id, State: s, MethodID: "cardpay", AmountMinor: 135, Currency: "EUR"}
		if s == data.LegWarned {
			le.Reason = data.LegReasonRestart
		}
		if err := legRepo(e.dp).Append(context.Background(), le); err != nil {
			t.Fatal(err)
		}
	}
}

// A plugin that runs and fails says nothing about the money, whatever its exit
// code: the sale stays locked and the machine is not asked again. The error is
// the one the wasm runtime builds for a .status that exits non-zero.
func TestTender_LockedRetryWithAFailingStatusStaysLocked(t *testing.T) {
	for name, failure := range map[string]error{
		"exit without an answer": errors.New("wasm handler: module closed with exit_code(2)"),
		"exit with a code":       &plugins.HandlerExitError{Code: 2, Stdout: []byte(`{"decline_code":"auth_failed"}`)},
	} {
		t.Run(name, func(t *testing.T) {
			mux, dp := newFiscalSignDeps(t)
			_, authIDs := seedCardPluginWithAnswerFunc(t, dp, nil, func(int) string { return "UNKNOWN" })
			addSeamHooks(t, dp, map[string]seamAnswer{"status": func(map[string]any) (string, error) { return "", failure }})
			if _, err := dp.Engine.Scan("ABC"); err != nil {
				t.Fatal(err)
			}
			postTender(t, mux, payDemo120)
			postTender(t, mux, payDemo120)
			if ids := authIDs(); len(ids) != 1 || dp.Engine.TenderLock() == "" {
				t.Fatalf("authorize ids = %v, locked %v: want one call and a locked sale", ids, dp.Engine.TenderLock() != "")
			}
		})
	}
}

// A plugin that gives no answer to the status question cannot settle the sale by
// another Pay, so the locked sale says what to do instead. A plugin that answers
// "pending", or a call that runs out of time (a slow connection), keeps the text
// that asks for Pay again: that can still settle the sale.
func TestTender_LockedSaleSaysWhatToDoWhenThePluginGivesNoAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		answer string
		err    error
		want   string
	}{
		"no answer": {"", errors.New("wasm handler: module closed with exit_code(2)"), "pos.toast.payment_outcome_no_answer"},
		"pending":   {`{"outcome":"pending"}`, nil, "pos.toast.payment_outcome_unknown"},
		"timed out": {"", fmt.Errorf("wasm handler: %w", context.DeadlineExceeded), "pos.toast.payment_outcome_unknown"},
		"stopped":   {"", fmt.Errorf("wasm handler: %w", context.Canceled), "pos.toast.payment_outcome_unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			mux, dp := newFiscalSignDeps(t)
			_, authIDs := seedCardPluginWithAnswerFunc(t, dp, nil, func(int) string { return "UNKNOWN" })
			addSeamHooks(t, dp, map[string]seamAnswer{"status": func(map[string]any) (string, error) { return tc.answer, tc.err }})
			scan(t, dp)
			for _, when := range []string{"first Pay", "Pay again"} {
				rec := postTender(t, mux, payDemo120)
				if want := template.HTMLEscapeString(enText(t, tc.want)); !strings.Contains(rec.Body.String(), want) {
					t.Errorf("%s: want %q in %s", when, want, rec.Body.String())
				}
			}
			if n := len(authIDs()); n != 1 || dp.Engine.TenderLock() == "" {
				t.Errorf("authorize calls %d, lock %q: want one call and a locked sale", n, dp.Engine.TenderLock())
			}
		})
	}
}

// The till's own limit ends the wait: whatever error comes back then, the plugin
// had no time to answer.
func TestAskPaymentStatus_OutOfTimeIsNotNoAnswer(t *testing.T) {
	_, dp := newFiscalSignDeps(t)
	seedCardPluginWithAnswerFunc(t, dp, nil, func(int) string { return "UNKNOWN" })
	addSeamHooks(t, dp, map[string]seamAnswer{"status": func(map[string]any) (string, error) {
		time.Sleep(60 * time.Millisecond)
		return "", errors.New("module closed")
	}})
	q := statusQuestion{Method: "demopay", Kind: statusKindAuthorize, RequestID: "r1", Currency: "GBP", Amount: money.FromMinor(120)}
	if v := askPaymentStatus(context.Background(), dp, q, 20*time.Millisecond); v.Status != verdictPending || v.NoAnswer {
		t.Errorf("out of time: %+v, want pending and not NoAnswer", v)
	}
	if v := askPaymentStatus(context.Background(), dp, q, time.Minute); v.Status != verdictPending || !v.NoAnswer {
		t.Errorf("refused in time: %+v, want pending and NoAnswer", v)
	}
}

// html/template escapes an attribute whose name starts with "data-on" as
// JavaScript, so the line would reach the cashier in quotes and escapes.
func TestCardWaitingPanel_ProgressLinesArePlainText(t *testing.T) {
	mux, dp := pickerRig(t)
	rp := seedReaderPlugin(t, dp, "p.demo", "demopay", true)
	rp.state = stateAnswer(map[string]string{"tmr_A": "ready"})
	addReader(t, dp, rp, "A", "tmr_A")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/pos/card-readers?method=demopay", nil))
	for attr, key := range map[string]string{
		"data-progress-not-on-machine": "card_reader.waiting.not_on_machine",
		"data-progress-on-machine":     "card_reader.waiting.on_machine",
		"data-progress-cancelling":     "card_reader.waiting.progress_cancelling",
	} {
		if want := attr + `="` + template.HTMLEscapeString(enText(t, key)) + `"`; !strings.Contains(rec.Body.String(), want) {
			t.Errorf("the waiting panel lacks %s", want)
		}
	}
}
