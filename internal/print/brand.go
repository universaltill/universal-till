package print

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"strings"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"

	"github.com/universaltill/universal-till/internal/imaging"
)

// Header with the logo beside the shop name (ut-docs#7941, owner 2026-12-06):
// a thermal printer cannot put text beside a raster in text mode, so the logo
// and the name are drawn together into one 1-bit raster block.
const (
	brandHeight = 96 // dots: the header band
	brandGap    = 20 // dots between logo and name
	brandFont   = 30.0
)

// RasterBrand draws the logo and the shop name side by side and returns the
// GS v 0 block. logoRight puts the logo at the right edge and the name at the
// left edge; otherwise the logo is at the left and the name at the right edge.
// nil means "use the stacked layout instead": no logo, no name, a name with a
// character the font lacks (non-Latin scripts), or a decode failure.
func RasterBrand(logoPNG []byte, name string, logoRight bool) []byte {
	name = strings.TrimSpace(name)
	if len(logoPNG) == 0 || name == "" {
		return nil
	}
	logo, _, err := imaging.DecodeBoundedFormats(logoPNG, imaging.MaxPixels, rasterFormats)
	if err != nil {
		return nil
	}
	ttf, err := opentype.Parse(gobold.TTF)
	if err != nil {
		return nil
	}
	face, err := opentype.NewFace(ttf, &opentype.FaceOptions{Size: brandFont, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		return nil
	}
	defer face.Close()
	for _, r := range name {
		if _, ok := face.GlyphAdvance(r); !ok {
			return nil
		}
	}

	// Logo scaled to the band, keeping its proportions (at most a third wide).
	lb := logo.Bounds()
	lw, lh := lb.Dx(), lb.Dy()
	if lw == 0 || lh == 0 {
		return nil
	}
	h := brandHeight
	w := lw * h / lh
	if maxW := rasterMaxWidth / 3; w > maxW {
		w = maxW
		h = lh * w / lw
	}
	if w < 1 || h < 1 {
		return nil
	}

	canvas := image.NewGray(image.Rect(0, 0, rasterMaxWidth, brandHeight))
	draw.Draw(canvas, canvas.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	scaled := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			scaled.Set(x, y, logo.At(lb.Min.X+x*lw/w, lb.Min.Y+y*lh/h))
		}
	}
	flat := image.NewGray(scaled.Bounds()) // transparent = paper
	draw.Draw(flat, flat.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(flat, flat.Bounds(), scaled, image.Point{}, draw.Over)
	logoX := 0
	if logoRight {
		logoX = rasterMaxWidth - w
	}
	draw.Draw(canvas, image.Rect(logoX, (brandHeight-h)/2, logoX+w, (brandHeight-h)/2+h), flat, image.Point{}, draw.Src)

	// The name in the space beside the logo, wrapped to at most two lines.
	room := rasterMaxWidth - w - brandGap
	lines := wrapName(face, name, room)
	if lines == nil {
		return nil
	}
	m := face.Metrics()
	lineH := (m.Ascent + m.Descent).Ceil()
	top := (brandHeight - lineH*len(lines)) / 2
	for i, ln := range lines {
		adv := font.MeasureString(face, ln).Ceil()
		x := 0 // logo right: name at the left edge
		if !logoRight {
			x = rasterMaxWidth - adv // logo left: name at the right edge
		}
		d := &font.Drawer{Dst: canvas, Src: image.NewUniform(color.Black), Face: face,
			Dot: fixed.P(x, top+i*lineH+m.Ascent.Ceil())}
		d.DrawString(ln)
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, canvas); err != nil {
		return nil
	}
	return RasterLogo(buf.Bytes())
}

// wrapName splits name into at most two lines that each fit room dots; nil
// when it cannot fit.
func wrapName(face font.Face, name string, room int) []string {
	if font.MeasureString(face, name).Ceil() <= room {
		return []string{name}
	}
	words := strings.Fields(name)
	for cut := len(words) - 1; cut >= 1; cut-- {
		a, b := strings.Join(words[:cut], " "), strings.Join(words[cut:], " ")
		if font.MeasureString(face, a).Ceil() <= room && font.MeasureString(face, b).Ceil() <= room {
			return []string{a, b}
		}
	}
	return nil
}
