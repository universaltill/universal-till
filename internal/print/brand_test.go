package print

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func brandLogo(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 200, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 200; x++ {
			img.Set(x, y, color.Black)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestRasterBrand_LatinNameBothSides(t *testing.T) {
	for _, right := range []bool{false, true} {
		if got := RasterBrand(brandLogo(t), "Aravira Barbers", right); len(got) == 0 {
			t.Errorf("logoRight=%v: no raster for a Latin name", right)
		}
	}
}

func TestRasterBrand_FallsBackWhenItCannotDrawTheName(t *testing.T) {
	if got := RasterBrand(brandLogo(t), "日本の理髪店", false); got != nil {
		t.Error("a name with glyphs the font lacks must fall back to the stacked layout (nil)")
	}
	if got := RasterBrand(brandLogo(t), "   ", false); got != nil {
		t.Error("an empty name must fall back (nil)")
	}
	if got := RasterBrand(nil, "Shop", false); got != nil {
		t.Error("no logo must fall back (nil)")
	}
}

func TestRasterBrand_NameTooLongForTwoLinesFallsBack(t *testing.T) {
	if got := RasterBrand(brandLogo(t), "Abcdefghijklmnopqrstuvwxyzabcdefghijklmnopqrstuvwxyz", false); got != nil {
		t.Error("an unbreakable over-long name must fall back (nil)")
	}
}
