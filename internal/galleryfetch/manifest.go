package galleryfetch

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/itemimages"
)

// manifestMaxBytes caps what a replica reads (10 pictures x 1 + variants).
const manifestMaxBytes = 64 << 10

// ManifestImage is one picture in gallery.json.
type ManifestImage struct {
	File  string `json:"file"`
	Alt   string `json:"alt,omitempty"`
	SHA16 string `json:"sha16,omitempty"`
}

// Manifest is items/<id>/gallery.json: the order and alt of an item's
// pictures (File "thumb.png" is the primary) and of each variant's.
type Manifest struct {
	V        int                        `json:"v"`
	Images   []ManifestImage            `json:"images"`
	Variants map[string][]ManifestImage `json:"variants,omitempty"`
}

// WriteManifest writes the item's manifest atomically (temp + rename), after
// creating the item directory. An empty manifest removes the file.
func WriteManifest(itemID string, m Manifest) error {
	if !itemimages.ValidID(itemID) {
		return fmt.Errorf("item id %q is not valid", itemID)
	}
	dir := ItemDir(itemID)
	dst := filepath.Join(dir, ManifestName)
	if len(m.Images) == 0 && len(m.Variants) == 0 {
		if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	m.V = 1
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("gallery manifest dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".gallery-json-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o644); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, dst); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// ReadManifest reads an item's manifest. Missing, oversize, invalid or
// carrying an unsafe file name = ok false (callers fall back to the primary
// only; never an error).
func ReadManifest(itemID string) (Manifest, bool) {
	var m Manifest
	if !itemimages.ValidID(itemID) {
		return m, false
	}
	f, err := os.Open(filepath.Join(ItemDir(itemID), ManifestName))
	if err != nil {
		return m, false
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, manifestMaxBytes+1))
	if err != nil || len(raw) > manifestMaxBytes {
		return m, false
	}
	if json.Unmarshal(raw, &m) != nil || m.V != 1 {
		return Manifest{}, false
	}
	safe := func(list []ManifestImage) bool {
		for _, im := range list {
			if im.File != "thumb.png" && !ValidFileName(im.File) {
				return false
			}
		}
		return true
	}
	if !safe(m.Images) {
		return Manifest{}, false
	}
	for _, v := range m.Variants {
		if !safe(v) {
			return Manifest{}, false
		}
	}
	return m, true
}

// BuildManifest composes an item's manifest from its item_images rows.
func BuildManifest(ctx context.Context, repo *data.CatalogRepo, itemID string) (Manifest, error) {
	var m Manifest
	toList := func(imgs []data.GalleryImage) []ManifestImage {
		out := make([]ManifestImage, 0, len(imgs))
		for _, g := range imgs {
			_, file, ok := SplitURL(g.Path)
			if !ok {
				if filepath.Base(g.Path) != "thumb.png" {
					continue
				}
				file = "thumb.png"
			}
			out = append(out, ManifestImage{File: file, Alt: g.Alt})
		}
		return out
	}
	imgs, err := repo.ItemGallery(ctx, itemID)
	if err != nil {
		return m, err
	}
	m.Images = toList(imgs)
	vids, err := repo.VariantGalleryIDs(ctx, itemID)
	if err != nil {
		return m, err
	}
	for _, v := range vids {
		vi, err := repo.VariantGallery(ctx, itemID, v)
		if err != nil {
			return m, err
		}
		if l := toList(vi); len(l) > 0 {
			if m.Variants == nil {
				m.Variants = map[string][]ManifestImage{}
			}
			m.Variants[v] = l
		}
	}
	return m, nil
}

// RefreshManifest rewrites (or removes) an item's gallery.json from its rows.
// Called by the main till after a directive's rows commit. Only a gallery of
// more than one picture is worth a manifest: a lone primary needs none.
func RefreshManifest(ctx context.Context, repo *data.CatalogRepo, itemID string) error {
	m, err := BuildManifest(ctx, repo, itemID)
	if err != nil {
		return err
	}
	if len(m.Images) <= 1 && len(m.Variants) == 0 {
		m = Manifest{}
	}
	return WriteManifest(itemID, m)
}
