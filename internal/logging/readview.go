package logging

import (
	"html"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// A log line as a person reads it (ut-docs#8773). The same name or number can
// stand in a line as it is, inside a URL, inside JSON inside a %q, or with
// other spaces, dashes and digits. The masking rules search what the line
// says; From and To lead back to the bytes to replace.

// View is a line as it reads. For every byte of Text, From and To give the
// bytes of the line it came from.
type View struct {
	Text     string
	From, To []int
	First    []bool // the byte begins what one character of the line became
	Upper    []bool // that character is a capital
}

type viewRune struct {
	r        rune
	from, to int
}

// maxDecode is how often an escape inside an escape is undone.
const maxDecode = 3

func decodeLine(s string) []viewRune {
	rs := make([]viewRune, 0, len(s))
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		rs = append(rs, viewRune{r, i, i + n})
		i += n
	}
	if !strings.ContainsAny(s, `%\&`) {
		return rs
	}
	for range maxDecode {
		out := make([]viewRune, 0, len(rs))
		for i := 0; i < len(rs); {
			r, n := decodeEscape(rs[i:])
			if n == 0 {
				out = append(out, rs[i])
				i++
				continue
			}
			out = append(out, viewRune{r, rs[i].from, rs[i+n-1].to})
			i += n
		}
		if len(out) == len(rs) {
			break
		}
		rs = out
	}
	return rs
}

// decodeEscape reads one character written as %XX (one or more, UTF-8), as a
// backslash escape or as an HTML entity at the start of rs. n is 0 when rs
// starts with none.
func decodeEscape(rs []viewRune) (r rune, n int) {
	switch rs[0].r {
	case '%':
		var raw []byte
		for n+3 <= len(rs) && rs[n].r == '%' && len(raw) < utf8.UTFMax {
			c, ok := hexValue(rs[n+1 : n+3])
			if !ok {
				break
			}
			raw = append(raw, byte(c))
			n += 3
			if utf8.FullRune(raw) {
				break
			}
		}
		if r, size := utf8.DecodeRune(raw); size > 0 && size == len(raw) && r != utf8.RuneError {
			return r, n
		}
	case '\\':
		if len(rs) < 2 {
			return 0, 0
		}
		switch c := rs[1].r; c {
		case 'n', 't', 'r':
			return ' ', 2
		case '"', '\\', '/', '\'':
			return c, 2
		case 'u':
			r, ok := unicodeEscape(rs)
			if !ok {
				return 0, 0
			}
			if utf16.IsSurrogate(r) && len(rs) > 6 {
				if low, ok := unicodeEscape(rs[6:]); ok {
					if full := utf16.DecodeRune(r, low); full != utf8.RuneError {
						return full, 12
					}
				}
			}
			return r, 6
		}
	case '&':
		var b strings.Builder
		for n < len(rs) && n < 10 {
			b.WriteRune(rs[n].r)
			n++
			if rs[n-1].r != ';' {
				continue
			}
			u := html.UnescapeString(b.String())
			if r, size := utf8.DecodeRuneInString(u); size == len(u) && r != utf8.RuneError {
				return r, n
			}
			break
		}
	}
	return 0, 0
}

func unicodeEscape(rs []viewRune) (rune, bool) {
	if len(rs) < 6 || rs[0].r != '\\' || rs[1].r != 'u' {
		return 0, false
	}
	return hexValue(rs[2:6])
}

func hexValue(rs []viewRune) (rune, bool) {
	var v rune
	for _, x := range rs {
		c := x.r
		switch {
		case c >= '0' && c <= '9':
			c -= '0'
		case c >= 'a' && c <= 'f':
			c -= 'a' - 10
		case c >= 'A' && c <= 'F':
			c -= 'A' - 10
		default:
			return 0, false
		}
		v = v<<4 | c
	}
	return v, true
}

// invisible characters say nothing: direction marks, zero-width joiners, soft
// hyphens, and the Arabic letter stretcher.
func invisible(r rune) bool { return unicode.Is(unicode.Cf, r) || r == '\u0640' }

func isDash(r rune) bool { return r == '-' || r >= '\u2010' && r <= '\u2015' || r == '\u2212' }

// plainDigit is the digit r stands for in Arabic, Persian, Devanagari or
// full-width writing, else r.
func plainDigit(r rune) rune {
	for _, zero := range [...]rune{'\u0660', '\u06F0', '\u0966', '\uFF10'} {
		if r >= zero && r <= zero+9 {
			return '0' + r - zero
		}
	}
	return r
}

type viewBuilder struct {
	v View
	b strings.Builder
}

func (vb *viewBuilder) add(text string, x viewRune) {
	for k := range len(text) {
		vb.v.From = append(vb.v.From, x.from)
		vb.v.To = append(vb.v.To, x.to)
		vb.v.First = append(vb.v.First, k == 0)
		vb.v.Upper = append(vb.v.Upper, k == 0 && (unicode.IsUpper(x.r) || unicode.IsTitle(x.r)))
	}
	vb.b.WriteString(text)
}

// extend counts x to the character before it, so that both are replaced.
func (vb *viewBuilder) extend(x viewRune) {
	last := len(vb.v.To) - 1
	if last < 0 {
		return
	}
	for k := last; k >= 0; k-- {
		vb.v.To[k] = x.to
		if vb.v.First[k] {
			return
		}
	}
}

func (vb *viewBuilder) done() View {
	vb.v.Text = vb.b.String()
	return vb.v
}

// ReadPlain decodes s and keeps its letters: for what is recognised by its
// shape. Digits become 0 to 9, and every space and dash the plain one.
func ReadPlain(s string) View {
	var vb viewBuilder
	for _, x := range decodeLine(s) {
		switch r := plainDigit(x.r); {
		case invisible(r):
		case unicode.IsSpace(r):
			vb.add(" ", x)
		case isDash(r):
			vb.add("-", x)
		default:
			vb.add(string(r), x)
		}
	}
	return vb.done()
}

// ReadFolded decodes s and folds it for the search of a stored name: no
// accents, lower case, ß as ss, Turkish i and ı as one letter, final sigma as
// sigma, Arabic and Persian yeh and kaf as one letter each, all apostrophes
// as one, and a run of spaces, dashes, underscores or + as one space.
func ReadFolded(s string) View {
	var vb viewBuilder
	space := false
	for _, x := range decodeLine(s) {
		if unicode.IsSpace(x.r) || isDash(x.r) || x.r == '_' || x.r == '+' {
			if space {
				vb.extend(x)
				continue
			}
			vb.add(" ", x)
			space = true
			continue
		}
		f := ""
		if !invisible(x.r) {
			f = foldRune(x.r)
		}
		if f == "" {
			if !space {
				vb.extend(x) // an accent of its own, or an invisible character
			}
			continue
		}
		space = false
		vb.add(f, x)
	}
	return vb.done()
}

var foldCache sync.Map // rune -> string

// foldRune is one character as the search compares it, "" for an accent.
func foldRune(r rune) string {
	if r < 0x80 {
		if r >= 'A' && r <= 'Z' {
			r += 'a' - 'A'
		}
		return string(r)
	}
	if f, ok := foldCache.Load(r); ok {
		return f.(string)
	}
	var f string
	switch r {
	case 'ß', 'ẞ':
		f = "ss"
	case 'ı', 'İ':
		f = "i"
	case 'ς':
		f = "σ"
	case 'æ', 'Æ':
		f = "ae"
	case 'œ', 'Œ':
		f = "oe"
	case 'ø', 'Ø':
		f = "o"
	case 'đ', 'Đ':
		f = "d"
	case 'ł', 'Ł':
		f = "l"
	case '‘', '’', 'ʼ', '´', '′', '＇':
		f = "'"
	case utf8.RuneError:
		f = string(r)
	default:
		var b strings.Builder
		for _, c := range norm.NFD.String(string(plainDigit(r))) {
			switch {
			case unicode.Is(unicode.Mn, c):
			case c == 'ي' || c == 'ى':
				b.WriteRune('ی')
			case c == 'ك':
				b.WriteRune('ک')
			case c == 'ة':
				b.WriteRune('ه')
			default:
				b.WriteRune(unicode.ToLower(c))
			}
		}
		f = b.String()
		// Hangul comes apart into its letters; one syllable is one character.
		if unicode.Is(unicode.Hangul, r) {
			f = string(r)
		}
	}
	foldCache.Store(r, f)
	return f
}

// Hit is one part of a View to replace: Text[From:To].
type Hit struct {
	From, To int
	Mark     string
}

// Replace puts each hit's mark in its place in line, which v was read from.
// Of two hits that overlap the earlier one in the list counts.
func (v View) Replace(line string, hits []Hit) string {
	if len(hits) == 0 {
		return line
	}
	var kept []Hit
	for _, h := range hits {
		at := Hit{v.From[h.From], v.To[h.To-1], h.Mark}
		free := true
		for _, k := range kept {
			free = free && (at.To <= k.From || k.To <= at.From)
		}
		if free {
			kept = append(kept, at)
		}
	}
	sortHits(kept)
	var b strings.Builder
	last := 0
	for _, h := range kept {
		b.WriteString(line[last:h.From])
		b.WriteString(h.Mark)
		last = h.To
	}
	b.WriteString(line[last:])
	return b.String()
}
