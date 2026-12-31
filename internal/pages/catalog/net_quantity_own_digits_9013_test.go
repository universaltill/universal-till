package catalog

import (
	"net/http"
	"net/url"
	"testing"
)

// ut-docs#9013: the pre-pack net quantity typed in Arabic digits is stored as
// the number; an unreadable one is refused.
func TestItemForm_NetQuantityOwnDigits(t *testing.T) {
	mux, db := newCatalogMux(t)
	form := url.Values{"name": {"Rice"}, "price": {"200"}, "netQuantityValue": {"٥٠٠"}, "netQuantityUnit": {"g"}}
	if rec := postForm(t, mux, "/api/catalog/item", form.Encode()); rec.Code != http.StatusOK {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body.String())
	}
	id, v, _ := readNetQuantity(t, db, "Rice")
	if !v.Valid || v.Int64 != 500 {
		t.Fatalf("stored %+v, want 500", v)
	}
	for _, bad := range []string{"١٬٠٠٠", "٥٫٥", "٠"} {
		form.Set("id", id)
		form.Set("netQuantityValue", bad)
		if rec := postForm(t, mux, "/api/catalog/item/update", form.Encode()); rec.Code != http.StatusBadRequest {
			t.Errorf("net quantity %q: %d, want 400", bad, rec.Code)
		}
		if _, v, _ := readNetQuantity(t, db, "Rice"); v.Int64 != 500 {
			t.Errorf("net quantity %q changed the stored value to %+v", bad, v)
		}
	}
}
