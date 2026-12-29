// Package textraster shapes, orders, wraps and draws lines of text into a
// 1-bit picture with a font embedded in the binary (ADR-0294). It knows
// nothing about receipts or ESC/POS, reads no file and opens no connection.
package textraster

import (
	"bytes"
	_ "embed"
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/go-text/typesetting/font"
	"github.com/go-text/typesetting/shaping"
)

//go:embed fonts/Vazirmatn-Regular.ttf
var regularTTF []byte

//go:embed fonts/Vazirmatn-Bold.ttf
var boldTTF []byte

// Weight selects one of the two embedded faces.
type Weight uint8

const (
	Regular Weight = iota
	Bold
)

// parseCount counts font parses; a test holds it at one per process.
var parseCount atomic.Int32

var parsed = sync.OnceValues(func() ([2]*font.Font, error) {
	parseCount.Add(1)
	return parseFonts(regularTTF, boldTTF)
})

func parseFonts(regular, bold []byte) (out [2]*font.Font, err error) {
	for i, data := range [2][]byte{regular, bold} {
		face, err := font.ParseTTF(bytes.NewReader(data))
		if err != nil {
			return out, fmt.Errorf("parse embedded font %d: %w", i, err)
		}
		out[i] = face.Font
	}
	return out, nil
}

// Engine lays out and draws text for one job. The parsed fonts are shared by
// the process; the faces and the shaper keep caches, so an Engine is not safe
// for concurrent use: make one per job.
type Engine struct {
	faces  [2]*font.Face
	shaper shaping.HarfbuzzShaper
}

// New returns an Engine, parsing the embedded fonts on first use.
func New() (*Engine, error) {
	fonts, err := parsed()
	if err != nil {
		return nil, err
	}
	return &Engine{faces: [2]*font.Face{font.NewFace(fonts[Regular]), font.NewFace(fonts[Bold])}}, nil
}
