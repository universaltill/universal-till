package textraster

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"golang.org/x/image/math/fixed"

	"github.com/universaltill/universal-till/internal/print/textraster/bidilevel"
)

func engine(t testing.TB) *Engine {
	t.Helper()
	e, err := New()
	if err != nil {
		t.Fatal(err)
	}
	return e
}

type glyph struct {
	name       string
	index      int // first rune of the cluster
	runes      int
	advance    fixed.Int26_6
	missingBox bool
}

// logicalGlyphs shapes one right-to-left word and returns its glyphs in
// logical order.
func logicalGlyphs(t *testing.T, e *Engine, s string) []glyph {
	t.Helper()
	text := []rune(s)
	sr := e.shape(text, run{start: 0, end: len(text), level: 1}, Style{Px: 24})
	var out []glyph
	for i, g := range sr.glyphs {
		out = append(out, glyph{e.faces[Regular].GlyphName(g.GlyphID), g.TextIndex(), g.RunesCount(), g.Advance, sr.missing[i]})
	}
	slices.Reverse(out) // the shaper returns right-to-left runs in visual order
	return out
}

func names(gs []glyph) []string {
	out := make([]string, len(gs))
	for i, g := range gs {
		out[i] = g.name
	}
	return out
}

// AC5 and AC13: joining, ligature, ZWNJ and marks, at glyph level.
func TestShaping(t *testing.T) {
	e := engine(t)
	if got, want := names(logicalGlyphs(t, e, "محمد")), []string{"uniFEE3", "uniFEA4", "uniFEE4", "uniFEAA"}; !slices.Equal(got, want) {
		t.Errorf("محمد: %v, want %v", got, want)
	}
	if got, want := names(logicalGlyphs(t, e, "لا")), []string{"uniFEFB"}; !slices.Equal(got, want) {
		t.Errorf("لا: %v, want %v", got, want)
	}

	// Persian "باقی‌مانده": the ZWNJ (rune 4) stops the join and draws nothing.
	text := "باقی\u200cمانده"
	byIndex := map[int]glyph{}
	for _, g := range logicalGlyphs(t, e, text) {
		byIndex[g.index] = g
	}
	if g := byIndex[3]; g.name != "uniFBFD" {
		t.Errorf("letter before ZWNJ: %s, want the final form uniFBFD", g.name)
	}
	if g, ok := byIndex[4]; ok && (g.advance != 0 || g.missingBox) {
		t.Errorf("ZWNJ draws something: %+v", g)
	}
	if g := byIndex[5]; g.name != "uniFEE3" {
		t.Errorf("letter after ZWNJ: %s, want the initial form uniFEE3", g.name)
	}

	// Harakat stay in the cluster of the letter they sit on.
	marked := []rune("مُحَمَّد")
	gs := logicalGlyphs(t, e, string(marked))
	covered, marks := 0, 0
	seen := map[int]bool{}
	for _, g := range gs {
		if !seen[g.index] {
			seen[g.index] = true
			covered += g.runes
			if r := marked[g.index]; r == '\u064f' || r == '\u064e' || r == '\u0651' {
				t.Errorf("a mark starts its own cluster at rune %d", g.index)
			}
		}
		if g.advance == 0 {
			marks++
		}
		if g.missingBox {
			t.Errorf("missing glyph in %s", string(marked))
		}
	}
	if covered != len(marked) || len(seen) != 4 || marks < 3 {
		t.Errorf("clusters %d, runes covered %d of %d, mark glyphs %d", len(seen), covered, len(marked), marks)
	}
}

// visual returns the runs of s in left-to-right order, isolates removed.
func visual(t *testing.T, s string, base Base) []string {
	t.Helper()
	text := []rune(s)
	para, err := bidilevel.Resolve(text, int8(base))
	if err != nil {
		t.Fatal(err)
	}
	levels := para.Levels(nil)
	var out []string
	for _, r := range visualRuns(levels) {
		part := strings.Map(func(c rune) rune {
			if c >= '\u2066' && c <= '\u2069' {
				return -1
			}
			return c
		}, string(text[r.start:r.end]))
		if part != "" {
			out = append(out, fmt.Sprintf("%s|%d", part, r.level))
		}
	}
	return out
}

// AC6, including the case go-text's own bidi gets wrong (levels 2 and 0
// merged into one run).
func TestVisualRunOrder(t *testing.T) {
	cases := []struct {
		text string
		base Base
		want []string
	}{
		{"قهوة عربية 2 x 12.50 QAR Latte", BaseRTL, []string{"x 12.50 QAR Latte|2", " |1", "2|2", "قهوة عربية |1"}},
		{"قهوة عربية 2 x 12.50 QAR Latte", BaseLTR, []string{"2|2", "قهوة عربية |1", " x 12.50 QAR Latte|0"}},
		{"قهوة 250 Latte", BaseLTR, []string{"250|2", "قهوة |1", " Latte|0"}},
		{"\u20662\u2069 × \u2068Latte (large)\u2069", BaseRTL, []string{"Latte (large)|2", " × |1", "2|2"}},
	}
	for _, c := range cases {
		if got := visual(t, c.text, c.base); !slices.Equal(got, c.want) {
			t.Errorf("%q base %d:\n got %q\nwant %q", c.text, c.base, got, c.want)
		}
	}
}

// AC12: every character a receipt in Arabic, Persian, English or Turkish needs.
func TestFontCoverage(t *testing.T) {
	sets := []string{
		"ءآأؤإئابةتثجحخدذرزسشصضطظعغفقكلمنهوىيًٌٍَُِّْٰٱ", // Arabic
		"پچژگکیۀهٔ\u200c", // Persian
		"٠١٢٣٤٥٦٧٨٩۰۱۲۳۴۵۶۷۸۹0123456789٫٬٪",
		"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz",
		"ÇĞİÖŞÜçğıöşü",
		"،؛؟«».,:;!?'\"()[]{}/\\-_–—+*×%#&@=<>…•",
		"﷼€£$₺ر.ق",
	}
	e := engine(t)
	for _, face := range e.faces {
		for _, set := range sets {
			for _, r := range set {
				if _, ok := face.NominalGlyph(r); !ok {
					t.Errorf("no glyph for %q U+%04X", r, r)
				}
			}
		}
	}
}

func ink(c *Canvas) (n int) {
	for _, b := range c.Bytes() {
		for ; b != 0; b &= b - 1 {
			n++
		}
	}
	return n
}

func drawn(t *testing.T, s string) (*Canvas, []Line) {
	t.Helper()
	e := engine(t)
	lines, err := e.Layout(s, Style{Px: 24}, BaseFirstStrong, 576)
	if err != nil {
		t.Fatal(err)
	}
	c := NewCanvas(576)
	for _, ln := range lines {
		e.Draw(c, ln, 0, c.Advance(36)+25)
	}
	return c, lines
}

// AC11: a character the font lacks leaves a visible box; invisible controls
// leave nothing.
func TestMissingGlyphBox(t *testing.T) {
	for _, s := range []string{"漢", "😀", "Ж", "א"} {
		c, lines := drawn(t, s)
		if ink(c) < 20 || lines[0].Width != boxAdvance(24) {
			t.Errorf("%q: ink %d, width %d", s, ink(c), lines[0].Width)
		}
	}
	c, _ := drawn(t, "\u200e\u200f\u061c\u2067\u2069\u200c\u200d\ufe0f\u00ad")
	if ink(c) != 0 {
		t.Errorf("invisible controls left %d dots of ink", ink(c))
	}
}

// ut-docs#8892 B2: marks above the letters of the first row are kept: the row
// has the ink it has further down the paper, and a second cell drawn at the
// same top stays level with the first.
func TestInkAboveTheFirstRow(t *testing.T) {
	e := engine(t)
	lines, err := e.Layout("آلُ الْأَسْوَاقِ", Style{Px: 44, Weight: Bold}, BaseRTL, 0)
	if err != nil {
		t.Fatal(err)
	}
	picture := func(blank int) *Canvas {
		c := NewCanvas(576)
		if blank > 0 {
			c.Advance(blank)
		}
		top := c.Advance(64)
		e.Draw(c, lines[0], 0, top+44)
		e.Draw(c, lines[0], 280, top+44)
		return c
	}
	first, lower := picture(0), picture(100)
	if first.Height() <= 64 {
		t.Fatalf("no ink above the row: %d dot rows", first.Height())
	}
	if a, b := first.Bytes(), lower.Bytes(); !bytes.Equal(a, b[len(b)-len(a):]) || ink(first) != ink(lower) {
		t.Errorf("first row differs: %d dots of ink, %d further down", ink(first), ink(lower))
	}
	first.Reset()
	if top := first.Advance(36); top != 0 || first.Height() != 36 {
		t.Errorf("after Reset: top %d, height %d", top, first.Height())
	}
}

func TestLayoutWraps(t *testing.T) {
	e := engine(t)
	long := strings.Repeat("قهوة عربية ", 8) + "Latte"
	signature := strings.Repeat("aB3+/x9Q", 16)
	for _, s := range []string{long, signature, "مممممممممممممممممممممممممممممممممممممممممممممممممممممممممممممممم"} {
		lines, err := e.Layout(s, Style{Px: 24}, BaseRTL, 200)
		if err != nil {
			t.Fatal(err)
		}
		if len(lines) < 2 {
			t.Fatalf("%q did not wrap", s)
		}
		advance := 0
		for _, ln := range lines {
			if ln.Width > 200 || ln.Width == 0 {
				t.Errorf("%q: row %d dots wide", s, ln.Width)
			}
			for _, r := range ln.runs {
				for _, g := range r.glyphs {
					advance += g.RunesCount() / g.GlyphsCount()
				}
			}
		}
		spaces := strings.Count(s, " ")
		if n := len([]rune(s)); advance < n-spaces {
			t.Errorf("%q: %d of %d runes kept", s, advance, n)
		}
	}
	if lines, err := e.Layout("   ", Style{Px: 24}, BaseLTR, 200); err != nil || len(lines) != 0 {
		t.Errorf("blank text: %d rows, %v", len(lines), err)
	}
	if _, err := e.Layout(strings.Repeat("a", maxRunes+1), Style{Px: 24}, BaseLTR, 200); err == nil {
		t.Error("over-long text must be refused")
	}
}

// AC17: one parse per process, safe from concurrent jobs (run with -race).
func TestFontParsedOnce(t *testing.T) {
	var wg sync.WaitGroup
	for range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e, err := New()
			if err != nil {
				t.Error(err)
				return
			}
			lines, err := e.Layout("قهوة 2 × Latte", Style{Px: 24, Weight: Bold}, BaseRTL, 576)
			if err != nil || len(lines) != 1 {
				t.Error("layout", err)
				return
			}
			c := NewCanvas(576)
			e.Draw(c, lines[0], 0, 25)
		}()
	}
	wg.Wait()
	if n := parseCount.Load(); n != 1 {
		t.Errorf("fonts parsed %d times", n)
	}
}

func TestParseFontsRejectsGarbage(t *testing.T) {
	if _, err := parseFonts([]byte("not a font"), boldTTF); err == nil {
		t.Error("garbage parsed as a font")
	}
}

// AC19: the embedded files are the upstream release, byte for byte.
func TestEmbeddedFontsAreTheUpstreamFiles(t *testing.T) {
	ofl, err := os.ReadFile("fonts/OFL.txt")
	if err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]struct {
		data []byte
		sum  string
	}{
		"Regular": {regularTTF, "b69fd4c680b8f3f225feabcc655a2c585d97627b8f5f5c0f9985e894069f3a56"},
		"Bold":    {boldTTF, "f635fdbea28f265de395ba83b4b1570dcf2f58d13c65469e61903b1c2d2ae723"},
		"OFL":     {ofl, "17e355067c8284f47743a1ee3b1ef7ff684ff0601eda357f9353b10b3016ab31"},
	} {
		got := sha256.Sum256(f.data)
		if hex.EncodeToString(got[:]) != f.sum {
			t.Errorf("%s: sha256 %x", name, got)
		}
	}
}

// AC18 and AC13: no file or network access, no system fonts, and no
// language-specific path.
func TestEngineIsSelfContained(t *testing.T) {
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if p == "os" || p == "net" || strings.HasPrefix(p, "net/") || strings.HasSuffix(p, "/fontscan") || p == "os/exec" {
				t.Errorf("%s imports %s", path, p)
			}
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(src), `"fa"`) {
			t.Errorf("%s has a Persian-specific path", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
