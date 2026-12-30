package pages

import (
	"errors"
	"net/http"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/settings"
)

// lastReturn is the money of the newest return: amount and the tip in it.
func (m *moneyRig) lastReturn(t *testing.T) (amount, tip int64) {
	t.Helper()
	if err := m.dp.Db.QueryRow(`SELECT p.amount, p.tip_amount FROM payments p JOIN sales s ON s.id = p.sale_id
WHERE s.sale_type = 'return' ORDER BY s.rowid DESC LIMIT 1`).Scan(&amount, &tip); err != nil {
		t.Fatal(err)
	}
	return amount, tip
}

// Owner rule: a refund of the whole sale pays the tip back too, to the card and in
// cash; a refund of some items, also the one that finishes the sale, never does.
func TestRefundTip_WholeSaleOnly(t *testing.T) {
	for _, method := range []string{"demopay", "cash"} {
		t.Run(method+" whole", func(t *testing.T) {
			m := newMoneyRig(t, 2, "GBP")
			m.exec(t, `UPDATE payments SET amount = amount + 20, tip_amount = 20`)
			if code, body := m.refundBy(method, 2); code != http.StatusOK {
				t.Fatalf("%d %s", code, body)
			}
			if a, tip := m.lastReturn(t); a != 260 || tip != 20 {
				t.Fatalf("paid back %d with tip %d, want 260 and 20", a, tip)
			}
			if got := m.refunds(); method == "demopay" && (len(got) != 1 || got[0]["amount"] != float64(260)) {
				t.Fatalf("asked the provider for %+v, want 260", got)
			}
		})
		t.Run(method+" in parts", func(t *testing.T) {
			m := newMoneyRig(t, 2, "GBP")
			m.exec(t, `UPDATE payments SET amount = amount + 20, tip_amount = 20`)
			for i := range 2 {
				if code, body := m.refundBy(method, 1); code != http.StatusOK {
					t.Fatalf("%d %s", code, body)
				}
				if a, tip := m.lastReturn(t); a != 120 || tip != 0 {
					t.Fatalf("part %d paid back %d with tip %d, want 120 and none", i+1, a, tip)
				}
			}
		})
	}
}

// How a returned tip is signed is not settled: a shop that must sign keeps the tip.
func TestRefundTip_NotWhereSalesAreSigned(t *testing.T) {
	m := newMoneyRig(t, 1, "EUR")
	m.exec(t, `UPDATE payments SET amount = amount + 20, tip_amount = 20`)
	signerAnswering(t, m.dp, "com.test.signer", `{"status":"approved"}`)
	if code, body := m.refundBy("demopay", 1); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	if a, tip := m.lastReturn(t); a != 120 || tip != 0 {
		t.Fatalf("paid back %d with tip %d, want 120 and none", a, tip)
	}
}

// Refused, then asked again from the same screen: nothing recorded in between, and
// the tip is in the second request as in the first.
func TestRefundTip_RefusedThenRepeated(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	rig := newRefCardRig(t, func(int) string { return `"pi_1"` }, "")
	receipt := rig.sellOne(t)
	rig.exec(t, `UPDATE payments SET amount = amount + 20, tip_amount = 20`)
	rig.setRefundError(errors.New("card machine not answering"))
	if rec := rig.postRefund(t, receipt, "att-1"); rec.Code == http.StatusOK || returnCount(t, rig) != 0 {
		t.Fatalf("%d, %d returns", rec.Code, returnCount(t, rig))
	}
	refundErrOverrides.Delete(rig.dp.Db)
	rig.postRefund(t, receipt, "att-1")
	got := rig.refunds()
	if len(got) != 2 || got[0]["amount"] != float64(140) || got[1]["amount"] != float64(140) || got[0]["_event_id"] != got[1]["_event_id"] {
		t.Fatalf("asked %+v, want twice the same request for 140", got)
	}
}

// Two card payments, a tip on each: both come back with what was paid on them.
func TestRefundTip_TwoCardPayments(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	rig := newChoiceRig(t)
	rig.sell(t, `[{"method":"demopay","amount":120},{"method":"demopay","amount":120}]`)
	rig.exec(t, `UPDATE payments SET amount = amount + 10, tip_amount = 10`)
	receipt := rig.receiptNo(t, 1)
	var want, tips int64
	if err := rig.dp.Db.QueryRow(`SELECT SUM(amount), SUM(tip_amount) FROM payments`).Scan(&want, &tips); err != nil {
		t.Fatal(err)
	}
	var units int
	if err := rig.dp.Db.QueryRow(`SELECT CAST(SUM(quantity) AS INTEGER) FROM sale_lines`).Scan(&units); err != nil {
		t.Fatal(err)
	}
	if rec := rig.postRefundLeg(t, receipt, units, "all", "demopay"); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	var sum int64
	for _, a := range refundLegRowsByID(t, rig) {
		sum += a
	}
	var back int64
	if err := rig.dp.Db.QueryRow(`SELECT SUM(p.tip_amount) FROM payments p JOIN sales s ON s.id = p.sale_id WHERE s.sale_type = 'return'`).Scan(&back); err != nil {
		t.Fatal(err)
	}
	if sum != want || tips != 20 || back != 20 {
		t.Fatalf("paid back %d over the payments with a tip of %d, want %d with %d", sum, back, want, tips)
	}
}

// Turkey signs per sale on the payment device, not through a signing plugin.
func TestRefundTip_NotWhereADeviceIssuesTheReceipt(t *testing.T) {
	m := newMoneyRig(t, 1, "TRY")
	d := m.dp
	ctx := t.Context()
	if ok, err := tipReturnUnsigned(ctx, d); err != nil || !ok {
		t.Fatalf("before: %v %v", ok, err)
	}
	for _, country := range []string{"TR", "DE"} {
		d.UpdateState(func(s *common.RuntimeState) { s.Country = country })
		for value, want := range map[string]bool{"false": true, "true": false} {
			if err := settings.NewStore(d.Db).Set(ctx, fiscal.KeySystemOfRecord, value); err != nil {
				t.Fatal(err)
			}
			if ok, err := tipReturnUnsigned(ctx, d); err != nil || ok != want {
				t.Fatalf("%s, system of record %s: tip returned = %v (%v), want %v", country, value, ok, err, want)
			}
		}
	}
}

// The answer of the terminal was lost with the tip in it. A signer installed since
// then must not make the confirmed refund impossible to record.
func TestRefundTip_ConfirmedAfterASignerWasInstalled(t *testing.T) {
	m := newMoneyRig(t, 1, "EUR")
	m.exec(t, `UPDATE payments SET amount = amount + 20, tip_amount = 20`)
	leg := m.lose("lost", 1)
	if leg.AmountMinor != 140 {
		t.Fatalf("asked for %d, want 140", leg.AmountMinor)
	}
	signerAnswering(t, m.dp, "com.test.signer", `{"status":"approved"}`)
	m.say(leg, "refunded", http.StatusOK)
	if a, tip := m.lastReturn(t); a != 140 || tip != 20 {
		t.Fatalf("recorded %d with tip %d, want 140 with 20", a, tip)
	}
}
