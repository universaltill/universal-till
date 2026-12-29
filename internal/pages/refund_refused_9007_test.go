package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#9007: a card terminal can refuse to pay a card back (a girocard, for
// example). Staff must read that no money went back, what to check, and that cash
// is allowed only then. A refund that is not clear must never read like that.

func TestRefundRefused_TextsKeepRefusedAndUnclearApart(t *testing.T) {
	refused := strings.ToLower(enText(t, refundRefusedText))
	for _, want := range []string{"no money went back", "give no cash yet", "a manager", "disputed", "an empty journal proves nothing", "only after the till has recorded", "slip", "journal", "once in cash", "keep the slip", "not clear", "no cash"} {
		if !strings.Contains(refused, want) {
			t.Errorf("the refusal does not say %q: %s", want, refused)
		}
	}
	if strings.Contains(refused, "try again") {
		t.Errorf("the refusal says try again: %s", refused)
	}
	if i := strings.Index(refused, "give no cash yet"); i < 0 || i > strings.Index(refused, "once in cash") || i > strings.Index(refused, "no money went back") {
		t.Errorf("the warning must come first: %s", refused)
	}
	if partial := strings.ToLower(enText(t, "refund.error.partial")); !strings.Contains(partial, "do not give cash") {
		t.Errorf("part of it went back: %s", partial)
	}
	unclear := strings.ToLower(enText(t, "refund.error.outcome_unknown"))
	if !strings.Contains(unclear, "do not give cash") || strings.Contains(unclear, "no money went back") {
		t.Errorf("not clear: %s", unclear)
	}
}

// Refused, then cash on the same screen, on a German till: one return, in cash,
// signed once. After it nothing can be paid back again.
func TestRefundRefused_ThenCashOnceAndSigned(t *testing.T) {
	m := newMoneyRig(t, 1, "EUR")
	makeGermanSystemOfRecord(t, m.dp)
	if err := m.dp.Settings.Set(t.Context(), fiscal.SigningDeviceConfiguredKey("DE"), "true"); err != nil {
		t.Fatal(err)
	}
	signed := 0
	subscribeFiscalSignHandler(t, m.dp, "com.test.signer", func(context.Context, plugins.Event) (json.RawMessage, error) {
		signed++
		return json.RawMessage(signedAnswer), nil
	})
	asked := 0
	refundAnswerOverrides.Store(m.dp.Db, func(string, map[string]any) (json.RawMessage, error) {
		asked++
		return nil, refundCode("refund_denied")
	})
	post := func(method string) (int, string) {
		rec := m.postRefundForm(t, m.receipt, "att-1", 1, "", method)
		return rec.Code, bodyText(rec)
	}
	if code, body := post("demopay"); code != http.StatusPaymentRequired || !strings.Contains(body, enText(t, refundRefusedText)) {
		t.Errorf("refused = %d %s", code, body)
	}
	if m.returns(t) != 0 || signed != 0 || len(m.refundLegs(t, data.LegDeclined)) != 1 {
		t.Fatalf("a refused refund left %d returns, %d signatures", m.returns(t), signed)
	}
	if code, body := post("cash"); code >= 400 {
		t.Fatalf("cash = %d %s", code, body)
	}
	for _, method := range []string{"cash", "demopay"} {
		if code, _ := post(method); code != http.StatusConflict {
			t.Errorf("%s again = %d, want 409", method, code)
		}
	}
	if m.returns(t) != 1 || m.booked("cash") != 120 || m.booked("demopay") != 0 || signed != 1 || asked != 1 {
		t.Errorf("%d returns, cash %d, card %d, signed %d times, terminal asked %d times", m.returns(t), m.booked("cash"), m.booked("demopay"), signed, asked)
	}
	if n := countAuditRows(t, m.dp, fiscalSignGapActionSigning); n != 0 {
		t.Errorf("%d marks for an unsigned return", n)
	}
}

// The terminal cannot cancel, then refuses the refund to the card as well.
func TestRefundRefused_AfterARefusedCancellation(t *testing.T) {
	rig, receipt := voidRig(t)
	rig.setRefundError(refundCode("void_not_possible"))
	rig.postRefund(t, receipt, "att-1")
	rig.setRefundError(refundCode("refund_denied"))
	rec := rig.postRefundWay(t, receipt, "att-1", "card")
	if rec.Code != http.StatusPaymentRequired || !strings.Contains(bodyText(rec), enText(t, refundRefusedText)) || rec.Header().Get("X-UT-Refund-Offer") != "" {
		t.Errorf("%d %q %s", rec.Code, rec.Header().Get("X-UT-Refund-Offer"), bodyText(rec))
	}
	if rec = rig.postRefundForm(t, receipt, "att-1", 1, "", "cash"); rec.Code >= 400 || returnCount(t, rig) != 1 {
		t.Errorf("cash = %d %s, %d returns", rec.Code, bodyText(rec), returnCount(t, rig))
	}
}

// Every other answer keeps its own text: a busy terminal is asked again, and
// nothing that is not clear points to cash.
func TestRefundRefused_OnlyForAClearRefusal(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	for code, key := range map[string]string{
		"terminal_busy": "refund.error.provider_declined", "terminal_unreachable": "refund.error.provider_declined",
		"outcome_unknown": "refund.error.outcome_unknown", "refund_failed": "refund.error.outcome_unknown",
		"refund_partial": "refund.error.partial", "refund_not_sent": refundNotSentText,
	} {
		rig := newRefCardRig(t, func(int) string { return `"pi_1"` }, "")
		rig.setRefundError(refundCode(code))
		body := bodyText(rig.postRefund(t, rig.sellOne(t), "att-1"))
		if !strings.Contains(body, enText(t, key)) || strings.Contains(body, enText(t, refundRefusedText)) {
			t.Errorf("%s: %s, want %s", code, body, key)
		}
	}
}
