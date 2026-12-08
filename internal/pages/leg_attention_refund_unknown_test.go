package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7691 (ADR-0136 D9.6/D9.8): an `unknown` refund leg is listed under
// Settings -> Payments the moment it is written, and a manager's Resolve
// settles it, without waiting for a restart. Drives the real /api/refund
// handler with a provider that answers "outcome unknown" (openRig).

func (r *refCardRig) attentionRoutes(t *testing.T) {
	t.Helper()
	registerLegAttention(r.mux, r.dp)
	registerTapAttention(r.mux, r.dp)
	seedDataAPIManager(t, r.dp.Db)
}

func (r *refCardRig) attnGET(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, req)
	return rec
}

func (r *refCardRig) attnResolve(t *testing.T, id, pin string) *httptest.ResponseRecorder {
	t.Helper()
	f := url.Values{"request_id": {id}}
	if pin != "" {
		f.Set("override_pin", pin)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/pay/legs/resolve", strings.NewReader(f.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, req)
	return rec
}

func (r *refCardRig) chainOf(t *testing.T, id string) []string {
	t.Helper()
	rows, err := r.dp.Db.Query(`SELECT state || '/' || reason FROM payment_leg_journal WHERE request_id = ? ORDER BY seq`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		out = append(out, s)
	}
	return out
}

func wantChain(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("journal chain = %v, want %v", got, want)
	}
}

// AC1: the refund POST leaves the leg unknown; the same process lists it.
func TestLegAttention_UnknownRefundListedLive_7691(t *testing.T) {
	rig, _, _, _ := openRig(t)
	rig.attentionRoutes(t)
	key := rig.refundLegs(t, data.LegUnknown)[0].RequestID
	rec := rig.attnGET(t, "/ui/settings/payment-attention")
	body := bodyText(rec)
	if rec.Code != http.StatusOK || !strings.Contains(body, enText(t, "pay.attention.explain.refund_not_confirmed")) || !strings.Contains(body, key) {
		t.Fatalf("card = %d %s, want the unknown refund leg listed with its own explanation", rec.Code, rec.Body.String())
	}
}

// AC2: Resolve settles it in one step and a different refund then goes through.
func TestLegAttention_ResolveUnknownRefund_UnblocksSale_7691(t *testing.T) {
	rig, receipt, ids, _ := openRig(t)
	rig.attentionRoutes(t)
	key := rig.refundLegs(t, data.LegUnknown)[0].RequestID

	// Before: another refund of the sale is refused.
	if rec := rig.postRefundForm(t, receipt, "att-B", 1, ids[1], "demopay"); rec.Code != http.StatusConflict ||
		!strings.Contains(bodyText(rec), enText(t, "refund.error.other_refund_unsettled")) {
		t.Fatalf("refund B = %d %s, want 409 other_refund_unsettled", rec.Code, rec.Body.String())
	}
	calls := len(rig.refunds())

	// No PIN: the elevation prompt; nothing written.
	if rec := rig.attnResolve(t, key, ""); rec.Header().Get("X-UT-Response") != "elevation-prompt" ||
		!strings.Contains(bodyText(rec), strings.Split(enText(t, "pay.attention.refund_unconfirmed.summary"), "%s")[0]) {
		t.Fatalf("no-PIN resolve = %d %s, want the elevation prompt with the refund summary", rec.Code, rec.Body.String())
	}
	wantChain(t, rig.chainOf(t, key), "asked/", "unknown/")

	rec := rig.attnResolve(t, key, dataAPITestManagerPIN)
	if rec.Code != http.StatusOK || !strings.Contains(bodyText(rec), enText(t, "pay.attention.resolved")) {
		t.Fatalf("resolve = %d %s", rec.Code, rec.Body.String())
	}
	wantChain(t, rig.chainOf(t, key), "asked/", "unknown/", "warned/"+data.LegReasonRefundUnknown, "resolved/"+data.LegReasonManagerResolved)
	if len(rig.refunds()) != calls {
		t.Fatalf("provider calls = %d, want %d: Resolve sends nothing", len(rig.refunds()), calls)
	}
	if n := rig.attnGET(t, "/ui/settings/payment-attention").Body.Len(); n != 0 {
		t.Fatalf("card still renders %d bytes after Resolve", n)
	}
	var payload string
	if err := rig.dp.Db.QueryRow(`SELECT data_json FROM audit_log WHERE action = 'payment_leg_resolve'`).Scan(&payload); err != nil {
		t.Fatalf("no payment_leg_resolve audit: %v", err)
	}
	var p map[string]any
	_ = json.Unmarshal([]byte(payload), &p)
	if p["prior_state"] != data.LegUnknown {
		t.Fatalf("audit prior_state = %v, want unknown", p["prior_state"])
	}

	// After: a different refund goes through, one provider call.
	refundErrOverrides.Delete(rig.dp.Db)
	if rec := rig.postRefundForm(t, receipt, "att-B", 1, ids[1], "demopay"); rec.Code >= 400 {
		t.Fatalf("refund B after resolve = %d %s, want it to go through", rec.Code, rec.Body.String())
	}
	rig.dp.WaitForAsyncWork()
	if n := len(rig.refunds()); n != calls+1 {
		t.Fatalf("provider calls = %d, want %d", n, calls+1)
	}
}

// AC3: a refund request of that sale is running (its lock is held): Resolve
// never waits and never writes.
func TestLegAttention_ResolveRefusedWhileSaleRefundRunning_7691(t *testing.T) {
	rig, _, _, _ := openRig(t)
	rig.attentionRoutes(t)
	key := rig.refundLegs(t, data.LegUnknown)[0].RequestID
	sale, _ := data.RefundLegOriginalSale(key)
	unlock, err := refundSaleLocks.lock(context.Background(), sale)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	rec := rig.attnResolve(t, key, dataAPITestManagerPIN)
	if rec.Code != http.StatusConflict || !strings.Contains(bodyText(rec), enText(t, "pay.attention.in_progress")) {
		t.Fatalf("resolve = %d %s, want 409 in_progress", rec.Code, rec.Body.String())
	}
	wantChain(t, rig.chainOf(t, key), "asked/", "unknown/")
	if n := rig.count(t, `SELECT COUNT(*) FROM audit_log WHERE action = 'payment_leg_resolve'`); n != 0 {
		t.Fatalf("audit rows = %d, want 0", n)
	}
}

// AC4: a same-key re-ask moved the leg to asked before Resolve looked.
func TestLegAttention_ResolveRefusedAfterReask_7691(t *testing.T) {
	rig, _, _, _ := openRig(t)
	rig.attentionRoutes(t)
	cur := rig.refundLegs(t, data.LegUnknown)[0]
	if _, err := data.NewPaymentLegJournalRepo(rig.dp.Db).AskLeg(context.Background(), cur); err != nil {
		t.Fatal(err)
	}
	rec := rig.attnResolve(t, cur.RequestID, dataAPITestManagerPIN)
	if rec.Code != http.StatusConflict || !strings.Contains(bodyText(rec), enText(t, "pay.attention.not_resolvable")) {
		t.Fatalf("resolve = %d %s, want 409 not_resolvable", rec.Code, rec.Body.String())
	}
	wantChain(t, rig.chainOf(t, cur.RequestID), "asked/", "unknown/", "asked/")
	if got := rig.attnGET(t, "/ui/settings/payment-attention").Body.Len(); got != 0 {
		t.Fatalf("an asked refund leg is listed (%d bytes)", got)
	}
}

// AC5: a sale-side unknown leg stays out; the JSON list carries the refund one.
func TestLegAttention_SaleSideUnknownNotListed_JSONListsRefund_7691(t *testing.T) {
	rig, _, _, _ := openRig(t)
	rig.attentionRoutes(t)
	repo := data.NewPaymentLegJournalRepo(rig.dp.Db)
	for _, s := range []string{data.LegAsked, data.LegUnknown} {
		if err := repo.Append(context.Background(), data.LegEntry{RequestID: "sale-side-1", State: s, MethodID: "demopay", AmountMinor: 120, Currency: "GBP"}); err != nil {
			t.Fatal(err)
		}
	}
	key := rig.refundLegs(t, data.LegUnknown)[0].RequestID
	if body := rig.attnGET(t, "/ui/settings/payment-attention").Body.String(); strings.Contains(body, "sale-side-1") || !strings.Contains(body, key) {
		t.Fatalf("card must list the refund leg only: %s", body)
	}
	rec := rig.attnGET(t, "/api/pay/attempts/attention")
	var out legAttnJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("json list = %d %s (%v)", rec.Code, rec.Body.String(), err)
	}
	if out.Data.LegsCount != 1 || out.Data.Legs[0]["request_id"] != key || out.Data.Legs[0]["state"] != data.LegUnknown {
		t.Fatalf("legs = %v, want exactly the refund leg with state unknown", out.Data.Legs)
	}
	// Resolve of the sale-side leg is refused too.
	if rec := rig.attnResolve(t, "sale-side-1", dataAPITestManagerPIN); rec.Code != http.StatusConflict {
		t.Fatalf("resolve sale-side unknown = %d, want 409", rec.Code)
	}
}
