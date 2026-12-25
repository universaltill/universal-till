package catalog

import (
	"net/http"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// The item cost and the modifier option price are read by the REQUEST's
// locale: on a three-decimal till in Turkish "1,250" is 1.250 and "1.250"
// is refused; in English the reverse. Both fail when the handler passes ""
// instead of the request's locale.

func TestItemCost_ThreeDecimalsFollowTheRequestLocale(t *testing.T) {
	chdirToRepoRoot(t)
	db := setupCatalogPageDB(t)
	defer db.Close()
	mux := http.NewServeMux()
	Register(mux, &common.Deps{Db: db, State: common.RuntimeState{Theme: "default", Currency: "KWD"}, Menu: []common.MenuItem{}})
	testsupport.SeedItem(t, db, testsupport.ItemSeed{ID: "itm1", SKU: "S1", Name: "Tea", BasePrice: 100, IsActive: true})
	cost := func() (minor int64) {
		_ = db.QueryRow(`SELECT cost_price FROM items WHERE id = 'itm1'`).Scan(&minor)
		return minor
	}
	if rec := postForm(t, mux, "/api/catalog/item-cost?lang=tr", "panelItem=itm1&cost=1%2C250"); rec.Code != http.StatusOK || cost() != 1250 {
		t.Fatalf("tr 1,250 = %d, stored %d; want 1250", rec.Code, cost())
	}
	if rec := postForm(t, mux, "/api/catalog/item-cost?lang=tr", "panelItem=itm1&cost=2.375"); rec.Code != http.StatusBadRequest || cost() != 1250 {
		t.Fatalf("tr 2.375 = %d, stored %d; want 400 and 1250 kept", rec.Code, cost())
	}
	if rec := postForm(t, mux, "/api/catalog/item-cost?lang=en", "panelItem=itm1&cost=2.375"); rec.Code != http.StatusOK || cost() != 2375 {
		t.Fatalf("en 2.375 = %d, stored %d; want 2375", rec.Code, cost())
	}
	if rec := postForm(t, mux, "/api/catalog/item-cost?lang=en", "panelItem=itm1&cost=1%2C250"); rec.Code != http.StatusBadRequest || cost() != 2375 {
		t.Fatalf("en 1,250 = %d, stored %d; want 400 and 2375 kept", rec.Code, cost())
	}
}

func TestModifierOption_ThreeDecimalsFollowTheRequestLocale(t *testing.T) {
	chdirToRepoRoot(t)
	db := setupCatalogPageDB(t)
	defer db.Close()
	if _, err := data.NewModifierRepo(db).CreateGroup(t.Context(), "g1", "Milk", false, 0, 1, 0); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	Register(mux, &common.Deps{Db: db, State: common.RuntimeState{Theme: "default", Currency: "KWD"}, Menu: []common.MenuItem{}})
	delta := func(name string) (minor int64, n int) {
		_ = db.QueryRow(`SELECT COALESCE(MAX(price_delta_minor),0), COUNT(*) FROM item_modifier_options WHERE name = ?`, name).Scan(&minor, &n)
		return minor, n
	}
	post := func(lang, name, price string) int {
		return postModifiers(t, mux, "/api/catalog/modifier-option?lang="+lang, "groupId=g1&name="+name+"&priceDeltaMajor="+price+"&isActive=1").Code
	}
	if code := post("tr", "Oat", "1%2C250"); code != http.StatusOK {
		t.Fatalf("tr 1,250 = %d", code)
	}
	if m, n := delta("Oat"); n != 1 || m != 1250 {
		t.Fatalf("tr 1,250 stored %d (%d rows), want 1250", m, n)
	}
	if code := post("tr", "Soy", "1.250"); code != http.StatusBadRequest {
		t.Fatalf("tr 1.250 = %d, want 400", code)
	}
	if code := post("en", "Rice", "2.375"); code != http.StatusOK {
		t.Fatalf("en 2.375 = %d", code)
	}
	if m, n := delta("Rice"); n != 1 || m != 2375 {
		t.Fatalf("en 2.375 stored %d (%d rows), want 2375", m, n)
	}
	if code := post("en", "Almond", "1%2C250"); code != http.StatusBadRequest {
		t.Fatalf("en 1,250 = %d, want 400", code)
	}
	for _, name := range []string{"Soy", "Almond"} {
		if _, n := delta(name); n != 0 {
			t.Fatalf("the refused option %s was stored", name)
		}
	}
}
