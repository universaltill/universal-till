package pages

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"testing"

	"github.com/universaltill/universal-till/internal/imaging"
)

func logoPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, w, h))
	for y := 0; y < h; y += 8 {
		for x := 0; x < w; x++ {
			img.SetGray(x, y, color.Gray{Y: 0})
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// ut-docs#7941: a 4096x4096 logo (the shop's own artwork) is accepted and
// stored as a PNG with a longest edge of 1024.
func TestReceiptLogoNormalise_BigLogoIsScaledDown(t *testing.T) {
	out, err := receiptLogoNormalise(logoPNG(t, 4096, 4096))
	if err != nil {
		t.Fatalf("4096x4096 logo rejected: %v", err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil || format != "png" {
		t.Fatalf("stored logo is %q (err %v), want png", format, err)
	}
	if cfg.Width != 1024 || cfg.Height != 1024 {
		t.Errorf("stored logo is %dx%d, want 1024x1024", cfg.Width, cfg.Height)
	}
}

func TestReceiptLogoNormalise_SmallLogoKeepsItsSize(t *testing.T) {
	out, err := receiptLogoNormalise(logoPNG(t, 300, 100))
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, _ := image.DecodeConfig(bytes.NewReader(out))
	if cfg.Width != 300 || cfg.Height != 100 {
		t.Errorf("stored logo is %dx%d, want 300x100", cfg.Width, cfg.Height)
	}
}

func TestReceiptLogoNormalise_OverTheCapIsTooBigNotUnreadable(t *testing.T) {
	_, err := receiptLogoNormalise(logoPNG(t, 4200, 4200))
	if !errors.Is(err, imaging.ErrTooManyPixels) {
		t.Fatalf("err = %v, want imaging.ErrTooManyPixels", err)
	}
}

func TestReceiptLogoNormalise_NotAnImage(t *testing.T) {
	if _, err := receiptLogoNormalise([]byte("hello")); err == nil || errors.Is(err, imaging.ErrTooManyPixels) {
		t.Fatalf("err = %v, want a plain decode error", err)
	}
}
