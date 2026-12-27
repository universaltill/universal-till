package pages

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/catalog"
	"github.com/universaltill/universal-till/internal/pos"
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
	asker := &pluginTaxRateAsker{db: d.Db}
	d.Engine.SetTaxRateAsker(asker)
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
	if body := strings.TrimSpace(get("g-milk", "", "no-such-code")); body != "" {
		t.Errorf("an unknown tax code must show no rate: %s", body)
	}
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
		// The final rates with each code, so my. does no arithmetic of its own.
		want := map[string]any{
			std:  map[string]any{"dine_in_bp": 1900, "takeaway_bp": 1900},
			milk: map[string]any{"dine_in_bp": 1900, "takeaway_bp": 700},
		}
		with, _ := ex["with_code"].(map[string]any)
		for code, rates := range want {
			if !reflect.DeepEqual(with[code], rates) {
				t.Errorf("with_code[%s] = %v, want %v", code, with[code], rates)
			}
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

	// The tax plugin gives no answer: no rate on the page, no example for my.
	d.Engine.SetTaxRateAsker(silentTaxAsker{})
	body = get("g-milk", "", std)
	check("no answer", body, "The tax plugin gives no answer")
	if strings.Contains(body, "%") {
		t.Errorf("no answer, but a rate: %s", body)
	}
	for _, g := range remoteModifierGroupsReport(ctx, d) {
		if g["tax_example"] != nil {
			t.Errorf("no answer, but the report has %v", g["tax_example"])
		}
	}
	d.Engine.SetTaxRateAsker(asker)

	// The wrong way round: the drink has 19 %, "cow's milk" the milk code. The
	// drink stays at 19 %, and the page says so before the option is saved.
	if _, err := d.Db.Exec(`UPDATE items SET tax_code_id = ? WHERE id = ?`, std, itemID); err != nil {
		t.Fatal(err)
	}
	check("cow option on a 19 % drink", get("g-milk", "", milk), "Takeaway: 19.00% tax (£0.61). Without this option: 19.00%.")
}

type silentTaxAsker struct{}

func (silentTaxAsker) AskTaxRateBP(pos.BasketLine, string) (int, bool, bool) { return 0, false, true }

type recordingTaxAsker struct{ items []string }

func (a *recordingTaxAsker) AskTaxRateBP(l pos.BasketLine, _ string) (int, bool, bool) {
	a.items = append(a.items, l.ItemID)
	return 0, false, false
}

// The groups are asked for in one order: when the time runs out, the same
// groups have an example every time, and the report does not change by itself.
func TestOptionTaxExamples_FixedOrder(t *testing.T) {
	_, d := newPOSTestDeps(t)
	ctx := t.Context()
	const groups = 40 // many: a few can come out of a map in order by chance
	for i := range groups {
		n := fmt.Sprintf("%02d", i)
		for _, q := range []string{
			`INSERT INTO items (id, sku, name, base_price) VALUES ('ex-` + n + `', 'ex-` + n + `', 'Item', 100)`,
			`INSERT INTO item_modifier_groups (id, name) VALUES ('ex-` + n + `', 'Group')`,
			`INSERT INTO item_modifier_group_links (item_id, group_id) VALUES ('ex-` + n + `', 'ex-` + n + `')`,
		} {
			if _, err := d.Db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
	}
	// A shop without the switch reports no example at all.
	for _, g := range remoteModifierGroupsReport(ctx, d) {
		if g["tax_example"] != nil {
			t.Fatalf("switched off, but the report has %v", g["tax_example"])
		}
	}
	if err := data.NewSettingsRepo(d.Db).Set(ctx, entitlement.KeyOptionTaxCodes, "true"); err != nil {
		t.Fatal(err)
	}
	rec := &recordingTaxAsker{}
	d.Engine.SetTaxRateAsker(rec)
	if got := optionTaxExamples(ctx, d); len(got) != groups {
		t.Fatalf("examples = %v", got)
	}
	if len(rec.items) == 0 || !slices.IsSorted(rec.items) {
		t.Errorf("asked in the order %v", rec.items)
	}
}

// eatInAsker charges more on the premises for one tax code of one item, as a
// tax plugin may, and gives no answer for another code.
type eatInAsker struct{ raised, silent string }

func (a eatInAsker) AskTaxRateBP(l pos.BasketLine, orderType string) (int, bool, bool) {
	if l.ItemID == "ex-1" && l.TaxCodeID == a.raised && orderType == "" {
		return 2000, true, false
	}
	return 0, false, l.TaxCodeID == a.silent
}

// The rate saved on a tax code is not always the one that is charged, not even
// on the premises: the report has what the till charges, and nothing for a
// code without an answer.
func TestOptionTaxExamples_RatesAreTheChargedOnes(t *testing.T) {
	_, d := newPOSTestDeps(t)
	ctx := t.Context()
	if err := data.NewSettingsRepo(d.Db).Set(ctx, entitlement.KeyOptionTaxCodes, "true"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO tax_codes (id, name, rate_basis_points, is_active) VALUES ('z-item', 'Zero', 0, 1), ('z-hot', 'Zero, hot', 0, 1), ('z-silent', 'Silent', 500, 1), ('z-off', 'Off', 900, 0)`,
		`INSERT INTO items (id, sku, name, base_price, tax_code_id) VALUES ('ex-1', 'ex-1', 'Sandwich', 300, 'z-item')`,
		`INSERT INTO item_modifier_groups (id, name) VALUES ('ex-g', 'Extras')`,
		`INSERT INTO item_modifier_group_links (item_id, group_id) VALUES ('ex-1', 'ex-g')`,
	} {
		if _, err := d.Db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	d.Engine.SetTaxRateAsker(eatInAsker{raised: "z-hot", silent: "z-silent"})
	ex, _ := optionTaxExamples(ctx, d)["ex-g"].(map[string]any)
	with, _ := ex["with_code"].(map[string]any)
	if want := (map[string]any{"dine_in_bp": 2000, "takeaway_bp": 0}); !reflect.DeepEqual(with["z-hot"], want) {
		t.Errorf("raised on the premises: %v, want %v", with["z-hot"], want)
	}
	if want := (map[string]any{"dine_in_bp": 0, "takeaway_bp": 0}); !reflect.DeepEqual(with["z-item"], want) {
		t.Errorf("the item's own code: %v, want %v", with["z-item"], want)
	}
	if with["z-silent"] != nil || with["z-off"] != nil {
		t.Errorf("no answer and switched off must be left out: %v", with)
	}
	// More codes than the report takes: the first ones by rate and name, the
	// same at every check-in.
	for i := range optionTaxExampleMaxCodes + 5 {
		if _, err := d.Db.Exec(`INSERT INTO tax_codes (id, name, rate_basis_points) VALUES (?, ?, 9000)`, fmt.Sprintf("m-%02d", i), fmt.Sprintf("Many %02d", i)); err != nil {
			t.Fatal(err)
		}
	}
	ex, _ = optionTaxExamples(ctx, d)["ex-g"].(map[string]any)
	with, _ = ex["with_code"].(map[string]any)
	if len(with) != optionTaxExampleMaxCodes || with["m-00"] == nil || with[fmt.Sprintf("m-%02d", optionTaxExampleMaxCodes-1)] == nil || with[fmt.Sprintf("m-%02d", optionTaxExampleMaxCodes)] != nil {
		t.Errorf("%d codes, want the first %d: %v", len(with), optionTaxExampleMaxCodes, with)
	}
}
