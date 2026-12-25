package pages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// kwdTill puts the test till on Kuwaiti dinars (three decimals: 1 dinar is
// 1000 fils) with 5 % tax included in the price, and one item at 1.250.
func kwdTill(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	mux, dp := newPOSTestDeps(t)
	t.Cleanup(httpx.SnapshotStateForTests())
	st := dp.UpdateState(func(s *common.RuntimeState) {
		s.Currency = "KWD"
		s.TaxRateBP = 500
		s.TaxInclusive = true
	})
	common.InitCurrencyFromState(st)
	httpx.InitCurrencyDecimalsInForce("KWD", 3)

	cur := httpx.ActiveCurrency()
	if cur.Decimals != 3 {
		t.Fatalf("KWD in force = %+v, want 3 decimals", cur)
	}
	price, err := httpx.ParseMoneyMajor("1.250", cur.Decimals)
	if err != nil || price != 1250 {
		t.Fatalf("price entry: %d, %v", price, err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO items(id,sku,name,base_price,tax_code_id,is_active) VALUES('itm-kwd','QAHWA','Coffee',?,'tax_std',1)`, price); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO inventory(id,item_id,variant_id,location_id,quantity,updated_at) VALUES('inv-kwd','itm-kwd',NULL,'loc_main',50,datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	dp.Engine = pos.NewServiceWithResolver(pos.Config{TaxRateBasisPoints: 500, TaxInclusive: true}, stubResolver{
		"QAHWA": {SKU: "QAHWA", Name: "Coffee", Qty: 1, PriceCents: money.FromMinor(price), ItemID: "itm-kwd", TaxRateBP: 500},
	})
	if _, err := dp.Engine.Scan("QAHWA"); err != nil {
		t.Fatalf("scan: %v", err)
	}
	return mux, dp
}

// One sale on a Kuwaiti-dinar till, end to end: the price as typed, tax, the
// total, cash change, the stored sale and the receipt. Every amount has three
// decimals and nothing may be divided by 100 on the way.
func TestKWDSale_EndToEnd(t *testing.T) {
	mux, dp := kwdTill(t)

	// 1.250 including 5 % is 0.060 of tax (1250 x 5 / 105 = 59.5, rounded).
	b := dp.Engine.Basket()
	if b.Total.Minor() != 1250 || b.Tax.Minor() != 60 {
		t.Fatalf("basket total %d tax %d, want 1250 and 60", b.Total.Minor(), b.Tax.Minor())
	}

	// Cash 2.000 for 1.250: change 0.750.
	req := httptest.NewRequest(http.MethodPost, "/api/pos/tender",
		strings.NewReader(`{"payments":[{"method":"cash","amount":2000}],"offline":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("tender = %d (%s)", rec.Code, rec.Body.String())
	}
	var out struct {
		Data struct {
			Total    int64 `json:"total"`
			Payments []struct {
				Amount      int64  `json:"amount"`
				Currency    string `json:"currency"`
				ChangeGiven int64  `json:"change_given"`
			} `json:"payments"`
			SaleID string `json:"saleId"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Data.Total != 1250 || len(out.Data.Payments) != 1 {
		t.Fatalf("tender answer = %s", rec.Body.String())
	}
	if p := out.Data.Payments[0]; p.Amount != 2000 || p.ChangeGiven != 750 || p.Currency != "KWD" {
		t.Fatalf("payment = %+v, want 2000 KWD with 750 change", p)
	}
	detail, found, err := data.NewPOSRepo(dp.Db).GetSaleDetailByID(t.Context(), out.Data.SaleID)
	if err != nil || !found {
		t.Fatalf("sale detail: found %v err %v", found, err)
	}
	if detail.Currency != "KWD" || detail.Total != 1250 || detail.TaxTotal != 60 {
		t.Fatalf("stored sale: currency %q subtotal %d tax %d total %d", detail.Currency, detail.Subtotal, detail.TaxTotal, detail.Total)
	}

	// Receipt text: a second sale, answered as the receipt the screen shows.
	if _, err := dp.Engine.Scan("QAHWA"); err != nil {
		t.Fatalf("scan: %v", err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/pos/tender",
		strings.NewReader(`{"payments":[{"method":"cash","amount":2000}],"offline":true}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("tender (receipt) = %d (%s)", rec.Code, rec.Body.String())
	}
	receipt := rec.Body.String()
	for _, want := range []string{"KWD 1.250", "KWD 2.000", "KWD 0.750", "KWD 0.060"} {
		if !strings.Contains(receipt, want) {
			t.Errorf("receipt lacks %q", want)
		}
	}
	for _, wrong := range []string{"12.50", "20.00", "7.50", "0.60", "£"} {
		if strings.Contains(receipt, wrong) {
			t.Errorf("receipt shows %q: an amount was written with two decimals or another currency", wrong)
		}
	}
}

// A payment plugin gets the amount in minor units and may assume 100 to the
// major unit; in a three-decimal currency that is a charge ten times off.
// No plugin can yet say it handles three decimals, so the till refuses the
// tender before any plugin is asked: nothing is charged, the basket is kept,
// and the cashier is told. Cash is not affected.
func TestTender_ThreeDecimalCurrencyNeverReachesAPaymentPlugin(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	defer httpx.SnapshotStateForTests()()
	st := dp.UpdateState(func(s *common.RuntimeState) { s.Currency = "KWD" })
	common.InitCurrencyFromState(st)
	httpx.InitCurrencyDecimalsInForce("KWD", 3)
	_, authorizeIDs := seedCannotSignCardPlugin(t, dp, nil)
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}

	rec := postTender(t, mux, `{"payments":[{"method":"demopay","amount":120}]}`)
	if rec.Code != http.StatusPaymentRequired {
		t.Fatalf("plugin tender in KWD = %d (%.300s), want 402", rec.Code, rec.Body.String())
	}
	if want := httpx.T("en", "pos.toast.payment_plugin_three_decimals"); !strings.Contains(rec.Body.String(), want) || want == "pos.toast.payment_plugin_three_decimals" {
		t.Errorf("refusal text = %q, want %q", rec.Body.String(), want)
	}
	if ids := authorizeIDs(); len(ids) != 0 {
		t.Fatalf("the plugin was asked to authorize %d time(s) in a three-decimal currency", len(ids))
	}
	if b := dp.Engine.Basket(); b.Total.Minor() != 120 {
		t.Errorf("the basket was not kept: total %d", b.Total.Minor())
	}
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 {
		t.Fatalf("sales after the refusal: %d", n)
	}

	// A split with cash first is refused as a whole, before the cash leg.
	rec = postTender(t, mux, `{"payments":[{"method":"cash","amount":20},{"method":"demopay","amount":100}]}`)
	if rec.Code != http.StatusPaymentRequired || len(authorizeIDs()) != 0 {
		t.Fatalf("split tender in KWD = %d, authorizes %d", rec.Code, len(authorizeIDs()))
	}
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 {
		t.Fatalf("sales after the refused split: %d", n)
	}

	// Cash alone completes the sale.
	rec = postTender(t, mux, `{"payments":[{"method":"cash","amount":120}]}`)
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 1 {
		t.Fatalf("cash tender in KWD = %d (%.300s), sales %d", rec.Code, rec.Body.String(), n)
	}
}

// A till that keeps an earlier build's two decimals for the same code is not
// a three-decimal till: the plugin is asked as before.
func TestTender_LegacyTwoDecimalDinarTillStillReachesThePaymentPlugin(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	defer httpx.SnapshotStateForTests()()
	st := dp.UpdateState(func(s *common.RuntimeState) { s.Currency = "KWD" })
	common.InitCurrencyFromState(st)
	httpx.InitCurrencyDecimalsInForce("KWD", 2)
	_, authorizeIDs := seedCannotSignCardPlugin(t, dp, nil)
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTender(t, mux, `{"payments":[{"method":"demopay","amount":120}]}`)
	if len(authorizeIDs()) != 1 || countRows(t, dp, "SELECT COUNT(*) FROM sales") != 1 {
		t.Fatalf("authorizes = %d (tender %d %.300s), want 1 and one sale", len(authorizeIDs()), rec.Code, rec.Body.String())
	}
}

// Settings accepts a three-decimal currency.
func TestSettingsSave_ThreeDecimalCurrency(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	defer httpx.SnapshotStateForTests()()
	for _, code := range []string{"KWD", "BHD", "OMR", "JOD", "TND", "LYD"} {
		rec := postForm(mux, "/api/settings/save", url.Values{"currency": {code}}, &mgrUser)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("currency=%s = %d (%s), want 204", code, rec.Code, rec.Body.String())
		}
		if got := d.CurrentState().Currency; got != code {
			t.Fatalf("currency = %q, want %s", got, code)
		}
		if c := httpx.ActiveCurrency(); c.Code != code || c.Decimals != 3 {
			t.Fatalf("%s in force = %+v, want 3 decimals", code, c)
		}
	}
}
