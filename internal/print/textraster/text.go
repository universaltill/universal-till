package textraster

import (
	"errors"
	"slices"
	"strings"
	"unicode"

	"github.com/go-text/typesetting/di"
	"github.com/go-text/typesetting/language"
	"github.com/go-text/typesetting/shaping"
	"golang.org/x/image/math/fixed"

	"github.com/universaltill/universal-till/internal/print/textraster/bidilevel"
)

// Base is the paragraph direction of a piece of text.
type Base int8

const (
	BaseLTR         = Base(bidilevel.LeftToRight)
	BaseRTL         = Base(bidilevel.RightToLeft)
	BaseFirstStrong = Base(bidilevel.Auto)
)

// Style is a text size in dots (the em square) and a weight.
type Style struct {
	Px     int
	Weight Weight
}

// maxRunes bounds one piece of text: far more than any receipt field, small
// enough that a runaway value cannot stall a print.
const maxRunes = 20000

var errTooLong = errors.New("text too long to draw")

// shapedRun is one level run as the shaper returned it: glyphs in visual
// order. missing[i] marks a character the font lacks.
type shapedRun struct {
	glyphs  []shaping.Glyph
	missing []bool
	advance fixed.Int26_6
}

// Line is one shaped and ordered row of text.
type Line struct {
	// Width is the advance of the row in dots.
	Width int
	style Style
	runs  []shapedRun
}

// Layout shapes text and wraps it into rows no wider than maxWidth dots,
// breaking at spaces; a single word wider than that breaks between glyph
// clusters, keeping every character. Runs of spaces collapse to one. maxWidth
// <= 0 means no wrapping. Empty text gives no rows.
func (e *Engine) Layout(text string, st Style, base Base, maxWidth int) ([]Line, error) {
	t := []rune(strings.Join(strings.FieldsFunc(text, isSpace), " "))
	if len(t) == 0 {
		return nil, nil
	}
	if len(t) > maxRunes {
		return nil, errTooLong
	}
	para, err := bidilevel.Resolve(t, int8(base))
	if err != nil {
		return nil, err
	}
	spans := [][2]int{{0, len(t)}}
	if maxWidth > 0 {
		spans = e.wrap(t, para.Levels(nil), st, fixed.I(maxWidth))
	}
	breaks := make([]int, len(spans))
	for i := range spans {
		if i+1 < len(spans) {
			breaks[i] = spans[i+1][0]
		} else {
			breaks[i] = len(t)
		}
	}
	levels := para.Levels(breaks)
	lines := make([]Line, len(spans))
	for i, s := range spans {
		row := t[s[0]:s[1]]
		ln := Line{style: st}
		var width fixed.Int26_6
		for _, r := range visualRuns(levels[s[0]:s[1]]) {
			sr := e.shape(row, r, st)
			width += sr.advance
			ln.runs = append(ln.runs, sr)
		}
		ln.Width = width.Ceil()
		lines[i] = ln
	}
	return lines, nil
}

// isSpace is the only break opportunity: a no-break space stays in its word.
func isSpace(r rune) bool { return r == ' ' }

// shape shapes one level run of row, with the whole row as context.
func (e *Engine) shape(row []rune, r run, st Style) shapedRun {
	in := shaping.Input{
		Text: row, RunStart: r.start, RunEnd: r.end,
		Direction: di.DirectionLTR, Script: language.Latin, Language: language.NewLanguage("en"),
		Face: e.faces[st.Weight], Size: fixed.I(st.Px),
	}
	if r.level%2 == 1 {
		in.Direction = di.DirectionRTL
	}
	if slices.ContainsFunc(row[r.start:r.end], func(c rune) bool { return unicode.Is(unicode.Arabic, c) }) {
		in.Script, in.Language = language.Arabic, language.NewLanguage("ar")
	}
	out := e.shaper.Shape(in)
	// The shaper owns out.Glyphs until the next call: keep a copy.
	sr := shapedRun{glyphs: slices.Clone(out.Glyphs), missing: make([]bool, len(out.Glyphs))}
	for i := range sr.glyphs {
		g := &sr.glyphs[i]
		// Glyph 0 is "not in this font". Vazirmatn's has no ink, so draw
		// our own box; an invisible control the font lacks stays invisible.
		if g.GlyphID == 0 {
			if c := g.TextIndex(); c >= 0 && c < len(row) && !invisible(row[c]) {
				sr.missing[i] = true
				g.Advance, g.XOffset, g.YOffset = fixed.I(boxAdvance(st.Px)), 0, 0
			}
		}
		sr.advance += g.Advance
	}
	return sr
}

func invisible(r rune) bool {
	return unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point)
}

func (e *Engine) width(t []rune, levels []int8, from, to int, st Style) fixed.Int26_6 {
	var w fixed.Int26_6
	row := t[from:to]
	for _, r := range visualRuns(levels[from:to]) {
		w += e.shape(row, r, st).advance
	}
	return w
}

// wrap returns the [start, end) rows of t. Arabic letters do not join across a
// space, so a row is as wide as its words and spaces: each word is shaped once.
func (e *Engine) wrap(t []rune, levels []int8, st Style, limit fixed.Int26_6) [][2]int {
	space := e.width([]rune{' '}, []int8{0}, 0, 1, st)
	var spans [][2]int
	start, end := -1, -1
	var width fixed.Int26_6
	emit := func() {
		if start >= 0 {
			spans = append(spans, [2]int{start, end})
		}
		start = -1
	}
	for from := 0; from < len(t); {
		to := from
		for to < len(t) && t[to] != ' ' {
			to++
		}
		w := e.width(t, levels, from, to, st)
		switch {
		case start >= 0 && width+space+w <= limit:
			end, width = to, width+space+w
		case w <= limit:
			emit()
			start, end, width = from, to, w
		default:
			emit()
			parts := e.splitWord(t, levels, from, to, st, limit)
			spans = append(spans, parts[:len(parts)-1]...)
			last := parts[len(parts)-1]
			start, end, width = last[0], last[1], e.width(t, levels, last[0], last[1], st)
		}
		from = to + 1
	}
	emit()
	return spans
}

// splitWord breaks one over-wide word between glyph clusters.
func (e *Engine) splitWord(t []rune, levels []int8, from, to int, st Style, limit fixed.Int26_6) [][2]int {
	// Advance per cluster, keyed by the first rune of the cluster.
	adv := make([]fixed.Int26_6, to-from)
	starts := make([]bool, to-from)
	word := t[from:to]
	for _, r := range visualRuns(levels[from:to]) {
		for _, g := range e.shape(word, r, st).glyphs {
			if i := g.TextIndex(); i >= 0 && i < len(word) {
				adv[i] += g.Advance
				starts[i] = true
			}
		}
	}
	var bounds []int // cluster starts, then the end
	for i := range starts {
		if i == 0 || starts[i] {
			bounds = append(bounds, from+i)
		}
	}
	bounds = append(bounds, to)

	var parts [][2]int
	for i := 0; i < len(bounds)-1; {
		j, w := i, fixed.Int26_6(0)
		for j < len(bounds)-1 && (j == i || w+adv[bounds[j]-from] <= limit) {
			w += adv[bounds[j]-from]
			j++
		}
		// Cutting a joined word changes the letter shapes at the cut.
		for j > i+1 && e.width(t, levels, bounds[i], bounds[j], st) > limit {
			j--
		}
		parts = append(parts, [2]int{bounds[i], bounds[j]})
		i = j
	}
	return parts
}
