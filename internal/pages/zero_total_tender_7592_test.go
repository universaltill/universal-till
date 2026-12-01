package pages

import (
	"net/http"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#7592 (SALE-1): a basket that comes to 0.00 (a fully discounted
// sale, a free item) can be completed with no payment, behind the dark flag
// pos.zero_total_completes, on a main/standalone till only. ABC is 1.00 at
// 20%.

func zeroTotalSetup(t *testing.T, flag string, inclusive bool, sku string, discount int64) (*http.ServeMux, *common.Deps) {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPOSTestDeps(t)
	if flag != "" {
		if err := dp.Settings.Set(t.Context(), "pos.zero_total_completes", flag); err != nil {
			t.Fatal(err)
		}
	}
	dp.UpdateState(func(s *common.RuntimeState) { s.TaxInclusive = inclusive })
	if _, err := dp.Engine.Scan(sku); err != nil {
		t.Fatalf("seed scan: %v", err)
	}
	if discount > 0 {
		dp.Engine.SetDiscount(money.FromMinor(discount))
	}
	return mux, dp
}

func zeroTotalCount(t *testing.T, dp *common.Deps, q string, args ...any) int {
	t.Helper()
	var n int
	if err := dp.Db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func TestTender_ZeroTotal_FlagOn_CompletesWithNoPayment(t *testing.T) {
	mux, dp := zeroTotalSetup(t, "true", true, "ABC", 100)
	rec := posPostForm(mux, "/api/pos/tender", "method=cash&amount=0")
	if rec.Code != http.StatusOK {
		t.Fatalf("tender: %d %s", rec.Code, rec.Body.String())
	}
	if n := zeroTotalCount(t, dp, `SELECT COUNT(*) FROM sales`); n != 1 {
		t.Fatalf("sales = %d, want 1", n)
	}
	var sub, disc, tax, total int64
	var tender string
	var inc *int64
	if err := dp.Db.QueryRow(`SELECT subtotal, discount_total, tax_total, total, tender_type, tax_inclusive FROM sales`).Scan(&sub, &disc, &tax, &total, &tender, &inc); err != nil {
		t.Fatal(err)
	}
	if sub != 100 || disc != 100 || tax != 0 || total != 0 || tender != "unknown" || inc == nil || *inc != 1 {
		t.Fatalf("sale = sub %d disc %d tax %d total %d tender %q inclusive %v", sub, disc, tax, total, tender, inc)
	}
	if n := zeroTotalCount(t, dp, `SELECT COUNT(*) FROM payments`); n != 0 {
		t.Fatalf("payments = %d, want 0", n)
	}
	if n := zeroTotalCount(t, dp, `SELECT COUNT(*) FROM stock_movements WHERE item_id = 'itm1' AND quantity = -1`); n != 1 {
		t.Fatalf("stock movements = %d, want 1", n)
	}
	if b := dp.Engine.Basket(); len(b.Lines) != 0 {
		t.Fatalf("basket not reset: %d lines", len(b.Lines))
	}
}

func TestTender_ZeroTotal_FlagOff_Unchanged(t *testing.T) {
	for _, flag := range []string{"", "1", "TRUE", "on", "false"} {
		t.Run("flag="+flag, func(t *testing.T) {
			mux, dp := zeroTotalSetup(t, flag, true, "ABC", 100)
			posPostForm(mux, "/api/pos/tender", "method=cash&amount=0")
			if n := zeroTotalCount(t, dp, `SELECT COUNT(*) FROM sales`); n != 0 {
				t.Fatalf("sales = %d, want 0 (refused as today)", n)
			}
		})
	}
	// An ordinary 1.00 basket is untouched by the flag: one cash payment.
	mux, dp := zeroTotalSetup(t, "true", true, "ABC", 0)
	if rec := posPostForm(mux, "/api/pos/tender", "method=cash&amount=0"); rec.Code != http.StatusOK {
		t.Fatalf("tender: %d %s", rec.Code, rec.Body.String())
	}
	var amt int64
	if err := dp.Db.QueryRow(`SELECT amount FROM payments`).Scan(&amt); err != nil || amt != 100 {
		t.Fatalf("payment amount = %d err %v, want 100", amt, err)
	}
}

func TestTender_ZeroTotal_FlagOn_AdditionalTillStillRefuses(t *testing.T) {
	mux, dp := zeroTotalSetup(t, "true", true, "ABC", 100)
	if err := dp.Settings.Set(t.Context(), "sync.primary_url", "http://main.local:8080"); err != nil {
		t.Fatal(err)
	}
	posPostForm(mux, "/api/pos/tender", "method=cash&amount=0")
	if n := zeroTotalCount(t, dp, `SELECT COUNT(*) FROM sales`); n != 0 {
		t.Fatalf("sales = %d, want 0 on an additional till", n)
	}
}

func TestTender_ZeroTotal_FlagOn_ZeroPricedItemExclusive(t *testing.T) {
	mux, dp := zeroTotalSetup(t, "true", false, "FREE", 0)
	rec := posPostForm(mux, "/api/pos/tender", "method=cash&amount=0")
	if rec.Code != http.StatusOK {
		t.Fatalf("tender: %d %s", rec.Code, rec.Body.String())
	}
	var total int64
	var inc *int64
	if err := dp.Db.QueryRow(`SELECT total, tax_inclusive FROM sales`).Scan(&total, &inc); err != nil {
		t.Fatalf("sale not recorded: %v", err)
	}
	if total != 0 || inc == nil || *inc != 0 {
		t.Fatalf("total %d inclusive %v, want 0 / 0", total, inc)
	}
}

func TestTender_ZeroTotal_FlagOn_TaxCarryingZeroRefused(t *testing.T) {
	mux, dp := zeroTotalSetup(t, "true", false, "ABC", 5000)
	rec := posPostForm(mux, "/api/pos/tender", "method=cash&amount=0")
	if n := zeroTotalCount(t, dp, `SELECT COUNT(*) FROM sales`); n != 0 {
		t.Fatalf("sales = %d, want 0 (tax-carrying zero total)", n)
	}
	if !strings.Contains(rec.Body.String(), "still carries VAT") {
		t.Fatalf("expected the zero_total_with_tax toast, got %d %s", rec.Code, rec.Body.String())
	}
	if len(dp.Engine.Basket().Lines) != 1 {
		t.Fatal("basket must be kept")
	}
}

func TestTender_ZeroTotal_FlagOn_TipRefused(t *testing.T) {
	mux, dp := zeroTotalSetup(t, "true", true, "ABC", 100)
	if err := dp.Settings.Set(t.Context(), common.KeyTipsEnabled, "1"); err != nil {
		t.Fatal(err)
	}
	rec := posPostForm(mux, "/api/pos/tender", "method=cash&amount=0&tip=50")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if n := zeroTotalCount(t, dp, `SELECT COUNT(*) FROM sales`); n != 0 {
		t.Fatalf("sales = %d, want 0", n)
	}
}
