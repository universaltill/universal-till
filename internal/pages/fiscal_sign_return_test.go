package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#8925: a return names the sale it belongs to, whether that sale was
// signed, and whether all of it comes back.
func TestFiscalSignAsk_ReturnNamesItsOriginalSale(t *testing.T) {
	e := newPFEnv(t)
	dp := e.dp
	ctx := context.Background()
	e.connect(t, cnAccountID, fiscal.CloudEnvSandbox)
	repo := data.NewPOSRepo(dp.Db)
	if _, err := dp.Db.Exec(`INSERT INTO items(id,sku,name,base_price,is_active) VALUES ('itm-return','RET','Thing',240,1)`); err != nil {
		t.Fatal(err)
	}
	mk := func(saleType, id, original string, qty float64) pos.SaleInput {
		amount := money.FromMinor(int64(240 * qty))
		return pos.SaleInput{
			SaleID: id, SaleType: saleType, OriginalSaleID: original, Currency: "EUR", TaxInclusive: true, AllowNegativeInventory: true,
			Lines:    []pos.SaleLineInput{{ItemID: "itm-return", LocationID: "loc_main", Name: "Thing", Qty: qty, UnitPrice: money.FromMinor(240), TaxRateBasisPoints: 1900}},
			Payments: []pos.PaymentInput{{MethodID: "cash", Amount: amount, Currency: "EUR"}},
		}
	}
	record := func(in pos.SaleInput) {
		t.Helper()
		if _, err := pos.CompleteSale(ctx, dp.Db, in); err != nil {
			t.Fatal(err)
		}
	}
	var got map[string]any
	e.onPayload = func(raw json.RawMessage) {
		got = nil
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Error(err)
		}
	}
	ask := func(in pos.SaleInput) any {
		dispatchFiscalSignAsk(ctx, dp, &in, "", false)
		return got["original_sale"]
	}
	record(mk("sale", "unsigned-sale", "", 2))
	record(mk("sale", "signed-sale", "", 2))
	if err := repo.RecordFiscalTSESignature(ctx, data.FiscalTSESignature{SaleID: "signed-sale", TransactionNumber: 1, SignatureCounter: 1, Signature: "s"}); err != nil {
		t.Fatal(err)
	}
	want := func(name string, got any, id string, signed, full bool) {
		t.Helper()
		if w := (map[string]any{"sale_id": id, "signed": signed, "full": full}); !reflect.DeepEqual(got, w) {
			t.Errorf("%s: %v, want %v", name, got, w)
		}
	}
	if o := ask(mk("sale", "s-1", "", 1)); o != nil {
		t.Errorf("a sale has no original: %v", o)
	}
	if o := ask(mk("return", "r-0", "", 1)); o != nil {
		t.Errorf("a return without a receipt has no original: %v", o)
	}
	want("all of an unsigned sale", ask(mk("return", "r-1", "unsigned-sale", 2)), "unsigned-sale", false, true)
	want("a part of a signed sale", ask(mk("return", "r-2", "signed-sale", 1)), "signed-sale", true, false)
	record(mk("return", "r-2", "signed-sale", 1))
	want("the rest of it is not the whole sale", ask(mk("return", "r-3", "signed-sale", 1)), "signed-sale", true, false)
	want("an unknown sale", ask(mk("return", "r-4", "gone", 1)), "gone", false, false)

	// Another CashBox, another environment, or a till that cannot tell: the
	// signer in use does not know that receipt.
	old := time.Now().Add(-time.Hour).UTC().Format(time.DateTime)
	if _, err := dp.Db.Exec(`UPDATE fiscal_tse_signatures SET created_at = ? WHERE sale_id = 'signed-sale'`, old); err != nil {
		t.Fatal(err)
	}
	want("signed before the account in use started", ask(mk("return", "r-5", "signed-sale", 1)), "signed-sale", false, false)
	if _, err := dp.Db.Exec(`UPDATE fiscal_tse_signatures SET created_at = datetime('now', '+1 second') WHERE sale_id = 'signed-sale'`); err != nil {
		t.Fatal(err)
	}
	want("control", ask(mk("return", "r-6", "signed-sale", 1)), "signed-sale", true, false)
	if rec := e.save(t, pfOtherAccount, cnToken, fiscal.CloudEnvSandbox, cnOwnerPIN); rec.Code != http.StatusSeeOther {
		t.Fatalf("save: %d", rec.Code)
	}
	want("another account", ask(mk("return", "r-7", "signed-sale", 1)), "signed-sale", false, false)
}
