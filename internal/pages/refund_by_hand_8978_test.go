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

// ut-docs#8978 (ADR-0136 9.10): staff cancelled a card payment by hand on the
// card terminal and a manager records it. The money is out already, so nothing
// may pay it out again.

// byHand posts the form; over replaces or removes ("-") single fields. Without a
// PIN in over it answers the PIN dialog as the manager would.
func (m *moneyRig) byHand(qty int, slip string, over url.Values) (int, string) {
	m.t.Helper()
	form := url.Values{"receipt": {m.receipt}, "method": {"demopay"}, "qty_0": {fmt.Sprint(qty)}, "hand_kind": {"refund"},
		"hand_slip": {slip}, "hand_reason": {"terminal refused the refund"},
		"hand_total": {minorToDecimal(m.booked("demopay")+int64(120*qty), 2)}, "override_pin": {"2468"}}
	for k, v := range over {
		if v[0] == "-" {
			form.Del(k)
		} else {
			form[k] = v
		}
	}
	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/refund/by-hand", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		rec := httptest.NewRecorder()
		m.mux.ServeHTTP(rec, req)
		return rec
	}
	if form.Get("approval") == "" && form.Get("override_pin") != "" {
		pin := form.Get("override_pin")
		form.Del("override_pin")
		dialog := post()
		tok := regexp.MustCompile(`name="approval" value="([^"]+)"`).FindStringSubmatch(html.UnescapeString(dialog.Body.String()))
		if tok == nil {
			return dialog.Code, bodyText(dialog)
		}
		form.Set("approval", tok[1])
		form.Set("override_pin", pin)
	}
	rec := post()
	return rec.Code, bodyText(rec) + rec.Header().Get("HX-Redirect")
}

func (m *moneyRig) recorded(qty int, slip string, over url.Values) {
	m.t.Helper()
	n := m.returns(m.t)
	if code, body := m.byHand(qty, slip, over); code != http.StatusOK || m.returns(m.t) != n+1 {
		m.t.Fatalf("refund by hand of %d = %d, returns %d -> %d: %s", qty, code, n, m.returns(m.t), body)
	}
}

func (m *moneyRig) notRecorded(name string, qty int, slip string, over url.Values, textKey string) {
	m.t.Helper()
	n, rows := m.returns(m.t), m.journalRows(m.t)
	code, body := m.byHand(qty, slip, over)
	if code < 400 || m.returns(m.t) != n || m.journalRows(m.t) != rows {
		m.t.Errorf("%s: code %d, returns %d -> %d, journal rows %d -> %d: want refused and nothing written", name, code, n, m.returns(m.t), rows, m.journalRows(m.t))
	}
	if !strings.Contains(body, enText(m.t, textKey)) {
		m.t.Errorf("%s says %q, want %s", name, body, textKey)
	}
}

func (m *moneyRig) handAudit() map[string]any {
	m.t.Helper()
	var raw string
	if err := m.dp.Db.QueryRow(`SELECT a.data_json FROM audit_log a JOIN sales s ON s.receipt_no = a.entity_id AND s.sale_type = 'return'
		WHERE a.entity_type = 'sale' AND a.action = 'refund_by_hand' ORDER BY a.rowid DESC LIMIT 1`).Scan(&raw); err != nil {
		m.t.Fatalf("audit row of the refund by hand: %v", err)
	}
	var p map[string]any
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		m.t.Fatal(err)
	}
	return p
}

// The case of the card: the terminal refuses, staff cancel by hand.
func TestRefundByHand_AfterARefusedRefundNothingIsPaidAgain(t *testing.T) {
	m := newMoneyRig(t, 2, "GBP")
	refundAnswerOverrides.Store(m.dp.Db, func(string, map[string]any) (json.RawMessage, error) { return nil, refundCode("declined") })
	if code, _ := m.refundBy("demopay", 2); code != http.StatusPaymentRequired {
		t.Fatalf("refused refund = %d", code)
	}
	refundAnswerOverrides.Store(m.dp.Db, m.prov.answer)
	before := m.stock(t)
	m.recorded(2, "0042", url.Values{"hand_kind": {"void"}})
	if m.prov.sent != 0 {
		t.Errorf("the terminal was asked %d times", m.prov.sent)
	}
	if got := m.stock(t); got != before+2 {
		t.Errorf("stock = %v, want %v", got, before+2)
	}
	m.want("recorded", 0, 240, 0)
	m.refused("cash", 1, "")
	m.refused("demopay", 1, "")
	m.want("end", 0, 240, 0)
}

func TestRefundByHand_WithoutAnEarlierTry_PartThenRest(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	m.recorded(1, "0042", nil)
	m.accepted("cash", 2)
	m.refused("cash", 1, "")
	m.want("end", 0, 120, 240)
}

func TestRefundByHand_Refusals(t *testing.T) {
	m := newMoneyRig(t, 2, "GBP")
	m.notRecorded("no slip", 1, " ", nil, "refund.by_hand.error.slip")
	m.notRecorded("a card number as slip", 1, "4111111111111111", nil, "refund.by_hand.error.slip")
	m.notRecorded("no reason", 1, "0042", url.Values{"hand_reason": {" "}}, "refund.by_hand.error.reason")
	m.notRecorded("a card number in the reason", 1, "0042", url.Values{"hand_reason": {"card 4111 1111 1111 1111"}}, "refund.by_hand.error.reason")
	m.notRecorded("no kind", 1, "0042", url.Values{"hand_kind": {"-"}}, "refund.by_hand.error.kind")
	m.notRecorded("a total that does not fit", 1, "0042", url.Values{"hand_total": {"2.40"}}, "refund.by_hand.error.total")
	m.notRecorded("no total", 1, "0042", url.Values{"hand_total": {""}}, "refund.by_hand.error.total")
	m.notRecorded("cash", 1, "0042", url.Values{"method": {"cash"}}, "refund.by_hand.error.method")
	m.notRecorded("cancelled, but only a part of the goods", 1, "0042", url.Values{"hand_kind": {"void"}}, "refund.by_hand.error.void_whole")
	m.recorded(1, "0042", nil)
	m.notRecorded("the same slip again", 1, "0042", nil, "refund.by_hand.error.slip_used")
	m.want("end", 0, 120, 0)
}

func TestRefundByHand_NeedsTheManagersPIN(t *testing.T) {
	m := newMoneyRig(t, 2, "GBP")
	rows := m.journalRows(t)
	for name, over := range map[string]url.Values{
		"no PIN":         {"override_pin": {"-"}},
		"a wrong PIN":    {"override_pin": {"1111"}},
		"no right token": {"approval": {"made-up"}},
	} {
		if m.byHand(1, "0042", over); m.returns(t) != 0 || m.journalRows(t) != rows {
			t.Errorf("%s: something was written", name)
		}
	}
}

// Another refund of the sale is unclear: the manager's list decides that first.
func TestRefundByHand_RefusedWhileARefundIsOpen(t *testing.T) {
	m := newMoneyRig(t, 2, "GBP")
	m.lose("lost", 1)
	m.notRecorded("open refund", 1, "0042", nil, "refund.error.other_refund_unconfirmed")
}

// Two people refund the same sale at the same moment.
func TestRefundByHand_TwoPeopleAtOnce(t *testing.T) {
	m := newMoneyRig(t, 1, "GBP")
	start, done := make(chan struct{}), make(chan int, 6)
	for i := range 6 {
		go func() {
			<-start
			var code int
			if i%2 == 0 {
				code, _ = m.byHand(1, fmt.Sprintf("00%d", i), url.Values{"hand_kind": {"void"}, "hand_total": {"1.20"}})
			} else {
				rec := m.postRefundForm(m.t, m.receipt, fmt.Sprintf("att-x%d", i), 1, "", "cash")
				code = rec.Code
			}
			done <- code
		}()
	}
	close(start)
	for range 6 {
		<-done
	}
	if n := m.returns(t); n != 1 {
		t.Errorf("%d returns of a sale of one unit, want 1", n)
	}
	if sum := m.booked("demopay") + m.booked("cash"); sum != 120 {
		t.Errorf("paid back %d of a sale of 120", sum)
	}
}

// The claim is written, the return is not (the till stops, the disk is full): the
// sale stays closed, and the manager's list has it.
func TestRefundByHand_AClaimWithoutAReturnKeepsTheSaleClosed(t *testing.T) {
	m := newMoneyRig(t, 1, "GBP")
	m.exec(t, `CREATE TRIGGER no_return BEFORE INSERT ON sales WHEN NEW.sale_type = 'return' BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	if code, body := m.byHand(1, "0042", nil); code < 400 || !strings.Contains(body, enText(t, "refund.by_hand.error.not_recorded")) {
		t.Fatalf("= %d %s", code, body)
	}
	m.exec(t, `DROP TRIGGER no_return`)
	m.restart()
	m.refused("cash", 1, "refund.error.other_refund_unconfirmed")
	m.refused("demopay", 1, "refund.error.other_refund_unconfirmed")
	open := m.refundLegs(t, data.LegWarned)
	if len(open) != 1 || !strings.Contains(m.card(), `data-testid="pay-attention-row"`) {
		t.Fatalf("open legs %v, or the manager's list does not show it", open)
	}
	m.say(open[0], "refunded", 200)
	m.want("finished on the list", 0, 120, 0)
	if p := m.handAudit(); p["confirmed_by"] != "person" || p["slip_no"] != "0042" {
		t.Errorf("finished later, the record lost who confirmed it: %v", p)
	}
	m.refused("cash", 1, "")
}

// More was paid than goods and tip: no return has the cancelled amount, so the sale closes.
func TestRefundByHand_NoReturnFitsTheMoney(t *testing.T) {
	m := newMoneyRig(t, 1, "GBP")
	m.exec(t, `UPDATE payments SET amount = 150`)
	code, body := m.byHand(1, "0042", url.Values{"hand_kind": {"void"}, "hand_total": {"1.50"}})
	if code != http.StatusOK || !strings.Contains(body, enText(t, "refund.by_hand.closed_unrecorded")) {
		t.Fatalf("= %d %s", code, body)
	}
	if m.returns(t) != 0 {
		t.Error("a return with another amount than the money was recorded")
	}
	m.refused("cash", 1, "refund.error.other_refund_sent")
	m.refused("demopay", 1, "refund.error.other_refund_sent")
}

// A tip was paid with it: cancelling the whole payment, or paying back goods and tip,
// records the tip as returned; a terminal that paid back the goods only does not.
func TestRefundByHand_WholeSaleWithATip(t *testing.T) {
	for _, c := range []struct {
		name, kind, total string
		amount, tip       int64
	}{
		{"cancelled", "void", "1.50", 150, 30},
		{"goods and tip", "refund", "1.50", 150, 30},
		{"goods only", "refund", "1.20", 120, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMoneyRig(t, 1, "GBP")
			m.exec(t, `UPDATE payments SET amount = 150, tip_amount = 30`)
			if code, body := m.byHand(1, "0042", url.Values{"hand_kind": {c.kind}, "hand_total": {c.total}}); code != http.StatusOK || m.returns(t) != 1 {
				t.Fatalf("= %d %s, %d returns", code, body, m.returns(t))
			}
			var amount, tip int64
			if err := m.dp.Db.QueryRow(`SELECT p.amount, p.tip_amount FROM payments p JOIN sales s ON s.id = p.sale_id WHERE s.sale_type = 'return'`).Scan(&amount, &tip); err != nil || amount != c.amount || tip != c.tip {
				t.Fatalf("paid back %d with tip %d (%v), want %d and %d", amount, tip, err, c.amount, c.tip)
			}
		})
	}
}

func TestRefundByHand_OnlyWhereTheSaleWasMade(t *testing.T) {
	m := newMoneyRig(t, 1, "GBP")
	m.exec(t, `UPDATE sales SET till_id = 'till-2'`)
	m.notRecorded("a sale of another till", 1, "0042", nil, "refund.by_hand.error.other_till")
	m.exec(t, `UPDATE sales SET till_id = ''`)
	if err := m.dp.Settings.Set(t.Context(), "sync.primary_url", "http://127.0.0.1:1"); err != nil {
		t.Fatal(err)
	}
	m.notRecorded("on an additional till", 1, "0042", nil, "refund.by_hand.error.other_till")
}

// The record says that a person confirmed it, not the terminal.
func TestRefundByHand_SaysWhoConfirmedIt(t *testing.T) {
	m := newMoneyRig(t, 2, "GBP")
	m.accepted("demopay", 1) // an ordinary refund is not counted
	m.recorded(1, "0042", nil)
	p := m.handAudit()
	for k, want := range map[string]any{"confirmed_by": "person", "terminal_confirmed": false, "slip_no": "0042", "reason": "terminal refused the refund", "kind": "refund", "amount": float64(120)} {
		if p[k] != want {
			t.Errorf("audit %s = %v, want %v", k, p[k], want)
		}
	}
	if p["manager_id"] == nil || p["manager_id"] == "" {
		t.Error("the audit row does not name the manager")
	}
	repo := data.NewPOSRepo(m.dp.Db)
	day := time.Now().Format("2006-01-02")
	rep, err := repo.EndOfDay(t.Context(), day)
	if err != nil {
		t.Fatal(err)
	}
	if rep.HandRefundCount != 1 || rep.HandRefundTotal != 120 || rep.RefundCount != 2 || rep.RefundTotal != 240 {
		t.Errorf("day end: by hand %d / %d, all refunds %d / %d; want 1 / 120 and 2 / 240", rep.HandRefundCount, rep.HandRefundTotal, rep.RefundCount, rep.RefundTotal)
	}
}

// The same slip for two sales at the same moment: the sales have separate locks.
func TestRefundByHand_OneSlipForTwoSalesAtOnce(t *testing.T) {
	m := newMoneyRig(t, 1, "GBP")
	m.sell(t, `[{"method":"demopay","amount":120}]`)
	other := *m
	other.receipt = m.receiptNo(t, 2)
	if other.receipt == m.receipt {
		t.Fatal("the rig has no second sale")
	}
	start, done := make(chan struct{}), make(chan struct{}, 2)
	for _, x := range []*moneyRig{m, &other} {
		go func() {
			<-start
			x.byHand(1, "0042", url.Values{"hand_total": {"1.20"}})
			done <- struct{}{}
		}()
	}
	close(start)
	<-done
	<-done
	if n := m.returns(t); n != 1 {
		t.Errorf("%d returns with one slip number, want 1", n)
	}
	// 42 is the same slip; the sale without a return says so.
	_, a := m.byHand(1, "42", url.Values{"hand_total": {"1.20"}})
	_, b := other.byHand(1, "42", url.Values{"hand_total": {"1.20"}})
	if !strings.Contains(a+b, enText(t, "refund.by_hand.error.slip_used")) || m.returns(t) != 1 {
		t.Errorf("slip 42 after 0042: %q / %q, %d returns", a, b, m.returns(t))
	}
}

// More than the card paid cannot have gone back to it: refused before the claim.
func TestRefundByHand_NeverMoreThanTheCardPaid(t *testing.T) {
	m := newMoneyRig(t, 1, "EUR")
	m.sell(t, `[{"method":"demopay","amount":120},{"method":"cash","amount":120}]`)
	m.receipt = m.receiptNo(t, 2)
	m.notRecorded("two articles, one paid by card", 2, "0042", nil, "refund.error.payment_exhausted")
	m.recorded(1, "0042", nil)
}

// Card payments the terminal gave no reference for cannot be told apart, and the
// screen offers no choice: the refusal says so.
func TestRefundByHand_SeveralPaymentsWithoutAReference(t *testing.T) {
	m := newMoneyRig(t, 1, "EUR")
	m.sell(t, `[{"method":"demopay","amount":120},{"method":"demopay","amount":120}]`)
	m.receipt = m.receiptNo(t, 2)
	m.exec(t, `UPDATE payments SET trace_id = NULL`)
	m.notRecorded("two payments, no reference", 1, "0042", nil, "refund.by_hand.error.several_payments")
}
