package print

import (
	"bytes"
	_ "image/gif" // logo decode: registers the decoder DecodeBoundedFormats
	// below dispatches to for a gif logo — internal/imaging itself only
	// registers jpeg/png (ut-docs#1417).

	"github.com/universaltill/universal-till/internal/imaging"
	"github.com/universaltill/universal-till/internal/print/textraster"
)

// rasterFormats is RasterLogo's own decode allowlist — wider than
// imaging.DefaultFormats (png/jpeg only) because receipt logos are a
// genuine, user-facing GIF upload path
// (web/ui/pages/receipt_designer.html's file picker advertises
// image/gif). ut-docs#1417: bounding RasterLogo's decode must not
// silently break that.
var rasterFormats = map[string]bool{"png": true, "jpeg": true, "gif": true}

// Receipt logo (docs: receipt-designer.md follow-up): the owner's PNG is
// rendered at the top of every thermal document via ESC/POS raster mode
// GS v 0 — universally supported, no printer-side logo registration.

const (
	// rasterMaxWidth is the printable dot width of a standard 80mm head.
	rasterMaxWidth = 576
	// rasterMaxHeight keeps a mis-sized upload from feeding paper forever.
	rasterMaxHeight = 240
	// rasterThreshold: luma below this prints black (0–255).
	rasterThreshold = 160
)

// RasterLogo converts an uploaded image to a GS v 0 block, downscaling to
// the printable width and thresholding to 1-bit. Returns nil when the
// image can't be decoded — a receipt without a logo beats no receipt.
func RasterLogo(imgBytes []byte) []byte {
	img, _, err := imaging.DecodeBoundedFormats(imgBytes, imaging.MaxPixels, rasterFormats)
	if err != nil {
		return nil
	}
	bounds := img.Bounds()
	srcW, srcH := bounds.Dx(), bounds.Dy()
	if srcW == 0 || srcH == 0 {
		return nil
	}

	w, h := srcW, srcH
	if w > rasterMaxWidth {
		h = h * rasterMaxWidth / w
		w = rasterMaxWidth
	}
	if h > rasterMaxHeight {
		w = w * rasterMaxHeight / h
		h = rasterMaxHeight
	}
	if w == 0 || h == 0 {
		return nil
	}

	widthBytes := (w + 7) / 8
	data := make([]byte, widthBytes*h)
	for y := range h {
		for x := range w {
			// Nearest-neighbour sample; logos are flat art, not photos.
			sx := bounds.Min.X + x*srcW/w
			sy := bounds.Min.Y + y*srcH/h
			r, g, bl, a := img.At(sx, sy).RGBA()
			// Transparent = paper (white).
			if a < 0x8000 {
				continue
			}
			// Rec. 601 luma on the 16-bit channels.
			luma := (299*r + 587*g + 114*bl) / 1000 >> 8
			if luma < rasterThreshold {
				data[y*widthBytes+x/8] |= 0x80 >> (x % 8)
			}
		}
	}

	var out bytes.Buffer
	// GS v 0 m xL xH yL yH data — m=0 normal density.
	out.Write([]byte{0x1d, 0x76, 0x30, 0x00,
		byte(widthBytes & 0xff), byte(widthBytes >> 8),
		byte(h & 0xff), byte(h >> 8)})
	out.Write(data)
	return out.Bytes()
}

// bandRows is the tallest GS v 0 block a drawn job sends: 8,640 bytes of data
// at 576 dots, half of what a logo may already send, for small printer
// buffers (ADR-0294).
const bandRows = 120

// rasterBands writes a drawn canvas as consecutive GS v 0 blocks of at most
// bandRows rows, with nothing between them. A block ends on an all-white row
// whenever one is within the limit, so a printer that pauses between blocks
// does not do it through a letter.
func rasterBands(b *bytes.Buffer, c *textraster.Canvas) {
	stride, pix := c.Stride(), c.Bytes()
	white := func(y int) bool {
		for _, v := range pix[y*stride : (y+1)*stride] {
			if v != 0 {
				return false
			}
		}
		return true
	}
	for y, h := 0, c.Height(); y < h; {
		end := min(y+bandRows, h)
		if end < h {
			for e := end; e > y; e-- {
				if white(e - 1) {
					end = e
					break
				}
			}
		}
		rows := end - y
		b.Write([]byte{0x1d, 0x76, 0x30, 0x00,
			byte(stride), byte(stride >> 8),
			byte(rows), byte(rows >> 8)})
		b.Write(pix[y*stride : end*stride])
		y = end
	}
}
