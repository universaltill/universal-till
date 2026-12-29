package textraster

import (
	"image"

	ot "github.com/go-text/typesetting/font/opentype"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"
)

// threshold: a dot prints when the glyph covers at least half of it.
const threshold = 0x80

// Canvas is a growing 1-bit picture, packed as ESC/POS raster data: one bit
// per dot, most significant first, 1 = black, Stride bytes per row.
type Canvas struct {
	width, stride int
	pix           []byte
	next          int // top of the next row
	above         int // dot rows added above row 0
}

// NewCanvas returns an empty canvas width dots wide.
func NewCanvas(width int) *Canvas { return &Canvas{width: width, stride: (width + 7) / 8} }

// Width is the canvas width in dots.
func (c *Canvas) Width() int { return c.width }

// Stride is the number of bytes per dot row.
func (c *Canvas) Stride() int { return c.stride }

// Height is the number of dot rows, including ink above the first
// reserved row and below the last.
func (c *Canvas) Height() int { return len(c.pix) / c.stride }

// Bytes is the picture, Height rows of Stride bytes.
func (c *Canvas) Bytes() []byte { return c.pix }

// Reset empties the canvas.
func (c *Canvas) Reset() { c.pix, c.next, c.above = c.pix[:0], 0, 0 }

// Advance reserves a row of pitch dots and returns its top.
func (c *Canvas) Advance(pitch int) int {
	top := c.next
	c.next += pitch
	c.grow(c.next)
	return top
}

func (c *Canvas) grow(height int) {
	if n := (c.above+height)*c.stride - len(c.pix); n > 0 {
		c.pix = append(c.pix, make([]byte, n)...)
	}
}

// raise adds rows above the picture, for ink that stands over the first row
// (marks on tall letters). Row numbers already handed out stay valid.
func (c *Canvas) raise(rows int) {
	c.pix = append(make([]byte, rows*c.stride, rows*c.stride+len(c.pix)), c.pix...)
	c.above += rows
}

// set blackens one dot; dots off the sides are dropped.
func (c *Canvas) set(x, y int) {
	if x < 0 || x >= c.width {
		return
	}
	if y < -c.above {
		c.raise(-c.above - y)
	}
	c.grow(y + 1)
	c.pix[(c.above+y)*c.stride+x/8] |= 0x80 >> (x % 8)
}

// Fill blackens a rectangle.
func (c *Canvas) Fill(x, y, w, h int) {
	for yy := y; yy < y+h; yy++ {
		for xx := x; xx < x+w; xx++ {
			c.set(xx, yy)
		}
	}
}

// The missing-glyph box: half an em wide, 0.7 em high, 2-dot stroke, with one
// dot of space on each side.
const boxStroke = 2

func boxAdvance(px int) int { return px/2 + 2 }

func (c *Canvas) box(x, baseline, px int) {
	w, h := px/2, px*7/10
	top := baseline - h
	c.Fill(x, top, w, boxStroke)
	c.Fill(x, baseline-boxStroke, w, boxStroke)
	c.Fill(x, top, boxStroke, h)
	c.Fill(x+w-boxStroke, top, boxStroke, h)
}

// Draw draws ln with its left edge at x and its baseline at baseline.
func (e *Engine) Draw(c *Canvas, ln Line, x, baseline int) {
	px := ln.style.Px
	face := e.faces[ln.style.Weight]
	// Room around the row for stacked marks, descenders and side bearings.
	pad, above, height := px, 2*px, 3*px
	img := image.NewAlpha(image.Rect(0, 0, ln.Width+2*pad, height))
	z := vector.NewRasterizer(img.Rect.Dx(), img.Rect.Dy())
	scale := float32(px) / float32(face.Upem())
	pen := fixed.I(pad)
	for _, r := range ln.runs {
		for i, g := range r.glyphs {
			if r.missing[i] {
				c.box(x+pen.Round()-pad+1, baseline, px)
				pen += g.Advance
				continue
			}
			if outline, ok := face.GlyphDataOutline(g.GlyphID); ok {
				ox := float32(pen+g.XOffset) / 64
				oy := float32(above) - float32(g.YOffset)/64
				at := func(p ot.SegmentPoint) (float32, float32) { return ox + p.X*scale, oy - p.Y*scale }
				for _, s := range outline.Segments {
					ax, ay := at(s.Args[0])
					switch s.Op {
					case ot.SegmentOpMoveTo:
						z.ClosePath()
						z.MoveTo(ax, ay)
					case ot.SegmentOpLineTo:
						z.LineTo(ax, ay)
					case ot.SegmentOpQuadTo:
						bx, by := at(s.Args[1])
						z.QuadTo(ax, ay, bx, by)
					case ot.SegmentOpCubeTo:
						bx, by := at(s.Args[1])
						cx, cy := at(s.Args[2])
						z.CubeTo(ax, ay, bx, by, cx, cy)
					}
				}
				z.ClosePath()
			}
			pen += g.Advance
		}
	}
	z.Draw(img, img.Rect, image.Opaque, image.Point{})
	for yy := 0; yy < img.Rect.Dy(); yy++ {
		row := img.Pix[yy*img.Stride:][:img.Rect.Dx()]
		for xx, a := range row {
			if a >= threshold {
				c.set(x+xx-pad, baseline-above+yy)
			}
		}
	}
}
