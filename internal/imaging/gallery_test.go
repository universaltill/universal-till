package imaging

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func solidPNG(t *testing.T, w, h int, c color.NRGBA) []byte {
	t.Helper()
	im := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			im.SetNRGBA(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, im); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestPrepareGallery_DownscalesTo1024AndWritesJPEG(t *testing.T) {
	img, err := PrepareGallery(solidPNG(t, 2400, 1800, color.NRGBA{R: 200, A: 255}))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 1024 || b.Dy() != 768 {
		t.Fatalf("size %dx%d, want 1024x768", b.Dx(), b.Dy())
	}
	dst := filepath.Join(t.TempDir(), "sub", "g-2-aaaaaaaaaaaaaaaa.jpg")
	n, err := WriteGalleryJPEG(img, dst)
	if err != nil || n <= 0 {
		t.Fatalf("write: %d %v", n, err)
	}
	raw, _ := os.ReadFile(dst)
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width != 1024 || cfg.Height != 768 {
		t.Fatalf("not a 1024x768 JPEG: %+v %v", cfg, err)
	}
	if int64(len(raw)) != n {
		t.Fatalf("reported %d bytes, file has %d", n, len(raw))
	}
}

func TestPrepareGallery_TransparentPNGIsFlattenedOnWhite(t *testing.T) {
	img, err := PrepareGallery(solidPNG(t, 10, 10, color.NRGBA{A: 0}))
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, a := img.At(5, 5).RGBA()
	if r>>8 != 255 || g>>8 != 255 || b>>8 != 255 || a>>8 != 255 {
		t.Fatalf("transparent pixel = %d %d %d %d, want opaque white", r>>8, g>>8, b>>8, a>>8)
	}
}

func TestPrepareGallery_RefusesGarbage(t *testing.T) {
	if _, err := PrepareGallery([]byte("not an image")); err == nil {
		t.Fatal("garbage must be refused")
	}
}
