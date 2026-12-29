package pages

import (
	"database/sql"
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
		} else if isCurrencyDecline(code) {
			want = "refund.error.currency"
		} else if code == "refund_not_sent" {
			want = refundNotSentText
		} else if code == declineCodeVoidNotPossible {
			want = refundVoidNotPossibleText
		} else if code == "refund_denied" {
			want = refundRefusedText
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
	if !strings.Contains(body, enText(t, "pay.attention.explain.refund_decide")) || strings.Contains(body, "att:0:sale") {
		t.Fatalf("the list must show the refund and only the refund: %s", body)
	}
	resolve := func(id string) *httptest.ResponseRecorder {
		return e.do(t, e.manager, http.MethodPost, "/api/pay/legs/resolve", url.Values{"request_id": {id}, "decision": {"total"}, "provider_total": {"0"}, "total_seen": {"0:0:not_missing"}, "override_pin": {dataAPITestManagerPIN}})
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
	closeNotRefunded(t, rig.dp.Db, rig.refundLegs(t, data.LegUnknown)[0])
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
		{"reader_not_ready", false}, {"not_enrolled", false}, {"no_reader_chosen", false}, {"reader_mode_mismatch", false}, {"", false}, {"a_word_core_does_not_know", false}, {"declined", true}, {"cancelled_on_terminal", true}, {"card_declined", true}, {"cancelled", true}, {"reader_timeout", false}, {"payment_failed", false}, {"failed", false}, {"generic_decline", false}, {"previous_attempt_settled", false}} {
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
	for _, code := range []string{"refund_denied", "currency_unsupported"} {
		err := errors.Join(plugins.ErrHandlerKilled, refundCode(code))
		if got := refundDeclineKey(err, true, false); got != "refund.error.outcome_unknown" {
			t.Errorf("killed after printing %s = %q", code, got)
		}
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

// A refusal must not point to cash when an earlier refund of the sale was never
// confirmed: that one may have gone through (a plugin sends refund_not_sent
// exactly then, because it still has its own open record).
func TestRefund_RefusalAfterAnUnconfirmedRefundWarnsBeforeCash(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	rig := newRefCardRig(t, func(int) string { return `"pi_1"` }, "")
	receipt := rig.sellOne(t)
	rig.setRefundError(refundCode("refund_not_sent"))
	if rec := rig.postRefund(t, receipt, "att-0"); !strings.Contains(bodyText(rec), enText(t, refundNotSentText)) {
		t.Fatalf("no earlier unconfirmed refund = %s, want the not-sent text", bodyText(rec))
	}
	rig.setRefundError(refundCode("outcome_unknown"))
	rig.postRefund(t, receipt, "att-1")
	closeNotRefunded(t, rig.dp.Db, rig.refundLegs(t, data.LegUnknown)[0])
	for _, code := range []string{"currency_unsupported", "refund_not_sent", "refund_denied"} {
		rig.setRefundError(refundCode(code))
		rec := rig.postRefund(t, receipt, "att-"+code)
		if rec.Code != http.StatusPaymentRequired || strings.Contains(bodyText(rec), enText(t, refundRefusedText)) || strings.Contains(bodyText(rec), enText(t, "refund.error.provider_declined")) ||
			!strings.Contains(bodyText(rec), enText(t, "refund.error.declined_earlier_unconfirmed")) {
			t.Errorf("%s = %d %s", code, rec.Code, bodyText(rec))
		}
	}
	// Another sale is not affected.
	rig.sell(t, `[{"method":"demopay","amount":120}]`)
	if rec := rig.postRefund(t, rig.receiptNo(t, 2), "att-9"); !strings.Contains(bodyText(rec), enText(t, refundRefusedText)) {
		t.Errorf("another sale = %s", bodyText(rec))
	}
}

// A sale locked on an unknown payment, at a shop that uses the app connection:
// neither a till without a token nor a refused token says anything about that
// payment. The sale stays locked, and a refused token is fetched again so that
// the next Pay can settle it.
func TestTender_LockedSaleSurvivesAMissingOrRefusedAppToken(t *testing.T) {
	mux, dp := pickerRig(t)
	cloud := appShop(t, dp, "app", false)
	rp := seedReaderPlugin(t, dp, "com.universaltill.payment-stripe", "stripe", true)
	rp.state = stateAnswer(nil)
	addReader(t, dp, rp, "Front", "tmr_OK1")
	scan(t, dp)
	pay := func() int { return postTender(t, mux, tenderBody(leg("stripe", 120, ""))).Code }
	locked := func(when string) {
		t.Helper()
		if dp.Engine.TenderLock() == "" {
			t.Fatalf("%s: the sale is free although the card may have been charged", when)
		}
	}
	rp.answer = func(int) string { return "DECLINE:outcome_unknown" }
	pay()
	locked("unknown")

	rp.answer = func(int) string { return "DECLINE:invalid_host_credential" }
	pulls := cloud.hits.Load()
	pay()
	locked("token refused by the plugin")

	cloud.denyCode.Store(http.StatusTooManyRequests) // the refused token is gone and no new one comes
	asked := len(rp.authCalls())
	pay()
	locked("no token on the till")
	if n := len(rp.authCalls()); n != asked || cloud.hits.Load() == pulls {
		t.Fatalf("the refused token was used again: calls %d -> %d, pulls %d -> %d", asked, n, pulls, cloud.hits.Load())
	}
}

// not_charged: the plugin's own proof that no try of this request took money.
// Only a real true counts, and never beside an answer that is itself unknown.
func TestTender_NotChargedFreesALockedSale(t *testing.T) {
	for _, c := range []struct {
		answer string
		free   bool
	}{
		{`{"decline_code":"generic_decline","not_charged":true}`, true},
		{`{"decline_code":"payment_failed","not_charged":true}`, true},
		{`{"decline_code":"payment_failed"}`, false},
		{`{"decline_code":"payment_failed","not_charged":false}`, false},
		{`{"decline_code":"payment_failed","not_charged":null}`, false},
		{`{"decline_code":"payment_failed","not_charged":"true"}`, false},
		{`{"decline_code":"payment_failed","not_charged":1}`, false},
		{`{"decline_code":"outcome_unknown","not_charged":true}`, false},
	} {
		mux, dp := newFiscalSignDeps(t)
		seedCardPluginWithAnswerFunc(t, dp, nil, func(n int) string {
			if n == 1 {
				return "UNKNOWN"
			}
			return "EXIT:" + c.answer
		})
		if _, err := dp.Engine.Scan("ABC"); err != nil {
			t.Fatal(err)
		}
		postTender(t, mux, `{"payments":[{"method":"demopay","amount":120}]}`)
		postTender(t, mux, `{"payments":[{"method":"demopay","amount":120}]}`)
		if free := dp.Engine.TenderLock() == ""; free != c.free {
			t.Errorf("%s: sale free = %v, want %v", c.answer, free, c.free)
		}
	}
	// Printed before the handler was stopped or crashed: it proves nothing.
	for _, core := range []error{plugins.ErrHandlerKilled, plugins.ErrHandlerCrashed} {
		exit := &plugins.HandlerExitError{Code: 2, Stdout: []byte(`{"decline_code":"payment_failed","not_charged":true}`)}
		if !authorizeOutcomeUnknown(errors.Join(core, exit), !paymentVerdict(exit)) {
			t.Errorf("%v with not_charged frees the sale", core)
		}
	}
}

// A tap: core itself asked the provider and it says not paid. That is the proof,
// whatever word the plugin declined with.
func TestTender_LockedTapIsFreedWhenCoreConfirmsNotPaid(t *testing.T) {
	e := tapRig(t)
	e.plugin.answer = func(int) string { return "DECLINE" }
	e.broker.setStatus("") // not reachable: may have been charged
	e.tender(t)
	if e.dp.Engine.TenderLock() == "" {
		t.Fatal("setup: not locked")
	}
	e.plugin.answer = func(int) string { return "DECLINE:generic_decline" }
	e.broker.setStatus(piStatus("requires_payment_method", 0))
	e.tender(t)
	if e.dp.Engine.TenderLock() != "" || e.sales(t) != 0 {
		t.Fatalf("lock = %q, sales = %d, want free and no sale", e.dp.Engine.TenderLock(), e.sales(t))
	}
}

// closeNotRefunded is a manager's Not refunded without the screen.
func closeNotRefunded(t *testing.T, db *sql.DB, leg data.LegEntry) {
	t.Helper()
	err := data.NewPaymentLegJournalRepo(db).DecideRefund(t.Context(), leg, data.LegReasonManagerNotRefunded, "", func(*sql.Tx) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
}
