package catalog

import (
	"net/http"
	"testing"

	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/ui"
)

// The Quick Buttons designer's "+ Add item" posts the catalog's own create form
// with quick=1: the new item becomes a quick button, a plain create does not.
func TestCreateItem_QuickFlagPlacesTheNewItemAsAQuickButton(t *testing.T) {
	chdirToRepoRoot(t)
	db := setupCatalogPageDB(t)
	t.Cleanup(func() { db.Close() })
	mux := http.NewServeMux()
	Register(mux, &common.Deps{Db: db, BtnStore: ui.NewButtonStore(db), State: common.RuntimeState{Theme: "default"}, Menu: []common.MenuItem{}})

	rec := postForm(t, mux, "/api/catalog/item", "name=Flat+White&price=320&sku=FW1&isActive=1&quick=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM shortcut_buttons sb JOIN items i ON i.id = sb.item_id WHERE i.name = 'Flat White'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("quick buttons for the new item = %d (%v), want 1", n, err)
	}
	rec = postForm(t, mux, "/api/catalog/item", "name=Plain+Tea&price=200&sku=PT1&isActive=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM shortcut_buttons sb JOIN items i ON i.id = sb.item_id WHERE i.name = 'Plain Tea'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a plain create made %d quick buttons, want 0", n)
	}
}
