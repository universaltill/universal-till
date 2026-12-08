package catalog

import (
	"encoding/json"
	"testing"

	"github.com/universaltill/universal-till/internal/testsupport"
)

// ut-docs#7101: icon-state reports how many pictures the item has, so the Item
// image tab knows whether to show the read-only gallery under the preview.
func TestIconState_ReportsGalleryCount(t *testing.T) {
	mux, db := newCatalogMux(t)
	testsupport.SeedItem(t, db, testsupport.ItemSeed{ID: "itm1", SKU: "SKU1", Name: "Mug", BasePrice: 250, IsActive: true})
	count := func() int {
		rec := get(t, mux, "/api/catalog/item/icon-state?item_id=itm1")
		var body struct {
			Data struct {
				GalleryCount int `json:"gallery_count"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != 200 {
			t.Fatalf("icon-state %d %v %s", rec.Code, err, rec.Body.String())
		}
		return body.Data.GalleryCount
	}
	if got := count(); got != 0 {
		t.Fatalf("no pictures: gallery_count = %d, want 0", got)
	}
	if _, err := db.Exec(`INSERT INTO item_images (id, item_id, path, role, sort_order) VALUES ('t1','itm1','/public/assets/items/itm1/thumb.png','thumbnail',1),('g2','itm1','/public/assets/items/itm1/g-2-aaaaaaaaaaaaaaaa.jpg','gallery',2)`); err != nil {
		t.Fatal(err)
	}
	if got := count(); got != 2 {
		t.Fatalf("thumbnail + 1 gallery row: gallery_count = %d, want 2", got)
	}
}
