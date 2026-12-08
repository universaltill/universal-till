package galleryfetch

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/itemimages"
)

// View states beyond data.Gallery*: a picture the manifest lists whose file
// is not on this till's disk (a replica still syncing, or a file removed).
const StateMissing = "missing"

// Gallery is what the viewer shows for an item or one variant.
type Gallery struct {
	Images []data.GalleryView
	// VariantFallback: the variant has no pictures of its own, Images are the item's.
	VariantFallback bool
}

func primaryURL(itemID string) string { return URL(itemID, "thumb.png") }

// localFile maps a picture's public path to its file; ok false for a path that
// is not one of this item tree's files (an icon or library tile).
func localFile(url string) (string, bool) {
	rest, ok := strings.CutPrefix(url, AssetURLPrefix)
	if !ok {
		return "", false
	}
	itemID, file, ok := strings.Cut(rest, "/")
	if !ok || !itemimages.ValidID(itemID) || (file != "thumb.png" && !ValidFileName(file)) {
		return "", false
	}
	return filepath.Join(ItemDir(itemID), file), true
}

func fileOnDisk(url string) bool {
	p, ok := localFile(url)
	if !ok {
		return true
	}
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// settle turns a row's recorded state into what the disk says: a "ready" file
// that is gone is "evicted" (shown as not here yet, fetched again when online).
func settle(v []data.GalleryView) {
	for i := range v {
		if v[i].State == data.GalleryReady && !fileOnDisk(v[i].Path) {
			v[i].State = data.GalleryEvicted
		}
	}
}

func fromManifest(itemID string, list []ManifestImage) []data.GalleryView {
	out := make([]data.GalleryView, 0, len(list))
	for i, im := range list {
		u := URL(itemID, im.File)
		state := data.GalleryReady
		if !fileOnDisk(u) {
			state = StateMissing
		}
		out = append(out, data.GalleryView{Position: i + 1, Path: u, Alt: im.Alt, State: state})
	}
	return out
}

// View assembles an item's (or, with variantID, a variant's) gallery for the
// viewer. The main till reads item_images rows plus their download state; a
// replica has files but no rows (rows do not travel), so with no rows it reads
// the item's gallery.json, and with no valid manifest it shows the primary
// alone. A variant with no pictures of its own shows the item's.
func View(ctx context.Context, repo *data.CatalogRepo, itemID, variantID string) (Gallery, error) {
	if variantID != "" {
		v, err := repo.VariantGalleryView(ctx, itemID, variantID)
		if err != nil {
			return Gallery{}, err
		}
		if len(v) == 0 {
			if m, ok := ReadManifest(itemID); ok {
				v = fromManifest(itemID, m.Variants[variantID])
			}
		}
		if len(v) > 0 {
			settle(v)
			return Gallery{Images: v}, nil
		}
	}
	v, err := repo.ItemGalleryView(ctx, itemID)
	if err != nil {
		return Gallery{}, err
	}
	if len(v) == 0 {
		if m, ok := ReadManifest(itemID); ok {
			v = fromManifest(itemID, m.Images)
		} else if _, ok := localFile(primaryURL(itemID)); ok && fileOnDisk(primaryURL(itemID)) {
			v = []data.GalleryView{{Position: 1, Path: primaryURL(itemID), State: data.GalleryReady}}
		}
	}
	settle(v)
	return Gallery{Images: v, VariantFallback: variantID != ""}, nil
}
