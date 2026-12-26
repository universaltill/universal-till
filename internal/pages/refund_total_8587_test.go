package pages

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8587, third review: a manager enters the total the provider shows as
// refunded for the sale, and the till finds out what is missing. Every case
// compares the provider, the till's books and the cash.

var totalSeenField = regexp.MustCompile(`name="total_seen" value="([^"]+)"`)

// ask types a total, or one per payment ("1.20|0"). The answer is the PIN dialog, or a refusal.
func (m *moneyRig) ask(leg data.LegEntry, total string, more url.Values) *httptest.ResponseRecorder {
	m.t.Helper()
	form := url.Values{"request_id": {leg.RequestID}, "decision": {"total"}, "provider_total": strings.Split(total, "|")}
	for k, v := range more {
		form[k] = v
	}
	req := httptest.NewRequest(http.MethodPost, "/api/pay/legs/resolve", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	m.mux.ServeHTTP(rec, req)
	return rec
}

// confirm enters the PIN in the dialog that ask answered.
func (m *moneyRig) confirm(dialog *httptest.ResponseRecorder, leg data.LegEntry, total string, more url.Values) *httptest.ResponseRecorder {
	m.t.Helper()
	seen := totalSeenField.FindStringSubmatch(html.UnescapeString(dialog.Body.String()))
	if seen == nil {
		return dialog
	}
	form := url.Values{"total_seen": {seen[1]}, "override_pin": {"2468"}}
	for k, v := range more {
		form[k] = v
	}
	return m.ask(leg, total, form)
}

// total answers with a total and the PIN, and returns the dialog and the answer.
func (m *moneyRig) total(leg data.LegEntry, total string, status int) (dialog, answer string) {
	m.t.Helper()
	d := m.ask(leg, total, nil)
	rec := m.confirm(d, leg, total, nil)
	if status == 200 && !totalSeenField.MatchString(html.UnescapeString(d.Body.String())) {
		m.t.Errorf("total %s: the PIN dialog does not carry what it showed", total)
	}
	if rec.Code != status {
		m.t.Errorf("total %s = %d, want %d: %s", total, rec.Code, status, bodyText(rec))
	}
	return html.UnescapeString(d.Body.String()), bodyText(rec)
}

func (m *moneyRig) text(got, key string, args ...any) {
	m.t.Helper()
	if want := fmt.Sprintf(enText(m.t, key), args...); !strings.Contains(got, want) {
		m.t.Errorf("want %q in: %s", want, got)
	}
}

// Probe 1: one refund booked here before, the next one was never made.
func TestRefundTotal_OwnEarlierReturn(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	m.accepted("demopay", 1)
	leg := m.lose("dropped", 1)
	dialog, answer := m.total(leg, "1.20", 200)
	m.text(dialog, "pay.attention.total.summary_none", "£1.20", "£1.20", "£1.20", "demopay")
	m.text(answer, "pay.attention.total.done_none")
	m.want("nothing missing", 120, 120, 0)
	m.accepted("cash", 2)
	m.want("the rest", 120, 120, 240)
}

// Probe 2: the other till's return went back to the sale's other card.
func TestRefundTotal_OtherCardOtherTill(t *testing.T) {
	rig := newChoiceRig(t)
	registerLegAttention(rig.mux, rig.dp)
	seedOperatorWithPIN(t, rig.dp.AuthSvc)
	rig.sell(t, `[{"method":"demopay","amount":240},{"method":"demopay","amount":240}]`)
	receipt := rig.receiptNo(t, 1)
	ids := legPaymentIDs(t, rig, receipt)
	m := &moneyRig{refCardRig: rig, t: t, receipt: receipt}
	m.otherTill("till-2", "Bar", time.Now())
	if rec := rig.postRefundForm(t, receipt, "b1", 1, ids[1], "demopay"); rec.Code != 200 {
		t.Fatal(bodyText(rec))
	}
	own := rig.refundLegs(t, data.LegSettled)[0]
	rig.exec(t, `UPDATE sales SET till_id = 'till-2' WHERE id = '`+own.SaleID+`'`)
	rig.exec(t, `DELETE FROM payment_leg_journal WHERE request_id = '`+own.RequestID+`'`)
	rig.exec(t, `DELETE FROM refund_leg_refunds`) // till-local, not synced
	rig.setRefundError(refundCode("outcome_unknown"))
	rig.postRefundForm(t, receipt, "a1", 1, ids[0], "demopay")
	refundErrOverrides.Delete(rig.dp.Db)
	m.total(rig.refundLegs(t, data.LegUnknown)[0], "1.20|1.20", 200)
	if got := m.booked("demopay"); got != 240 {
		t.Errorf("booked %d, the provider paid 240", got)
	}
	if rec := rig.postRefundForm(t, receipt, "c1", 3, "", "cash"); rec.Code < 400 || m.booked("cash") != 0 {
		t.Errorf("cash for 3 of the 2 pieces left = %d, booked %d", rec.Code, m.booked("cash"))
	}
}

// Probe 3: two open refunds, both made, and another till's return.
func TestRefundTotal_TwoOpenBothMade(t *testing.T) {
	m := newMoneyRig(t, 5, "GBP")
	m.otherTill("till-2", "Bar", time.Now())
	m.prov.dumb = true
	a := m.lose("lost", 1)
	m.oldButton(a)
	b := m.oldRefund("att-old", 1)
	m.syncedReturnBehind("till-2")
	m.total(a, "3.60", 200)
	m.want("one booked", 360, 240, 0)
	m.total(b, "3.60", 200)
	m.want("both booked", 360, 360, 0)
}

// syncedReturnBehind is syncedReturn for a sale that an open refund keeps closed.
func (m *moneyRig) syncedReturnBehind(tillID string) {
	m.t.Helper()
	rows := map[string]string{}
	for _, l := range m.legs() {
		rows[l.RequestID] = "hidden" + strings.TrimPrefix(l.RequestID, "refund")
	}
	move := func(from, to string) {
		m.exec(m.t, `DROP TRIGGER IF EXISTS pleg_no_update`)
		m.exec(m.t, `UPDATE payment_leg_journal SET request_id = '`+to+`' WHERE request_id = '`+from+`'`)
	}
	for id, hidden := range rows {
		move(id, hidden)
	}
	m.syncedReturn(tillID)
	for id, hidden := range rows {
		move(hidden, id)
	}
}

// Probe 4: what the dialog showed is not true any more, or the form is changed.
func TestRefundTotal_ChangedBetweenDialogAndPIN(t *testing.T) {
	m := newMoneyRig(t, 5, "GBP")
	m.otherTill("till-2", "Bar", time.Now())
	leg := m.lose("dropped", 1)
	m.total(leg, "0", 200)
	dialog := m.ask(leg, "1.20", nil)
	m.text(html.UnescapeString(dialog.Body.String()), "pay.attention.total.summary_made", "£1.20", "£0.00", "£1.20", "demopay")
	m.syncedReturn("till-2") // now 1.20 is what is booked
	rec := m.confirm(dialog, leg, "1.20", nil)
	if rec.Code != 409 {
		t.Errorf("the books changed = %d, want 409", rec.Code)
	}
	m.text(bodyText(rec), "pay.attention.total.changed")
	for _, seen := range []string{"x", "120:0:missing", "240:120:not_missing"} {
		if rec := m.ask(leg, "2.40", url.Values{"total_seen": {seen}, "override_pin": {"2468"}}); rec.Code != 409 {
			t.Errorf("form %q = %d, want 409", seen, rec.Code)
		}
	}
	if rec := m.ask(leg, "2.40", url.Values{"override_pin": {"2468"}}); totalSeenField.FindString(html.UnescapeString(rec.Body.String())) == "" {
		t.Errorf("a PIN without the dialog = %d, want the dialog", rec.Code)
	}
	m.want("end", 120, 120, 0)
}

// Equal amounts, one made: the first answered is booked, the next one compares
// with the new total.
func TestRefundTotal_TwoOpenOneMade(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	first := m.lose("lost", 1)
	m.oldButton(first)
	second := m.oldRefund("att-old", 1)
	delete(m.prov.paid, "att-old:0123456789abcdef") // never made
	m.total(second, "1.20", 200)
	m.total(first, "1.20", 200)
	m.want("one booked", 120, 120, 0)
	m.accepted("cash", 2)
	m.want("the rest", 120, 120, 240)
}

// Case 1: two open refunds of different amounts.
func TestRefundTotal_DifferentAmounts(t *testing.T) {
	for total, booked := range map[string]int64{"0": 0, "1.20": 120, "2.40": 240, "3.60": 360} {
		t.Run(total, func(t *testing.T) {
			m := newMoneyRig(t, 3, "GBP")
			small := m.lose("lost", 1)
			m.oldButton(small)
			big := m.oldRefund("att-old", 2)
			_, answer := m.total(small, total, 200)
			if total == "2.40" {
				m.text(answer, "pay.attention.total.done_other", "£2.40")
			}
			m.total(big, total, 200)
			if got := m.booked("demopay"); got != booked {
				t.Errorf("booked %d, want %d", got, booked)
			}
		})
	}
	t.Run("a part of a refund, or one from the dashboard", func(t *testing.T) {
		m := newMoneyRig(t, 3, "GBP")
		leg := m.lose("lost", 1)
		_, answer := m.total(leg, "0.50", 409)
		m.text(answer, "pay.attention.total.unclear", "£0.50", "£0.00", "£0.50")
		m.total(leg, "1.70", 409)
		if got := m.lastLeg(t, leg.RequestID); got.State != data.LegWarned || m.returns(t) != 0 {
			t.Errorf("leg %s, %d returns, want unchanged", got.State, m.returns(t))
		}
		m.refused("cash", 1, "refund.error.other_refund_unconfirmed")
	})
	t.Run("1 and 2 make 3, and so does the third", func(t *testing.T) {
		m := newMoneyRig(t, 6, "GBP")
		one := m.lose("lost", 1)
		m.oldRefund("att-two", 2)
		m.oldRefund("att-three", 3)
		m.total(one, "3.60", 409)
		m.want("nothing booked", 720, 0, 0)
	})
}

// Case 2: a refund closed as made without a return counts.
func TestRefundTotal_CountsUnrecorded(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	first := m.lose("lost", 1)
	m.oldButton(first)
	second := m.oldRefund("att-old", 1)
	delete(m.prov.paid, "att-old:0123456789abcdef")
	m.exec(t, `DELETE FROM refund_leg_choices WHERE request_id = '`+first.RequestID+`'`)
	m.say(first, "refunded_unrecorded", 200)
	m.total(second, "1.20", 200)
	m.want("not missing", 120, 0, 0)
	if got := refundDecisionOf(m.lastLeg(t, second.RequestID)); got != refundDecisionNotRefunded {
		t.Errorf("the second is %q, want closed as not refunded", got)
	}
	m.refused("cash", 1, "refund.error.other_refund_sent")
}

// Case 3: made in part.
func TestRefundTotal_PartlyMade(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	leg := m.lose("lost", 2)
	m.rewriteJournal(`reason = 'refund_partial' WHERE state = 'unknown'`)
	for _, total := range []string{"0", "0.50", "2"} {
		if _, answer := m.total(leg, total, 409); total == "0.50" {
			m.text(answer, "pay.attention.total.unclear_part", "£0.50", "£0.00", "£0.50")
		}
	}
	m.want("nothing booked", 240, 0, 0)
	if card := m.card(); !strings.Contains(card, `data-testid="pay-attention-unrecorded"`) {
		t.Error("no way out when the rest cannot be sent")
	}
	m.total(leg, "2.40", 200)
	m.want("the whole amount", 240, 240, 0)
}

// Case 4: two payment methods of one provider, and one of another.
func TestRefundTotal_MethodsOfOneProvider(t *testing.T) {
	for plugin, booked := range map[string]int64{"com.universaltill.payment-demo": 120, "com.example.other": 240} {
		t.Run(plugin, func(t *testing.T) {
			m := newMoneyRig(t, 3, "GBP")
			m.exec(t, `INSERT INTO payment_methods (id, name, type, is_active, plugin_id) VALUES ('demotap', 'Demo Tap', 'card', 1, '`+plugin+`')`)
			m.prov.dumb = true
			m.accepted("demopay", 1)
			m.exec(t, `UPDATE payments SET method_id = 'demotap' WHERE sale_id IN (SELECT id FROM sales WHERE sale_type = 'return')`)
			leg := m.lose("dropped", 1)
			m.total(leg, "1.20", 200)
			if got := m.booked("demopay") + m.booked("demotap"); got != booked {
				t.Errorf("booked %d, want %d", got, booked)
			}
		})
	}
}

// Case 5: another till's return may not have arrived.
func TestRefundTotal_OtherTillsNotChecked(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	leg := m.lose("lost", 1)
	if strings.Contains(m.card(), `name="other_tills_looked"`) {
		t.Error("a shop with one till is asked about other tills")
	}
	m.otherTill("till-2", "Bar", time.Now().Add(-time.Hour))
	if card := m.card(); !strings.Contains(card, `name="other_tills_looked"`) || !strings.Contains(card, enText(t, "pay.attention.other_return.not_checked")) {
		t.Error("the row does not ask about the other tills")
	}
	if rec := m.ask(leg, "1.20", nil); rec.Code != 409 {
		t.Errorf("before the PIN = %d, want 409", rec.Code)
	}
	_, answer := m.total(leg, "1.20", 409)
	m.text(answer, "pay.attention.total.look_first")
	// The contact is lost between the dialog and the PIN.
	m.exec(t, `UPDATE tills SET last_seen_at = '`+time.Now().UTC().Format(time.RFC3339)+`'`)
	dialog := m.ask(leg, "1.20", nil)
	m.exec(t, `UPDATE tills SET last_seen_at = '2026-01-01T00:00:00Z'`)
	if rec := m.confirm(dialog, leg, "1.20", nil); rec.Code != 409 {
		t.Errorf("contact lost = %d, want 409", rec.Code)
	}
	m.want("nothing booked", 120, 0, 0)
	looked := url.Values{"other_tills_looked": {"1"}}
	if rec := m.confirm(m.ask(leg, "1.20", looked), leg, "1.20", looked); rec.Code != 200 {
		t.Errorf("looked = %d %s", rec.Code, bodyText(rec))
	}
	m.want("booked", 120, 120, 0)
}

// Another till's unknown return and this refund can add up to another open
// refund by chance, so closing this one needs the look at the other tills too.
func TestRefundTotal_OtherTillsNotCheckedAndClosed(t *testing.T) {
	m := newMoneyRig(t, 4, "GBP")
	leg := m.lose("lost", 1)
	m.oldButton(leg)
	m.oldRefund("att-old", 2)
	m.otherTill("till-2", "Bar", time.Now().Add(-time.Hour))
	_, answer := m.total(leg, "2.40", 409)
	m.text(answer, "pay.attention.total.look_first")
	m.total(leg, "0", 200) // nothing at the provider: no return can be unknown
}

// Case 5 on an additional till: the return is only in its copy, so what is left
// of the sale is not known here until it arrives.
func TestRefundTotal_ReturnOnlyInTheCopy(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	leg := m.lose("lost", 1)
	if err := m.dp.Settings.Set(t.Context(), "sync.primary_url", "http://127.0.0.1:1"); err != nil {
		t.Fatal(err)
	}
	m.copiedReturn(leg, "r-main")
	dialog, answer := m.total(leg, "1.20", 200)
	m.text(dialog, "pay.attention.total.summary_held", "£1.20", "£1.20", "£1.20", "demopay")
	m.text(answer, "pay.attention.total.done_held")
	m.want("not booked again", 120, 0, 0)
	m.refused("cash", 1, "refund.error.other_refund_sent")
	m.text(m.refundScreen(m.receipt), "refund.notice.open_row_elsewhere")
	m.age(400)
	m.sell(t, `[{"method":"demopay","amount":120}]`) // clean-up
	m.refused("cash", 1, "refund.error.other_refund_sent")
	sale, _ := data.RefundLegOriginalSale(leg.RequestID)
	m.exec(t, `INSERT INTO sales (id, receipt_no, status, sale_type, tender_type, currency, subtotal, discount_total, tax_total, total, created_at) VALUES ('r-main', 'M-77', 'completed', 'return', 'demopay', 'GBP', 120, 0, 0, 120, '2026-01-01T00:00:00Z')`)
	m.exec(t, `INSERT INTO sale_links (id, sale_id, original_sale_id, reason) VALUES ('l-own', 'r-main', '`+sale+`', 'return')`)
	m.accepted("cash", 1)
}

// Cases 6 and 7: the text asks for pending refunds and the sale's currency, and
// the field is read in that currency.
func TestRefundTotal_TheFieldItself(t *testing.T) {
	help := enText(t, "pay.attention.total.help_one")
	for _, want := range []string{"still pending", "currency of the sale", "Add up"} {
		if !strings.Contains(help, want) {
			t.Errorf("the text does not say %q", want)
		}
	}
	for currency, c := range map[string]struct{ good, bad []string }{
		"GBP": {[]string{"1.20", "1,20", " 1.2 "}, []string{"", "abc", "-1.20", "1.200", "1,000.00", "1e2", "£1.20"}},
		"JPY": {[]string{"120"}, []string{"1.20", "120,0"}},
	} {
		for _, good := range c.good {
			m := newMoneyRig(t, 2, currency)
			m.total(m.lose("lost", 1), good, 200)
			m.want(currency+" "+good, 120, 120, 0)
		}
		m := newMoneyRig(t, 2, currency)
		leg := m.lose("lost", 1)
		for _, bad := range c.bad {
			_, answer := m.total(leg, bad, 400)
			m.text(answer, "pay.attention.total.invalid")
		}
		m.want(currency+" bad", 120, 0, 0)
		if card := m.card(); !strings.Contains(card, fmt.Sprintf(enText(t, "pay.attention.total.label_one"), "", currency)) {
			t.Errorf("the field does not name %s", currency)
		}
	}
}

// The row does not tell what the till has recorded: nobody just copies it.
func TestRefundTotal_NotPrefilled(t *testing.T) {
	m := newMoneyRig(t, 6, "GBP")
	m.accepted("demopay", 2)
	leg := m.lose("lost", 1)
	card := m.card()
	field := regexp.MustCompile(`<input[^>]*name="provider_total"[^>]*>`).FindString(card)
	if field == "" || strings.Contains(field, "value=") {
		t.Errorf("the field: %q", field)
	}
	if strings.Contains(card, "2.40") {
		t.Error("the row shows the recorded total")
	}
	m.text(card, "pay.attention.total.question_one")
	dialog, _ := m.total(leg, "3.60", 200)
	m.text(dialog, "pay.attention.total.summary_made", "£3.60", "£2.40", "£1.20", "demopay")
	m.want("end", 360, 360, 0)
}

func TestRefundTotal_CannotCheckNow(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	leg := m.lose("lost", 1)
	if !strings.Contains(m.card(), `value="later"`) {
		t.Error("no way out for a manager who cannot see the provider")
	}
	before := m.lastLeg(t, leg.RequestID)
	rec := m.ask(leg, "", url.Values{"decision": {"later"}})
	if rec.Code != 200 || m.lastLeg(t, leg.RequestID) != before {
		t.Errorf("later = %d, or the refund changed", rec.Code)
	}
	m.text(bodyText(rec), "pay.attention.total.later_done")
	m.refused("cash", 1, "refund.error.other_refund_unconfirmed")
}

// A plugin approved a later refund because it found this one: booked once.
func TestRefundTotal_TakenOverByALaterRefund(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	m.prov.dumb = true
	refundAnswerOverrides.Store(m.dp.Db, takingPlugin(m))
	leg := m.lose("lost", 1)
	m.total(leg, "0", 200) // wrong
	m.accepted("demopay", 1)
	_, answer := m.total(leg, "1.20", 200)
	m.text(answer, "pay.attention.total.stays")
	m.want("booked once", 120, 120, 0)
	m.accepted("cash", 2)
	m.refused("cash", 1, "")
}

// Closed as not made, then made by hand on the card machine: the new total books
// the return once, and the till asks no provider (the first-day guide of the ZVT plugin).
func TestRefundTotal_MadeByHandAfterZero(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	leg := m.lose("dropped", 1)
	m.total(leg, "0", 200)
	m.want("closed", 0, 0, 0)
	sent := m.prov.sent
	m.prov.paid["by hand"] = 120
	m.total(leg, "1.20", 200)
	m.want("booked", 120, 120, 0)
	if m.prov.sent != sent {
		t.Error("the till sent a refund")
	}
}

// The old one-word answers do nothing any more for a refund nobody confirmed.
func TestRefundTotal_BareAnswersAreRefused(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	leg := m.lose("lost", 1)
	for _, d := range []string{"refunded", "not_refunded", "refunded_same"} {
		rec := m.ask(leg, "", url.Values{"decision": {d}, "override_pin": {"2468"}})
		if rec.Code < 400 {
			t.Errorf("%s = %d, want refused", d, rec.Code)
		}
	}
	m.want("end", 120, 0, 0)
}

// What earlier builds wrote stays readable, blocks as before and can be corrected.
func TestRefundTotal_OldAnswersInTheDatabase(t *testing.T) {
	for reason, c := range map[string]struct {
		saleID, cash string
	}{
		"manager_not_refunded": {"", ""},
		"manager_same_refund":  {"r-elsewhere", "refund.error.other_refund_sent"},
		"manager_refunded":     {"", "refund.error.other_refund_sent"},
		"manager_resolved":     {"", "refund.error.other_refund_unconfirmed"},
	} {
		t.Run(reason, func(t *testing.T) {
			m := newMoneyRig(t, 3, "GBP")
			leg := m.lose("lost", 1)
			m.oldButton(leg)
			m.rewriteJournal(`reason = '` + reason + `', sale_id = '` + c.saleID + `' WHERE state = 'resolved'`)
			if !strings.Contains(m.card(), leg.RequestID) {
				t.Error("not listed")
			}
			if c.cash != "" {
				m.refused("cash", 1, c.cash)
			}
			m.total(leg, "1.20", 200)
			m.want("corrected", 120, 120, 0)
			m.accepted("cash", 2)
		})
	}
}

// Both totals are in the audit log.
func TestRefundTotal_Audit(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	m.accepted("demopay", 1)
	leg := m.lose("lost", 1)
	m.total(leg, "2.40", 200)
	var n int
	if err := m.dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_id = ? AND data_json LIKE '%"provider_total_minor":240%' AND data_json LIKE '%"recorded_minor":120%'`, leg.RequestID).Scan(&n); err != nil || n != 1 {
		t.Errorf("audit rows = %d (%v), want 1", n, err)
	}
}

// A further refund tells the plugin both: what was closed, and what is booked.
func TestRefundTotal_PluginHearsBoth(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	m.accepted("demopay", 1)
	m.total(m.lose("dropped", 1), "1.20", 200)
	var got map[string]any
	refundAnswerOverrides.Store(m.dp.Db, func(id string, p map[string]any) (json.RawMessage, error) {
		got = p
		return m.prov.answer(id, p)
	})
	m.accepted("demopay", 1)
	closed, _ := got["closed_refunds"].([]any)
	if len(closed) != 1 || closed[0].(map[string]any)["decision"] != "not_refunded" {
		t.Errorf("closed_refunds = %v", got["closed_refunds"])
	}
	if b := got["original_payments"].([]any)[0].(map[string]any)["refunded_amount"]; fmt.Sprint(b) != "120" {
		t.Errorf("refunded_amount = %v, want 120", b)
	}
}
