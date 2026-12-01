package catalog

import (
	"net/http"
	"net/http/httptest"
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
		ItemsAmendments: []uislot.Amendment{{Slot: uislot.ItemsSlot, Key: "/catalog", LabelKey: "layout.salon.services"}},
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
	service := []uislot.Amendment{{Slot: uislot.ItemsSlot, Key: "/catalog", LabelKey: "layout.salon.services"}}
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
