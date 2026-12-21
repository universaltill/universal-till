package pages

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/galleryfetch"
	"github.com/universaltill/universal-till/internal/imaging"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/catalog"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// set_catalog_image v2 (ut-docs#7101, ADR-0218): an item's gallery or one
// variant's gallery. Position 1 of an item gallery is the thumbnail
// (items/<id>/thumb.png, the file every reader and LAN sync already knows):
// it is fetched and written here, on the sync tick, exactly as a v1 image is,
// so the sale screen's picture stays prompt. Everything else (positions 2..N
// and every variant picture) is written as rows plus a "pending" state and
// downloaded afterwards by the background galleryfetch.Fetcher: one image at a
// time, 1024 px JPEG, inside a disk budget, off below a memory/disk floor. The
// directive is applied as soon as the primary and the rows are in; a fetch
// failure of an extra never fails it. Files are named g-<n>-<sha16>.jpg, a
// variant's v-<variant>-<n>-<sha16>.jpg, beside thumb.png.

func itemAssetDir(itemID string) string { return galleryfetch.ItemDir(itemID) }

// removeGalleryFiles deletes files of one item whose name starts with prefix
// and are not in keep (best effort: a leftover file is harmless, a missing one is not).
func removeGalleryFiles(itemID, prefix string, keep map[string]bool) {
	entries, err := os.ReadDir(itemAssetDir(itemID))
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), prefix) || keep[e.Name()] {
			continue
		}
		_ = os.Remove(filepath.Join(itemAssetDir(itemID), e.Name()))
	}
}

func itemHasGallery(ctx context.Context, repo *data.CatalogRepo, img cloudsync.CatalogImage) bool {
	g, err := repo.ItemGallery(ctx, img.ID)
	return err != nil || len(g) > 0
}

func sameGallery(a, b []data.GalleryImage) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Path != b[i].Path || a[i].Alt != b[i].Alt {
			return false
		}
	}
	return true
}

func cloudSetItemGallery(ctx context.Context, d *common.Deps, repo *data.CatalogRepo, img cloudsync.CatalogImage, name string) (string, error) {
	if !safeCategoryID(img.VariantID) && img.VariantID != "" {
		return "", fmt.Errorf("variant %s is not on this till", img.VariantID)
	}
	audit := func(action string, payload map[string]any) {
		auditCloudDirective(ctx, d, "item", img.ID, action, payload)
		d.NudgeLink(fleetlink.ScopeAdmin)
	}
	variant := img.VariantID != ""
	scope := galleryScope(img.ID, img.VariantID)
	if img.Clear {
		msg := fmt.Sprintf("images removed from item %s", name)
		var err error
		if variant {
			msg = fmt.Sprintf("images removed from a variant of item %s", name)
			err = repo.ReplaceVariantGallery(ctx, img.ID, img.VariantID, nil)
			if errors.Is(err, data.ErrItemNotFound) {
				return "", cloudsync.NotOnTillYet(fmt.Sprintf("variant %s is not on item %s", img.VariantID, name))
			}
			removeGalleryFiles(img.ID, "v-"+img.VariantID+"-", nil)
		} else if err = repo.ReplaceItemGallery(ctx, img.ID, nil); err == nil {
			removeGalleryFiles(img.ID, "g-", nil)
		}
		if err != nil {
			return "", err
		}
		finishGallery(ctx, repo, img.ID, scope, nil)
		audit("cloud_catalog_image_cleared", nil)
		return msg, nil
	}

	prefix := "g-"
	if variant {
		prefix = "v-" + img.VariantID + "-"
	}
	// 1. the primary of an item gallery: fetched, decoded and written now,
	// before any row, so a failed fetch leaves the gallery as it was.
	// (A variant has no sale-screen picture: all of its pictures are extras.)
	for i, ref := range img.Images {
		if !variant && i == 0 && ref.Fetch == nil {
			return "", errors.New("this till cannot download images right now; save the images again to retry")
		}
		if !galleryfetch.ValidFileName(galleryfetch.FileName(prefix, i+1, ref.SHA256, "jpg")) {
			return "", fmt.Errorf("image %d of variant %s has no usable file name on this till", i+1, img.VariantID)
		}
	}
	beforeSHA := ""
	if !variant && len(img.Images) > 0 {
		raw, err := img.Images[0].Fetch(ctx)
		if err != nil {
			return "", err
		}
		pic, err := imaging.PrepareThumb(raw)
		if err != nil {
			if errors.Is(err, imaging.ErrTooManyPixels) {
				return "", errors.New("image 1 from the cloud has too many pixels for this till")
			}
			return "", errors.New("image 1 from the cloud could not be read as a PNG or JPEG")
		}
		beforeSHA = cloudsync.ServedImageSHA256(catalog.ItemThumbURL(img.ID))
		if err := imaging.WriteThumbPNG(pic, filepath.Join(itemAssetDir(img.ID), "thumb.png")); err != nil {
			return "", err
		}
	}
	// 2. the rows they will have; extras point at files the fetcher fills in
	rows := make([]data.GalleryImage, len(img.Images))
	keep := map[string]bool{}
	var specs []data.GalleryFileSpec
	for i, ref := range img.Images {
		if i == 0 && !variant {
			rows[i] = data.GalleryImage{Path: catalog.ItemThumbURL(img.ID), Alt: ref.Alt}
			continue
		}
		fn := galleryfetch.FileName(prefix, i+1, ref.SHA256, "jpg")
		keep[fn] = true
		url := galleryfetch.URL(img.ID, fn)
		rows[i] = data.GalleryImage{Path: url, Alt: ref.Alt}
		specs = append(specs, data.GalleryFileSpec{Path: url, SHA256: ref.SHA256})
	}
	// 3. rows in one transaction
	var before []data.GalleryImage
	var err error
	if variant {
		before, _ = repo.VariantGallery(ctx, img.ID, img.VariantID)
		err = repo.ReplaceVariantGallery(ctx, img.ID, img.VariantID, rows)
		if errors.Is(err, data.ErrItemNotFound) {
			removeGalleryFiles(img.ID, prefix, keepOnly(before))
			return "", cloudsync.NotOnTillYet(fmt.Sprintf("variant %s is not on item %s", img.VariantID, name))
		}
	} else {
		before, _ = repo.ItemGallery(ctx, img.ID)
		err = repo.ReplaceItemGallery(ctx, img.ID, rows)
	}
	if err != nil {
		return "", err
	}
	removeGalleryFiles(img.ID, prefix, keep)
	finishGallery(ctx, repo, img.ID, scope, specs)
	if d.GalleryFetcher != nil && len(specs) > 0 {
		d.GalleryFetcher.Nudge()
	}
	if !variant {
		catalog.RefreshBasketPhoto(ctx, d, repo, img.ID)
	}
	changed := !sameGallery(before, rows)
	if !variant && cloudsync.ServedImageSHA256(catalog.ItemThumbURL(img.ID)) != beforeSHA {
		changed = true
	}
	if changed || variant && len(before) == 0 {
		audit("cloud_catalog_image_set", map[string]any{"sha256": img.SHA256, "images": len(img.Images), "variant_id": img.VariantID})
	}
	if variant {
		return fmt.Sprintf("images set on a variant of item %s", name), nil
	}
	return fmt.Sprintf("images set on item %s", name), nil
}

// keepOnly turns existing rows' file names into a keep set (used when a write
// is refused after new files landed: only the previous files survive).
func keepOnly(rows []data.GalleryImage) map[string]bool {
	k := map[string]bool{}
	for _, r := range rows {
		k[filepath.Base(r.Path)] = true
	}
	return k
}

// galleryScope is the path prefix of the state rows one directive owns: an
// item's extras, or one variant's pictures.
func galleryScope(itemID, variantID string) string {
	if variantID != "" {
		return galleryfetch.AssetURLPrefix + itemID + "/v-" + variantID + "-"
	}
	return galleryfetch.AssetURLPrefix + itemID + "/g-"
}

// finishGallery records which files the new rows expect (pending until the
// fetcher has them) and rewrites the item's gallery.json for replicas. Best
// effort, like the superseded-file removal: the rows are the truth, and the
// fetcher's start-up pass rebuilds a missing manifest.
func finishGallery(ctx context.Context, repo *data.CatalogRepo, itemID, scope string, specs []data.GalleryFileSpec) {
	if err := repo.SyncGalleryStates(ctx, scope, specs); err != nil {
		logging.L().Errorf("gallery: record file states for item %s: %v", itemID, err)
	}
	if err := galleryfetch.RefreshManifest(ctx, repo, itemID); err != nil {
		logging.L().Errorf("gallery: write gallery.json for item %s: %v", itemID, err)
	}
}
