package pages

import (
	"net/http"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/diskspace"
	"github.com/universaltill/universal-till/internal/galleryfetch"
)

// ut-docs#7101 (ADR-0218): the cashier's way to an item's pictures from the
// sell-screen grid, a view-only "Photos" button beside the tile.

func TestTilePhotosButton_OnlyWhenMoreThanOneImage_ViewOnlyForCashier(t *testing.T) {
	mux, d := newButtonsMux(t)
	if _, err := d.Db.Exec(`INSERT INTO shortcut_buttons(barcode,label,item_id,sort_order) VALUES ('J1','First','itm1',0)`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	repo := data.NewCatalogRepo(d.Db)
	tile := func() string {
		t.Helper()
		rec := getWithUser(mux, "/ui/buttons", &cashUser)
		if rec.Code != http.StatusOK {
			t.Fatalf("cashier /ui/buttons = %d", rec.Code)
		}
		return rec.Body.String()
	}
	// one picture only: no button, the tile cell stays display: contents
	if err := repo.ReplaceItemGallery(t.Context(), "itm1", []data.GalleryImage{{Path: galleryfetch.URL("itm1", "thumb.png")}}); err != nil {
		t.Fatal(err)
	}
	if body := tile(); strings.Contains(body, `data-testid="tile-photos"`) || strings.Contains(body, "tile-cell--photos") {
		t.Fatalf("an item with one picture must have no Photos button: %.1500s", body)
	}
	// two pictures: a sibling button that only opens the read-only viewer
	if err := repo.ReplaceItemGallery(t.Context(), "itm1", []data.GalleryImage{
		{Path: galleryfetch.URL("itm1", "thumb.png")},
		{Path: galleryfetch.URL("itm1", galleryfetch.FileName("g-", 2, strings.Repeat("a", 64), "jpg"))},
	}); err != nil {
		t.Fatal(err)
	}
	body := tile()
	for _, want := range []string{
		`tile-cell tile-cell--photos`,
		`data-testid="tile-photos"`,
		`/ui/item-gallery?item=itm1`,
		`frame=1"`,
		`hx-target="#gallery-frame-body"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("tile with 2 pictures lacks %q: %.2500s", want, body)
		}
	}
	i := strings.Index(body, `data-testid="tile-photos"`)
	btn := body[strings.LastIndex(body[:i], "<button"):]
	btn = btn[:strings.Index(btn, "</button>")]
	if strings.Contains(btn, "hx-post") || strings.Contains(btn, "/api/") {
		t.Errorf("the Photos button must only view, never post: %s", btn)
	}
}

func TestItemGalleryHandler_PendingTileSaysPausedWhenCacheOff(t *testing.T) {
	mux, d := newGalleryMux(t)
	seedGallery(t, d, "a", "b")
	repo := data.NewCatalogRepo(d.Db)
	f := galleryfetch.New(repo, nil, nil)
	f.Low = func(_ diskspace.Usage) bool { return true }
	d.GalleryFetcher = f
	f.Tick(t.Context())
	body := getAs(mux, "/ui/item-gallery?item="+galItem, &cashUser).Body.String()
	if !strings.Contains(body, "Paused: this till is low on space or memory.") || strings.Contains(body, "Downloading...") {
		t.Fatalf("a pending picture while the cache is off must say paused, not Downloading: %s", body)
	}
}
