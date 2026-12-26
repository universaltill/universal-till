package pages

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// Findings of the independent review of ut-docs#8587, each with the probe that
// showed it.

// takingPlugin is Stripe plugin 1.16.1: an open older refund of the same amount
// "is" the new one, so it answers approved and sends nothing.
func takingPlugin(m *moneyRig) func(string, map[string]any) (json.RawMessage, error) {
	taken := map[string]bool{}
	return func(id string, p map[string]any) (json.RawMessage, error) {
		amount := int64(p["amount"].(float64))
		if m.prov.mode == "" {
			for o, a := range m.prov.paid {
				if o != id && a == amount && !taken[o] {
					taken[o] = true
					return json.RawMessage(`{"outcome":"refunded"}`), nil
				}
			}
		}
		taken[id] = m.prov.mode == ""
		return m.prov.answer(id, p)
	}
}

// An earlier return and this refund, both made.
func TestRefundDecision_EarlierOwnReturn(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	m.accepted("demopay", 1)
	leg := m.lose("lost", 1)
	m.say(leg, "refunded", 200)
	m.want("end", 240, 240, 0)
}

// M2: the other till's clock is behind; the manager sees the time and judges.
func TestRefundDecision_OtherTillClockBehind(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	m.otherTill("till-2", "Bar", time.Now())
	leg := m.lose("dropped", 1)
	m.say(leg, "not_refunded", 200)
	m.syncedReturn("till-2")
	m.exec(t, `UPDATE sales SET created_at = '2026-03-04T12:30:00Z' WHERE till_id = 'till-2'`)
	at := time.Date(2026, 3, 4, 12, 30, 0, 0, time.UTC).Local()
	if card := m.card(); !strings.Contains(card, "Bar") || !strings.Contains(card, at.Format("15:04")) || !strings.Contains(card, "2026") {
		t.Errorf("the row does not show the return's till and time: %s", card)
	}
	m.want("end", 120, 120, 0)
}

// M3: part of the refund went out and the rest failed.
func TestRefundDecision_PartlyMade(t *testing.T) {
	rig := newChoiceRig(t)
	registerLegAttention(rig.mux, rig.dp)
	seedOperatorWithPIN(t, rig.dp.AuthSvc)
	rig.sell(t, `[{"method":"demopay","amount":240},{"method":"demopay","amount":240}]`)
	receipt := rig.receiptNo(t, 1)
	rig.setRefundError(refundCode("refund_partial"))
	rig.postRefundForm(t, receipt, "a1", 3, "all", "demopay")
	m := &moneyRig{refCardRig: rig, t: t}
	check := func(when string) data.LegEntry {
		t.Helper()
		card := m.card()
		for _, key := range []string{"pay.attention.explain.refund_partial", "pay.attention.refund_decision.part_help"} {
			if !strings.Contains(card, enText(t, key)) {
				t.Errorf("%s: the row does not say %s: %s", when, key, card)
			}
		}
		legs := rig.refundLegs(t, data.LegUnknown, data.LegWarned)
		return legs[0]
	}
	check("at once")
	rig.setRefundError(refundCode("outcome_unknown")) // asked again, no answer: part is still out
	rig.postRefundForm(t, receipt, "a1", 3, "all", "demopay")
	check("asked again")
	ReconcilePaymentLegs(t.Context(), rig.dp, time.Now().Add(time.Minute))
	leg := check("after a restart")
	if rec := rig.decide(t, leg.RequestID, "not_refunded"); rec.Code != 409 || !strings.Contains(bodyText(rec), "is not the whole amount of this refund") {
		t.Errorf("not refunded = %d %s", rec.Code, bodyText(rec))
	}
	if rec := rig.decide(t, leg.RequestID, ""); rec.Code != 409 || rig.returns(t) != 0 {
		t.Errorf("no answer = %d, returns %d", rec.Code, rig.returns(t))
	}
	// The rest was finished at the provider.
	if rec := rig.decide(t, leg.RequestID, "refunded"); rec.Code != 200 || m.booked("demopay") != 360 {
		t.Errorf("whole amount = %d, booked %d", rec.Code, m.booked("demopay"))
	}
}

// M4: refund_not_sent is also a plain fault: the text names both reasons.
func TestRefund_NotSentNamesBothReasons(t *testing.T) {
	s := enText(t, refundNotSentText)
	for _, want := range []string{"earlier refund", "could not send", "Do not give cash"} {
		if !strings.Contains(s, want) {
			t.Errorf("%q does not say %q", s, want)
		}
	}
}

// L1: a refund closed as refunded without a return survives a clean-up.
func TestRefundMoney_UnrecordedSurvivesTheCleanUp(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	leg := m.lose("lost", 1)
	m.exec(t, `DELETE FROM refund_leg_choices`)
	m.say(leg, "refunded_unrecorded", 200)
	m.age(400)
	m.sell(t, `[{"method":"demopay","amount":120}]`) // an asked row cleans up
	if got := m.lastLeg(t, leg.RequestID); got.State != data.LegResolved {
		t.Errorf("deleted: %q", got.State)
	}
	m.refused("cash", 1, "refund.error.other_refund_sent")
}

// L1: another amount than the one that was sent is not booked.
func TestRefundDecision_ChangedAmountIsNotBooked(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	leg := m.lose("dropped", 1)
	m.say(leg, "not_refunded", 200)
	m.accepted("demopay", 1) // the sale's state, and with it the refund's key, changes
	m.rewriteJournal(`amount_minor = 119 WHERE request_id = '` + leg.RequestID + `'`)
	m.say(leg, "refunded", 409)
	m.want("end", 120, 120, 0)
}

// The state is read again under the sale's lock: an answer that waited behind
// another one books nothing.
func TestRefundDecision_StaleAnswerBooksNothing(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	leg := m.lose("lost", 1)
	m.say(leg, "refunded", 200)
	req, _ := http.NewRequest(http.MethodPost, "/", nil)
	if receipt, _, err := bookConfirmedRefund(req, m.mux, m.dp, leg, nil, elevationCheck{ActorID: m.manager(), ApproverID: m.manager()}); receipt != "" {
		t.Errorf("booked again as %s (%v)", receipt, err)
	}
	m.want("end", 120, 120, 0)
}

// L2: a clock far ahead stops the block, but deletes nothing: once it is right
// again, the refund blocks as before.
func TestRefundMoney_ClockAheadDeletesNothing(t *testing.T) {
	m := newMoneyRig(t, 1, "GBP")
	leg := m.lose("lost", 1)
	m.oldButton(leg)
	m.age(91)
	m.sell(t, `[{"method":"demopay","amount":120}]`) // would clean up
	m.age(1)
	m.refused("cash", 1, "refund.error.other_refund_unconfirmed")
}

// L3: every sale a refund keeps closed can be reached, however many there are.
func TestRefundDecision_EveryClosedSaleIsListed(t *testing.T) {
	m := newMoneyRig(t, 1, "GBP")
	repo := data.NewPaymentLegJournalRepo(m.dp.Db)
	add := func(sale string, states []string, reason string) {
		e := data.LegEntry{RequestID: data.RefundLegKey(sale, "demopay", "a:0123456789abcdef"), MethodID: "demopay", AmountMinor: 120, Currency: "GBP"}
		for _, s := range states {
			e.State = s
			if err := repo.Append(t.Context(), e); err != nil {
				t.Fatal(err)
			}
		}
		if reason != "" {
			m.exec(t, fmt.Sprintf(`INSERT INTO payment_leg_journal (request_id, ask, state, method_id, amount_minor, currency, reason, at) VALUES ('%s', 1, 'resolved', 'demopay', 120, 'GBP', '%s', '%s')`,
				e.RequestID, reason, time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")))
		}
	}
	open := []string{data.LegAsked, data.LegUnknown, data.LegWarned}
	add("held-old", open, data.LegReasonManagerRefunded)
	for i := range attentionListMax + 20 {
		add(fmt.Sprintf("free-%d", i), open, data.LegReasonManagerNotRefunded)
		add(fmt.Sprintf("warned-%d", i), open, "")
	}
	card := m.card()
	for _, sale := range []string{"held-old", fmt.Sprintf("warned-%d", attentionListMax+19)} {
		if !strings.Contains(card, "refund:"+sale+":") {
			t.Errorf("%s keeps its sale closed and is not listed", sale)
		}
	}
	if i, j := strings.Index(card, "refund:held-old:"), strings.Index(card, "refund:free-"); i < 0 || j < i {
		t.Error("the one that keeps a sale closed is not first")
	}
}

// L4: the provider confirmed it, an older till closed it.
func TestRefundDecision_ConfirmedAndClosedByAnOlderTill(t *testing.T) {
	m := newMoneyRig(t, 2, "GBP")
	m.exec(t, failReturnInsert)
	m.refundBy("demopay", 1)
	leg := m.refundLegs(t, data.LegWarned)[0]
	m.oldButton(leg)
	card, page := m.card(), m.refundScreen(m.receipt)
	if !strings.Contains(card, enText(t, "pay.attention.explain.refund_confirmed_closed")) || strings.Contains(card, enText(t, "pay.attention.explain.refund_undecided")) {
		t.Errorf("the row does not say that the provider confirmed it: %s", card)
	}
	if !strings.Contains(page, enText(t, "refund.notice.open_row_confirmed")) || !strings.Contains(page, `data-testid="refund-open-sent"`) {
		t.Error("the refund screen does not say that the provider confirmed it")
	}
}

// L5: a refund form without an attempt id: the plugin is asked under the id the
// journal keeps, so closed_refunds names a refund the plugin knows.
func TestRefundDecision_NoAttemptIDHasOneID(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	m.prov.mode = "lost"
	m.postRefundForm(t, m.receipt, "", 1, "", "demopay")
	m.prov.mode = ""
	leg := m.refundLegs(t, data.LegUnknown)[0]
	for id := range m.prov.paid {
		if !strings.HasSuffix(leg.RequestID, ":"+id) {
			t.Errorf("asked as %q, kept as %q", id, leg.RequestID)
		}
	}
	m.say(leg, "not_refunded", 200)
	m.refused("demopay", 2, "refund.error.declined_earlier_unconfirmed")
}

func (m *moneyRig) manager() (id string) {
	m.t.Helper()
	if err := m.dp.Db.QueryRow(`SELECT id FROM users LIMIT 1`).Scan(&id); err != nil {
		m.t.Fatal(err)
	}
	return id
}

// L6: a return that arrives after the manager answered, before the booking.
func TestRefundDecision_ReturnArrivesBeforeTheBooking(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	m.otherTill("till-2", "Bar", time.Now())
	leg := m.lose("dropped", 1)
	m.say(leg, "not_refunded", 200)
	seen := m.lastLeg(t, leg.RequestID)
	m.syncedReturn("till-2")
	req, _ := http.NewRequest(http.MethodPost, "/", nil)
	receipt, _, _ := bookConfirmedRefund(req, m.mux, m.dp, seen, &typedTotal{Minor: []int64{120}, Seen: "120:0:missing"}, elevationCheck{ActorID: m.manager(), ApproverID: m.manager()})
	if receipt != "" {
		t.Errorf("booked as %s although another till's return arrived", receipt)
	}
	m.want("end", 120, 120, 0)
}

// N5: guards behind other guards.
func TestRefundDecision_ClosedMeanwhile(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	leg := m.lose("lost", 1)
	seen := m.lastLeg(t, leg.RequestID)
	m.say(leg, "not_refunded", 200)
	repo := data.NewPaymentLegJournalRepo(m.dp.Db)
	if err := repo.DecideRefund(t.Context(), seen, data.LegReasonManagerRefunded, "", func(*sql.Tx) error { return nil }); !errors.Is(err, data.ErrLegJournalTransition) {
		t.Errorf("an outdated answer = %v", err)
	}
	m.exec(t, `INSERT INTO payment_leg_journal (request_id, ask, state, method_id, amount_minor, currency, at) SELECT request_id, ask, 'declined', method_id, amount_minor, currency, at FROM payment_leg_journal WHERE request_id = '`+leg.RequestID+`' LIMIT 1`)
	req, _ := http.NewRequest(http.MethodPost, "/", nil)
	if receipt, _, _ := bookConfirmedRefund(req, m.mux, m.dp, seen, nil, elevationCheck{ActorID: m.manager(), ApproverID: m.manager()}); receipt != "" {
		t.Errorf("booked as %s, though it is not open any more", receipt)
	}
}
