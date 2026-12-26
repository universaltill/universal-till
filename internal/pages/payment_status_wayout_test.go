package pages

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#6577: a plugin that declares .status but cannot answer (not connected,
// switched off, provider down) must never trap a shop. The sale stays locked,
// New sale still frees the till, and the payment goes to the manager's list at
// once, where "Mark as handled" works without the plugin.
func TestUnknownPayment_ManagerWayOutStaysOpenWithoutAStatusAnswer(t *testing.T) {
	for _, c := range []struct {
		name   string
		status seamAnswer // nil: the plugin is switched off after the payment
	}{
		{"hook fails", func(map[string]any) (string, error) { return "", errSeamDown }},
		{"not available", seamSays(`{"ok":false,"error":"not_available"}`)},
		{"no output", seamSays(``)},
		{"plugin switched off", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := legRig(t)
			wireAbandonedTenderReversal(e.dp)
			e.card.answer = func(int) string { return "UNKNOWN" }
			if c.status != nil {
				addSeamHooksFor(t, e.dp, "p.card", "cardpay", map[string]seamAnswer{"status": c.status})
			}
			pay := func() string {
				return postTender(t, e.mux, `{"payments":[{"method":"cardpay","amount":120}]}`).Body.String()
			}
			pay()
			if c.status == nil {
				if _, err := e.dp.Db.Exec(`UPDATE plugins SET is_active = 0 WHERE id = 'p.card'`); err != nil {
					t.Fatal(err)
				}
			}
			pay()
			if e.dp.Engine.TenderLock() == "" {
				t.Fatal("no answer is not an answer: the sale stays locked")
			}
			unknown := e.dp.Engine.PendingTender().Unknown
			if len(unknown) != 1 {
				t.Fatalf("unknown legs = %+v", unknown)
			}
			id := unknown[0].RequestID

			e.dp.Engine.AbandonTender(pos.AbandonCleared)
			if e.dp.Engine.TenderLock() != "" {
				t.Fatal("New sale must free the till")
			}
			last := e.last(t, id)
			if last.State != data.LegWarned || last.Reason != data.LegReasonSaleAbandoned {
				t.Fatalf("leg = %s/%q, want it on the manager's list now, not after a restart", last.State, last.Reason)
			}
			if body := e.fragment(t, e.manager).Body.String(); !strings.Contains(body, id) || !strings.Contains(body, "/api/pay/legs/resolve") {
				t.Fatalf("not offered to the manager: %s", body)
			}
			if c.status != nil { // asking the provider changes nothing, and closes no door
				wantFmt(t, e.checkLeg(t, e.manager, id, dataAPITestManagerPIN), "pay.attention.check_unknown")
			}
			rec := e.do(t, e.manager, http.MethodPost, "/api/pay/legs/resolve", url.Values{"request_id": {id}, "override_pin": {dataAPITestManagerPIN}})
			if rec.Code != http.StatusOK || e.last(t, id).State != data.LegResolved {
				t.Fatalf("Mark as handled = %d, leg %s: %s", rec.Code, e.last(t, id).State, rec.Body.String())
			}
			if n := len(e.card.refundCalls()); n != 0 {
				t.Fatalf("refunds = %d: nothing may be sent back on a guess", n)
			}
		})
	}
}

// The provider comes back after the sale was cleared: the manager's check settles it.
func TestLegCheck_AfterTheSaleWasCleared(t *testing.T) {
	e := legRig(t)
	addSeamHooksFor(t, e.dp, "p.card", "cardpay", map[string]seamAnswer{"status": seamSays(`{"outcome":"approved","amount":135}`)})
	for _, le := range []data.LegEntry{{State: data.LegAsked}, {State: data.LegUnknown}, {State: data.LegWarned, Reason: data.LegReasonSaleAbandoned}} {
		le.RequestID, le.MethodID, le.AmountMinor, le.Currency = "ab", "cardpay", 135, "EUR"
		if err := legRepo(e.dp).Append(context.Background(), le); err != nil {
			t.Fatal(err)
		}
	}
	wantFmt(t, e.checkLeg(t, e.manager, "ab", dataAPITestManagerPIN), "pay.attention.check_returned")
	if n := len(e.card.refundCalls()); n != 1 {
		t.Fatalf("refunds = %d, want 1", n)
	}
}

// Boot with a silent provider: listed for the manager, as before the hook existed.
func TestLegReconcile_SilentStatusStillListsTheLeg(t *testing.T) {
	e := legRig(t)
	addSeamHooksFor(t, e.dp, "p.card", "cardpay", map[string]seamAnswer{"status": func(map[string]any) (string, error) { return "", errSeamDown }})
	e.seed(t, "b", "cardpay", data.LegAsked, data.LegUnknown)
	ReconcilePaymentLegs(context.Background(), e.dp, time.Now().Add(time.Minute))
	rec := e.do(t, e.manager, http.MethodPost, "/api/pay/legs/resolve", url.Values{"request_id": {"b"}, "override_pin": {dataAPITestManagerPIN}})
	if rec.Code != http.StatusOK || e.last(t, "b").State != data.LegResolved {
		t.Fatalf("resolve = %d, leg %s", rec.Code, e.last(t, "b").State)
	}
}

// The sale is cleared while the till still asks about an unclear payment, and the
// answer is "approved". Nobody asked for the money back: it goes to the manager's
// list, like every other unclear payment of a cleared sale.
func TestUnknownPayment_ApprovedAfterTheSaleWasClearedIsListed(t *testing.T) {
	for _, retry := range []bool{false, true} {
		e := legRig(t)
		wireAbandonedTenderReversal(e.dp)
		e.card.answer = func(int) string { return "UNKNOWN" }
		clearNow := !retry
		seam := addSeamHooksFor(t, e.dp, "p.card", "cardpay", map[string]seamAnswer{"status": func(map[string]any) (string, error) {
			if !clearNow {
				return `{"outcome":"pending"}`, nil
			}
			e.dp.Engine.AbandonTender(pos.AbandonCleared)
			return `{"outcome":"approved","amount":120,"transaction_ref":"ref-late"}`, nil
		}})
		pay := func() { postTender(t, e.mux, `{"payments":[{"method":"cardpay","amount":120}]}`) }
		pay()
		if retry {
			clearNow = true
			pay()
		}
		asked := seam.of("status")
		id, _ := asked[len(asked)-1]["authorize_request_id"].(string)
		if n := len(e.card.refundCalls()); n != 0 {
			t.Fatalf("retry %v: %d refund(s) with nobody asked", retry, n)
		}
		if last := e.last(t, id); last.State != data.LegWarned || last.Reason != data.LegReasonSaleAbandoned {
			t.Fatalf("retry %v: leg = %s/%q, want it on the manager's list", retry, last.State, last.Reason)
		}
	}
}
