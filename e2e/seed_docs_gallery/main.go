// Command seed_docs_gallery gives a throwaway till one item (itm001, the demo
// catalogue's Coca-Cola) with a four-picture gallery, so the manual's
// `catalog-item-gallery` and `sell-gallery` screenshots and the gallery e2e
// spec (e2e/tests/item-gallery-7101.spec.ts) have something to show
// (ut-docs#7101, ADR-0218).
//
// It runs ONLY from run-till.sh under UT_DOCS_SHOTS_SEED_SALES=1 (the docs
// harness) and from run-till-gallery.sh (the gallery spec's own till); the
// shared e2e suite's tills stay gallery-free.
//
// DETERMINISM. The four pictures are generated from fixed arithmetic (no clock,
// no random, no network): a flat colour with a diagonal band and a stripe
// count, so each is visibly different. Go's PNG/JPEG encoders are
// deterministic, so the bytes are stable for a given Go version. The extras
// are written the way the till's own fetcher writes them (1024 px JPEG,
// g-<n>-<sha16>.jpg), with their gallery_file_state rows marked ready, and the
// item gets its gallery.json like a directive would write.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/galleryfetch"
	"github.com/universaltill/universal-till/internal/imaging"
	"github.com/universaltill/universal-till/internal/paths"
)

const itemID = "itm001"

var pictures = []struct {
	alt   string
	base  color.NRGBA
	bands int
}{
	{"Front of the can", color.NRGBA{R: 200, G: 30, B: 30, A: 255}, 2},
	{"Back of the can", color.NRGBA{R: 30, G: 90, B: 200, A: 255}, 3},
	{"Six-pack", color.NRGBA{R: 30, G: 150, B: 70, A: 255}, 4},
	{"On the shelf", color.NRGBA{R: 230, G: 170, B: 20, A: 255}, 5},
}

// picture draws one 1200x900 image: the base colour, a lighter diagonal band
// and `bands` darker vertical stripes.
func picture(base color.NRGBA, bands int) image.Image {
	const w, h = 1200, 900
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := base
			if d := x - y; d > 300 && d < 520 {
				c = color.NRGBA{R: min(255, base.R+70), G: min(255, base.G+70), B: min(255, base.B+70), A: 255}
			}
			if (x*bands*2/w)%2 == 1 && y > h*3/4 {
				c = color.NRGBA{R: base.R / 2, G: base.G / 2, B: base.B / 2, A: 255}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

func main() {
	dataDir := os.Getenv("UT_DATA_DIR")
	if dataDir == "" {
		fmt.Fprintln(os.Stderr, "seed_docs_gallery: UT_DATA_DIR must be set")
		os.Exit(1)
	}
	paths.Init(dataDir)
	conn, err := db.Open(filepath.Join(dataDir, "unitill-pos.db"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "seed_docs_gallery: open db: %v\n", err)
		os.Exit(1)
	}
	defer conn.Close()
	if err := seed(context.Background(), conn.DB); err != nil {
		fmt.Fprintf(os.Stderr, "seed_docs_gallery: %v\n", err)
		os.Exit(1)
	}
}

func seed(ctx context.Context, sqlDB *sql.DB) error {
	repo := data.NewCatalogRepo(sqlDB)
	dir := galleryfetch.ItemDir(itemID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var rows []data.GalleryImage
	var specs []data.GalleryFileSpec
	sizes := map[string]int64{}
	for i, p := range pictures {
		img := picture(p.base, p.bands)
		if i == 0 {
			if err := imaging.WriteThumbPNG(imaging.DownscaleMaxEdge(img, imaging.MaxThumbEdge), filepath.Join(dir, "thumb.png")); err != nil {
				return err
			}
			rows = append(rows, data.GalleryImage{Path: galleryfetch.URL(itemID, "thumb.png"), Alt: p.alt})
			continue
		}
		// a fixed fake checksum per picture: only its first 16 characters name the file
		sum := strings.Repeat(fmt.Sprintf("%x", i), 64)[:64]
		url := galleryfetch.URL(itemID, galleryfetch.FileName("g-", i+1, sum, "jpg"))
		dst, _ := galleryfetch.DiskPath(url)
		n, err := imaging.WriteGalleryJPEG(imaging.DownscaleMaxEdge(img, imaging.GalleryMaxEdge), dst)
		if err != nil {
			return err
		}
		rows = append(rows, data.GalleryImage{Path: url, Alt: p.alt})
		specs = append(specs, data.GalleryFileSpec{Path: url, SHA256: sum})
		sizes[url] = n
	}
	if err := repo.ReplaceItemGallery(ctx, itemID, rows); err != nil {
		return err
	}
	if err := repo.SyncGalleryStates(ctx, galleryfetch.AssetURLPrefix+itemID+"/g-", specs); err != nil {
		return err
	}
	for u, n := range sizes {
		if err := repo.SetGalleryState(ctx, u, data.GalleryReady, n, 0, 1); err != nil {
			return err
		}
	}
	return galleryfetch.RefreshManifest(ctx, repo, itemID)
}
