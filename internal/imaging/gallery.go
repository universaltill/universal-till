package imaging

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"os"
	"path/filepath"
)

// GalleryMaxEdge bounds the longer edge of an extra gallery picture (position
// 2.. of an item gallery, ut-docs#7101, ADR-0218). Extras are viewed on a
// phone, tablet or till screen, never as a sale-screen tile, so they are kept
// at 1024 px and as JPEG: about a tenth of the 1600 px PNG the primary keeps.
const GalleryMaxEdge = 1024

// GalleryJPEGQuality is the JPEG quality of an extra gallery picture.
const GalleryJPEGQuality = 82

// PrepareGallery decodes raw (png/jpeg only, pixel-count bounded like
// PrepareThumb) and downscales it to GalleryMaxEdge, flattened onto white
// (JPEG has no alpha).
func PrepareGallery(raw []byte) (image.Image, error) {
	img, err := Decode(raw)
	if err != nil {
		return nil, err
	}
	img = DownscaleMaxEdge(img, GalleryMaxEdge)
	b := img.Bounds()
	flat := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(flat, flat.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(flat, flat.Bounds(), img, b.Min, draw.Over)
	return flat, nil
}

// WriteGalleryJPEG encodes img as JPEG at dst, creating dst's directory first,
// through a temp file and rename so a viewer never reads a half-written file.
func WriteGalleryJPEG(img image.Image, dst string) (int64, error) {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, fmt.Errorf("gallery dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".gallery-*.jpg")
	if err != nil {
		return 0, fmt.Errorf("gallery temp: %w", err)
	}
	name := tmp.Name()
	fail := func(step string, err error) (int64, error) {
		tmp.Close()
		os.Remove(name)
		return 0, fmt.Errorf("gallery %s: %w", step, err)
	}
	if err := jpeg.Encode(tmp, img, &jpeg.Options{Quality: GalleryJPEGQuality}); err != nil {
		return fail("encode", err)
	}
	if err := tmp.Close(); err != nil {
		return fail("close", err)
	}
	if err := os.Chmod(name, 0o644); err != nil {
		return fail("chmod", err)
	}
	st, err := os.Stat(name)
	if err != nil {
		return fail("stat", err)
	}
	if err := os.Rename(name, dst); err != nil {
		return fail("rename", err)
	}
	return st.Size(), nil
}
