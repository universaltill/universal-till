package pages

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pos"
)

// Contract 1.25.0: each line carries its product group and its unit. A line
// without a known article carries neither, and the sale is asked all the same.
func TestFiscalSignAsk_GroupAndUnit(t *testing.T) {
	e := newPFEnv(t)
	e.connect(t, cnAccountID, fiscal.CloudEnvSandbox)
	if _, err := e.dp.Db.Exec(`INSERT INTO categories(id,name) VALUES ('c-hot','Hot drinks');
		INSERT INTO items(id,sku,name,base_price,is_active,category_id,unit,is_weighed) VALUES
		('i-cup','G1','Cup',400,1,'c-hot','Mug, large',0), ('i-kg','G2','Beans',1200,1,NULL,'each',1)`); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Lines []map[string]any `json:"lines"`
	}
	e.onPayload = func(raw json.RawMessage) {
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Error(err)
		}
	}
	line := func(id string, qty float64) pos.SaleLineInput {
		return pos.SaleLineInput{ItemID: id, Name: "x", Qty: qty, UnitPrice: money.FromMinor(400), TaxRateBasisPoints: 1900}
	}
	in := pos.SaleInput{SaleID: "g-1", SaleType: "sale", Currency: "EUR", TaxInclusive: true,
		Lines: []pos.SaleLineInput{line("i-cup", 1), line("i-kg", 0.5), line("gone", 1), line("", 1), line("i-cup", 2)}}
	dispatchFiscalSignAsk(context.Background(), e.dp, &in, "", false)
	want := [][2]any{{"Hot drinks", "each"}, {nil, "kg"}, {nil, nil}, {nil, nil}, {"Hot drinks", "each"}}
	if len(got.Lines) != len(want) {
		t.Fatalf("%d lines", len(got.Lines))
	}
	for i, w := range want {
		if g := got.Lines[i]; g["group"] != w[0] || g["unit"] != w[1] {
			t.Errorf("line %d: group %v unit %v, want %v", i+1, g["group"], g["unit"], w)
		}
	}
}
