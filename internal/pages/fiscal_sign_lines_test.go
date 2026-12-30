package pages

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pos"
)

func signLinesInput(inclusive bool) *pos.SaleInput {
	return &pos.SaleInput{
		SaleID: "s-1", Currency: "EUR", TaxInclusive: inclusive,
		SaleDiscount: money.FromMinor(100),
		Charges:      []pos.ChargeInput{{Key: pos.ServiceChargeKey, Amount: money.FromMinor(120)}},
		VoucherIssues: []pos.VoucherIssueInput{
			{Purpose: data.VoucherPurposeSingle, Amount: money.FromMinor(1000), VATRateBasisPoints: 1900},
			{Purpose: data.VoucherPurposeMulti, Amount: money.FromMinor(2500)},
		},
		Lines: []pos.SaleLineInput{
			{SKU: "CAP-1", Barcode: "4006381333931", Name: "Cappuccino", Qty: 2, UnitPrice: money.FromMinor(480), LineDiscount: money.FromMinor(60), TaxRateBasisPoints: 1900, StaffID: "st-1", StaffName: "Somebody"},
			{Name: "Cheese", Qty: 0.345, UnitPrice: money.FromMinor(1199), TaxRateBasisPoints: 700},
			{SKU: "CAP-1", Name: "Cappuccino", Qty: 1, UnitPrice: money.FromMinor(480), TaxRateBasisPoints: 700, OrderType: pos.OrderTypeTakeaway},
		},
	}
}

// ut-docs#8926: the signer gets each article line with the rate stored on it,
// and nothing about people.
func TestFiscalSignPayload_ArticleLines(t *testing.T) {
	p := buildFiscalSignPayload(signLinesInput(true), time.Now())
	want := []fiscalSignAskLine{
		{Number: "CAP-1", Barcode: "4006381333931", Name: "Cappuccino", Quantity: "2", UnitPrice: 480, Discount: 60, Amount: 900, Tax: 144, RateBP: 1900},
		{Name: "Cheese", Quantity: "0.345", UnitPrice: 1199, Amount: 414, Tax: 27, RateBP: 700},
		{Number: "CAP-1", Name: "Cappuccino", Quantity: "1", UnitPrice: 480, Amount: 480, Tax: 31, RateBP: 700, Takeaway: true},
	}
	if !reflect.DeepEqual(p.Lines, want) {
		t.Fatalf("lines\n got %+v\nwant %+v", p.Lines, want)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"quantity":0.345`) {
		t.Errorf("the quantity is not a number: %s", raw)
	}
	for _, no := range []string{"Somebody", "st-1"} {
		if strings.Contains(string(raw), no) {
			t.Errorf("%q must not reach the signer", no)
		}
	}
}

// Contract 1.20.0: per rate, lines + single-purpose vouchers + service charge
// are the VAT breakdown, in both pricing modes.
func TestFiscalSignPayload_LinesReconcileWithTheBreakdown(t *testing.T) {
	for _, inclusive := range []bool{true, false} {
		in := signLinesInput(inclusive)
		p := buildFiscalSignPayload(in, time.Now())
		net, tax := map[int]int64{}, map[int]int64{}
		for _, l := range p.Lines {
			net[l.RateBP] += l.Amount
			tax[l.RateBP] += l.Tax
		}
		for _, v := range in.VoucherIssues {
			if v.Purpose == data.VoucherPurposeSingle {
				vt, _ := pos.ComputeTaxBasisPoints(v.Amount, v.VATRateBasisPoints, inclusive)
				net[v.VATRateBasisPoints] += v.Amount.Minor()
				tax[v.VATRateBasisPoints] += vt.Minor()
			}
		}
		if len(p.VATBreakdown) != 2 {
			t.Fatalf("breakdown = %+v", p.VATBreakdown)
		}
		for _, b := range p.VATBreakdown {
			if net[b.RateBP]+b.ServiceChargeNet != b.Net || tax[b.RateBP]+b.ServiceChargeTax != b.Tax {
				t.Errorf("inclusive=%v rate %d: lines %d/%d + charge %d/%d, breakdown %d/%d", inclusive, b.RateBP, net[b.RateBP], tax[b.RateBP], b.ServiceChargeNet, b.ServiceChargeTax, b.Net, b.Tax)
			}
		}
	}
}
