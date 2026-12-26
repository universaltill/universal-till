package pages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// One sale on a Rwandan-franc till, end to end: the price as typed, 18 % tax
// included in the price, the total, cash change, the receipt and the stored
// sale the cloud journal is built from. RWF has no decimals: every amount is
// whole francs and nothing may be divided by 100 on the way.
func TestRWFSale_EndToEnd(t *testing.T) {
	mux, dp := newPOSTestDeps(t)
	defer httpx.SnapshotStateForTests()()
	st := dp.UpdateState(func(s *common.RuntimeState) {
		s.Currency = "RWF"
		s.TaxRateBP = 1800
		s.TaxInclusive = true
	})
	common.InitCurrencyFromState(st)

	// Price entry: "1500" typed into a price field is 1500 minor units.
	cur := httpx.ActiveCurrency()
	price, err := httpx.ParseMoneyMajor("1500", cur.Decimals)
	if err != nil || price != 1500 {
		t.Fatalf("price entry: %d, %v", price, err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO items(id,sku,name,base_price,tax_code_id,is_active) VALUES('itm-rwf','IKAWA','Coffee',?,'tax_std',1)`, price); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO inventory(id,item_id,variant_id,location_id,quantity,updated_at) VALUES('inv-rwf','itm-rwf',NULL,'loc_main',50,datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	dp.Engine = pos.NewServiceWithResolver(pos.Config{TaxRateBasisPoints: 1800, TaxInclusive: true}, stubResolver{
		"IKAWA": {SKU: "IKAWA", Name: "Coffee", Qty: 1, PriceCents: money.FromMinor(price), ItemID: "itm-rwf", TaxRateBP: 1800},
	})
	if _, err := dp.Engine.Scan("IKAWA"); err != nil {
		t.Fatalf("scan: %v", err)
	}

	// Total and tax: 1500 francs including 18 % is 229 francs of tax
	// (1500 x 18 / 118 = 228.8, rounded to the whole franc).
	b := dp.Engine.Basket()
	if b.Total.Minor() != 1500 || b.Tax.Minor() != 229 {
		t.Fatalf("basket total %d tax %d, want 1500 and 229", b.Total.Minor(), b.Tax.Minor())
	}

	// Cash 2000 for 1500: change 500.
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
	if out.Data.Total != 1500 || len(out.Data.Payments) != 1 {
		t.Fatalf("tender answer = %s", rec.Body.String())
	}
	if p := out.Data.Payments[0]; p.Amount != 2000 || p.ChangeGiven != 500 || p.Currency != "RWF" {
		t.Fatalf("payment = %+v, want 2000 RWF with 500 change", p)
	}

	// The stored sale, which the cloud sales journal copies field by field
	// (cloudsync.journalSaleOf): RWF, whole francs.
	detail, found, err := data.NewPOSRepo(dp.Db).GetSaleDetailByID(t.Context(), out.Data.SaleID)
	if err != nil || !found {
		t.Fatalf("sale detail: found %v err %v", found, err)
	}
	if detail.Currency != "RWF" || detail.Total != 1500 || detail.TaxTotal != 229 || detail.Subtotal+detail.TaxTotal != 1500 && detail.Subtotal != 1500 {
		t.Fatalf("stored sale: currency %q subtotal %d tax %d total %d", detail.Currency, detail.Subtotal, detail.TaxTotal, detail.Total)
	}
	if len(detail.Lines) != 1 || len(detail.Payments) != 1 {
		t.Fatalf("stored sale has %d lines and %d payments", len(detail.Lines), len(detail.Payments))
	}

	// Receipt text: a second sale, answered as the receipt the screen shows.
	if _, err := dp.Engine.Scan("IKAWA"); err != nil {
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
	for _, want := range []string{"FRw 1,500", "FRw 2,000", "FRw 500", "FRw 229"} {
		if !strings.Contains(receipt, want) {
			t.Errorf("receipt lacks %q", want)
		}
	}
	for _, wrong := range []string{"15.00", "20.00", "5.00", "2.29", "1,500.00", "£"} {
		if strings.Contains(receipt, wrong) {
			t.Errorf("receipt shows %q: an amount was written with two decimals or another currency", wrong)
		}
	}
	// The printed slip writes the same amounts (Latin digits, printer charset).
	if got := httpx.FormatMoneyPrint(1500, "en-GB", "cp858"); got != "FRw 1,500" {
		t.Errorf("printed total = %q, want %q", got, "FRw 1,500")
	}
}
