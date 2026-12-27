package pages

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pos"
)

// Contract 1.24.0: the signer is told which lines were sold to take away.
func TestFiscalSignLines_Takeaway(t *testing.T) {
	const away = pos.OrderTypeTakeaway
	for _, tc := range []struct {
		name         string
		sale, l1, l2 string
		want1, want2 bool
	}{
		{"dine in", "", "", "", false, false},
		{"mixed", "mixed", "", away, false, true},
		{"only the sale says takeaway", away, "", "", true, true},
		{"the lines win over the sale", away, away, "", true, false},
	} {
		in := &pos.SaleInput{TaxInclusive: true, OrderType: tc.sale, Lines: []pos.SaleLineInput{
			{Name: "Coffee", Qty: 1, UnitPrice: money.FromMinor(400), TaxRateBasisPoints: 1900, OrderType: tc.l1},
			{Name: "Cake", Qty: 1, UnitPrice: money.FromMinor(500), TaxRateBasisPoints: 700, OrderType: tc.l2},
		}}
		raw, err := json.Marshal(buildFiscalSignPayload(in, time.Now()))
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Lines []map[string]any `json:"lines"`
		}
		if err := json.Unmarshal(raw, &got); err != nil || len(got.Lines) != 2 {
			t.Fatalf("%v %s", err, raw)
		}
		for i, want := range []bool{tc.want1, tc.want2} {
			v, present := got.Lines[i]["takeaway"]
			if present != want || (want && v != true) {
				t.Errorf("%s: line %d takeaway = %v (present %v), want %v", tc.name, i+1, v, present, want)
			}
		}
	}
}
