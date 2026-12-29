// Package printtest decodes a thermal print job back into the picture and the
// printer commands it holds, so tests can look at what would reach the paper.
// It is test support: no product code imports it.
package printtest

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
)

// Command is one printer command of a job.
type Command struct {
	Name string
	Raw  []byte // the whole command, parameters and data
	// WidthBytes and Height describe a "raster" command.
	WidthBytes, Height int
}

// Job is a decoded print job. Image stacks every raster block (logo, text
// bands, QR) top to bottom, as wide as the widest one.
type Job struct {
	Commands []Command
	Image    *image.Gray
}

// fixed lists the commands of constant length the till sends.
var fixed = []struct {
	prefix string
	length int
	name   string
}{
	{"\x1b@", 2, "init"},
	{"\x1bt", 3, "codepage"},
	{"\x1bp", 5, "drawer"},
	{"\x1ba", 3, "align"},
	{"\x1bE", 3, "bold"},
	{"\x1d!", 3, "size"},
	{"\x1dh", 3, "barcode-height"},
	{"\x1dw", 3, "barcode-width"},
	{"\x1dH", 3, "barcode-hri"},
	{"\x1dVB", 4, "cut"},
	{"\n", 1, "lf"},
}

// Decode parses job. It fails on any byte that is not part of a command it
// knows, so printed text (which a drawn job must not hold) is an error.
func Decode(job []byte) (*Job, error) {
	out := &Job{}
	width, height := 0, 0
	for i := 0; i < len(job); {
		rest := job[i:]
		c, err := next(rest)
		if err != nil {
			return nil, fmt.Errorf("offset %d: %w", i, err)
		}
		out.Commands = append(out.Commands, c)
		if c.Name == "raster" {
			width, height = max(width, c.WidthBytes*8), height+c.Height
		}
		i += len(c.Raw)
	}
	out.Image = image.NewGray(image.Rect(0, 0, width, height))
	for i := range out.Image.Pix {
		out.Image.Pix[i] = 0xff
	}
	y := 0
	for _, c := range out.Commands {
		if c.Name != "raster" {
			continue
		}
		data := c.Raw[8:]
		for row := range c.Height {
			for x := range c.WidthBytes * 8 {
				if data[row*c.WidthBytes+x/8]&(0x80>>(x%8)) != 0 {
					out.Image.SetGray(x, y+row, color.Gray{})
				}
			}
		}
		y += c.Height
	}
	return out, nil
}

func next(b []byte) (Command, error) {
	take := func(name string, n int) (Command, error) {
		if n > len(b) {
			return Command{}, fmt.Errorf("truncated %s command", name)
		}
		return Command{Name: name, Raw: b[:n]}, nil
	}
	has := func(p string) bool { return len(b) >= len(p) && string(b[:len(p)]) == p }
	switch {
	case has("\x1dv0"):
		if len(b) < 8 {
			return Command{}, fmt.Errorf("truncated raster header")
		}
		w, h := int(b[4])|int(b[5])<<8, int(b[6])|int(b[7])<<8
		c, err := take("raster", 8+w*h)
		c.WidthBytes, c.Height = w, h
		return c, err
	case has("\x1dkI"):
		if len(b) < 4 {
			return Command{}, fmt.Errorf("truncated barcode header")
		}
		return take("barcode", 4+int(b[3]))
	}
	for _, f := range fixed {
		if has(f.prefix) {
			return take(f.name, f.length)
		}
	}
	return Command{}, fmt.Errorf("unknown bytes % x", b[:min(len(b), 4)])
}

// WritePNG writes the job's picture to path.
func (j *Job) WritePNG(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := png.Encode(f, j.Image); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
