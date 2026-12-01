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

// ut-docs#7211 K: under a Service shop the empty state and the search box no
// longer say "items". One neutral wording for every shop type.
func TestCatalogPage_ServiceTypeSaysNoItems_7211(t *testing.T) {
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
