package pages

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8587: where the money really is. A fake provider keeps a ledger of
// what it paid out; every case compares it, the cash paid out and what the till
// booked. The plugin in front of it follows payment-provider-contract.md:
// closed_refunds, refunded_amount, refund_not_sent.

var refundAnswerOverrides sync.Map // *sql.DB -> func(event id, payload) (answer, error)

type ledgerProvider struct {
	paid   map[string]int64 // event id -> paid out
	mode   string           // "", "lost" (paid, no answer), "dropped" (not paid, no answer)
	dumb   bool             // an old plugin: ignores the new fields, sends whatever is new
	sent   int              // times money was asked for
	closed []string         // decisions of the last call
}

func (l *ledgerProvider) total() (sum int64) {
	for _, a := range l.paid {
		sum += a
	}
	return sum
}

func (l *ledgerProvider) answer(id string, p map[string]any) (json.RawMessage, error) {
	amount := int64(p["amount"].(float64))
	ok := json.RawMessage(`{"outcome":"refunded"}`)
	if _, done := l.paid[id]; done {
		return ok, nil
	}
	l.closed = nil
	if !l.dumb {
		closed, _ := p["closed_refunds"].([]any)
		for _, c := range closed {
			m := c.(map[string]any)
			l.closed = append(l.closed, m["decision"].(string))
			cid := m["refund_id"].(string)
			if m["decision"] == "not_refunded" && l.paid[cid] > 0 {
				return nil, refundCode("refund_not_sent")
			}
		}
		if e, _ := p["original_payments"].([]any); len(e) == 1 {
			if booked, there := e[0].(map[string]any)["refunded_amount"].(float64); there && l.total() > int64(booked) {
				return nil, refundCode("refund_not_sent")
			}
		}
	}
	l.sent++
	if l.mode != "dropped" {
		l.paid[id] = amount
	}
	if l.mode != "" {
		return nil, refundCode("outcome_unknown")
	}
	return ok, nil
}

type moneyRig struct {
	*refCardRig
	t       *testing.T
	prov    *ledgerProvider
	receipt string
	n       int
}

// newMoneyRig sells units of an article that costs 120 minor units, by card.
func newMoneyRig(t *testing.T, units int, currency string) *moneyRig {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	rig := newRefCardRig(t, func(int) string { return `"pi_1"` }, "")
	registerLegAttention(rig.mux, rig.dp)
	seedOperatorWithPIN(t, rig.dp.AuthSvc)
	rig.sell(t, fmt.Sprintf(`[{"method":"demopay","amount":%d}]`, 120*units))
	rig.exec(t, `UPDATE sales SET currency = '`+currency+`'`)
	rig.exec(t, `UPDATE payments SET currency = '`+currency+`'`)
	m := &moneyRig{refCardRig: rig, t: t, prov: &ledgerProvider{paid: map[string]int64{}}, receipt: rig.receiptNo(t, 1)}
	refundAnswerOverrides.Store(rig.dp.Db, m.prov.answer)
	t.Cleanup(func() { refundAnswerOverrides.Delete(rig.dp.Db) })
	return m
}

// refundBy posts a fresh refund form and returns the status and text.
func (m *moneyRig) refundBy(method string, qty int) (int, string) {
	m.t.Helper()
	m.n++
	rec := m.postRefundForm(m.t, m.receipt, fmt.Sprintf("att-%d", m.n), qty, "", method)
	return rec.Code, bodyText(rec)
}

func (m *moneyRig) restart() {
	m.t.Helper()
	ReconcilePaymentLegs(m.t.Context(), m.dp, time.Now().Add(time.Minute))
}

// legs are the refund legs of the sale, oldest first.
func (m *moneyRig) legs() []data.LegEntry {
	return m.refundLegs(m.t, data.LegAsked, data.LegCaptured, data.LegUnknown, data.LegWarned, data.LegResolved, data.LegSettled, data.LegDeclined)
}

// oldButton is what Mark as handled of till v0.45.1 left behind.
func (m *moneyRig) oldButton(leg data.LegEntry) {
	m.t.Helper()
	m.exec(m.t, fmt.Sprintf(`INSERT INTO payment_leg_journal (request_id, ask, state, method_id, amount_minor, currency, tip_minor, reader_ref, transaction_ref, sale_id, reason, at)
		SELECT request_id, ask, 'resolved', method_id, amount_minor, currency, tip_minor, reader_ref, transaction_ref, '', 'manager_resolved', at
		FROM payment_leg_journal WHERE seq = (SELECT MAX(seq) FROM payment_leg_journal WHERE request_id = '%s')`, leg.RequestID))
}

func (m *moneyRig) say(leg data.LegEntry, decision string, want int) string {
	m.t.Helper()
	rec := m.decide(m.t, leg.RequestID, decision)
	if rec.Code != want {
		m.t.Fatalf("%s = %d, want %d: %s", decision, rec.Code, want, bodyText(rec))
	}
	return bodyText(rec)
}

func (m *moneyRig) booked(method string) (sum int64) {
	m.t.Helper()
	if err := m.dp.Db.QueryRow(`SELECT COALESCE(SUM(p.amount), 0) FROM payments p JOIN sales s ON s.id = p.sale_id WHERE s.sale_type = 'return' AND s.status = 'completed' AND p.method_id = ?`, method).Scan(&sum); err != nil {
		m.t.Fatal(err)
	}
	return sum
}

// want compares the provider's ledger with what the till booked, per method.
func (m *moneyRig) want(when string, atProvider, bookedCard, bookedCash int64) {
	m.t.Helper()
	if got := m.prov.total(); got != atProvider {
		m.t.Errorf("%s: the provider paid out %d, want %d", when, got, atProvider)
	}
	if got := m.booked("demopay"); got != bookedCard {
		m.t.Errorf("%s: booked on the card %d, want %d", when, got, bookedCard)
	}
	if got := m.booked("cash"); got != bookedCash {
		m.t.Errorf("%s: booked in cash %d, want %d", when, got, bookedCash)
	}
}

// lose sends one refund whose answer is lost (mode "lost" or "dropped") and
// restarts the till.
func (m *moneyRig) lose(mode string, qty int) data.LegEntry {
	m.t.Helper()
	m.prov.mode = mode
	if code, body := m.refundBy("demopay", qty); code != http.StatusPaymentRequired {
		m.t.Fatalf("lost refund = %d %s", code, body)
	}
	m.prov.mode = ""
	m.restart()
	open := m.refundLegs(m.t, data.LegWarned)
	return open[len(open)-1]
}

func (m *moneyRig) refused(method string, qty int, textKey string) {
	m.t.Helper()
	sent := m.prov.sent
	code, body := m.refundBy(method, qty)
	if code < 400 || m.prov.sent != sent {
		m.t.Errorf("%s refund of %d = %d, sent %d more, want refused and nothing sent", method, qty, code, m.prov.sent-sent)
	}
	if textKey != "" && !strings.Contains(body, enText(m.t, textKey)) {
		m.t.Errorf("%s refund of %d says %q, want %s", method, qty, body, textKey)
	}
}

func (m *moneyRig) accepted(method string, qty int) {
	m.t.Helper()
	if code, body := m.refundBy(method, qty); code >= 400 {
		m.t.Fatalf("%s refund of %d = %d %s", method, qty, code, body)
	}
}

// Every case is run in a currency with no, two and three decimals. A payment
// plugin is never asked for a refund in a three-decimal currency, so there the
// lost refund is one an older till version sent.
func TestRefundMoney(t *testing.T) {
	cases := []struct {
		name  string
		units int
		run   func(m *moneyRig)
	}{
		{"made, says Refunded, then a real second refund of the same amount", 2, func(m *moneyRig) {
			leg := m.lose("lost", 1)
			before := m.stock(m.t)
			m.say(leg, "refunded", 200)
			m.want("after Refunded", 120, 120, 0)
			if got := m.stock(m.t); got != before+1 {
				m.t.Errorf("stock = %v, want %v", got, before+1)
			}
			m.accepted("demopay", 1)
			m.want("second refund", 240, 240, 0)
		}},
		{"made, says Refunded, then the rest in cash", 3, func(m *moneyRig) {
			m.say(m.lose("lost", 1), "refunded", 200)
			m.accepted("cash", 2)
			m.refused("cash", 1, "")
			m.want("end", 120, 120, 240)
		}},
		{"made, says Refunded, the whole sale: nothing is left", 1, func(m *moneyRig) {
			m.say(m.lose("lost", 1), "refunded", 200)
			m.refused("demopay", 1, "")
			m.refused("cash", 1, "")
			m.want("end", 120, 120, 0)
		}},
		{"made, says Not refunded by mistake: nothing is sent, whatever the amount", 3, func(m *moneyRig) {
			leg := m.lose("lost", 1)
			m.say(leg, "not_refunded", 200)
			m.refused("demopay", 1, "refund.error.declined_earlier_unconfirmed")
			m.refused("demopay", 2, "refund.error.declined_earlier_unconfirmed")
			m.want("refused", 120, 0, 0)
			m.say(leg, "refunded", 200) // the correction
			m.want("corrected", 120, 120, 0)
			m.say(leg, "refunded", 409) // never booked twice
			m.accepted("demopay", 2)
			m.want("end", 360, 360, 0)
		}},
		{"not made, says Not refunded: the new refund is sent once", 2, func(m *moneyRig) {
			m.say(m.lose("dropped", 1), "not_refunded", 200)
			m.accepted("demopay", 2)
			m.want("end", 240, 240, 0)
		}},
		{"not made, says Not refunded, pays cash", 1, func(m *moneyRig) {
			m.say(m.lose("dropped", 1), "not_refunded", 200)
			m.accepted("cash", 1)
			m.want("end", 0, 0, 120)
		}},
		{"made, closed with the old button: no refund of any kind until a manager decides", 3, func(m *moneyRig) {
			leg := m.lose("lost", 1)
			m.oldButton(leg)
			m.refused("demopay", 1, "refund.error.other_refund_unconfirmed")
			m.refused("demopay", 2, "refund.error.other_refund_unconfirmed")
			m.refused("cash", 1, "refund.error.other_refund_unconfirmed")
			m.want("undecided", 120, 0, 0)
			m.say(leg, "refunded", 200)
			m.accepted("demopay", 1)
			m.accepted("cash", 1)
			m.want("end", 240, 240, 120)
		}},
		{"two older refunds, both made, both closed with the old button", 3, func(m *moneyRig) {
			first := m.lose("lost", 1)
			m.oldButton(first)
			second := m.oldRefund("att-old", 2)
			m.oldButton(second)
			m.say(second, "refunded", 200)
			m.want("one decided", 360, 240, 0)
			m.refused("demopay", 1, "refund.error.other_refund_unconfirmed")
			m.say(first, "refunded", 200)
			m.want("both decided", 360, 360, 0)
		}},
		{"two older refunds, the first not made, the second made", 3, func(m *moneyRig) {
			first := m.lose("dropped", 1)
			m.say(first, "not_refunded", 200)
			second := m.lose("lost", 2)
			m.refused("cash", 1, "refund.error.other_refund_unconfirmed")
			m.say(second, "refunded", 200)
			m.accepted("demopay", 1)
			if got := strings.Join(m.prov.closed, ","); got != "not_refunded,refunded" {
				m.t.Errorf("closed_refunds = %q", got)
			}
			m.want("end", 360, 360, 0)
		}},
		{"Refunded that is booked is not taken back", 2, func(m *moneyRig) {
			leg := m.lose("lost", 1)
			m.say(leg, "refunded", 200)
			if body := m.say(leg, "not_refunded", 409); !strings.Contains(body, enText(m.t, "pay.attention.refund_decision.booked_stays")) {
				m.t.Errorf("no clear reason: %s", body)
			}
			m.want("end", 120, 120, 0)
		}},
		{"made, but the return cannot be recorded", 2, func(m *moneyRig) {
			leg := m.lose("lost", 1)
			m.exec(m.t, `DELETE FROM refund_leg_choices`)
			m.say(leg, "refunded", 409)
			m.say(leg, "refunded_unrecorded", 200)
			m.refused("demopay", 1, "refund.error.other_refund_sent")
			m.refused("cash", 1, "refund.error.other_refund_sent")
			m.want("end", 120, 0, 0)
			m.say(leg, "not_refunded", 200) // that was wrong: can be corrected, nothing was booked
		}},
	}
	for _, currency := range []string{"JPY", "GBP"} {
		for _, c := range cases {
			t.Run(currency+"/"+c.name, func(t *testing.T) { c.run(newMoneyRig(t, c.units, currency)) })
		}
	}
	t.Run("KWD/an older till's lost refund", func(t *testing.T) {
		m := newMoneyRig(t, 2, "GBP")
		leg := m.lose("lost", 1)
		m.exec(t, `UPDATE sales SET currency = 'KWD'`)
		m.exec(t, `UPDATE payments SET currency = 'KWD'`)
		m.rewriteJournal(`currency = 'KWD'`)
		m.say(leg, "refunded", 200)
		m.want("booked", 120, 120, 0)
		m.refused("demopay", 1, "refund.error.plugin_three_decimals")
		m.accepted("cash", 1)
		m.want("end", 120, 120, 120)
	})
}

// oldRefund is a second refund an older till sent while the first was already
// closed with the old button: paid at the provider, answer lost.
func (m *moneyRig) oldRefund(attempt string, qty int) data.LegEntry {
	m.t.Helper()
	first := m.legs()[0]
	saleID, _ := data.RefundLegOriginalSale(first.RequestID)
	id := attempt + ":0123456789abcdef"
	e := data.LegEntry{RequestID: data.RefundLegKey(saleID, "demopay", id), MethodID: "demopay", AmountMinor: int64(120 * qty), Currency: first.Currency, TransactionRef: "pi_1"}
	repo := data.NewPaymentLegJournalRepo(m.dp.Db)
	for _, s := range []string{data.LegAsked, data.LegUnknown, data.LegWarned} {
		e.State = s
		if err := repo.Append(m.t.Context(), e); err != nil {
			m.t.Fatal(err)
		}
	}
	c, ok, err := data.NewRefundLegChoicesRepo(m.dp.Db).Get(m.t.Context(), first.RequestID)
	if err != nil || !ok {
		m.t.Fatalf("choices: %v %v", ok, err)
	}
	c.RequestID = e.RequestID
	for k := range c.QtyByLine {
		c.QtyByLine[k] = float64(qty)
	}
	if err := data.NewRefundLegChoicesRepo(m.dp.Db).Save(m.t.Context(), c); err != nil {
		m.t.Fatal(err)
	}
	m.prov.paid[id] = e.AmountMinor
	return e
}

// An older plugin ignores the new fields. The till alone still keeps a refund
// closed with the old button from being paid twice.
func TestRefundMoney_OldPluginAndTheOldButton(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	m.prov.dumb = true
	leg := m.lose("lost", 1)
	m.oldButton(leg)
	m.refused("demopay", 2, "refund.error.other_refund_unconfirmed")
	m.say(leg, "refunded", 200)
	m.want("end", 120, 120, 0)
}

// Nothing was sent and the till knows of no earlier refund (made in the
// provider's dashboard, on another till, or before a restore): own words.
func TestRefund_NotSentHasItsOwnText(t *testing.T) {
	m := newMoneyRig(t, 1, "GBP")
	m.prov.paid["made in the dashboard"] = 120
	m.refused("demopay", 1, "refund.error.not_sent_check_first")
	if txt := strings.ToLower(enText(t, "refund.error.not_sent_check_first")); strings.Contains(txt, "try again") || strings.Contains(txt, "another method") {
		t.Errorf("the text invites a second payment: %s", txt)
	}
	m.want("end", 120, 0, 0)
}

// The bare Mark as handled no longer closes a refund.
func TestRefundDecision_NoBareMarkAsHandled(t *testing.T) {
	m := newMoneyRig(t, 1, "GBP")
	leg := m.lose("lost", 1)
	for _, d := range []string{"", "handled"} {
		if rec := m.decide(t, leg.RequestID, d); rec.Code < 400 {
			t.Errorf("decision %q = %d, want refused", d, rec.Code)
		}
	}
	if got := m.lastLeg(t, leg.RequestID); got.State != data.LegWarned {
		t.Errorf("leg = %s", got.State)
	}
}

// A refund closed with the old button stays listed, survives the journal's
// clean-up, and every change of a decision is in the audit.
func TestRefundDecision_OldButtonListedKeptAndAudited(t *testing.T) {
	m := newMoneyRig(t, 2, "GBP")
	leg := m.lose("lost", 1)
	m.oldButton(leg)
	m.age(89)
	m.sell(t, `[{"method":"demopay","amount":120}]`) // an asked row sweeps the old ones
	card := func() string {
		rec := httptest.NewRecorder()
		m.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/settings/payment-attention", nil))
		return bodyText(rec)
	}
	if body := card(); !strings.Contains(body, enText(t, "pay.attention.explain.refund_undecided")) {
		t.Fatalf("not listed for a decision: %s", body)
	}
	m.say(leg, "not_refunded", 200)
	if body := card(); !strings.Contains(body, `data-decision="not_refunded"`) || strings.Contains(body, `data-testid="pay-attention-row"`) {
		t.Fatalf("the decision cannot be found again: %s", body)
	}
	m.say(leg, "refunded", 200)
	var changes, first int
	if err := m.dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'payment_leg_decision_changed' AND entity_id = ? AND data_json LIKE '%"from":"not_refunded"%' AND data_json LIKE '%"decision":"refunded"%'`, leg.RequestID).Scan(&changes); err != nil {
		t.Fatal(err)
	}
	if err := m.dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'payment_leg_resolve' AND entity_id = ?`, leg.RequestID).Scan(&first); err != nil {
		t.Fatal(err)
	}
	if changes != 1 || first != 1 {
		t.Errorf("audit: %d changes, %d decisions, want 1 and 1", changes, first)
	}
	if got := m.returns(t); got != 1 {
		t.Errorf("returns = %d, want 1", got)
	}
}

// The provider approved the refund and only the return is missing: it can be
// recorded, and nobody can say it was not refunded.
func TestRefundDecision_RefundedWithoutAReturn(t *testing.T) {
	m := newMoneyRig(t, 2, "GBP")
	m.exec(t, failReturnInsert)
	m.refundBy("demopay", 1)
	m.exec(t, `DROP TRIGGER fail_return`)
	leg := m.refundLegs(t, data.LegWarned)[0]
	m.say(leg, "not_refunded", http.StatusConflict)
	m.say(leg, "refunded", 200)
	m.want("end", 120, 120, 0)
}

// Two managers, or a double tap, on two screens: one return.
func TestRefundDecision_TwoAtOnceBookOnce(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	leg := m.lose("lost", 1)
	var wg sync.WaitGroup
	for _, d := range []string{"refunded", "refunded", "not_refunded", "refunded_unrecorded", "refunded"} {
		wg.Go(func() { m.decide(t, leg.RequestID, d) })
	}
	wg.Wait()
	if got := m.lastLeg(t, leg.RequestID); refundDecisionOf(got) != refundDecisionRefunded {
		m.say(leg, "refunded", 200)
	}
	m.want("end", 120, 120, 0)
}

// Two card payments on one sale: the return goes on the payment the refund was
// for, also when the sale has another return since, and the next refund says per
// payment what is booked.
func TestRefundDecision_KeepsThePaymentOfTheRefund(t *testing.T) {
	rig := newChoiceRig(t)
	registerLegAttention(rig.mux, rig.dp)
	seedOperatorWithPIN(t, rig.dp.AuthSvc)
	rig.sell(t, `[{"method":"demopay","amount":240},{"method":"demopay","amount":240}]`)
	receipt := rig.receiptNo(t, 1)
	ids := legPaymentIDs(t, rig, receipt)
	rig.setRefundError(refundCode("outcome_unknown"))
	rig.postRefundForm(t, receipt, "a1", 1, ids[1], "demopay")
	leg := rig.refundLegs(t, data.LegUnknown)[0]
	rig.decide(t, leg.RequestID, "not_refunded")
	refundErrOverrides.Delete(rig.dp.Db)
	if rec := rig.postRefundForm(t, receipt, "a2", 1, ids[0], "demopay"); rec.Code != 200 {
		t.Fatalf("refund on the first payment = %d %s", rec.Code, bodyText(rec))
	}
	if rec := rig.decide(t, leg.RequestID, "refunded"); rec.Code != 200 {
		t.Fatalf("correction = %d %s", rec.Code, bodyText(rec))
	}
	if rec := rig.postRefundForm(t, receipt, "a3", 1, ids[1], "demopay"); rec.Code != 200 {
		t.Fatalf("third = %d %s", rec.Code, bodyText(rec))
	}
	if got := bookedOf(t, rig, 2); got != float64(120) {
		t.Errorf("refunded_amount on the second payment = %v, want 120", got)
	}
	if got := rig.returns(t); got != 3 {
		t.Errorf("returns = %d, want 3", got)
	}
}

// The refund was split over both payments ("all"). After another return the
// split is not known any more, so nothing is guessed.
func TestRefundDecision_ChangedSplitIsNotGuessed(t *testing.T) {
	rig := newChoiceRig(t)
	registerLegAttention(rig.mux, rig.dp)
	seedOperatorWithPIN(t, rig.dp.AuthSvc)
	rig.sell(t, `[{"method":"demopay","amount":240},{"method":"demopay","amount":240}]`)
	receipt := rig.receiptNo(t, 1)
	rig.setRefundError(refundCode("outcome_unknown"))
	rig.postRefundForm(t, receipt, "a1", 2, "all", "demopay")
	leg := rig.refundLegs(t, data.LegUnknown)[0]
	rig.decide(t, leg.RequestID, "not_refunded")
	refundErrOverrides.Delete(rig.dp.Db)
	rig.postRefundForm(t, receipt, "a2", 1, legPaymentIDs(t, rig, receipt)[0], "demopay")
	if rec := rig.decide(t, leg.RequestID, "refunded"); rec.Code != http.StatusConflict || !strings.Contains(bodyText(rec), `value="refunded_unrecorded"`) {
		t.Fatalf("correction = %d %s", rec.Code, bodyText(rec))
	}
	if got := rig.returns(t); got != 1 {
		t.Errorf("returns = %d, want 1", got)
	}
}

// The old decision of a sale is not known (journal read fault): nothing is sent.
func TestRefundDecision_UnreadableJournalSendsNothing(t *testing.T) {
	m := newMoneyRig(t, 1, "GBP")
	m.exec(t, `ALTER TABLE payment_leg_journal RENAME TO gone`)
	m.refused("demopay", 1, "")
	m.want("end", 0, 0, 0)
}

// rewriteJournal changes the append-only journal, for a state only time or an
// older till version makes.
func (m *moneyRig) rewriteJournal(set string) {
	m.t.Helper()
	m.exec(m.t, `DROP TRIGGER IF EXISTS pleg_no_update`)
	m.exec(m.t, `UPDATE payment_leg_journal SET `+set)
}

// age makes the whole journal days old.
func (m *moneyRig) age(days int) {
	m.t.Helper()
	m.rewriteJournal(`at = '` + time.Now().UTC().AddDate(0, 0, -days).Format("2006-01-02T15:04:05.000000000Z") + `'`)
}

// closed_refunds names every refund a manager closed on the sale, also one on
// another card payment than the one refunded now (ut-docs#8818): the plugin
// asks the provider about it, and nothing is paid on top.
func TestRefundDecision_ClosedOnAnotherPaymentIsSent(t *testing.T) {
	rig := newChoiceRig(t)
	registerLegAttention(rig.mux, rig.dp)
	seedOperatorWithPIN(t, rig.dp.AuthSvc)
	rig.sell(t, `[{"method":"demopay","amount":240},{"method":"demopay","amount":240}]`)
	receipt := rig.receiptNo(t, 1)
	ids := legPaymentIDs(t, rig, receipt)
	prov := &ledgerProvider{paid: map[string]int64{}}
	var last map[string]any
	refundAnswerOverrides.Store(rig.dp.Db, func(id string, p map[string]any) (json.RawMessage, error) {
		last = p
		for _, e := range p["original_payments"].([]any) {
			delete(e.(map[string]any), "refunded_amount") // only closed_refunds can stop it
		}
		return prov.answer(id, p)
	})
	t.Cleanup(func() { refundAnswerOverrides.Delete(rig.dp.Db) })
	closed := func() string {
		raw, err := json.Marshal(last["closed_refunds"])
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	lose := func(attempt, payment, decision string) string {
		t.Helper()
		prov.mode = "lost"
		if rec := rig.postRefundForm(t, receipt, attempt, 1, payment, "demopay"); rec.Code != http.StatusPaymentRequired {
			t.Fatalf("lost refund = %d %s", rec.Code, bodyText(rec))
		}
		prov.mode = ""
		leg := rig.refundLegs(t, data.LegUnknown)[0]
		if rec := rig.decide(t, leg.RequestID, decision); rec.Code != 200 {
			t.Fatalf("%s = %d %s", decision, rec.Code, bodyText(rec))
		}
		sale, _ := data.RefundLegOriginalSale(leg.RequestID)
		return strings.TrimPrefix(leg.RequestID, data.RefundLegKey(sale, "demopay", ""))
	}
	first := lose("a1", ids[0], "refunded")
	second := lose("a2", ids[1], "not_refunded") // wrong: it was paid
	for i, payment := range ids {
		rec := rig.postRefundForm(t, receipt, fmt.Sprintf("b%d", i), 1, payment, "demopay")
		if rec.Code != http.StatusPaymentRequired || prov.total() != 240 {
			t.Errorf("refund on payment %d = %d, paid out %d, want refused and 240", i+1, rec.Code, prov.total())
		}
		if want := fmt.Sprintf(`[{"decision":"refunded","refund_id":%q},{"decision":"not_refunded","refund_id":%q}]`, first, second); closed() != want {
			t.Errorf("refund on payment %d: closed_refunds = %s, want %s", i+1, closed(), want)
		}
	}
}
