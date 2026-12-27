package pages

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
)

// The signing device fails: no return, the sale stays closed, and the manager
// finishes it on the list when signing works.
func TestRefundByHand_AFailingTSEWaitsForSigning(t *testing.T) {
	m := newMoneyRig(t, 1, "EUR")
	seedFailingConfiguredTSE(t, m.dp)
	code, body := m.byHand(1, "0042", url.Values{"hand_kind": {"void"}})
	if code != http.StatusConflict || !strings.Contains(body, enText(t, "refund.by_hand.error.signing_failing")) || m.returns(t) != 0 {
		t.Fatalf("= %d %s, %d returns", code, body, m.returns(t))
	}
	if err := m.dp.Settings.Set(t.Context(), fiscal.SigningDeviceFailingSinceKey("DE"), ""); err != nil {
		t.Fatal(err)
	}
	m.refused("cash", 1, "refund.error.other_refund_unconfirmed")
	m.say(m.refundLegs(t, data.LegWarned)[0], "refunded", 200)
	m.want("signing works again", 0, 120, 0)
	m.refused("cash", 1, "")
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
