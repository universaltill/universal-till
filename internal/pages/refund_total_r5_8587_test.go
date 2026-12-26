package pages

import (
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8587, fifth review.

const unrecordedButton = `data-testid="pay-attention-unrecorded"`

// demoProvider names the card method and its plugin.
func (m *moneyRig) demoProvider() {
	m.t.Helper()
	m.exec(m.t, `INSERT INTO plugins (id, name, version, entrypoint) VALUES ('com.universaltill.payment-demo', 'Demo Provider', '1', 'x') ON CONFLICT (id) DO UPDATE SET name = excluded.name`)
	m.exec(m.t, `UPDATE payment_methods SET plugin_id = 'com.universaltill.payment-demo', name = 'Reader card' WHERE id = 'demopay'`)
}

// form is the refund form of the card shown now.
func (m *moneyRig) form() string {
	m.t.Helper()
	_, f, ok := strings.Cut(m.card(), `data-testid="pay-attention-refund-form"`)
	if !ok {
		m.t.Fatal("no refund form")
	}
	f, _, _ = strings.Cut(f, "</form>")
	return f
}

// S1: the field says which payment, by which method, at which provider.
func TestRefundTotal_NamesTheOnlyPayment(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	m.demoProvider()
	m.exec(t, `UPDATE payments SET masked_pan = '************4242', paid_at = '2026-03-04T12:30:00Z'`)
	m.lose("lost", 1)
	form := m.form()
	at := time.Date(2026, 3, 4, 12, 30, 0, 0, time.UTC).Local().Format("15:04")
	for _, want := range []string{"£3.60", "Reader card", "Demo Provider", "4242", at} {
		if !strings.Contains(form, want) {
			t.Errorf("the field does not name %q", want)
		}
	}
	m.text(form, "pay.attention.total.question_one")
	if strings.Contains(form, enText(t, "pay.attention.total.only_named")) {
		t.Error("speaks of another payment, there is none")
	}
}

func TestRefundTotal_TwoProviders(t *testing.T) {
	m, ids := twoCards(t)
	m.demoProvider()
	m.exec(t, `INSERT INTO plugin_catalog (id, version, name, description, runtime, entrypoint, package_url, sha256, author, website, tags_json, is_deprecated, min_pos_version, api_version, published_at) VALUES ('com.example.other', '1', 'Other Provider', '', 'wasm', 'x', 'x', 'x', '', '', '[]', 0, '0', '1', '2026-01-01T00:00:00Z')`)
	m.exec(t, `INSERT INTO plugins (id, name, version, entrypoint) VALUES ('com.example.other', 'Other Provider', '1', 'x')`)
	m.exec(t, `INSERT INTO payment_methods (id, name, type, is_active, plugin_id) VALUES ('otherpay', 'Other card', 'card', 1, 'com.example.other')`)
	m.exec(t, `UPDATE payments SET method_id = 'otherpay' WHERE id = '`+ids[1]+`'`)
	m.loseOn(ids[0], 1)
	form := m.form()
	if n := strings.Count(form, `name="provider_total"`); n != 1 {
		t.Errorf("%d fields, want 1", n)
	}
	for _, want := range []string{"£2.40", "Reader card", "Demo Provider"} {
		if !strings.Contains(form, want) {
			t.Errorf("the field does not name %q", want)
		}
	}
	if strings.Contains(form, "Other Provider") {
		t.Error("names the provider that is not meant")
	}
	m.text(form, "pay.attention.total.only_named")
}

// S2: a return by a method with one payment in the sale is on that payment.
func TestRefundTotal_TwoMethodsOfOneProvider(t *testing.T) {
	for _, till := range []string{"", "till-2"} {
		m, ids := twoCards(t)
		m.demoProvider()
		m.otherTill("till-2", "Bar", time.Now())
		m.exec(t, `INSERT INTO payment_methods (id, name, type, is_active, plugin_id) VALUES ('demotap', 'Tap', 'card', 1, 'com.universaltill.payment-demo')`)
		if rec := m.postRefundForm(t, m.receipt, "b1", 1, ids[1], "demopay"); rec.Code != 200 {
			t.Fatal(bodyText(rec))
		}
		m.exec(t, `UPDATE payments SET method_id = 'demotap' WHERE id = '`+ids[1]+`' OR sale_id IN (SELECT id FROM sales WHERE sale_type = 'return')`)
		m.exec(t, `DELETE FROM refund_leg_refunds`) // the refund handler keeps none for a method's only payment
		m.exec(t, `UPDATE sales SET till_id = '`+till+`' WHERE sale_type = 'return'`)
		leg := m.loseOn(ids[0], 1)
		_, answer := m.total(leg, "1.20|0", 409)
		m.text(answer, "pay.attention.total.below")
		m.unchanged(leg)
		if rec := m.postRefundForm(t, m.receipt, "c1", 3, "", "cash"); rec.Code < 400 {
			t.Error("cash for 3 pieces, 2 are left")
		}
		dialog, _ := m.total(leg, "1.20|1.20", 200)
		m.text(dialog, "pay.attention.total.per_payment", 2, "£1.20", "£1.20")
		if m.booked("demopay") != 120 {
			t.Errorf("booked %d, want 120", m.booked("demopay"))
		}
	}
}

// S3: payments.amount is with the tip already.
func TestRefundTotal_TipOnce(t *testing.T) {
	m, ids := twoCards(t)
	m.exec(t, `UPDATE payments SET amount = 290, tip_amount = 50 WHERE id = '`+ids[0]+`'`)
	m.loseOn(ids[0], 1)
	if form := m.form(); !strings.Contains(form, "£2.90") || strings.Contains(form, "£3.40") {
		t.Error("the payment of 2.90 is not named by 2.90")
	}
}

// S4: too low a total is no reason to say that this refund was made.
func TestRefundTotal_UnrecordedOnlyWhenUnclear(t *testing.T) {
	m := newMoneyRig(t, 5, "GBP")
	m.accepted("demopay", 2)
	leg := m.lose("lost", 1)
	if _, answer := m.total(leg, "1.20", 409); strings.Contains(answer, unrecordedButton) {
		t.Error("offered after a total that is too low")
	}
	if _, answer := m.total(leg, "3.00", 409); !strings.Contains(answer, unrecordedButton) {
		t.Error("not offered after an unclear total")
	}
}

// A refund that the provider confirmed and that has no return yet explains its
// amount: the total says nothing about the lost one, and less is too low.
func TestRefundTotal_ConfirmedWithoutReturn(t *testing.T) {
	m := newMoneyRig(t, 3, "GBP")
	m.prov.dumb = true // a plugin that does not look for the first refund
	confirmed := m.lose("lost", 1)
	m.oldButton(confirmed)
	m.rewriteJournal(`reason = 'x' WHERE reason = 'manager_resolved'`) // v0.45.1 did not block on it
	leg := m.lose("dropped", 1)
	m.rewriteJournal(`state = 'captured', reason = '' WHERE request_id = '` + confirmed.RequestID + `'`)
	_, answer := m.total(leg, "0", 409)
	m.text(answer, "pay.attention.total.below")
	m.total(leg, "1.20", 200)
	if got := m.lastLeg(t, leg.RequestID); got.Reason != data.LegReasonManagerNotRefunded || m.booked("demopay") != 0 {
		t.Errorf("%s/%s, booked %d", got.State, got.Reason, m.booked("demopay"))
	}
}

func TestRefundTotal_CancelledPaymentText(t *testing.T) {
	for _, key := range []string{"help", "help_one", "help_many", "below"} {
		if s := enText(t, "pay.attention.total."+key); !strings.Contains(s, "cancelled") || !strings.Contains(s, "refunded in full") {
			t.Errorf("%s does not say that a cancelled payment counts as refunded in full", key)
		}
	}
}

// The readers give what each method paid back.
func TestRecordedReturns_ByMethod(t *testing.T) {
	m, _ := twoCards(t)
	m.accepted("demopay", 1)
	var sale string
	if err := m.dp.Db.QueryRow(`SELECT id FROM sales WHERE sale_type <> 'return'`).Scan(&sale); err != nil {
		t.Fatal(err)
	}
	got, err := data.NewPaymentLegJournalRepo(m.dp.Db).RecordedReturns(t.Context(), sale, []string{"demopay", "demotap"})
	if err != nil || len(got) != 1 || got[0].Amount != 120 || got[0].ByMethod["demopay"] != 120 || len(got[0].ByMethod) != 1 {
		t.Errorf("by card: %+v %v", got, err)
	}
	got, err = data.NewPaymentLegJournalRepo(m.dp.Db).RecordedReturns(t.Context(), sale, []string{"demotap"})
	if err != nil || len(got) != 1 || got[0].Amount != 0 || len(got[0].ByMethod) != 0 {
		t.Errorf("a return by another method stays in the list: %+v %v", got, err)
	}
}
