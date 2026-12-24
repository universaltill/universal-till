package pages

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/plugins"
)

// A refund handed to a payment plugin was refunded, or was refused with a
// definite reason, or is UNKNOWN. Unknown keeps the refund open: a second
// refund of the sale under a new id could pay the customer twice.

func exitWith(stdout string) error {
	return &plugins.HandlerExitError{Code: 2, Stdout: json.RawMessage(stdout)}
}

func refundCode(code string) error { return exitWith(`{"decline_code":"` + code + `"}`) }

func TestRefund_AnythingButADefiniteReasonStaysOpen(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	for name, err := range map[string]error{
		"network_error":        refundCode("network_error"),
		"provider_unavailable": refundCode("provider_unavailable"),
		"timeout":              refundCode("timeout"),
		"no_reply":             refundCode("no_reply"),
		"refund_failed":        refundCode("refund_failed"), // a released plugin sends it for a 5xx too
		"a code we never saw":  refundCode("Some provider text"),
		"no code":              exitWith(`{"outcome":"declined"}`),
		"unreadable answer":    exitWith(`<html>502`),
		"killed":               fmt.Errorf("%w: deadline", plugins.ErrHandlerKilled),
		"crashed":              errors.New("wasm handler: wasm error: unreachable"),
	} {
		t.Run(name, func(t *testing.T) {
			rig := newRefCardRig(t, func(int) string { return `"pi_1"` }, "")
			receipt := rig.sellOne(t)
			rig.setRefundError(err)
			rec := rig.postRefund(t, receipt, "att-1")
			if rec.Code != http.StatusPaymentRequired || !strings.Contains(bodyText(rec), enText(t, "refund.error.outcome_unknown")) {
				t.Fatalf("answer = %d %s, want the not-confirmed text", rec.Code, rec.Body.String())
			}
			if l := rig.refundLegs(t, data.LegUnknown); len(l) != 1 {
				t.Fatalf("unknown legs = %+v, want 1", l)
			}
			first := rig.refunds()[0]["_event_id"]
			rec = rig.postRefund(t, receipt, "att-2") // the screen was opened again
			if rec.Code != http.StatusConflict || len(rig.refunds()) != 1 {
				t.Fatalf("a second refund id: %d, provider calls = %d, want 409 and 1", rec.Code, len(rig.refunds()))
			}
			refundErrOverrides.Delete(rig.dp.Db)
			if rec = rig.postRefund(t, receipt, "att-1"); rec.Code >= 400 { // the same refund settles it
				t.Fatalf("repeat = %d %s", rec.Code, rec.Body.String())
			}
			if got := rig.refunds(); len(got) != 2 || got[1]["_event_id"] != first {
				t.Fatalf("the repeat must carry the same id: %+v", got)
			}
		})
	}
}

// A plain refusal leaves the sale free: refund again, or by another method.
func TestRefund_DefiniteReasonsDoNotLockTheSale(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	for code := range definiteRefundRefusals {
		want := "refund.error.provider_declined"
		if alreadyRefundedOrDisputed[code] {
			want = "refund.error.provider_already_refunded"
		}
		t.Run(code, func(t *testing.T) {
			rig := newRefCardRig(t, func(int) string { return `"pi_1"` }, "")
			receipt := rig.sellOne(t)
			rig.setRefundError(refundCode(code))
			rec := rig.postRefund(t, receipt, "att-1")
			if !strings.Contains(bodyText(rec), enText(t, want)) || len(rig.refundLegs(t, data.LegDeclined)) != 1 {
				t.Fatalf("answer = %d %s, want a plain refusal", rec.Code, rec.Body.String())
			}
			refundErrOverrides.Delete(rig.dp.Db)
			if rec = rig.postRefund(t, receipt, "att-2"); rec.Code >= 400 {
				t.Fatalf("a new refund = %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

// Not handed to the plugin: nothing can have moved.
func TestRefund_PluginNotLoadedIsAPlainRefusal(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	rig := newRefCardRig(t, func(int) string { return `"pi_1"` }, "")
	receipt := rig.sellOne(t)
	plugins.SharedBus(rig.dp.Db).ResetSubscribers()
	rec := rig.postRefund(t, receipt, "att-1")
	if !strings.Contains(bodyText(rec), enText(t, "refund.error.provider_declined")) || len(rig.refundLegs(t, data.LegUnknown)) != 0 {
		t.Fatalf("answer = %d %s", rec.Code, rec.Body.String())
	}
}

// After an unknown answer a refusal of the REPEAT says nothing about the first
// call ("already refunded" even hints that it went through).
func TestRefund_RefusalOfTheRepeatDoesNotCloseAnUnknownRefund(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	for _, code := range []string{"invalid_secret_key", "charge_already_refunded", "refund_denied"} {
		rig := newRefCardRig(t, func(int) string { return `"pi_1"` }, "")
		receipt := rig.sellOne(t)
		rig.setRefundError(refundCode("outcome_unknown"))
		rig.postRefund(t, receipt, "att-1")
		rig.setRefundError(refundCode(code))
		rig.postRefund(t, receipt, "att-1")
		if l := rig.refundLegs(t, data.LegUnknown); len(l) != 1 || l[0].Ask != 2 {
			t.Fatalf("%s: legs = %+v, want still unknown after ask 2", code, l)
		}
		if rec := rig.postRefund(t, receipt, "att-2"); rec.Code != http.StatusConflict || len(rig.refunds()) != 2 {
			t.Fatalf("%s: a new refund id = %d, provider calls %d", code, rec.Code, len(rig.refunds()))
		}
	}
}

// The till itself refuses the repeat before any plugin is called: an app shop
// without a token, a plugin that is no longer loaded. On a first try nothing was
// sent; on a repeat that says nothing about the first call.
func TestRefund_TheTillsOwnRefusalOfARepeatDoesNotCloseAnUnknownRefund(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	for name, breakIt := range map[string]func(t *testing.T, rig *refCardRig){
		"no app token": func(t *testing.T, rig *refCardRig) {
			rig.exec(t, `UPDATE plugin_entries SET config_json = '{"connect":{"source_setting":"credential_source","legacy_source_key":"payments.demopay.credential_source"}}' WHERE key = 'demopay'`)
			if err := rig.dp.Settings.Set(t.Context(), "payments.demopay.credential_source", "app"); err != nil {
				t.Fatal(err)
			}
			if !appCredentialSource(t.Context(), rig.dp, "demopay") {
				t.Fatal("setup: the shop must be app-connected")
			}
		},
		"plugin not loaded": func(t *testing.T, rig *refCardRig) { plugins.SharedBus(rig.dp.Db).ResetSubscribers() },
	} {
		t.Run(name, func(t *testing.T) {
			rig := newRefCardRig(t, func(int) string { return `"pi_1"` }, "")
			receipt := rig.sellOne(t)
			breakIt(t, rig)
			rec := rig.postRefund(t, receipt, "att-0")
			if len(rig.refunds()) != 0 || !strings.Contains(bodyText(rec), enText(t, "refund.error.provider_declined")) || len(rig.refundLegs(t, data.LegUnknown)) != 0 {
				t.Fatalf("a first try that was never sent is a plain refusal: %d %s", rec.Code, rec.Body.String())
			}
		})
		t.Run(name+", repeat", func(t *testing.T) {
			rig := newRefCardRig(t, func(int) string { return `"pi_1"` }, "")
			receipt := rig.sellOne(t)
			rig.setRefundError(refundCode("outcome_unknown"))
			rig.postRefund(t, receipt, "att-1")
			breakIt(t, rig)
			rec := rig.postRefund(t, receipt, "att-1")
			if len(rig.refunds()) != 1 || !strings.Contains(bodyText(rec), enText(t, "refund.error.outcome_unknown")) || len(rig.refundLegs(t, data.LegUnknown)) != 1 {
				t.Fatalf("the repeat freed the sale: %d %s", rec.Code, rec.Body.String())
			}
			if rec := rig.postRefund(t, receipt, "att-2"); rec.Code != http.StatusConflict {
				t.Fatalf("a new refund id = %d, want 409", rec.Code)
			}
		})
	}
}

// The way out while the till runs: the manager sees the open refund, checks at
// the provider and marks it as handled.
func TestRefund_ManagerClosesAnUnknownRefundWithoutARestart(t *testing.T) {
	e := legRig(t)
	id := data.RefundLegKey("sale-1", "cardpay", "att-1")
	e.seed(t, id, "cardpay", data.LegAsked, data.LegUnknown)
	e.seed(t, "att:0:sale", "cardpay", data.LegAsked, data.LegUnknown) // a sale leg: still open at the till
	body := bodyText(e.fragment(t, e.manager))
	if !strings.Contains(body, enText(t, "pay.attention.explain.refund_open")) || strings.Contains(body, "att:0:sale") {
		t.Fatalf("the list must show the refund and only the refund: %s", body)
	}
	resolve := func(id string) *httptest.ResponseRecorder {
		return e.do(t, e.manager, http.MethodPost, "/api/pay/legs/resolve", url.Values{"request_id": {id}, "override_pin": {dataAPITestManagerPIN}})
	}
	unlock, err := refundSaleLocks.lock(t.Context(), "sale-1") // a repeat is at the provider right now
	if err != nil {
		t.Fatal(err)
	}
	if rec := resolve(id); rec.Code != http.StatusConflict || e.last(t, id).State != data.LegUnknown {
		t.Fatalf("while the refund is being repeated: %d, leg %s", rec.Code, e.last(t, id).State)
	}
	unlock()
	if rec := resolve(id); rec.Code != http.StatusOK || e.last(t, id).State != data.LegResolved {
		t.Fatalf("resolve = %d, leg %s", rec.Code, e.last(t, id).State)
	}
	if rec := resolve("att:0:sale"); rec.Code != http.StatusConflict {
		t.Fatalf("a sale leg of unknown outcome is not closed here: %d", rec.Code)
	}
}

// Once the manager closed it, the sale can be refunded again.
func TestRefund_AfterTheManagerClosedTheUnknownOne(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	rig := newRefCardRig(t, func(int) string { return `"pi_1"` }, "")
	receipt := rig.sellOne(t)
	rig.setRefundError(refundCode("network_error"))
	rig.postRefund(t, receipt, "att-1")
	leg, unlock, ok := closeOpenRefundLeg(t.Context(), rig.dp, rig.refundLegs(t, data.LegUnknown)[0])
	if !ok {
		t.Fatal("not closed")
	}
	unlock()
	if err := appendLegResolved(t.Context(), data.NewPaymentLegJournalRepo(rig.dp.Db), leg); err != nil {
		t.Fatal(err)
	}
	refundErrOverrides.Delete(rig.dp.Db)
	// The form that is still open must not claim that the money went back.
	if rec := rig.postRefund(t, receipt, "att-1"); rec.Code != http.StatusConflict || !strings.Contains(bodyText(rec), enText(t, "refund.error.closed_by_manager")) {
		t.Fatalf("the old form = %d %s", rec.Code, rec.Body.String())
	}
	if rec := rig.postRefund(t, receipt, "att-2"); rec.Code >= 400 {
		t.Fatalf("a new refund = %d %s", rec.Code, rec.Body.String())
	}
}

// The sale side: an authorize that crashed or answered nothing readable is not
// a decline either, and while a sale is locked a "not sent" refusal of the
// retry says nothing about the first payment.
func TestTender_CrashedAuthorizeIsUnknown(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	seedCardPluginWithAnswerFunc(t, dp, nil, func(int) string { return "CRASH" })
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTender(t, mux, `{"payments":[{"method":"demopay","amount":120}]}`)
	if !strings.Contains(rec.Body.String(), unknownOutcomeToast) || dp.Engine.TenderLock() == "" {
		t.Fatalf("a crashed handler may have charged: %s", rec.Body.String())
	}
}

func TestTender_LockedSaleIsNotFreedByARefusalOfTheRetry(t *testing.T) {
	for _, c := range []struct {
		code string
		free bool
	}{{"invalid_secret_key", false}, {"reader_offline", false}, {"reader_busy", false}, {"network_error", false}, {"no_reader", false},
		{"invalid_host_credential", false}, {"terminal_unreachable", false}, {"terminal_busy", false}, {"provider_unavailable", false},
		{"not_configured", false}, {"reader_unreachable", false}, {"reader_error", false}, {"no_api_key", false}, {"currency_mismatch", false},
		{"reader_not_ready", false}, {"not_enrolled", false}, {"no_reader_chosen", false}, {"reader_mode_mismatch", false}, {"", false}, {"a_word_core_does_not_know", false}, {"declined", true}, {"cancelled_on_terminal", true}, {"card_declined", true}, {"cancelled", true}, {"reader_timeout", true}, {"payment_failed", true}} {
		mux, dp := newFiscalSignDeps(t)
		seedCardPluginWithAnswerFunc(t, dp, nil, func(n int) string {
			if n == 1 {
				return "UNKNOWN"
			}
			return "CODE:" + c.code
		})
		if _, err := dp.Engine.Scan("ABC"); err != nil {
			t.Fatal(err)
		}
		postTender(t, mux, `{"payments":[{"method":"demopay","amount":120}]}`)
		postTender(t, mux, `{"payments":[{"method":"demopay","amount":120}]}`)
		if free := dp.Engine.TenderLock() == ""; free != c.free {
			t.Errorf("%s: sale free = %v, want %v", c.code, free, c.free)
		}
	}
}

// The plugin was switched off after the unknown answer: the repeat reaches
// nobody. That must not be recorded as refunded, or as paid.
func TestRepeatOfAnUnknownPaymentWithThePluginSwitchedOff(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	t.Run("refund", func(t *testing.T) {
		rig := newRefCardRig(t, func(int) string { return `"pi_1"` }, "")
		receipt := rig.sellOne(t)
		rig.setRefundError(refundCode("outcome_unknown"))
		rig.postRefund(t, receipt, "att-1")
		rig.exec(t, `UPDATE plugins SET is_active = 0`)
		rec := rig.postRefund(t, receipt, "att-1")
		if rec.Code < 400 || rig.count(t, `SELECT COUNT(*) FROM sales WHERE sale_type = 'return'`) != 0 || len(rig.refundLegs(t, data.LegUnknown)) != 1 {
			t.Fatalf("recorded a return nobody confirmed: %d %s", rec.Code, rec.Body.String())
		}
	})
	t.Run("sale", func(t *testing.T) {
		mux, dp := newFiscalSignDeps(t)
		seedCardPluginWithAnswerFunc(t, dp, nil, func(int) string { return "UNKNOWN" })
		if _, err := dp.Engine.Scan("ABC"); err != nil {
			t.Fatal(err)
		}
		postTender(t, mux, `{"payments":[{"method":"demopay","amount":120}]}`)
		if _, err := dp.Db.Exec(`UPDATE plugins SET is_active = 0`); err != nil {
			t.Fatal(err)
		}
		postTender(t, mux, `{"payments":[{"method":"demopay","amount":120}]}`)
		if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 || dp.Engine.TenderLock() == "" {
			t.Fatalf("recorded as paid without asking anyone: sales = %d, locked = %v", n, dp.Engine.TenderLock() != "")
		}
	})
}

// Already refunded or disputed: no money moved now, but it must not be paid by
// another method either, so it never says "try again or choose another method".
func TestRefund_AlreadyRefundedOrDisputedSaysDoNotPayAgain(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	for _, code := range []string{"charge_already_refunded", "charge_disputed", "refund_disputed_payment"} {
		rig := newRefCardRig(t, func(int) string { return `"pi_1"` }, "")
		receipt := rig.sellOne(t)
		rig.setRefundError(refundCode(code))
		rec := rig.postRefund(t, receipt, "att-1")
		if rec.Code != http.StatusPaymentRequired || !strings.Contains(bodyText(rec), enText(t, "refund.error.provider_already_refunded")) {
			t.Errorf("%s: %d %s", code, rec.Code, rec.Body.String())
		}
		if n := len(rig.refundLegs(t, data.LegDeclined)); n != 1 {
			t.Errorf("%s: declined legs = %d, want 1", code, n)
		}
	}
}

// A handler stopped at its deadline may have printed a refusal first; what it
// did after that is not known.
func TestRefund_StoppedHandlerIsUnknownWhateverItPrinted(t *testing.T) {
	err := errors.Join(plugins.ErrHandlerKilled, refundCode("refund_denied"))
	if got := refundDeclineKey(err, true, false); got != "refund.error.outcome_unknown" {
		t.Errorf("killed after printing a refusal = %q", got)
	}
}

// The "unknown" row can be missing (the write failed): a leg still "asked" is a
// refund nobody confirmed too, so a refusal of the repeat does not close it.
func TestRefund_AskedLegIsAsOpenAsAnUnknownOne(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	rig := newRefCardRig(t, func(int) string { return `"pi_1"` }, "")
	receipt := rig.sellOne(t)
	rig.setRefundError(refundCode("outcome_unknown"))
	rig.postRefund(t, receipt, "att-1")
	rig.exec(t, `DELETE FROM payment_leg_journal WHERE state = 'unknown'`)
	rig.setRefundError(refundCode("refund_denied"))
	rec := rig.postRefund(t, receipt, "att-1")
	if !strings.Contains(bodyText(rec), enText(t, "refund.error.outcome_unknown")) || len(rig.refundLegs(t, data.LegDeclined)) != 0 {
		t.Fatalf("closed by a refusal of the repeat: %d %s", rec.Code, rec.Body.String())
	}
}
