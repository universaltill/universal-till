package pages

import (
	"net/http"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8141: the refund leg key includes the picked per-line quantities, so
// another line choice at an equal total is a new refund (ADR-0136 D9.8), not a
// re-ask of the open one.

func TestRefund_EqualTotalDifferentLinesWhileUnknown_Refused_8141(t *testing.T) {
	rig, receipt, _ := openTwoLine(t, "") // asked for line 1 (DEF), left unknown
	rows := rig.journalRows(t)
	hooks := len(rig.refunds())
	rec := rig.postRefundValues(t, refundForm(receipt, "att-A", "demopay", "", "1", "0")) // line 0, same total
	if rec.Code != http.StatusConflict || !strings.Contains(bodyText(rec), enText(t, "refund.error.other_refund_open")) {
		t.Fatalf("other lines at an equal total = %d %s, want 409 other_refund_open", rec.Code, rec.Body.String())
	}
	rig.dp.WaitForAsyncWork()
	if got := len(rig.refunds()); got != hooks {
		t.Fatalf("provider hook calls = %d, want %d (the provider must not be asked again)", got, hooks)
	}
	if got := rig.journalRows(t); got != rows {
		t.Fatalf("journal rows = %d, want %d (no row for the other lines)", got, rows)
	}
	if n := rig.count(t, `SELECT COUNT(DISTINCT request_id) FROM payment_leg_journal WHERE request_id LIKE 'refund:%'`); n != 1 {
		t.Fatalf("journal keys = %d, want 1", n)
	}
	if n := rig.count(t, `SELECT COUNT(*) FROM sales WHERE sale_type='return'`); n != 0 {
		t.Fatalf("return sales = %d, want 0", n)
	}
	if l := rig.refundLegs(t, data.LegUnknown); len(l) != 1 {
		t.Fatalf("unknown legs = %+v, want the one still open", l)
	}
}

func TestRefund_SameLinesAnySpellingReasksSameKey_8141(t *testing.T) {
	spellings := map[string][2]string{"spaces": {" 0 ", " 1 "}, "empty_zero": {"", "1"}, "plain": {"0", "1"}}
	for name, q := range spellings {
		t.Run(name, func(t *testing.T) {
			rig, receipt, _ := openTwoLine(t, "")
			refundErrOverrides.Delete(rig.dp.Db)
			rec := rig.postRefundValues(t, refundForm(receipt, "att-A", "demopay", "", q[0], q[1]))
			if rec.Code >= 400 {
				t.Fatalf("same lines spelled %q = %d %s, want a re-ask", q, rec.Code, rec.Body.String())
			}
			rig.dp.WaitForAsyncWork()
			if n := rig.count(t, `SELECT COUNT(DISTINCT request_id) FROM payment_leg_journal WHERE request_id LIKE 'refund:%'`); n != 1 {
				t.Fatalf("journal keys = %d, want 1", n)
			}
		})
	}
}

func TestRefund_LinesChangeAfterSettledGoesThrough_8141(t *testing.T) {
	rig, receipt, _ := prefillRig(t)
	if rec := rig.postRefundValues(t, refundForm(receipt, "att-A", "demopay", "", "0", "1")); rec.Code >= 400 {
		t.Fatalf("first refund = %d %s", rec.Code, rec.Body.String())
	}
	rig.dp.WaitForAsyncWork()
	if rec := rig.postRefundValues(t, refundForm(receipt, "att-B", "demopay", "", "1", "0")); rec.Code >= 400 {
		t.Fatalf("other lines after a settled refund = %d %s, want it to go through", rec.Code, rec.Body.String())
	}
}

func TestRefundRequestID_QuantitiesAreInTheKey_8141(t *testing.T) {
	payload := map[string]any{"method": "demopay", "amount": int64(12000), "currency": "EUR"}
	ret := map[string]float64{}
	key := func(lines map[string]float64) string {
		t.Helper()
		k, err := refundRequestID("att", payload, ret, lines)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	if key(map[string]float64{"a": 1}) != key(map[string]float64{"a": 1.0}) || key(nil) != key(map[string]float64{}) {
		t.Fatal("equal quantities must give the same key")
	}
	if key(map[string]float64{"a": 1}) == key(map[string]float64{"a": 2}) {
		t.Fatal("1 vs 2 on one line must differ")
	}
	if key(map[string]float64{"a": 1}) == key(map[string]float64{"b": 1}) {
		t.Fatal("a unit moved between lines at an equal total must differ")
	}
	if key(map[string]float64{"a": 0.333, "b": 2.5}) != key(map[string]float64{"b": 2.5, "a": 0.333}) {
		t.Fatal("fractions must be stable")
	}
}
