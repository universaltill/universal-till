package pages

import (
	"context"
	"image/color"
	"os"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/diskspace"
	"github.com/universaltill/universal-till/internal/galleryfetch"
	"github.com/universaltill/universal-till/internal/paths"
)

// ut-docs#7101 (ADR-0218): the till side of set_catalog_image v2.

func galleryDirective(t *testing.T, id string, cols ...color.NRGBA) (cloudsync.CatalogImage, *int) {
	t.Helper()
	calls := new(int)
	img := cloudsync.CatalogImage{Entity: "item", ID: id}
	for i, c := range cols {
		body := testPNG(t, c)
		ref := cloudsync.CatalogImageRef{SHA256: shaHex(body), Alt: []string{"front", "back", "side"}[i%3],
			Fetch: func(context.Context) ([]byte, error) { *calls++; return body, nil }}
		img.Images = append(img.Images, ref)
	}
	img.SHA256, img.Fetch = img.Images[0].SHA256, img.Images[0].Fetch
	return img, calls
}

func TestCloudSetItemGallery_WritesRowsPendingFetcherFills(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	hooks := buildCloudHooks(dp, nil)
	red, green, blue := color.NRGBA{R: 200, A: 255}, color.NRGBA{G: 200, A: 255}, color.NRGBA{B: 200, A: 255}
	d, calls := galleryDirective(t, "itm1", red, green, blue)
	msg, err := hooks.SetCatalogImage(ctx, d)
	// only the primary is fetched on the sync tick; the extras are the fetcher's job
	if err != nil || msg != "images set on item Apple" || *calls != 1 {
		t.Fatalf("set: %q %v fetches %d, want 1 (the primary)", msg, err, *calls)
	}
	repo := data.NewCatalogRepo(dp.Db)
	g, err := repo.ItemGalleryView(ctx, "itm1")
	if err != nil || len(g) != 3 {
		t.Fatalf("gallery %+v %v", g, err)
	}
	if g[0].Path != "/public/assets/items/itm1/thumb.png" || g[0].Alt != "front" || g[1].Alt != "back" || g[2].Alt != "side" {
		t.Fatalf("gallery %+v", g)
	}
	wantState := []string{data.GalleryReady, data.GalleryPending, data.GalleryPending}
	for i, x := range g {
		if x.State != wantState[i] {
			t.Errorf("picture %d state %s, want %s", i+1, x.State, wantState[i])
		}
		f := paths.Data("public", "assets", x.Path[len("/public/assets/"):])
		_, statErr := os.Stat(f)
		if (i == 0) != (statErr == nil) {
			t.Errorf("picture %d file present=%v, want only the primary on disk", i+1, statErr == nil)
		}
	}
	if !strings.HasSuffix(g[1].Path, ".jpg") {
		t.Fatalf("extras are JPEG files: %s", g[1].Path)
	}
	if got := cloudsync.ServedImageSHA256(g[0].Path); got != d.SHA256 {
		t.Fatalf("primary served sha %s want %s", got, d.SHA256)
	}
	if m, ok := galleryfetch.ReadManifest("itm1"); !ok || len(m.Images) != 3 || m.Images[1].Alt != "back" {
		t.Fatalf("gallery.json %+v %v, want 3 images with alt kept", m, ok)
	}
	if n := cloudAuditCount(t, dp, "cloud_catalog_image_set", "itm1"); n != 1 {
		t.Fatalf("audit %d", n)
	}
	// the background fetcher fills the extras in
	body := testPNG(t, green)
	f := galleryfetch.New(repo, func(context.Context, string) ([]byte, error) { return body, nil }, nil)
	f.Gap = 0
	f.MemAvailable = func() (uint64, bool) { return 1 << 30, true }
	f.Probe = func(string) (diskspace.Usage, error) { return diskspace.Usage{Free: 15 << 30, Total: 20 << 30}, nil }
	if n := f.Tick(ctx); n != 2 {
		t.Fatalf("fetcher stored %d, want 2", n)
	}
	g, _ = repo.ItemGalleryView(ctx, "itm1")
	for i, x := range g {
		if x.State != data.GalleryReady {
			t.Errorf("after the fetcher picture %d state %s, want ready", i+1, x.State)
		}
	}
	// replay: same state, no second audit row
	d2, _ := galleryDirective(t, "itm1", red, green, blue)
	if _, err := hooks.SetCatalogImage(ctx, d2); err != nil {
		t.Fatal(err)
	}
	if n := cloudAuditCount(t, dp, "cloud_catalog_image_set", "itm1"); n != 1 {
		t.Fatalf("replay audit %d", n)
	}
	if g, _ = repo.ItemGalleryView(ctx, "itm1"); g[1].State != data.GalleryReady {
		t.Fatalf("a replay must keep a downloaded picture ready, got %s", g[1].State)
	}
	// shrink to one picture: no leftovers (rows, files, states, manifest)
	d3, _ := galleryDirective(t, "itm1", green)
	if _, err := hooks.SetCatalogImage(ctx, d3); err != nil {
		t.Fatal(err)
	}
	g, _ = repo.ItemGalleryView(ctx, "itm1")
	if len(g) != 1 {
		t.Fatalf("after shrink %+v", g)
	}
	left, _ := os.ReadDir(paths.Data("public", "assets", "items", "itm1"))
	if len(left) != 1 || left[0].Name() != "thumb.png" {
		t.Fatalf("files left: %v, want only thumb.png", left)
	}
	if tot, _ := repo.GalleryTotals(ctx); tot.Files != 0 || tot.Pending != 0 {
		t.Fatalf("state rows left: %+v", tot)
	}
}

func TestSetCatalogImageV2_FetchFailureChangesNothing(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	hooks := buildCloudHooks(dp, nil)
	d, _ := galleryDirective(t, "itm1", color.NRGBA{R: 9, A: 255}, color.NRGBA{G: 9, A: 255})
	d.Images[0].Fetch = func(context.Context) ([]byte, error) { return nil, os.ErrDeadlineExceeded }
	if _, err := hooks.SetCatalogImage(ctx, d); err == nil {
		t.Fatal("a failed fetch of the primary must fail the directive")
	}
	if g, _ := data.NewCatalogRepo(dp.Db).ItemGallery(ctx, "itm1"); len(g) != 0 {
		t.Fatalf("partial gallery written: %+v", g)
	}
}

func TestSetCatalogImageV1_StillWorksAndClearDropsGallery(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	hooks := buildCloudHooks(dp, nil)
	d, _ := galleryDirective(t, "itm1", color.NRGBA{R: 1, A: 255}, color.NRGBA{G: 1, A: 255})
	if _, err := hooks.SetCatalogImage(ctx, d); err != nil {
		t.Fatal(err)
	}
	calls := 0
	if msg, err := hooks.SetCatalogImage(ctx, setImage("item", "itm1", testPNG(t, color.NRGBA{B: 5, A: 255}), nil, &calls)); err != nil || msg != "image set on item Apple" {
		t.Fatalf("v1: %q %v", msg, err)
	}
	if _, err := hooks.SetCatalogImage(ctx, cloudsync.CatalogImage{Entity: "item", ID: "itm1", Clear: true}); err != nil {
		t.Fatal(err)
	}
	if g, _ := data.NewCatalogRepo(dp.Db).ItemGallery(ctx, "itm1"); len(g) != 0 {
		t.Fatalf("clear left %+v", g)
	}
	if left, _ := os.ReadDir(paths.Data("public", "assets", "items", "itm1")); len(left) != 0 {
		t.Fatalf("clear left files %v", left)
	}
}

func TestSetCatalogImageV2_VariantGallery(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	hooks := buildCloudHooks(dp, nil)
	if _, err := dp.Db.Exec(`INSERT INTO item_variants (id, item_id, sku, name, price) VALUES ('galvar1','itm1','GALV1','Red',100)`); err != nil {
		t.Fatal(err)
	}
	d, _ := galleryDirective(t, "itm1", color.NRGBA{R: 7, A: 255}, color.NRGBA{G: 7, A: 255})
	d.VariantID = "galvar1"
	if _, err := hooks.SetCatalogImage(ctx, d); err != nil {
		t.Fatal(err)
	}
	repo := data.NewCatalogRepo(dp.Db)
	vg, _ := repo.VariantGalleryView(ctx, "itm1", "galvar1")
	if len(vg) != 2 || vg[0].Alt != "front" || vg[0].State != data.GalleryPending || vg[1].State != data.GalleryPending {
		t.Fatalf("variant gallery %+v, want 2 pending pictures", vg)
	}
	if _, ok, _ := repo.ItemThumbnailPath(ctx, "itm1"); ok {
		t.Fatal("variant gallery changed the item thumbnail")
	}
	d.VariantID = "nope"
	if _, err := hooks.SetCatalogImage(ctx, d); err == nil {
		t.Fatal("unknown variant must fail")
	}
}
