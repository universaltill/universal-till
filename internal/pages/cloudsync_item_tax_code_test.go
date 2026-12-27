package pages

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/paths"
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

// The audit row names the code every changed item had before, so a wrong bulk
// change can be traced and undone; an item named twice counts once, and one
// that already has the code is left alone.
func TestCloudSetItemsTaxCode_AuditSaysWhatEachItemHad(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false)
	d, ctx := fx.dp.dp, t.Context()
	food, err := data.NewCatalogRepo(d.Db).CreateTaxCode(ctx, "Food 7", 700, nil)
	if err != nil {
		t.Fatal(err)
	}
	for id, code := range map[string]any{"has-old": fx.taxID, "has-none": nil, "has-food": food} {
		if _, err := d.Db.Exec(`INSERT INTO items (id, sku, name, base_price, is_active, tax_code_id, updated_at) VALUES (?, ?, ?, 100, 1, ?, 'before')`, id, id, id, code); err != nil {
			t.Fatal(err)
		}
	}
	msg, err := cloudSetItemsTaxCode(ctx, d, cloudsync.ShopSetupPayload{"tax_code_id": food, "item_ids": `["has-old","has-none","has-food","has-old","gone"]`})
	if err != nil {
		t.Fatal(err)
	}
	if msg != "tax code set on 2 item(s); 1 already had it; 1 no longer exist" {
		t.Errorf("result = %q", msg)
	}
	var updated string
	if err := d.Db.QueryRow(`SELECT updated_at FROM items WHERE id = 'has-food'`).Scan(&updated); err != nil || updated != "before" {
		t.Errorf("an unchanged item was written: %q (%v)", updated, err)
	}
	var raw string
	if err := d.Db.QueryRow(`SELECT data_json FROM audit_log WHERE action = 'cloud_items_tax_code_set' AND entity_id = ?`, food).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Before map[string]string `json:"before"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"has-old": fx.taxID, "has-none": ""}; !reflect.DeepEqual(got.Before, want) {
		t.Errorf("audit before = %v, want %v", got.Before, want)
	}
}

// No audit row, no change.
func TestCloudSetItemsTaxCode_NoChangeWithoutTheAuditRow(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false)
	d := fx.dp.dp
	if _, err := d.Db.Exec(`CREATE TRIGGER fail BEFORE INSERT ON audit_log BEGIN SELECT RAISE(ABORT, 'no'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudSetItemsTaxCode(t.Context(), d, cloudsync.ShopSetupPayload{"tax_code_id": "", "item_ids": itemIDsJSON(t, fx, "30005")}); err == nil {
		t.Error("applied without an audit row")
	}
	if got := itemTaxCode(t, fx, "30005"); got != fx.taxID {
		t.Errorf("tax code = %q, want %q", got, fx.taxID)
	}
}

// A tax plugin that holds the hook but declares no takeaway_rate_overrides
// (the UK one) switches rates its own way: my. must not offer a takeaway rate
// that would never be charged.
func TestTaxCodesReport_OwnerWithoutTheSetting(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false)
	files, err := filepath.Glob(filepath.Join(paths.Plugins(), "*", "*", "manifest.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no installed manifest (%v)", err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, bytes.ReplaceAll(raw, []byte(takeawayOverrides), []byte("another_setting")), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if r := taxCodeReport(t, fx, fx.taxID); r["takeaway_switch"] != false || r["takeaway_charged_bp"] != nil {
		t.Errorf("report = %v", r)
	}
}
