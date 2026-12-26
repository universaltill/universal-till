package pages

import (
	"fmt"
	"html"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8587, fourth review.

// twoCards is a sale of four pieces paid with two cards, 2.40 each.
func twoCards(t *testing.T) (m *moneyRig, ids []string) {
	t.Helper()
	rig := newChoiceRig(t)
	registerLegAttention(rig.mux, rig.dp)
	seedOperatorWithPIN(t, rig.dp.AuthSvc)
	rig.sell(t, `[{"method":"demopay","amount":240},{"method":"demopay","amount":240}]`)
	m = &moneyRig{refCardRig: rig, t: t, receipt: rig.receiptNo(t, 1), prov: &ledgerProvider{paid: map[string]int64{}}}
	return m, legPaymentIDs(t, rig, m.receipt)
}

// loseOn loses the answer of a refund of qty pieces to one payment ("all": split).
func (m *moneyRig) loseOn(payment string, qty int) data.LegEntry {
	m.t.Helper()
	m.setRefundError(refundCode("outcome_unknown"))
	m.n++
	m.postRefundForm(m.t, m.receipt, fmt.Sprintf("lost-%d", m.n), qty, payment, "demopay")
	refundErrOverrides.Delete(m.dp.Db)
	legs := m.refundLegs(m.t, data.LegUnknown)
	return legs[len(legs)-1]
}

// onPayments is what this till booked per card payment.
func (m *moneyRig) onPayments(ids []string) string {
	m.t.Helper()
	by := refundLegRowsByID(m.t, m.refCardRig)
	return fmt.Sprint(by[ids[0]], " ", by[ids[1]])
}

func (m *moneyRig) unchanged(leg data.LegEntry) {
	m.t.Helper()
	if got := m.lastLeg(m.t, leg.RequestID); got.State != leg.State || got.Reason != leg.Reason {
		m.t.Errorf("the refund changed to %s/%s", got.State, got.Reason)
	}
}

// R1: the provider shows less than is recorded: nothing is known, nothing opens.
func TestRefundTotal_LowerThanBooked(t *testing.T) {
	for _, typed := range []string{"0", "0.36", "1.20"} {
		m := newMoneyRig(t, 5, "GBP")
		m.accepted("demopay", 2)
		leg := m.lose("lost", 1)
		_, answer := m.total(leg, typed, 409)
		m.text(answer, "pay.attention.total.below")
		if strings.Contains(answer, "£2.40") {
			t.Error("the answer tells what the till has recorded")
		}
		m.unchanged(leg)
		m.refused("cash", 3, "refund.error.other_refund_unconfirmed")
		m.refused("demopay", 1, "refund.error.other_refund_unconfirmed")
		m.want("typed "+typed, 360, 240, 0)
	}
	below := enText(t, "pay.attention.total.below")
	for _, want := range []string{"less than this till has recorded", "right payment", "later", "never paid"} {
		if !strings.Contains(below, want) {
			t.Errorf("the text does not say %q", want)
		}
	}
}

// R2: each card has its own field; one of them alone is no answer.
func TestRefundTotal_OneFieldPerPayment(t *testing.T) {
	setup := func(t *testing.T) (*moneyRig, []string, data.LegEntry) {
		m, ids := twoCards(t)
		if rec := m.postRefundForm(t, m.receipt, "b1", 1, ids[1], "demopay"); rec.Code != 200 {
			t.Fatal(bodyText(rec))
		}
		return m, ids, m.loseOn(ids[0], 1)
	}
	m, ids, leg := setup(t)
	m.exec(t, `UPDATE payments SET masked_pan = '************4242', paid_at = '2026-03-04T12:30:00Z' WHERE id = '`+ids[0]+`'`)
	m.exec(t, `UPDATE payments SET trace_id = 'pi_abcWXYZ' WHERE id = '`+ids[1]+`'`)
	card := m.card()
	if n := strings.Count(card, `name="provider_total"`); n != 2 {
		t.Errorf("%d fields, want 2", n)
	}
	at := time.Date(2026, 3, 4, 12, 30, 0, 0, time.UTC).Local().Format("15:04")
	for _, want := range []string{"£2.40", "4242", "WXYZ", at} {
		if !strings.Contains(card, want) {
			t.Errorf("the fields do not name %q", want)
		}
	}
	for typed, status := range map[string]int{
		"1.20": 400, "1.20|": 400, "|1.20": 400, // not all filled
		"1.20|0":    409, // the sum is what is recorded, but card B shows less
		"0|1.20|0":  400,
		"1.20|2":    409, // B is unclear, so nothing is said about A
		"2.40|1.20": 409,
		"0|0":       409,
	} {
		m.total(leg, typed, status)
		m.unchanged(leg)
	}
	if m.booked("demopay") != 120 {
		t.Errorf("booked %d", m.booked("demopay"))
	}
	dialog, _ := m.total(leg, "1.20|1.20", 200)
	m.text(dialog, "pay.attention.total.summary_made", "£2.40", "£1.20", "£1.20", "demopay")
	m.text(dialog, "pay.attention.total.per_payment", 1, "£1.20", "£0.00")
	m.text(dialog, "pay.attention.total.per_payment", 2, "£1.20", "£1.20")
	if got := m.onPayments(ids); got != "120 120" {
		t.Errorf("booked per card %s", got)
	}
	if rec := m.postRefundForm(t, m.receipt, "c1", 3, "", "cash"); rec.Code < 400 {
		t.Error("cash for 3 pieces, 2 are left")
	}

	m, _, leg = setup(t) // not made
	m.total(leg, "0|1.20", 200)
	if rec := m.postRefundForm(t, m.receipt, "c1", 3, "", "cash"); rec.Code != 200 || m.booked("demopay") != 120 {
		t.Errorf("the 3 pieces left = %d", rec.Code)
	}
}

// R5: equal refunds on two cards, one was made: the money says which.
func TestRefundTotal_EqualRefundsOnTwoCards(t *testing.T) {
	m, ids := twoCards(t)
	a := m.loseOn(ids[0], 1)
	m.oldButton(a)
	m.rewriteJournal(`reason = 'x' WHERE reason = 'manager_resolved'`) // v0.45.1 did not block on it
	b := m.loseOn(ids[1], 1)
	m.rewriteJournal(`reason = 'manager_resolved' WHERE reason = 'x'`)
	m.total(b, "1.20|0", 200)
	if m.booked("demopay") != 0 {
		t.Fatal("booked the refund that was not made")
	}
	m.total(a, "1.20|0", 200)
	if got := m.onPayments(ids); got != "120 0" {
		t.Errorf("booked per card %s, want the first", got)
	}
}

// A refund whose card is not known goes where exactly its amount is missing.
func TestRefundTotal_CardNotKnown(t *testing.T) {
	for typed, booked := range map[string]string{"0|1.20": "0 120", "1.20|0": "120 0", "0.60|0.60": "", "1.20|1.20": ""} {
		m, ids := twoCards(t)
		leg := m.loseOn(ids[0], 1)
		m.exec(t, `UPDATE refund_leg_choices SET refund_leg = ''`)
		status := 200
		if booked == "" {
			status, booked = 409, "0 0"
		}
		m.total(leg, typed, status)
		if got := m.onPayments(ids); got != booked {
			t.Errorf("%s: booked per card %s, want %s", typed, got, booked)
		}
	}
}

// A refund that was split over both cards is there when both parts are.
func TestRefundTotal_SplitOverTwoCards(t *testing.T) {
	m, ids := twoCards(t)
	leg := m.loseOn("all", 3)
	for _, typed := range []string{"2.40|0", "1.80|1.80", "0|3.60"} {
		m.total(leg, typed, 409)
	}
	m.total(leg, "2.40|1.20", 200)
	if got := m.onPayments(ids); got != "240 120" {
		t.Errorf("booked per card %s", got)
	}
}

// Another till's return does not say which card: every reading must agree.
func TestRefundTotal_OtherTillsReturnOnSomeCard(t *testing.T) {
	m, ids := twoCards(t)
	m.otherTill("till-2", "Bar", time.Now())
	if rec := m.postRefundForm(t, m.receipt, "b1", 1, ids[1], "demopay"); rec.Code != 200 {
		t.Fatal(bodyText(rec))
	}
	m.exec(t, `UPDATE sales SET till_id = 'till-2' WHERE sale_type = 'return'`)
	m.exec(t, `DELETE FROM refund_leg_refunds`)
	leg := m.loseOn(ids[0], 1)
	m.total(leg, "0|0", 409) // that return is nowhere
	m.total(leg, "1.20|1.20", 200)
	if got := m.onPayments(ids); got != "120 0" {
		t.Errorf("booked per card %s, want this refund on the first", got)
	}
}

// R3: the dialog says the same after a wrong PIN.
func TestRefundTotal_WrongPIN(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	leg := m.lose("lost", 1)
	seen := totalSeenField.FindStringSubmatch(html.UnescapeString(m.ask(leg, "1.20", nil).Body.String()))
	rec := m.ask(leg, "1.20", url.Values{"total_seen": {seen[1]}, "override_pin": {"9999"}})
	body := html.UnescapeString(rec.Body.String())
	m.text(body, "pay.attention.total.summary_made", "£1.20", "£0.00", "£1.20", "demopay")
	if strings.Contains(body, "as handled") {
		t.Error("the dialog speaks of Mark as handled")
	}
	m.want("wrong PIN", 120, 0, 0)
	if rec = m.confirm(rec, leg, "1.20", nil); rec.Code != 200 {
		t.Errorf("then the right PIN = %d", rec.Code)
	}
	m.want("right PIN", 120, 120, 0)
}

// R4 and R6: the wait of the card plugin, and returns that are on their way.
func TestRefundTotal_WhatTakesTime(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	leg := m.lose("dropped", 1)
	const recent = "pay.attention.total.recent"
	if strings.Contains(m.card(), enText(t, recent)) {
		t.Error("a shop with one till reads about other tills")
	}
	m.otherTill("till-2", "Bar", time.Now())
	m.text(m.card(), recent)
	_, answer := m.total(leg, "0", 200)
	if !strings.Contains(answer, "10 minutes") {
		t.Errorf("does not say that a card refund may have to wait: %s", answer)
	}
}
