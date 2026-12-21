package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#7846: a refund_attempt_id that already became a recorded return is
// refused (409) before the guard state, the leg journal, the provider and the
// fiscal signer. Sale "ABC" x3 = 360; qty_0=1 refunds 120.

const alreadyRefundedKey = "refund.error.already_refunded"

func (r *refCardRig) postRefundQtyAttempt(t *testing.T, receipt, attemptID string, qty int) *httptest.ResponseRecorder {
	t.Helper()
	return r.postRefundForm(t, receipt, attemptID, qty, "", "demopay")
}

func assertAlreadyRefunded(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusConflict || !strings.Contains(bodyText(rec), enText(t, alreadyRefundedKey)) {
		t.Fatalf("resubmit = %d %s, want 409 already_refunded", rec.Code, rec.Body.String())
	}
	if h := rec.Header().Get("X-UT-Refund-Refresh"); h != "already_refunded" {
		t.Errorf("X-UT-Refund-Refresh = %q, want already_refunded", h)
	}
}

func scanOrFatal(t *testing.T, rig *refCardRig, q string, dst any) {
	t.Helper()
	if err := rig.dp.Db.QueryRow(q).Scan(dst); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// The backstop branch: another writer commits the same attempt between the
// pre-check and CompleteSale (here: from the fiscal-sign hook). Cash answers
// 409 already_refunded and records no return; a hooked method, whose money
// already went back, reports refunded_not_recorded instead.
func TestRefund_BackstopAttemptCommittedAfterPreCheck(t *testing.T) {
	for _, method := range []string{"cash", "demopay"} {
		t.Run(method, func(t *testing.T) {
			rig := newDemoRig(t)
			sellThree(t, rig)
			receipt := rig.receiptNo(t, 1)
			var origID string
			scanOrFatal(t, rig, `SELECT id FROM sales WHERE sale_type<>'return' ORDER BY rowid LIMIT 1`, &origID)
			refundBeforeFiscalSignHook = func() {
				rig.exec(t, fmt.Sprintf(`INSERT INTO refund_attempts (original_sale_id, refund_attempt_id, return_sale_id) VALUES ('%s', 'att-race', 'other-return')`, origID))
			}
			t.Cleanup(func() { refundBeforeFiscalSignHook = nil })
			rec := rig.postRefundForm(t, receipt, "att-race", 1, "", method)
			if n := rig.count(t, `SELECT COUNT(*) FROM sales WHERE sale_type='return'`); n != 0 {
				t.Errorf("return sales = %d, want 0 (rolled back)", n)
			}
			if method == "cash" {
				assertAlreadyRefunded(t, rec)
				return
			}
			if rec.Code != http.StatusInternalServerError || !strings.Contains(bodyText(rec), enText(t, "refund.error.refunded_not_recorded")) {
				t.Fatalf("hooked = %d %s, want 500 refunded_not_recorded", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestRefund_CashResubmitCommittedAttempt_409(t *testing.T) {
	rig := newDemoRig(t)
	sellThree(t, rig)
	receipt := rig.receiptNo(t, 1)
	// demopay has a refund subscriber; "cash" has none, so this is the
	// no-provider path.
	post := func(qty int) *httptest.ResponseRecorder {
		return rig.postRefundForm(t, receipt, "att-cash", qty, "", "cash")
	}
	if rec := post(1); rec.Code != 200 {
		t.Fatalf("first = %d %s", rec.Code, rec.Body.String())
	}
	var qtyBefore, stockBefore float64
	scanOrFatal(t, rig, `SELECT COALESCE(SUM(quantity),0) FROM sale_lines WHERE sale_id IN (SELECT id FROM sales WHERE sale_type='return')`, &qtyBefore)
	scanOrFatal(t, rig, `SELECT COALESCE(SUM(quantity),0) FROM stock_movements`, &stockBefore)
	assertAlreadyRefunded(t, post(1))
	if n := rig.count(t, `SELECT COUNT(*) FROM sales WHERE sale_type='return'`); n != 1 {
		t.Errorf("return sales = %d, want 1", n)
	}
	var qtyAfter, stockAfter float64
	scanOrFatal(t, rig, `SELECT COALESCE(SUM(quantity),0) FROM sale_lines WHERE sale_id IN (SELECT id FROM sales WHERE sale_type='return')`, &qtyAfter)
	scanOrFatal(t, rig, `SELECT COALESCE(SUM(quantity),0) FROM stock_movements`, &stockAfter)
	if qtyAfter != qtyBefore || stockAfter != stockBefore {
		t.Errorf("returned qty %v->%v, stock %v->%v; want unchanged", qtyBefore, qtyAfter, stockBefore, stockAfter)
	}
	if n := rig.count(t, `SELECT COUNT(*) FROM refund_attempts`); n != 1 {
		t.Errorf("refund_attempts rows = %d, want 1", n)
	}
}

func TestRefund_HookedResubmitCommittedAttempt_NoProviderNoFiscal(t *testing.T) {
	rig := newDemoRig(t)
	sellThree(t, rig)
	receipt := rig.receiptNo(t, 1)
	if rec := rig.postRefundQtyAttempt(t, receipt, "att-h", 1); rec.Code != 200 {
		t.Fatalf("first = %d %s", rec.Code, rec.Body.String())
	}
	journalBefore := rig.journalRows(t)
	signs := 0
	refundBeforeFiscalSignHook = func() { signs++ }
	t.Cleanup(func() { refundBeforeFiscalSignHook = nil })

	assertAlreadyRefunded(t, rig.postRefundQtyAttempt(t, receipt, "att-h", 1))
	if n := len(rig.refunds()); n != 1 {
		t.Errorf("provider refund calls = %d, want 1", n)
	}
	if n := rig.journalRows(t); n != journalBefore {
		t.Errorf("journal rows %d -> %d, want unchanged", journalBefore, n)
	}
	if signs != 0 {
		t.Errorf("fiscal sign hook ran %d times for the refused request", signs)
	}
	if n := rig.count(t, `SELECT COUNT(*) FROM sales WHERE sale_type='return'`); n != 1 {
		t.Errorf("return sales = %d, want 1", n)
	}
}

func TestRefund_DifferentAttemptSameSale_Refunds(t *testing.T) {
	rig := newDemoRig(t)
	sellThree(t, rig)
	receipt := rig.receiptNo(t, 1)
	for _, id := range []string{"att-1", "att-2"} {
		if rec := rig.postRefundQtyAttempt(t, receipt, id, 1); rec.Code != 200 {
			t.Fatalf("%s = %d %s", id, rec.Code, rec.Body.String())
		}
	}
	if n := rig.count(t, `SELECT COUNT(*) FROM refund_attempts`); n != 2 {
		t.Errorf("refund_attempts rows = %d, want 2", n)
	}
}

func TestRefund_SameAttemptOtherSale_NotRefused(t *testing.T) {
	rig := newDemoRig(t)
	sellThree(t, rig)
	rig.sell(t, `[{"method":"demopay","amount":120}]`)
	for n := 1; n <= 2; n++ {
		if rec := rig.postRefundQtyAttempt(t, rig.receiptNo(t, n), "att-same", 1); rec.Code != 200 {
			t.Fatalf("sale %d = %d %s", n, rec.Code, rec.Body.String())
		}
	}
}

func TestRefund_DeclinedAttemptRetry_NotRefused(t *testing.T) {
	rig := newDemoRig(t)
	sellThree(t, rig)
	receipt := rig.receiptNo(t, 1)
	rig.setRefundError(&plugins.HandlerExitError{Code: 2, Stdout: []byte(`{"decline_code":"card_declined"}`)})
	if rec := rig.postRefundQtyAttempt(t, receipt, "att-d", 1); rec.Code != http.StatusPaymentRequired {
		t.Fatalf("decline = %d %s", rec.Code, rec.Body.String())
	}
	if n := rig.count(t, `SELECT COUNT(*) FROM refund_attempts`); n != 0 {
		t.Fatalf("declined attempt left %d rows", n)
	}
	refundErrOverrides.Delete(rig.dp.Db)
	if rec := rig.postRefundQtyAttempt(t, receipt, "att-d", 1); rec.Code != 200 {
		t.Fatalf("retry = %d %s", rec.Code, rec.Body.String())
	}
}

func TestRefund_NoOrInvalidAttemptID_Unchanged(t *testing.T) {
	rig := newDemoRig(t)
	// Four units, so the same id-less form can be resubmitted twice.
	for i := 0; i < 3; i++ {
		if _, err := rig.dp.Engine.Scan("ABC"); err != nil {
			t.Fatal(err)
		}
	}
	rig.sell(t, `[{"method":"demopay","amount":480}]`)
	receipt := rig.receiptNo(t, 1)
	long := strings.Repeat("x", 200)
	for _, id := range []string{"", "", long, long} {
		if rec := rig.postRefundQtyAttempt(t, receipt, id, 1); rec.Code != 200 {
			t.Fatalf("id %q = %d %s", id, rec.Code, rec.Body.String())
		}
	}
	if n := rig.count(t, `SELECT COUNT(*) FROM refund_attempts`); n != 0 {
		t.Errorf("refund_attempts rows = %d, want 0 for absent/invalid ids", n)
	}
}

func TestRefund_CommittedLookupError_FailsClosed500(t *testing.T) {
	rig := newDemoRig(t)
	sellThree(t, rig)
	receipt := rig.receiptNo(t, 1)
	rig.exec(t, `ALTER TABLE refund_attempts RENAME TO refund_attempts_gone`)
	rec := rig.postRefundQtyAttempt(t, receipt, "att-x", 1)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("= %d %s, want 500", rec.Code, rec.Body.String())
	}
	if n := len(rig.refunds()); n != 0 {
		t.Errorf("provider called %d times", n)
	}
	if n := rig.count(t, `SELECT COUNT(*) FROM sales WHERE sale_type='return'`); n != 0 {
		t.Errorf("return sales = %d, want 0", n)
	}
}

func TestRefund_AttemptRowRolledBackWithReturn(t *testing.T) {
	rig := newDemoRig(t)
	sellThree(t, rig)
	receipt := rig.receiptNo(t, 1)
	rig.exec(t, failReturnInsert)
	// cash: no provider, so the failure is CompleteSale's own.
	if rec := rig.postRefundForm(t, receipt, "att-r", 1, "", "cash"); rec.Code < 400 {
		t.Fatalf("forced failure = %d", rec.Code)
	}
	if n := rig.count(t, `SELECT COUNT(*) FROM refund_attempts`); n != 0 {
		t.Fatalf("rolled-back return left %d attempt rows", n)
	}
	rig.exec(t, `DROP TRIGGER fail_return`)
	if rec := rig.postRefundForm(t, receipt, "att-r", 1, "", "cash"); rec.Code != 200 {
		t.Fatalf("retry = %d %s", rec.Code, rec.Body.String())
	}
}

func TestRefundPage_NoticeAlreadyRefunded(t *testing.T) {
	rig := newDemoRig(t)
	sellThree(t, rig)
	receipt := rig.receiptNo(t, 1)
	get := func(q string) string {
		req := httptest.NewRequest(http.MethodGet, "/refund/"+url.PathEscape(receipt)+q, nil)
		rec := httptest.NewRecorder()
		rig.mux.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("GET = %d", rec.Code)
		}
		return bodyText(rec)
	}
	msg := enText(t, alreadyRefundedKey)
	if body := get(""); strings.Contains(body, msg) {
		t.Error("message shown without notice")
	}
	if body := get("?notice=already_refunded"); !strings.Contains(body, msg) {
		t.Error("notice=already_refunded did not render the message")
	}
	if body := get("?notice=%3Cscript%3Ealert(1)%3C/script%3E"); strings.Contains(body, "alert(1)") || strings.Contains(body, msg) {
		t.Error("unknown notice was reflected or rendered")
	}
}

// ut-docs#7021 (review): the backstop branch runs after the fiscal ask, so a
// signer may have signed a return that rolled back: its answer is kept as a
// "signed, no sale" row, never left asked.
func TestRefund_BackstopAttemptCommitted_KeepsSignedNoSale(t *testing.T) {
	rig := newDemoRig(t)
	sellThree(t, rig)
	receipt := rig.receiptNo(t, 1)
	var origID, saleID string
	scanOrFatal(t, rig, `SELECT id FROM sales WHERE sale_type<>'return' ORDER BY rowid LIMIT 1`, &origID)
	subscribeFiscalSignHandler(t, rig.dp, "com.test.fiscal-sign-7021-backstop", func(_ context.Context, ev plugins.Event) (json.RawMessage, error) {
		var p fiscalSignAskPayload
		_ = json.Unmarshal(ev.Payload, &p)
		saleID = p.SaleID
		return json.RawMessage(signedAnswer), nil
	})
	refundBeforeFiscalSignHook = func() {
		rig.exec(t, fmt.Sprintf(`INSERT INTO refund_attempts (original_sale_id, refund_attempt_id, return_sale_id) VALUES ('%s', 'att-race-fs', 'other-return')`, origID))
	}
	t.Cleanup(func() { refundBeforeFiscalSignHook = nil })
	assertAlreadyRefunded(t, rig.postRefundForm(t, receipt, "att-race-fs", 1, "", "cash"))
	if saleID == "" {
		t.Fatal("signer never asked")
	}
	e, ok, err := data.NewFiscalSignJournalRepo(rig.dp.Db).Get(context.Background(), saleID)
	if err != nil || !ok || e.State != data.FiscalSignSignedNoSale {
		t.Fatalf("journal row = %+v ok=%v err=%v, want signed_no_sale", e, ok, err)
	}
}
