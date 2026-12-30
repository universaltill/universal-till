package pages

import (
	"image/color"
	"testing"
)

// Own colour (owner 2026-12-29): exactly "#rrggbb"; the tile's own colour
// stays limited to the palette.
func TestCutoutBackground_Custom(t *testing.T) {
	if c, ok := cutoutBackground("custom", "#12ab3f"); !ok || c != (color.RGBA{R: 0x12, G: 0xab, B: 0x3f, A: 0xff}) {
		t.Fatalf("custom = %v %v", c, ok)
	}
	for _, bad := range []string{"", "12ab3f", "#fff", "#12ab3f00", "red", "url(x)"} {
		if _, ok := cutoutBackground("custom", bad); ok {
			t.Errorf("custom accepted %q", bad)
		}
	}
	if _, ok := cutoutBackground("tile", "#12ab3f"); ok {
		t.Error("tile must stay a palette colour")
	}
}
