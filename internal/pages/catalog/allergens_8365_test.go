package catalog

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/allergens"
	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/pages/common"
)

func allergenShop(t *testing.T) (*http.ServeMux, *common.Deps, string) {
	t.Helper()
	t.Setenv("UT_AUTH", "on")
	mux, d := newCatalogMuxRealSession(t)
	// The audit row names the user (review M-B), so the manager exists.
	if _, err := d.Db.Exec(`INSERT OR IGNORE INTO users (id, username, display_name, role) VALUES ('m1', 'm1', 'Manager', 'manager')`); err != nil {
		t.Fatal(err)
	}
	if err := data.NewSettingsRepo(d.Db).Set(t.Context(), entitlement.KeyCatalogAllergens, "true"); err != nil {
		t.Fatal(err)
	}
	id := createTagged(t, mux, d, "Cake", "-")
	for _, q := range []string{
		`INSERT INTO item_variants (id, item_id, sku, name, price) VALUES ('var', '` + id + `', 'CAKE-L', 'Large', 700)`,
		`INSERT INTO item_modifier_groups (id, name) VALUES ('grp', 'Milk')`,
		`INSERT INTO item_modifier_options (id, group_id, name) VALUES ('opt', 'grp', 'Oat')`,
	} {
		if _, err := d.Db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return mux, d, id
}

func storedAllergens(t *testing.T, d *common.Deps, kind, id string) string {
	t.Helper()
	a, _, err := data.NewAllergenRepo(d.Db).Get(t.Context(), kind, id)
	if err != nil {
		t.Fatal(err)
	}
	return a.Encode()
}

func TestAllergenEditorSavesThreeStates(t *testing.T) {
	mux, d, item := allergenShop(t)
	for kind, id := range map[string]string{"item": item, "variant": "var", "option": "opt"} {
		seen := ""
		for _, step := range []struct {
			form url.Values
			want string
		}{
			{url.Values{"state": {"list"}, "allergens": {"milk", "eggs"}, "may_contain": {"nuts"}, "dietary": {"vegetarian"}},
				`{"allergens":["eggs","milk"],"may_contain":["nuts"],"dietary":["vegetarian"]}`},
			{url.Values{"state": {"none"}}, `{"allergens":[],"may_contain":[],"dietary":[]}`},
			{url.Values{"state": {"undeclared"}}, ``},
		} {
			step.form.Set("kind", kind)
			step.form.Set("id", id)
			step.form.Set("seen", seen)
			rec := tagsPost(mux, "/api/catalog/allergens", step.form, tagsManager)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", kind, rec.Code, rec.Body)
			}
			if got := storedAllergens(t, d, kind, id); got != step.want {
				t.Errorf("%s: stored %q, want %q", kind, got, step.want)
			}
			seen = step.want
		}
	}
}

// A choice that disagrees with the ticked boxes, or no choice at all, is
// refused: guessing could turn a ticked allergen into "none".
func TestAllergenEditorRefusesUnclearForms(t *testing.T) {
	mux, d, item := allergenShop(t)
	for name, form := range map[string]url.Values{
		"none with a ticked allergen": {"state": {"none"}, "allergens": {"milk"}},
		"list with nothing ticked":    {"state": {"list"}},
		"undeclared with ticks":       {"state": {"undeclared"}, "may_contain": {"milk"}},
		"no state":                    {"allergens": {"milk"}},
		"vegan with milk":             {"state": {"list"}, "allergens": {"milk"}, "dietary": {"vegan"}},
		"damaged seen":                {"state": {"none"}, "seen": {"{"}},
	} {
		form.Set("kind", "item")
		form.Set("id", item)
		if rec := tagsPost(mux, "/api/catalog/allergens", form, tagsManager); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, rec.Code)
		}
		if got := storedAllergens(t, d, "item", item); got != "" {
			t.Errorf("%s: stored %q", name, got)
		}
	}
}

func TestAllergenEditorConflict(t *testing.T) {
	mux, d, item := allergenShop(t)
	post := func(seen string, state string, codes ...string) string {
		rec := tagsPost(mux, "/api/catalog/allergens", url.Values{"kind": {"item"}, "id": {item}, "seen": {seen}, "state": {state}, "allergens": codes}, tagsManager)
		if rec.Code != http.StatusOK {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	post("", "list", "milk")
	body := post("", "none")
	if got := storedAllergens(t, d, "item", item); got != "" {
		t.Fatalf("after a conflict: %q, want not declared", got)
	}
	if !strings.Contains(body, `role="alert"`) {
		t.Error("the person is not told that the declaration was cleared")
	}
}

func TestAllergenPanel(t *testing.T) {
	mux, d, item := allergenShop(t)
	none, _ := allergens.New(nil, nil, nil)
	if _, err := data.NewAllergenRepo(d.Db).SetAs(t.Context(), "", "item", item, nil, none); err != nil {
		t.Fatal(err)
	}
	body := tagsGet(mux, "/api/catalog/allergens-panel?item_id="+item, tagsManager).Body.String()
	for _, want := range []string{"None of the 14 allergens is an ingredient", "No allergen information", `the online menu says &#34;No allergen information here. Ask staff.&#34;`, "Cake", "Large", `value="cereals_gluten"`, `value="molluscs"`} {
		if !strings.Contains(body, want) {
			t.Errorf("panel lacks %q", want)
		}
	}
	if strings.Contains(strings.ToLower(body), "allergen free") || strings.Contains(strings.ToLower(body), "allergen-free") {
		t.Error("the panel must never say allergen free")
	}
	// A code this build does not know stays ticked, so a save keeps it.
	future := allergens.Parse(`{"allergens":["future_allergen"],"may_contain":[],"dietary":[]}`)
	if _, err := data.NewAllergenRepo(d.Db).SetAs(t.Context(), "", "option", "opt", nil, future); err != nil {
		t.Fatal(err)
	}
	body = tagsGet(mux, "/api/catalog/allergens-panel?option_id=opt", tagsManager).Body.String()
	if !strings.Contains(body, `value="future_allergen" checked`) {
		t.Error("an unknown code is not offered as ticked")
	}
}

func TestAllergenEditorGates(t *testing.T) {
	mux, d, item := allergenShop(t)
	cashier := auth.User{ID: "c1", Role: "cashier"}
	form := url.Values{"kind": {"item"}, "id": {item}, "seen": {""}, "state": {"none"}}
	if rec := tagsPost(mux, "/api/catalog/allergens", form, cashier); rec.Code != http.StatusForbidden {
		t.Errorf("cashier: %d", rec.Code)
	}
	page := tagsGet(mux, "/catalog", tagsManager).Body.String()
	if !strings.Contains(page, "item-allergens-slot") {
		t.Error("switched on: the item form has no allergen slot")
	}
	if err := data.NewSettingsRepo(d.Db).Set(t.Context(), entitlement.KeyCatalogAllergens, "false"); err != nil {
		t.Fatal(err)
	}
	if rec := tagsPost(mux, "/api/catalog/allergens", form, tagsManager); rec.Code != http.StatusNotFound {
		t.Errorf("switched off: %d", rec.Code)
	}
	if storedAllergens(t, d, "item", item) != "" {
		t.Error("a refused save wrote something")
	}
	page = tagsGet(mux, "/catalog", tagsManager).Body.String()
	if strings.Contains(page, `id="item-allergens-slot"`) || strings.Contains(page, "/api/catalog/allergens") {
		t.Error("switched off: the page still offers the allergen editor")
	}
}

// The item, variant and option forms do not carry the field (as an older
// till's forms never will): saving them keeps the declaration.
func TestOtherCatalogueFormsKeepAllergens(t *testing.T) {
	mux, d, item := allergenShop(t)
	milk, _ := allergens.New([]string{"milk"}, nil, nil)
	for kind, id := range map[string]string{"item": item, "variant": "var", "option": "opt"} {
		if _, err := data.NewAllergenRepo(d.Db).SetAs(t.Context(), "", kind, id, nil, milk); err != nil {
			t.Fatal(err)
		}
	}
	for path, form := range map[string]url.Values{
		"/api/catalog/item/update":     {"id": {item}, "name": {"Cake"}, "price": {"450"}},
		"/api/catalog/variant":         {"id": {"var"}, "itemId": {item}, "name": {"Large"}, "price": {"800"}},
		"/api/catalog/modifier-option": {"id": {"opt"}, "groupId": {"grp"}, "name": {"Oat"}},
	} {
		if rec := tagsPost(mux, path, form, tagsManager); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	for kind, id := range map[string]string{"item": item, "variant": "var", "option": "opt"} {
		if got := storedAllergens(t, d, kind, id); got != milk.Encode() {
			t.Errorf("%s: %q", kind, got)
		}
	}
}

// Review round 3: a Save on the till's item form that renames a declared item
// clears its allergens (migration 177), and the form is told so it can say it.
func TestItemFormRenameTellsAllergensCleared(t *testing.T) {
	mux, d, item := allergenShop(t)
	milk, _ := allergens.New([]string{"milk"}, nil, nil)
	if _, err := data.NewAllergenRepo(d.Db).SetAs(t.Context(), "", "item", item, nil, milk); err != nil {
		t.Fatal(err)
	}
	rec := tagsPost(mux, "/api/catalog/item/update", url.Values{"id": {item}, "name": {"Cheese cake"}, "price": {"450"}}, tagsManager)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("HX-Trigger"); !strings.Contains(got, "allergens-cleared") {
		t.Fatalf("HX-Trigger = %q, want allergens-cleared", got)
	}
	if got := storedAllergens(t, d, "item", item); got != "" {
		t.Fatalf("renamed item still declares %q", got)
	}
	rec = tagsPost(mux, "/api/catalog/item/update", url.Values{"id": {item}, "name": {"Cheese cake"}, "price": {"500"}}, tagsManager)
	if got := rec.Header().Get("HX-Trigger"); strings.Contains(got, "allergens-cleared") {
		t.Fatalf("an ordinary save says %q", got)
	}
}
