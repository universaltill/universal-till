package catalog

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/uislot"
)

// ut-docs#7203: a shop type that relabels the Items rail's /catalog section
// (service: "Services") must see the same word as the panel heading.
func TestCatalogPage_HeadingFollowsShopTypeRelabel_7203(t *testing.T) {
	chdirToRepoRoot(t)
	db := setupCatalogPageDB(t)
	defer db.Close()

	mux := http.NewServeMux()
	Register(mux, &common.Deps{
		Db: db, State: common.RuntimeState{Theme: "default"}, Menu: []common.MenuItem{},
		ItemsAmendments: []uislot.Amendment{{Slot: uislot.ItemsSlot, Key: "/catalog", LabelKey: "template.service.services"}},
	})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/catalog", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /catalog = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "<title>Services") {
		t.Errorf("browser title should follow the relabel too; body: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "<h1>Services</h1>") {
		t.Errorf("heading should be the relabelled \"Services\"; body: %s", rec.Body.String())
	}
}

func TestCatalogPage_HeadingDefaultsToCatalog_7203(t *testing.T) {
	chdirToRepoRoot(t)
	db := setupCatalogPageDB(t)
	defer db.Close()
	mux := http.NewServeMux()
	Register(mux, &common.Deps{Db: db, State: common.RuntimeState{Theme: "default"}, Menu: []common.MenuItem{}})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/catalog", nil))
	if !strings.Contains(rec.Body.String(), "<h1>Catalog</h1>") {
		t.Errorf("default heading should stay \"Catalog\"")
	}
}

// addBtnAttrs returns the aria-label and title values of #item-form-add-btn
// for GET target. The id itself contains "item", so only the values are
// compared (ut-docs#7606).
func addBtnAttrs(t *testing.T, amend []uislot.Amendment, target string) (aria, title string) {
	t.Helper()
	chdirToRepoRoot(t)
	db := setupCatalogPageDB(t)
	defer db.Close()
	mux := http.NewServeMux()
	Register(mux, &common.Deps{
		Db: db, State: common.RuntimeState{Theme: "default"}, Menu: []common.MenuItem{},
		ItemsAmendments: amend,
	})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	b := rec.Body.String()
	i := strings.Index(b, `id="item-form-add-btn"`)
	if i < 0 {
		t.Fatalf("add button missing from %s", target)
	}
	end := strings.Index(b[i:], ">")
	tag := b[i : i+end]
	attr := func(name string) string {
		j := strings.Index(tag, name+`="`)
		if j < 0 {
			t.Fatalf("%s missing on add button: %s", name, tag)
		}
		rest := tag[j+len(name)+2:]
		return rest[:strings.Index(rest, `"`)]
	}
	return attr("aria-label"), attr("title")
}

// ut-docs#7606: the add button's accessible name is neutral under Service
// and under the default shop type.
func TestCatalogPage_AddButtonNameHasNoItem_7606(t *testing.T) {
	service := []uislot.Amendment{{Slot: uislot.ItemsSlot, Key: "/catalog", LabelKey: "template.service.services"}}
	for name, amend := range map[string][]uislot.Amendment{"service": service, "default": nil} {
		aria, title := addBtnAttrs(t, amend, "/catalog")
		if aria != "Add" || title != "Add" {
			t.Errorf("%s: aria-label=%q title=%q, want both \"Add\"", name, aria, title)
		}
	}
}

// ut-docs#7606: locales that only translated the legacy key keep their words.
func TestCatalogPage_AddButtonKeepsLegacyTranslation_7606(t *testing.T) {
	for lang, want := range map[string]string{"fa": "افزودن کالا", "ar": "إضافة صنف", "tr": "Ürün ekle"} {
		aria, title := addBtnAttrs(t, nil, "/catalog?lang="+lang)
		if aria != want || title != want {
			t.Errorf("%s: aria-label=%q title=%q, want %q", lang, aria, title, want)
		}
	}
}

func TestUseNeutralAddBtn_7606(t *testing.T) {
	for _, c := range []struct{ neutral, legacy, want bool }{
		{true, true, true}, {true, false, true}, {false, true, false}, {false, false, true},
	} {
		if got := useNeutralAddBtn(c.neutral, c.legacy); got != c.want {
			t.Errorf("useNeutralAddBtn(%v,%v)=%v want %v", c.neutral, c.legacy, got, c.want)
		}
	}
	for lang, want := range map[string]bool{"en": true, "fa": false, "ar": false, "tr": false, "de": true} {
		if got := addBtnNeutral(lang); got != want {
			t.Errorf("addBtnNeutral(%q)=%v want %v", lang, got, want)
		}
	}
}

// ut-docs#7211 K: under a Service shop the empty state and the search box no
// longer say "items". One neutral wording for every shop type.
func TestCatalogPage_ServiceTypeSaysNoItems_7211(t *testing.T) {
	chdirToRepoRoot(t)
	db := setupCatalogPageDB(t)
	defer db.Close()
	mux := http.NewServeMux()
	Register(mux, &common.Deps{
		Db: db, State: common.RuntimeState{Theme: "default"}, Menu: []common.MenuItem{},
		ItemsAmendments: []uislot.Amendment{{Slot: uislot.ItemsSlot, Key: "/catalog", LabelKey: "template.service.services"}},
	})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/catalog", nil))
	b := rec.Body.String()
	if !strings.Contains(b, "<h1>Services</h1>") {
		t.Fatalf("heading should be Services; body: %s", b)
	}
	for _, bad := range []string{"Search items", "No items yet"} {
		if strings.Contains(b, bad) {
			t.Errorf("a Service shop's catalog says %q", bad)
		}
	}
	for _, want := range []string{
		`placeholder="Search…"`, `aria-label="Search…"`, // the box has a name, not only a placeholder
		"Nothing here yet. Tap &#43; to add the first one.",
	} {
		if !strings.Contains(b, want) {
			t.Errorf("catalog page lacks %q", want)
		}
	}
}

// The empty row is a translated key, not a hard-coded English literal: its
// text equals the en.json value, and the template source holds no literal.
func TestCatalogPage_EmptyStateIsLocalized_7211(t *testing.T) {
	chdirToRepoRoot(t)
	src, err := os.ReadFile("web/ui/partials/catalog_row.html")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "No items yet") {
		t.Error("catalog_row.html still hard-codes the English empty state")
	}
	if !strings.Contains(string(src), `T "catalog.empty_state"`) {
		t.Error("catalog_row.html must render the empty state through T \"catalog.empty_state\"")
	}
}
