package pages

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/settings"
)

func itemTaxCode(t *testing.T, fx *takeawayRealChainFixture, sku string) string {
	t.Helper()
	var id string
	if err := fx.dp.dp.Db.QueryRow(`SELECT COALESCE(tax_code_id, '') FROM items WHERE sku = ?`, sku).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func taxCodeReport(t *testing.T, fx *takeawayRealChainFixture, id string) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(remoteTaxCodesReport(t.Context(), fx.dp.dp))
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r["id"] == id {
			return r
		}
	}
	t.Fatalf("%s is not in the report: %s", id, raw)
	return nil
}

func itemIDsJSON(t *testing.T, fx *takeawayRealChainFixture, skus ...string) string {
	t.Helper()
	ids := []string{}
	for _, s := range skus {
		var id string
		if err := fx.dp.dp.Db.QueryRow(`SELECT id FROM items WHERE sku = ?`, s).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	raw, _ := json.Marshal(ids)
	return string(raw)
}

// One message sets one tax code on many items, far above the 100 messages a
// check-in carries; the till's catalogue is all or nothing on a bad code.
func TestCloudSetItemsTaxCode_ManyItemsInOneMessage(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false)
	d, ctx := fx.dp.dp, t.Context()
	repo := data.NewCatalogRepo(d.Db)
	food, err := repo.CreateTaxCode(ctx, "Food 7", 700, nil)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := range 350 {
		id := fmt.Sprintf("bulk-%d", i)
		if _, err := d.Db.Exec(`INSERT INTO items (id, sku, name, base_price, is_active) VALUES (?, ?, ?, 100, 1)`, id, id, id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	raw, _ := json.Marshal(append(ids, "gone-since-the-preview"))
	msg, err := cloudSetItemsTaxCode(ctx, d, cloudsync.ShopSetupPayload{"tax_code_id": food, "item_ids": string(raw)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "350") || !strings.Contains(msg, "1 no longer") {
		t.Errorf("result = %q", msg)
	}
	var n int
	if err := d.Db.QueryRow(`SELECT COUNT(*) FROM items WHERE tax_code_id = ?`, food).Scan(&n); err != nil || n != 350 {
		t.Fatalf("items on the code = %d (%v)", n, err)
	}
	// "" takes the code off: the shop's default rate.
	if _, err := cloudSetItemsTaxCode(ctx, d, cloudsync.ShopSetupPayload{"tax_code_id": "", "item_ids": `["bulk-1"]`}); err != nil {
		t.Fatal(err)
	}
	if got := itemTaxCode(t, fx, "bulk-1"); got != "" {
		t.Errorf("tax code = %q", got)
	}
	// A retired or unknown code changes nothing.
	if err := repo.UpdateTaxCode(ctx, food, "Food 7", 700, nil, false); err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{food, "nope"} {
		if _, err := cloudSetItemsTaxCode(ctx, d, cloudsync.ShopSetupPayload{"tax_code_id": code, "item_ids": `["bulk-1"]`}); err == nil {
			t.Errorf("code %q was accepted", code)
		}
	}
	if got := itemTaxCode(t, fx, "bulk-1"); got != "" {
		t.Errorf("a refused message changed the item: %q", got)
	}
	for _, bad := range []any{"", "[]", "{}", `[1]`, 5.0} {
		if _, err := cloudSetItemsTaxCode(ctx, d, cloudsync.ShopSetupPayload{"tax_code_id": "", "item_ids": bad}); err == nil {
			t.Errorf("item_ids %v was accepted", bad)
		}
	}
}

// The report carries the code list my. offers, with the rate a takeaway sale
// is really charged beside the saved one.
func TestTaxCodesReport_SavedAndChargedRate(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false) // saved 7, charged 19
	if r := taxCodeReport(t, fx, fx.taxID); r["rate_bp"] != 1900.0 || r["takeaway_rate_bp"] != 700.0 || r["takeaway_charged_bp"] != nil || r["takeaway_switch"] != true || r["active"] != true || r["item_count"] != 1.0 {
		t.Errorf("report: %v", r)
	}
}

// An item given another code from my. is charged that code's rate.
func TestCloudSetItemsTaxCode_ChangesWhatIsCharged(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false)
	if got := takeawayTax(t, fx); got != taxAt19 {
		t.Fatalf("before: tax = %d", got)
	}
	food, err := data.NewCatalogRepo(fx.dp.dp.Db).CreateTaxCode(t.Context(), "Food 7", 700, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cloudSetItemsTaxCode(t.Context(), fx.dp.dp, cloudsync.ShopSetupPayload{"tax_code_id": food, "item_ids": itemIDsJSON(t, fx, "30005")}); err != nil {
		t.Fatal(err)
	}
	if got := takeawayTax(t, fx); got != taxAt7 {
		t.Errorf("tax = %d, want %d", got, taxAt7)
	}
}

// On an additional till the main till's data wins.
func TestCloudSetItemsTaxCode_OnlyOnTheMainTill(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false)
	d := fx.dp.dp
	d.Settings = settings.NewStore(d.Db)
	if err := d.Settings.Set(t.Context(), "sync.primary_url", "http://192.0.2.1:8080"); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudSetItemsTaxCode(t.Context(), d, cloudsync.ShopSetupPayload{"tax_code_id": "", "item_ids": itemIDsJSON(t, fx, "30005")}); err == nil {
		t.Error("set_items_tax_code was applied")
	}
}
