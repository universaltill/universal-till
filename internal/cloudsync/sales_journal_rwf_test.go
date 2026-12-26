package cloudsync

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// The sales journal carries a sale's ISO 4217 code and its amounts in minor
// units exactly as stored: a 1500-franc RWF sale (no decimals) travels as
// currency "RWF", total_minor 1500. Nothing is scaled by 100 on the way. The
// row has no exponent of its own: the cloud takes it from the code (and from
// the heartbeat's currency_decimals).
func TestJournalSale_ZeroDecimalCurrencyTravelsUnscaled(t *testing.T) {
	row, _ := journalSaleOf(data.SaleDetail{
		ID: "s1", ReceiptNo: "000000001", Status: "completed", SaleType: "sale", Currency: "RWF",
		Subtotal: 1271, TaxTotal: 229, Total: 1500,
		Lines:    []data.SaleDetailLine{{Name: "Coffee", Qty: 1, UnitPrice: 1500, TaxRateBP: 1800, TaxAmount: 229, LineTotal: 1500}},
		Payments: []data.SaleDetailPayment{{Method: "cash", Amount: 2000, ChangeGiven: 500}},
	}, data.SaleProvenance{}, data.SalesJournalExtras{})
	if row.Currency != "RWF" || row.TotalMinor != 1500 || row.TaxTotalMinor != 229 || row.SubtotalMinor != 1271 {
		t.Fatalf("journal row = %+v", row)
	}
	if len(row.Lines) != 1 || row.Lines[0].UnitPriceMinor != 1500 || row.Lines[0].TaxMinor != 229 || row.Lines[0].LineTotalMinor != 1500 {
		t.Fatalf("journal line = %+v", row.Lines)
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"currency":"RWF"`, `"total_minor":1500`, `"tax_total_minor":229`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("journal JSON lacks %s: %s", want, raw)
		}
	}
}
