package pages

import (
	"net/http"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// The money is out already: a signing device that fails must not hide the return.
// It is recorded and marked as not signed; every other refund stays refused.
func TestRefundByHand_AFailingTSEKeepsTheReturnMarkedNotSigned(t *testing.T) {
	m := newMoneyRig(t, 2, "EUR")
	seedFailingConfiguredTSE(t, m.dp)
	if code, _ := m.refundBy("cash", 1); code != http.StatusConflict {
		t.Fatalf("an ordinary refund with a failing TSE = %d, want 409", code)
	}
	m.recorded(1, "0042", nil)
	var id string
	if err := m.dp.Db.QueryRow(`SELECT id FROM sales WHERE sale_type = 'return'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	// What the receipt, the journal and the list of unsigned sales read.
	if kind := saleFiscalSigningGapKind(t.Context(), data.NewPOSRepo(m.dp.Db), id); kind != fiscalSignGapActionSigning {
		t.Errorf("the return is marked %q, want %q (not signed)", kind, fiscalSignGapActionSigning)
	}
	if p := m.handAudit(); p["signing_device_failing"] != true || p["slip_no"] != "0042" || p["reason"] == "" {
		t.Errorf("the override is not in the audit row: %v", p)
	}
	if code, _ := m.refundBy("cash", 1); code != http.StatusConflict {
		t.Errorf("the rest in cash with a failing TSE = %d, want 409: the exception is for the return made by hand only", code)
	}
	m.want("end", 0, 120, 0)
}

// Never set up: refused, but the claim keeps the sale closed.
func TestRefundByHand_NoTSESetUpKeepsTheSaleClosed(t *testing.T) {
	m := newMoneyRig(t, 1, "EUR")
	makeGermanSystemOfRecord(t, m.dp)
	code, body := m.byHand(1, "0042", nil)
	if code != http.StatusConflict || !strings.Contains(body, "fiscal-signing device") {
		t.Fatalf("= %d %s", code, body)
	}
	if m.returns(t) != 0 {
		t.Error("a return was recorded on a till that cannot sign")
	}
	if _, err := m.dp.Db.Exec(`DELETE FROM settings WHERE key LIKE 'fiscal.%' OR key LIKE 'shop.country%'`); err != nil {
		t.Fatal(err)
	}
	m.refused("cash", 1, "refund.error.other_refund_unconfirmed")
}

// The signer works and says that this sale's data cannot be signed: that is no
// failing device. Never recorded unsigned; recorded once the signer accepts it.
func TestRefundByHand_ASignerThatRefusesTheDataIsNotAnOutage(t *testing.T) {
	m := newMoneyRig(t, 1, "EUR")
	signerAnswering(t, m.dp, "com.test.signer", `{"status":"cannot-sign"}`)
	text := enText(t, "refund.by_hand.error.cannot_sign")
	code, body := m.byHand(1, "0042", nil)
	if code != http.StatusConflict || !strings.Contains(body, text) || m.returns(t) != 0 {
		t.Fatalf("= %d %s, %d returns", code, body, m.returns(t))
	}
	leg := m.refundLegs(t, data.LegWarned)[0]
	if got := m.say(leg, "refunded", http.StatusConflict); !strings.Contains(got, text) || m.returns(t) != 0 {
		t.Errorf("again from the list: %s, %d returns", got, m.returns(t))
	}
	if n := countAuditRows(t, m.dp, fiscalSignGapActionCannotSign) + countAuditRows(t, m.dp, fiscalSignGapActionSigning); n != 0 {
		t.Errorf("%d unsigned markers", n)
	}
	m.want("refused", 0, 0, 0)
}

// The signer cannot be reached at that moment: recorded and marked not signed.
func TestRefundByHand_AnUnreachableSignerIsMarkedNotSigned(t *testing.T) {
	m := newMoneyRig(t, 1, "EUR")
	signerAnswering(t, m.dp, "com.test.signer", `{"status":"unreachable"}`)
	m.recorded(1, "0042", nil)
	if n := countAuditRows(t, m.dp, fiscalSignGapActionSigning); n != 1 {
		t.Errorf("%d not-signed markers, want 1", n)
	}
	m.want("end", 0, 120, 0)
}
