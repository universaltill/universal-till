package printtest

import (
	"bytes"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func band(widthBytes, rows int, fill byte) []byte {
	b := []byte{0x1d, 0x76, 0x30, 0x00, byte(widthBytes), 0, byte(rows), byte(rows >> 8)}
	return append(b, bytes.Repeat([]byte{fill}, widthBytes*rows)...)
}

func TestDecode_BothPaperWidths(t *testing.T) {
	for _, dots := range []int{576, 384} {
		var job []byte
		job = append(job, 0x1b, 0x40, 0x1b, 0x70, 0x00, 0x19, 0xfa, 0x1b, 0x61, 0x00)
		job = append(job, band(dots/8, 3, 0x80)...)
		job = append(job, band(dots/8, 2, 0x00)...)
		job = append(job, 0x1d, 0x68, 0x50, 0x1d, 0x77, 0x02, 0x1d, 0x48, 0x02, 0x1d, 0x6b, 0x49, 0x03, '{', 'B', 'A', '\n')
		job = append(job, 0x1d, 0x56, 0x42, 0x03)
		j, err := Decode(job)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, c := range j.Commands {
			names = append(names, c.Name)
		}
		want := "init drawer align raster raster barcode-height barcode-width barcode-hri barcode lf cut"
		if got := join(names); got != want {
			t.Errorf("%d: commands %q, want %q", dots, got, want)
		}
		if b := j.Image.Bounds(); b.Dx() != dots || b.Dy() != 5 {
			t.Errorf("image %v, want %dx5", b, dots)
		}
		if j.Image.GrayAt(0, 0).Y != 0 || j.Image.GrayAt(1, 0).Y != 255 || j.Image.GrayAt(0, 4).Y != 255 {
			t.Error("dots decoded wrongly")
		}
		path := filepath.Join(t.TempDir(), "job.png")
		if err := j.WritePNG(path); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if img, err := png.Decode(f); err != nil || img.Bounds().Dx() != dots {
			t.Errorf("png: %v %v", img, err)
		}
	}
}

func TestDecode_RejectsUnknownAndTruncated(t *testing.T) {
	for _, job := range [][]byte{[]byte("text"), {0x1b, 0x21, 0x00}, band(72, 4, 0)[:40], {0x1d, 0x76}} {
		if _, err := Decode(job); err == nil {
			t.Errorf("% x decoded", job)
		}
	}
}

func join(s []string) string {
	var b bytes.Buffer
	for i, v := range s {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(v)
	}
	return b.String()
}
