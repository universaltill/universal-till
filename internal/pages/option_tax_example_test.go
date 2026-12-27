package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/catalog"
)

// Before an option is saved, its row shows which rate a drink gets with it,
// with one real item of the group, worked out by the same engine and plugin
// that charge the sale (ADR-0294 section 8).
func TestOptionTaxExample_RealChain(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, true)
	ctx, d := t.Context(), fx.dp.dp
	d.State.TaxInclusive, d.State.Currency = true, "GBP"
	t.Setenv("UT_AUTH", "off")
	std, err := data.NewCatalogRepo(d.Db).CreateTaxCode(ctx, "Standard", 1900, nil)
	if err != nil {
		t.Fatal(err)
	}
	var itemID, name, milk string
	if err := d.Db.QueryRow(`SELECT id, name, tax_code_id FROM items WHERE sku = '30005'`).Scan(&itemID, &name, &milk); err != nil {
		t.Fatal(err)
	}
	opts := []data.ModifierOption{{ID: "o-oat", Name: "Oat", IsActive: true}}
	mods := data.NewModifierRepo(d.Db)
	if _, err := mods.SaveGroup(ctx, data.ModifierGroupSave{ID: "g-milk", Create: true, Name: sp("Milk"), Options: &opts, AttachItemIDs: []string{itemID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := mods.SaveGroup(ctx, data.ModifierGroupSave{ID: "g-free", Create: true, Name: sp("Unused"), Options: &[]data.ModifierOption{}}); err != nil {
		t.Fatal(err)
	}
	if err := data.NewSettingsRepo(d.Db).Set(ctx, entitlement.KeyOptionTaxCodes, "true"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	catalog.Register(mux, d)
	get := func(group, price, code string) string {
		t.Helper()
		q := url.Values{"groupId": {group}, "name": {"Oat"}, "priceDeltaMajor": {price}, "taxCodeId": {code}}
		req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/api/catalog/option-tax-example?"+q.Encode(), nil), mgrUser)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("example: %d %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	check := func(step, body string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s: no %q in\n%s", step, w, body)
			}
		}
	}
	// The item costs 3.80 and has the milk drink code: 19 % on the premises,
	// 7 % to take away.
	check("oat", get("g-milk", "0.50", std), name, "£4.30",
		"Dine in: 19.00% tax (£0.69). Without this option: 19.00%.",
		"Takeaway: 19.00% tax (£0.69). Without this option: 7.00%.")
	check("no code", get("g-milk", "", ""), "£3.80", "Takeaway: 7.00% tax (£0.25). Without this option: 7.00%.")
	check("no item", get("g-free", "", std), "No item with a price uses this group yet")
	if body := get("g-milk", "abc", std); strings.Contains(body, "£") {
		t.Errorf("an unreadable price must show no amount: %s", body)
	}

	// The report carries the item, so my. shows the same example.
	for _, g := range remoteModifierGroupsReport(ctx, d) {
		ex, _ := g["tax_example"].(map[string]any)
		if g["id"] == "g-free" {
			if g["tax_example"] != nil {
				t.Errorf("a group without an item has an example: %v", ex)
			}
			continue
		}
		if ex["name"] != name || ex["price_minor"] != int64(380) || ex["dine_in_bp"] != 1900 || ex["takeaway_bp"] != 700 {
			t.Errorf("tax_example = %v", ex)
		}
	}

	// A shop that does not ask for the order type: one line, one rate.
	httpx.InitOrderTypePromptMode("off")
	t.Cleanup(func() { httpx.InitOrderTypePromptMode("top") })
	body := get("g-milk", "", std)
	check("order type off", body, "Every sale: 19.00% tax")
	if strings.Contains(body, "Takeaway") {
		t.Errorf("order type off: %s", body)
	}
	for _, g := range remoteModifierGroupsReport(ctx, d) {
		if ex, _ := g["tax_example"].(map[string]any); ex != nil && ex["takeaway_bp"] != nil {
			t.Errorf("order type off: tax_example = %v", ex)
		}
	}
	httpx.InitOrderTypePromptMode("top")

	// The wrong way round: the drink has 19 %, "cow's milk" the milk code. The
	// drink stays at 19 %, and the page says so before the option is saved.
	if _, err := d.Db.Exec(`UPDATE items SET tax_code_id = ? WHERE id = ?`, std, itemID); err != nil {
		t.Fatal(err)
	}
	check("cow option on a 19 % drink", get("g-milk", "", milk), "Takeaway: 19.00% tax (£0.61). Without this option: 19.00%.")
}
