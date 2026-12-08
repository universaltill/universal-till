package pages

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#7698 (ADR-0136 Decision 9.2/9.3): a live reversal of a leg whose
// best-effort captured write failed (the leg is still asked, or unknown) first
// catches the journal up, in one transaction, and a refused or failed journal
// write is logged, never dropped.

func (e *legEnv) catchupLeg(method, id string) pos.CapturedLeg {
	return pos.CapturedLeg{MethodID: method, Currency: "EUR", RequestID: id, Amount: money.FromMinor(135), TipAmount: money.FromMinor(15), TransactionRef: "ch_FULLREF9876", ReaderRef: "rdr_1"}
}

// seedAsked seeds an asked (or asked,unknown...) leg as the failed captured write leaves it.
func (e *legEnv) seedAsked(t *testing.T, id, method string, states ...string) {
	t.Helper()
	for _, s := range states {
		le := data.LegEntry{RequestID: id, State: s, MethodID: method, AmountMinor: 120, Currency: "EUR"}
		if err := legRepo(e.dp).Append(context.Background(), le); err != nil {
			t.Fatalf("seed %s: %v", s, err)
		}
	}
}

func joinChain(c []string) string { return strings.Join(c, ",") }

func TestReversal_AskedCardLegCaughtUpAndReversed_7698(t *testing.T) {
	e := legRig(t)
	e.seedAsked(t, "att:0:c", "cardpay", data.LegAsked)
	if f, m := reversePaymentLegsDetail(context.Background(), e.dp, []pos.CapturedLeg{e.catchupLeg("cardpay", "att:0:c")}, "test"); f != 0 || m != 0 {
		t.Fatalf("failed=%d mainOnly=%d", f, m)
	}
	if c := joinChain(e.chain(t, "att:0:c")); c != "asked,captured,reversing,reversed" {
		t.Fatalf("chain = %s", c)
	}
	rows := e.rowsOf(t, "att:0:c")
	if c := rows[1]; c.AmountMinor != 135 || c.TipMinor != 15 || c.TransactionRef != "ch_FULLREF9876" || c.ReaderRef != "rdr_1" {
		t.Fatalf("captured row = %+v", c)
	}
	if n := len(e.card.refundCalls()); n != 1 {
		t.Fatalf("refunds = %d, want 1", n)
	}
	if res := ReconcilePaymentLegs(context.Background(), e.dp, time.Now().Add(time.Minute)); res != (LegReconcileResult{}) {
		t.Fatalf("boot result = %+v, want all zero", res)
	}
	if strings.Contains(e.fragment(t, e.manager).Body.String(), "att:0:c") {
		t.Fatal("a cleanly reversed leg is listed")
	}
}

func (e *legEnv) rowsOf(t *testing.T, id string) []data.LegEntry {
	t.Helper()
	rows, err := e.dp.Db.Query(`SELECT `+"seq, request_id, ask, state, method_id, amount_minor, currency, tip_minor, reader_ref, transaction_ref, sale_id, reason, at"+` FROM payment_leg_journal WHERE request_id = ? ORDER BY seq`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []data.LegEntry
	for rows.Next() {
		var le data.LegEntry
		var at string
		if err := rows.Scan(&le.Seq, &le.RequestID, &le.Ask, &le.State, &le.MethodID, &le.AmountMinor, &le.Currency, &le.TipMinor, &le.ReaderRef, &le.TransactionRef, &le.SaleID, &le.Reason, &at); err != nil {
			t.Fatal(err)
		}
		out = append(out, le)
	}
	return out
}

func TestReversal_AskedCardLegSendFailsListedAsReverseFailed_7698(t *testing.T) {
	e := legRig(t)
	e.card.onRefund = func(context.Context, plugins.Event) error { return errors.New("provider down") }
	e.seedAsked(t, "att:0:c", "cardpay", data.LegAsked)
	if f, _ := reversePaymentLegsDetail(context.Background(), e.dp, []pos.CapturedLeg{e.catchupLeg("cardpay", "att:0:c")}, "test"); f != 1 {
		t.Fatalf("failed = %d, want 1", f)
	}
	if c := joinChain(e.chain(t, "att:0:c")); c != "asked,captured,reversing,reverse_failed" {
		t.Fatalf("chain = %s", c)
	}
	if got := e.last(t, "att:0:c"); got.Reason != data.LegReasonReversalFailed {
		t.Fatalf("reason = %q", got.Reason)
	}
	res := ReconcilePaymentLegs(context.Background(), e.dp, time.Now().Add(time.Minute))
	if res.TapChargedNoSale != 0 || res.Warned != 0 {
		t.Fatalf("boot result = %+v", res)
	}
	if !strings.Contains(e.fragment(t, e.manager).Body.String(), "att:0:c") {
		t.Fatal("the failed reversal is not listed")
	}
	found := false
	for _, l := range e.listJSON(t).Data.Legs {
		if l["request_id"] == "att:0:c" {
			found = true
			if l["state"] != data.LegReverseFailed {
				t.Fatalf("listed as %v, want reverse_failed", l["state"])
			}
		}
	}
	if !found {
		t.Fatal("not in the JSON list")
	}
}

func TestReversal_AskedTapLegApprovedAttemptNotChargedNoSale_7698(t *testing.T) {
	e := legRig(t)
	id := "att:0:tap"
	repo := data.NewPaymentAttemptRepo(e.dp.Db)
	if _, err := repo.Begin(context.Background(), data.PaymentAttempt{Key: id, Provider: "stripe", AmountMinor: 120, Currency: "gbp", Deadline: time.Now().Add(2 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := repo.Mark(context.Background(), id, data.AttemptApproved, data.AttemptUpdate{PIID: chargedPIID, CardBrand: "visa", Last4: "4242"}); err != nil {
		t.Fatal(err)
	}
	e.seedAsked(t, id, "tapstripe", data.LegAsked)
	if f, _ := reversePaymentLegsDetail(context.Background(), e.dp, []pos.CapturedLeg{e.catchupLeg("tapstripe", id)}, "test"); f != 0 {
		t.Fatalf("failed = %d", f)
	}
	if c := joinChain(e.chain(t, id)); c != "asked,captured,reversing,reversed" {
		t.Fatalf("chain = %s", c)
	}
	res := ReconcilePaymentLegs(context.Background(), e.dp, time.Now().Add(time.Minute))
	if res.TapChargedNoSale != 0 || res.Warned != 0 {
		t.Fatalf("boot result = %+v, want no charged-no-sale", res)
	}
	if got := e.last(t, id); got.State != data.LegReversed {
		t.Fatalf("state = %s", got.State)
	}
}

func TestReversal_UnknownTapLegReAskedCaughtUp_7698(t *testing.T) {
	e := legRig(t)
	e.seedAsked(t, "att:0:tap", "tapstripe", data.LegAsked, data.LegUnknown)
	if f, _ := reversePaymentLegsDetail(context.Background(), e.dp, []pos.CapturedLeg{e.catchupLeg("tapstripe", "att:0:tap")}, "test"); f != 0 {
		t.Fatalf("failed = %d", f)
	}
	if c := joinChain(e.chain(t, "att:0:tap")); c != "asked,unknown,asked,captured,reversing,reversed" {
		t.Fatalf("chain = %s", c)
	}
}

func TestReversal_MainOnlyOnAskedLeg_7698(t *testing.T) {
	e := legRig(t)
	e.joinTill(t, data.TillRoleAdditional)
	e.seedAsked(t, "att:0:tap", "tapstripe", data.LegAsked)
	if f, m := reversePaymentLegsDetail(context.Background(), e.dp, []pos.CapturedLeg{e.catchupLeg("tapstripe", "att:0:tap")}, "test"); f != 1 || m != 1 {
		t.Fatalf("failed=%d mainOnly=%d, want 1 1", f, m)
	}
	if c := joinChain(e.chain(t, "att:0:tap")); c != "asked,captured,reversing,reverse_failed" {
		t.Fatalf("chain = %s", c)
	}
	if got := e.last(t, "att:0:tap"); got.Reason != data.LegReasonMainTillOnly {
		t.Fatalf("reason = %q", got.Reason)
	}
	if n := len(e.plugin.refundCalls()); n != 0 {
		t.Fatalf("sent %d refunds", n)
	}
}

func TestReversal_RefusedStateIsLoggedNotWritten_7698(t *testing.T) {
	e := legRig(t)
	buf := captureLog(t)
	e.seed(t, "att:0:s", "cardpay", data.LegAsked, data.LegCaptured, data.LegSettled)
	reversePaymentLegsDetail(context.Background(), e.dp, []pos.CapturedLeg{e.catchupLeg("cardpay", "att:0:s")}, "test")
	if c := joinChain(e.chain(t, "att:0:s")); c != "asked,captured,settled" {
		t.Fatalf("chain = %s, want no new rows", c)
	}
	if n := len(e.card.refundCalls()); n != 1 {
		t.Fatalf("refunds = %d, want the send unchanged (1)", n)
	}
	log := buf.String()
	for _, want := range []string{"[WARN]", "att:0:s", `"settled"`, "ut-docs#7698", "9876"} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "ch_FULLREF9876") {
		t.Errorf("the full reference leaked into the log:\n%s", log)
	}

	// a leg already reversing: no rows, and no journal WARN for it
	e2 := legRig(t)
	buf2 := captureLog(t)
	e2.seed(t, "att:0:r", "cardpay", data.LegAsked, data.LegCaptured, data.LegReversing)
	reversePaymentLegsDetail(context.Background(), e2.dp, []pos.CapturedLeg{e2.catchupLeg("cardpay", "att:0:r")}, "test")
	if c := joinChain(e2.chain(t, "att:0:r")); c != "asked,captured,reversing,reversed" {
		t.Fatalf("reversing chain = %s", c)
	}
	if strings.Contains(buf2.String(), "payment leg journal:") {
		t.Errorf("a reversing leg logged a journal line:\n%s", buf2.String())
	}
}

func TestReversal_CatchUpWriteFailureLoggedSendStillGoes_7698(t *testing.T) {
	e := legRig(t)
	buf := captureLog(t)
	e.seedAsked(t, "att:0:c", "cardpay", data.LegAsked)
	if _, err := e.dp.Db.Exec(`CREATE TRIGGER no_reversing BEFORE INSERT ON payment_leg_journal WHEN NEW.state = 'reversing' BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	reversePaymentLegsDetail(context.Background(), e.dp, []pos.CapturedLeg{e.catchupLeg("cardpay", "att:0:c")}, "test")
	if c := joinChain(e.chain(t, "att:0:c")); c != "asked" {
		t.Fatalf("chain = %s, want asked only", c)
	}
	if n := len(e.card.refundCalls()); n != 1 {
		t.Fatalf("refunds = %d, want 1", n)
	}
	log := buf.String()
	if !strings.Contains(log, "[WARN]") || !strings.Contains(log, "att:0:c") || !strings.Contains(log, "NOT journaled") {
		t.Fatalf("log lacks the not-journaled warning:\n%s", log)
	}
	// the outcome write (reversed from asked) is refused and must be logged too
	if !strings.Contains(log, `"asked" -> "reversed"`) {
		t.Fatalf("the dropped outcome write is not logged:\n%s", log)
	}
}

func TestTender_CapturedWriteFailsThenCannotSign_ReversalJournaled_7698(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	refunds, authIDs := seedCardPluginWithAnswerFunc(t, dp, nil, func(int) string { return journalApproved })
	if _, err := dp.Db.Exec(`CREATE TABLE t7698_fail (x INTEGER); INSERT INTO t7698_fail VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`CREATE TRIGGER no_captured BEFORE INSERT ON payment_leg_journal WHEN NEW.state = 'captured' AND EXISTS (SELECT 1 FROM t7698_fail) BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	// the signer is asked after the capture and before the reversal: only the
	// tender's own captured write fails, the catch-up one succeeds.
	subscribeFiscalSignHandler(t, dp, "com.test.fiscal-sign-7698", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		_, _ = dp.Db.Exec(`DELETE FROM t7698_fail`)
		return json.RawMessage(`{"status":"cannot-sign"}`), nil
	})
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	assertCannotSignRefused(t, dp, postTender(t, mux, journalCardTender))
	ids := authIDs()
	if len(ids) != 1 {
		t.Fatalf("authorize calls = %v", ids)
	}
	rows, err := dp.Db.Query(`SELECT state, transaction_ref FROM payment_leg_journal WHERE request_id = ? ORDER BY seq`, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var states, refs []string
	for rows.Next() {
		var s, r string
		_ = rows.Scan(&s, &r)
		states, refs = append(states, s), append(refs, r)
	}
	if joinChain(states) != "asked,captured,reversing,reversed" {
		t.Fatalf("chain = %v", states)
	}
	if refs[1] != "ch_FULLREF9876" {
		t.Fatalf("captured ref = %q", refs[1])
	}
	if n := len(refunds()); n != 1 {
		t.Fatalf("refunds = %d, want 1", n)
	}
	if res := ReconcilePaymentLegs(context.Background(), dp, time.Now().Add(time.Minute)); res != (LegReconcileResult{}) {
		t.Fatalf("boot result = %+v, want all zero", res)
	}
}
