package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/money"
)

// ut-docs#126 line 3: the JSON settle of a charged-no-sale tap
// (POST /api/pay/attempts/attention/resolve) follows the #7028 rules of the
// settings card: no broker call, no refund, one audit with source "api".
// Fixture: leg key tap-1, amount 135 EUR (120 + tip 15), attempt approved 120 gbp.

const jsonKey = "tap-1"

func (e *legEnv) resolveJSON(t *testing.T, key, decision, pin string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	rec := e.resolveAttn(t, e.manager, key, decision, "", pin)
	var m map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	return rec, m
}

func jsonErrCode(m map[string]any) string {
	if er, ok := m["error"].(map[string]any); ok {
		s, _ := er["code"].(string)
		return s
	}
	return ""
}

func (e *legEnv) wantNoSettleEffects(t *testing.T) {
	t.Helper()
	if n := len(e.audit(t, "tap_resolve")); n != 0 {
		t.Fatalf("tap_resolve audits = %d, want 0", n)
	}
	e.wantChargedNoSaleListed(t, jsonKey)
}

func TestChargedNoSaleJSON_Settles200OneAuditSourceAPI_126(t *testing.T) {
	e := legRig(t)
	e.bootCapturedTap(t, jsonKey, true)
	rec, m := e.resolveJSON(t, jsonKey, "charged_refund_at_provider", dataAPITestManagerPIN)
	if rec.Code != 200 {
		t.Fatalf("status = %d %s", rec.Code, rec.Body.String())
	}
	want := map[string]any{"data": map[string]any{"key": jsonKey, "state": "approved", "outcome": "charged_no_sale", "broker_status": "", "leg_resolved": true}, "error": nil}
	if !reflect.DeepEqual(m, want) {
		t.Fatalf("body = %v, want %v", m, want)
	}
	if a := e.attemptByKey(t, jsonKey); a.State != data.AttemptApproved || a.Reason != data.AttemptReasonChargedNoSale {
		t.Fatalf("attempt = %+v", a)
	}
	if got := e.last(t, jsonKey); got.State != data.LegResolved {
		t.Fatalf("leg = %s", got.State)
	}
	if l := e.listJSON(t); l.Data.LegsCount != 0 || len(l.Data.Legs) != 0 {
		t.Fatalf("list = %+v, want empty", l.Data)
	}
	audits := e.audit(t, "tap_resolve")
	if len(audits) != 1 {
		t.Fatalf("tap_resolve audits = %d, want 1", len(audits))
	}
	a := audits[0]
	if a["decision"] != "charged_refund_at_provider" || a["outcome"] != "charged_no_sale" || a["mode"] != "core_confirmed" || a["context"] != "captured_no_sale" ||
		a["source"] != "api" || a["leg_state"] != data.LegWarned || a["attempt_state"] != data.AttemptApproved || a["stamped"] != true || a["amount_minor"] != float64(135) {
		t.Fatalf("audit = %+v", a)
	}
	if _, ok := a["note"]; ok {
		t.Fatalf("audit carries a note: %+v", a)
	}
}

func TestChargedNoSaleJSON_ZeroBrokerCallsZeroRefunds_126(t *testing.T) {
	e := legRig(t)
	e.bootCapturedTap(t, jsonKey, true)
	if rec, _ := e.resolveJSON(t, jsonKey, "charged_refund_at_provider", dataAPITestManagerPIN); rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	if n := len(e.broker.log()); n != 0 {
		t.Fatalf("broker calls = %d, want 0", n)
	}
	if n := e.refundCount(); n != 0 {
		t.Fatalf("refunds = %d, want 0", n)
	}
}

func TestChargedNoSaleJSON_NotChargedRefused409NothingWritten_126(t *testing.T) {
	e := legRig(t)
	e.bootCapturedTap(t, jsonKey, true)
	rec, m := e.resolveJSON(t, jsonKey, "not_charged", dataAPITestManagerPIN)
	if rec.Code != http.StatusConflict || jsonErrCode(m) != "charged_no_sale_not_charged_refused" {
		t.Fatalf("= %d %s", rec.Code, rec.Body.String())
	}
	e.wantText(t, rec, "pay.attention.charged_no_sale.not_charged_refused")
	e.wantNoSettleEffects(t)
	if a := e.attemptByKey(t, jsonKey); a.Reason != "" || a.State != data.AttemptApproved {
		t.Fatalf("attempt changed: %+v", a)
	}
}

func TestChargedNoSaleJSON_BadDecision400BadChoice_126(t *testing.T) {
	e := legRig(t)
	e.bootCapturedTap(t, jsonKey, true)
	rec, m := e.resolveJSON(t, jsonKey, "", dataAPITestManagerPIN)
	if rec.Code != http.StatusBadRequest || jsonErrCode(m) != "bad_choice" {
		t.Fatalf("= %d %s", rec.Code, rec.Body.String())
	}
	e.wantNoSettleEffects(t)
}

func TestChargedNoSaleJSON_NoPINWrongPINCashier403NoWrites_126(t *testing.T) {
	e := legRig(t)
	e.bootCapturedTap(t, jsonKey, true)
	_, unknown := e.resolveJSON(t, "no-such-key", "charged_refund_at_provider", "")
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"no pin":    e.resolveAttn(t, e.manager, jsonKey, "charged_refund_at_provider", "", ""),
		"wrong pin": e.resolveAttn(t, e.manager, jsonKey, "charged_refund_at_provider", "", "000000"),
		"cashier":   e.resolveAttn(t, e.cashier, jsonKey, "charged_refund_at_provider", "", dataAPITestManagerPIN),
	} {
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		if rec.Code != http.StatusForbidden || !reflect.DeepEqual(m, unknown) {
			t.Fatalf("%s: %d %s, want 403 and the unknown-key body %v", name, rec.Code, rec.Body.String(), unknown)
		}
	}
	e.wantNoSettleEffects(t)
	if a := e.attemptByKey(t, jsonKey); a.Reason != "" {
		t.Fatalf("attempt stamped: %+v", a)
	}
}

func TestChargedNoSaleJSON_RepeatAfterSuccess409SettledStillOneAudit_126(t *testing.T) {
	e := legRig(t)
	e.bootCapturedTap(t, jsonKey, true)
	if rec, _ := e.resolveJSON(t, jsonKey, "charged_refund_at_provider", dataAPITestManagerPIN); rec.Code != 200 {
		t.Fatalf("first = %d", rec.Code)
	}
	rec, m := e.resolveJSON(t, jsonKey, "charged_refund_at_provider", dataAPITestManagerPIN)
	if rec.Code != http.StatusConflict || jsonErrCode(m) != "settled" {
		t.Fatalf("repeat = %d %s, want 409 settled", rec.Code, rec.Body.String())
	}
	if n := len(e.audit(t, "tap_resolve")); n != 1 {
		t.Fatalf("audits = %d, want 1", n)
	}
}

func TestChargedNoSaleJSON_ConcurrentPostsOne200OneAudit_126(t *testing.T) {
	e := legRig(t)
	e.bootCapturedTap(t, jsonKey, true)
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = e.resolveAttn(t, e.manager, jsonKey, "charged_refund_at_provider", "", dataAPITestManagerPIN).Code
		}()
	}
	wg.Wait()
	ok := 0
	for _, c := range codes {
		if c == 200 {
			ok++
		} else if c != http.StatusConflict {
			t.Fatalf("codes = %v", codes)
		}
	}
	if ok != 1 {
		t.Fatalf("codes = %v, want exactly one 200", codes)
	}
	if n := len(e.audit(t, "tap_resolve")); n != 1 {
		t.Fatalf("audits = %d, want 1", n)
	}
}

func TestChargedNoSaleJSON_AttemptMissing200StateEmptyStampedFalse_126(t *testing.T) {
	e := legRig(t)
	e.bootCapturedTap(t, jsonKey, false)
	rec, m := e.resolveJSON(t, jsonKey, "charged_refund_at_provider", dataAPITestManagerPIN)
	if rec.Code != 200 {
		t.Fatalf("= %d %s", rec.Code, rec.Body.String())
	}
	d, _ := m["data"].(map[string]any)
	if d["state"] != "" || d["outcome"] != "charged_no_sale" || d["leg_resolved"] != true {
		t.Fatalf("data = %v", d)
	}
	audits := e.audit(t, "tap_resolve")
	if len(audits) != 1 || audits[0]["stamped"] != false {
		t.Fatalf("audits = %+v", audits)
	}
	if _, ok := audits[0]["attempt_state"]; ok {
		t.Fatalf("audit has attempt_state: %+v", audits[0])
	}
	if _, ok := audits[0]["attempt_reason"]; ok {
		t.Fatalf("audit has attempt_reason: %+v", audits[0])
	}
}

func TestChargedNoSaleJSON_NonApprovedAttemptUntouched200_126(t *testing.T) {
	e := legRig(t)
	e.capturedTap(t, jsonKey, true)
	e.setAttempt(t, jsonKey, data.AttemptResolvedNotCharged, "")
	ReconcilePaymentLegs(context.Background(), e.dp, time.Now().Add(time.Minute))
	e.wantChargedNoSaleListed(t, jsonKey)
	before := e.attemptByKey(t, jsonKey)
	rec, m := e.resolveJSON(t, jsonKey, "charged_refund_at_provider", dataAPITestManagerPIN)
	if rec.Code != 200 {
		t.Fatalf("= %d %s", rec.Code, rec.Body.String())
	}
	if d, _ := m["data"].(map[string]any); d["state"] != data.AttemptResolvedNotCharged {
		t.Fatalf("data = %v", d)
	}
	if after := e.attemptByKey(t, jsonKey); after != before {
		t.Fatalf("attempt changed: %+v -> %+v", before, after)
	}
	if audits := e.audit(t, "tap_resolve"); len(audits) != 1 || audits[0]["stamped"] != false {
		t.Fatalf("audits = %+v", audits)
	}
}

func TestChargedNoSaleJSON_JournalFailure200LegNotResolvedThenRetryAuditsOnceAlreadyStamped_126(t *testing.T) {
	e := legRig(t)
	e.bootCapturedTap(t, jsonKey, true)
	if _, err := e.dp.Db.Exec(`CREATE TRIGGER no_resolved BEFORE INSERT ON payment_leg_journal WHEN NEW.state = 'resolved' BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	rec, m := e.resolveJSON(t, jsonKey, "charged_refund_at_provider", dataAPITestManagerPIN)
	if rec.Code != 200 {
		t.Fatalf("= %d %s", rec.Code, rec.Body.String())
	}
	if d, _ := m["data"].(map[string]any); d["leg_resolved"] != false || d["outcome"] != "charged_no_sale" {
		t.Fatalf("data = %v", d)
	}
	if a := e.attemptByKey(t, jsonKey); a.Reason != data.AttemptReasonChargedNoSale {
		t.Fatalf("attempt = %+v", a)
	}
	if n := len(e.audit(t, "tap_resolve")); n != 0 {
		t.Fatalf("audited before the journal closed: %d", n)
	}
	if _, err := e.dp.Db.Exec(`DROP TRIGGER no_resolved`); err != nil {
		t.Fatal(err)
	}
	if rec, _ := e.resolveJSON(t, jsonKey, "charged_refund_at_provider", dataAPITestManagerPIN); rec.Code != 200 {
		t.Fatalf("retry = %d %s", rec.Code, rec.Body.String())
	}
	audits := e.audit(t, "tap_resolve")
	if len(audits) != 1 || audits[0]["already_stamped"] != true || audits[0]["stamped"] != false || audits[0]["source"] != "api" {
		t.Fatalf("audits = %+v", audits)
	}
}

func TestChargedNoSaleJSON_ManagerOverrideOriginAuditModeManagerOverride_126(t *testing.T) {
	e := legRig(t)
	e.capturedTap(t, jsonKey, true)
	e.setAttempt(t, jsonKey, data.AttemptApproved, "manager_override")
	ReconcilePaymentLegs(context.Background(), e.dp, time.Now().Add(time.Minute))
	if rec, _ := e.resolveJSON(t, jsonKey, "charged_refund_at_provider", dataAPITestManagerPIN); rec.Code != 200 {
		t.Fatalf("= %d", rec.Code)
	}
	audits := e.audit(t, "tap_resolve")
	if len(audits) != 1 || audits[0]["mode"] != "manager_override" || audits[0]["attempt_reason"] != "manager_override" {
		t.Fatalf("audits = %+v", audits)
	}
}

func TestChargedNoSaleJSON_StampedKeyNeverConfirmsASale_126(t *testing.T) {
	e := legRig(t)
	e.bootCapturedTap(t, jsonKey, true)
	if rec, _ := e.resolveJSON(t, jsonKey, "charged_refund_at_provider", dataAPITestManagerPIN); rec.Code != 200 {
		t.Fatalf("= %d", rec.Code)
	}
	_, _, conf, err := tapAuthorize(context.Background(), e.dp, "tapstripe", jsonKey, money.FromMinor(120), "gbp", map[string]any{"method": "tapstripe", "amount": int64(120)})
	if err == nil || conf != nil {
		t.Fatalf("the key confirmed a payment: conf=%v err=%v", conf, err)
	}
}

func TestChargedNoSaleJSON_TapGateSameAsAfterHTMLSettle_126(t *testing.T) {
	e := legRig(t)
	e.bootCapturedTap(t, jsonKey, true)
	e.wantChargedNoSaleListed(t, jsonKey)
	if rec, _ := e.resolveJSON(t, jsonKey, "charged_refund_at_provider", dataAPITestManagerPIN); rec.Code != 200 {
		t.Fatalf("= %d", rec.Code)
	}
	e.wantGateLifted(t)
}

// normalised: what the two settle routes wrote, minus the two fields that differ by design.
func (e *legEnv) settleFacts(t *testing.T) map[string]any {
	t.Helper()
	audits := e.audit(t, "tap_resolve")
	if len(audits) != 1 {
		t.Fatalf("audits = %d, want 1", len(audits))
	}
	delete(audits[0], "source")
	delete(audits[0], "note")
	delete(audits[0], "manager_id") // a fresh random user id per rig
	a := e.attemptByKey(t, jsonKey)
	return map[string]any{"audit": audits[0], "attempt": []string{a.Key, a.State, a.Reason, a.PIID}, "chain": e.chain(t, jsonKey)}
}

func TestChargedNoSale_HTMLAndJSONEquivalentExceptSourceAndNote_126(t *testing.T) {
	h := legRig(t)
	h.bootCapturedTap(t, jsonKey, true)
	if rec := h.resolveTap(t, h.manager, jsonKey, "charged_refund_at_provider", "", dataAPITestManagerPIN, "a note"); rec.Code != 200 {
		t.Fatalf("html = %d", rec.Code)
	}
	j := legRig(t)
	j.bootCapturedTap(t, jsonKey, true)
	if rec, _ := j.resolveJSON(t, jsonKey, "charged_refund_at_provider", dataAPITestManagerPIN); rec.Code != 200 {
		t.Fatalf("json = %d", rec.Code)
	}
	hf, jf := h.settleFacts(t), j.settleFacts(t)
	if !reflect.DeepEqual(hf, jf) {
		t.Fatalf("html settle %v != json settle %v", hf, jf)
	}
}

// Line 3 touches only charged_no_sale legs: a refund_no_return leg answers as before.
func TestTapAttentionResolve_RefundNoReturnLegAnswerUnchanged_126(t *testing.T) {
	e := legRig(t)
	key, _ := e.refundNoReturn(t)
	rec, m := e.resolveJSON(t, key, "charged_refund_at_provider", dataAPITestManagerPIN)
	if rec.Code != 404 || jsonErrCode(m) != "not_found" {
		t.Fatalf("= %d %s", rec.Code, rec.Body.String())
	}
}
