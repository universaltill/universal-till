package pages

import (
	"fmt"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/money"
)

// Contract 1.27.0: the till keeps the signatures of every signed receipt that
// is not a sale, as the provider sent them.
func TestOtherReceipts_AreKept(t *testing.T) {
	e := newRecordEnv(t)
	e.connect(t, cnAccountID, fiscal.CloudEnvSandbox)
	receipt := func(ref, kind, data string) string {
		return fmt.Sprintf(`{"receipt_ref":%q,"kind":%q,"receipt_no":"ft7#9","queue_id":"q-1","signed_at":"2026-06-15T10:00:00Z","signatures":[{"format":3,"type":7,"caption":"QR","data":%q}]}`, ref, kind, data)
	}
	rows := func() (out []string) {
		t.Helper()
		rs, err := e.dp.Db.Query(`SELECT receipt_ref||' '||kind||' '||provider||' '||environment||' '||receipt_no||' '||queue_id||' '||signed_at||' '||signatures_json FROM fiscal_other_receipts ORDER BY receipt_ref`)
		if err != nil {
			t.Fatal(err)
		}
		defer rs.Close()
		for rs.Next() {
			var s string
			if err := rs.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		return out
	}
	long := strings.Repeat("x", 9000) // longer than the old limit of an answer
	e.answer = `{"status":"recorded","receipts":[` + receipt("m-1", "cash_movement", long) + `]}`
	recordFiscalCashMovement(t.Context(), e.dp, "m-1", "skim", money.FromMinor(-1250), 0)
	if e.audited(t, "fiscal_cash_movement_recorded") != 1 {
		t.Error("a long answer counts as no answer")
	}
	// The same receipt again changes nothing: the first copy stays.
	e.answer = `{"status":"recorded","receipts":[` + receipt("m-1", "cash_movement", "other") + `]}`
	recordFiscalCashMovement(t.Context(), e.dp, "m-1", "skim", money.FromMinor(-1250), 0)
	e.status = `{"status":"ok","environments":["sandbox"],"queue_state":"ready","receipts":[` + receipt("init-1", "start", "a") + `,` + receipt("zero-1", "check", "b") + `]}`
	e.test(t)
	acc, _ := signingAccount(t.Context(), e.dp)
	tail := " " + acc.Provider + ` sandbox ft7#9 q-1 2026-06-15T10:00:00Z [{"format":3,"type":7,"caption":"QR","data":"`
	want := []string{"init-1 start" + tail + `a"}]`, "m-1 cash_movement" + tail + long + `"}]`, "zero-1 check" + tail + `b"}]`}
	if got := rows(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("%d rows: %.300v", len(got), got)
	}
	// Nonsense from an add-on is not kept, and the answer still counts.
	e.answer = `{"status":"recorded","receipts":[{"receipt_ref":"","kind":"day_close"},{"receipt_ref":"x","kind":"sale"}]}`
	recordFiscalCashMovement(t.Context(), e.dp, "m-3", "skim", money.FromMinor(-1), 0)
	if got := rows(); len(got) != 3 || e.audited(t, "fiscal_cash_movement_recorded") != 3 {
		t.Errorf("%d rows, %d recorded", len(got), e.audited(t, "fiscal_cash_movement_recorded"))
	}
	// The same reference from the other environment is another receipt.
	if err := data.NewPOSRepo(e.dp.Db).KeepFiscalOtherReceipt(t.Context(), data.FiscalOtherReceipt{Ref: "m-1", Kind: "cash_movement", Provider: acc.Provider, Environment: fiscal.CloudEnvProduction, Signatures: "[]"}); err != nil {
		t.Fatal(err)
	}
	if got := rows(); len(got) != 4 {
		t.Errorf("%d rows, want the production receipt too", len(got))
	}
}
