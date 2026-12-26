package pages

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8587: "Refunded" must not book a return another till already booked.

// syncedReturn books a return of one unit that this till did not send: what a
// sync from another till leaves behind. It returns the return's receipt number.
func (m *moneyRig) syncedReturn(tillID string) string {
	m.t.Helper()
	m.accepted("demopay", 1)
	legs := m.refundLegs(m.t, data.LegSettled)
	leg := legs[len(legs)-1]
	m.exec(m.t, `DELETE FROM payment_leg_journal WHERE request_id = '`+leg.RequestID+`'`)
	m.exec(m.t, `UPDATE sales SET till_id = '`+tillID+`' WHERE id = '`+leg.SaleID+`'`)
	var receipt string
	if err := m.dp.Db.QueryRow(`SELECT receipt_no FROM sales WHERE id = ?`, leg.SaleID).Scan(&receipt); err != nil {
		m.t.Fatal(err)
	}
	return receipt
}

func (m *moneyRig) otherTill(id, name string, seen time.Time) {
	m.t.Helper()
	m.exec(m.t, fmt.Sprintf(`INSERT INTO tills (id, name, last_seen_at) VALUES ('%s', '%s', '%s')`, id, name, seen.UTC().Format(time.RFC3339)))
}

func (m *moneyRig) card() string {
	m.t.Helper()
	rec := httptest.NewRecorder()
	m.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/settings/payment-attention", nil))
	return html.UnescapeString(rec.Body.String())
}

// copiedReturn puts a return of one unit of leg's sale into the copy of the
// other tills' sales.
func (m *moneyRig) copiedReturn(leg data.LegEntry, id string) {
	m.t.Helper()
	saleID, _ := data.RefundLegOriginalSale(leg.RequestID)
	m.exec(m.t, `INSERT INTO mirror_sales (id, src_seq, epoch, origin_till_id, origin_till_name, receipt_no, status, sale_type, tender_type, currency, subtotal, discount_total, tax_total, total, rounding, service_charge_amount, service_charge_tax_basis_bp, voucher_issue_total, offline, created_at, local_date, received_at)
		VALUES ('`+id+`', 1, 'e', 'main', 'Counter', 'M-77', 'completed', 'return', 'demopay', 'GBP', 120, 0, 0, 120, 0, 0, 0, 0, 0, '`+time.Now().UTC().Format(time.RFC3339)+`', '2026-01-01', '2026-01-01')`)
	m.exec(m.t, `INSERT INTO mirror_payments (id, sale_id, method_id, amount, currency, change_given, tip_amount, paid_at) VALUES ('p-main', '`+id+`', 'demopay', 120, 'GBP', 0, 0, '2026-01-01')`)
	m.exec(m.t, `INSERT INTO mirror_sale_links (id, sale_id, original_sale_id) VALUES ('l-main', '`+id+`', '`+saleID+`')`)
}

const notCheckedText = "pay.attention.other_return.not_checked"

// The other till's return is named, with what is not a return on this card left out.
func TestRefundDecision_NamesTheReturns(t *testing.T) {
	for change, named := range map[string]bool{
		"":                                       true,
		`UPDATE payments SET method_id = 'cash'`: false,
		`UPDATE sales SET status = 'voided'`:     false,
	} {
		m := newMoneyRig(t, 3, "GBP")
		m.otherTill("till-2", "Bar", time.Now())
		leg := m.lose("dropped", 1)
		m.say(leg, "not_refunded", 200)
		receipt := m.syncedReturn("till-2")
		if change != "" {
			where := ` WHERE sale_id = (SELECT id FROM sales WHERE till_id = 'till-2')`
			if strings.Contains(change, "sales") {
				where = ` WHERE till_id = 'till-2'`
			}
			m.exec(t, change+where)
		}
		if got := strings.Contains(m.card(), receipt+" (Bar, "); got != named {
			t.Errorf("%q: named = %v, want %v", change, got, named)
		}
	}
}

// An additional till looks in its sales copy, and says when that copy is off or
// not up to date.
func TestRefundDecision_OnAnAdditionalTill(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	leg := m.lose("lost", 1)
	if err := m.dp.Settings.Set(t.Context(), "sync.primary_url", "http://127.0.0.1:1"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.card(), enText(t, notCheckedText)) {
		t.Error("no copy, and the card does not say that other tills were not checked")
	}
	m.copiedReturn(leg, "r-main")
	card := m.card()
	if !strings.Contains(card, "M-77 (Counter, ") {
		t.Fatalf("the return the main till booked is not shown: %s", card)
	}

	p := newSalesMirrorPuller(m.dp, nil)
	fresh := func(s SalesMirrorStatus) bool { return salesCopyCurrent(s, time.Now()) }
	now := time.Now().UTC().Format(time.RFC3339)
	for name, c := range map[string]struct {
		s    SalesMirrorStatus
		want bool
	}{
		"never pulled":          {p.Status(t.Context()), false},
		"up to date":            {SalesMirrorStatus{State: "on", LastPullAt: now}, true},
		"behind":                {SalesMirrorStatus{State: "on", LastPullAt: now, Lag: 3}, false},
		"main till not reached": {SalesMirrorStatus{State: "on", LastPullAt: now, LastError: "x"}, false},
		"old":                   {SalesMirrorStatus{State: "on", LastPullAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}, false},
		"paused":                {SalesMirrorStatus{State: "paused:low_disk", LastPullAt: now}, false},
	} {
		if got := fresh(c.s); got != c.want {
			t.Errorf("%s: current = %v, want %v", name, got, c.want)
		}
	}
}

// A main till that has not heard from another till says so; one with no other
// till has nothing to say.
func TestRefundDecision_OtherTillsNotChecked(t *testing.T) {
	m := newMoneyRig(t, 2, "GBP")
	m.lose("lost", 1)
	if strings.Contains(m.card(), enText(t, notCheckedText)) {
		t.Error("a shop with one till is told that other tills were not checked")
	}
	m.otherTill("till-2", "Bar", time.Now().Add(-time.Hour))
	if !strings.Contains(m.card(), enText(t, notCheckedText)) {
		t.Error("the other till was last seen an hour ago, and the card does not say so")
	}
}

func (m *moneyRig) refundScreen(receipt string) string {
	m.t.Helper()
	rec := httptest.NewRecorder()
	m.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/refund/"+receipt, nil))
	if rec.Code != 200 {
		m.t.Fatalf("refund screen = %d", rec.Code)
	}
	return html.UnescapeString(rec.Body.String())
}

// The refund screen lists what blocks it and the way to the manager's list.
func TestRefundScreen_ListsWhatBlocksIt(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	m.oldButton(m.lose("lost", 1))
	m.oldButton(m.oldRefund("att-old", 2))
	page := m.refundScreen(m.receipt)
	for _, want := range []string{"£1.20", "£2.40", enText(t, "refund.notice.open_row_undecided"), enText(t, "refund.notice.call_manager"), `href="/settings#settings-payments"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the refund screen does not show %q", want)
		}
	}
	if n := strings.Count(page, `data-testid="refund-open-row"`); n != 2 {
		t.Errorf("%d rows, want 2", n)
	}
}

// Many refunds closed with the old button block only their own sales, and none
// longer than 90 days after it was closed.
func TestRefundMoney_ManyOldButtonRefunds(t *testing.T) {
	m := newMoneyRig(t, 1, "GBP")
	leg := m.lose("lost", 1)
	m.oldButton(leg)
	repo := data.NewPaymentLegJournalRepo(m.dp.Db)
	for i := range 150 { // other sales
		e := data.LegEntry{RequestID: data.RefundLegKey(fmt.Sprintf("old-%d", i), "demopay", "a:0123456789abcdef"), MethodID: "demopay", AmountMinor: 120, Currency: "GBP"}
		for _, s := range []string{data.LegAsked, data.LegUnknown, data.LegWarned} {
			e.State = s
			if err := repo.Append(t.Context(), e); err != nil {
				t.Fatal(err)
			}
		}
		m.oldButton(e)
	}
	m.sell(t, `[{"method":"demopay","amount":120}]`)
	first := m.receipt
	m.receipt = m.receiptNo(t, 2)
	paid := m.prov.paid
	m.prov.paid = map[string]int64{} // the provider's ledger is per payment
	m.accepted("demopay", 1)         // no wall for another sale
	m.prov.paid = paid
	m.receipt = first
	m.refused("cash", 1, "refund.error.other_refund_unconfirmed")

	m.age(89)
	m.refused("cash", 1, "refund.error.other_refund_unconfirmed")
	m.age(91)
	if card := m.card(); strings.Contains(card, `data-testid="pay-attention-row"`) {
		t.Error("still listed after 90 days")
	}
	if page := m.refundScreen(first); strings.Contains(page, `data-testid="refund-open-row"`) {
		t.Error("the refund screen still shows a block after 90 days")
	}
	// The plugin still finds it: more was paid out than this till booked. The
	// till keeps the entry, so its text names the earlier refund.
	m.refused("demopay", 1, "refund.error.declined_earlier_unconfirmed")
	m.accepted("cash", 1)
}

// What a manager said never expires, and neither does a refund nobody handled.
func TestRefundMoney_OnlyTheOldButtonExpires(t *testing.T) {
	m := newMoneyRig(t, 2, "GBP")
	leg := m.lose("lost", 1)
	m.age(400)
	m.refused("cash", 1, "refund.error.other_refund_unconfirmed")
	m.exec(t, `DELETE FROM refund_leg_choices`)
	m.say(leg, "refunded_unrecorded", 200)
	m.age(400)
	m.refused("cash", 1, "refund.error.other_refund_sent")
}
