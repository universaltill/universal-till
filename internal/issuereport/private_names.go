package issuereport

import (
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/universaltill/universal-till/internal/logging"
)

// How a stored name is found in a log line (ut-docs#8773). Both are read as a
// person reads them: URL and %q escapes decoded, accents dropped, ß as ss,
// Turkish i and ı as one letter, final sigma as sigma, in lower case. So
// "IŞIK", "isik" and "%C4%B1%C5%9F%C4%B1k" all find "Işık", and "GROSS"
// finds "Groß". No regular expression is built from a stored value: a broken
// character in it (an old Latin-1 import) is one more letter, never a panic.

// view is a line as it reads: text is the folded form, and for every byte of
// text, from and to give the bytes of the line it came from.
type view struct {
	text     string
	from, to []int
	first    []bool // the byte begins the fold of one character of the line
	upper    []bool // that character is a capital
}

func notWordRune(r rune) bool { return !isWordRune(r) }

func isWordRune(r rune) bool {
	return r != utf8.RuneError && (r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r))
}

// readView decodes and folds s.
func readView(s string) view {
	var v view
	var b strings.Builder
	emit := func(r rune, from, to int) {
		f := foldRune(r)
		for k := 0; k < len(f); k++ {
			v.from = append(v.from, from)
			v.to = append(v.to, to)
			v.first = append(v.first, k == 0)
			v.upper = append(v.upper, k == 0 && (unicode.IsUpper(r) || unicode.IsTitle(r)))
		}
		b.WriteString(f)
	}
	for i := 0; i < len(s); {
		if r, n := decodeEscape(s[i:]); n > 0 {
			emit(r, i, i+n)
			i += n
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == '+' {
			r = ' ' // a space in a query
		}
		emit(r, i, i+n)
		i += n
	}
	v.text = b.String()
	return v
}

// decodeEscape reads one character written as %XX (one or more, UTF-8) or as
// a backslash escape at the start of s. n is 0 when s starts with none.
func decodeEscape(s string) (rune, int) {
	switch {
	case len(s) >= 3 && s[0] == '%' && isHex(s[1]) && isHex(s[2]):
		var raw []byte
		n := 0
		for n+3 <= len(s) && s[n] == '%' && isHex(s[n+1]) && isHex(s[n+2]) && len(raw) < 4 {
			c, _ := strconv.ParseUint(s[n+1:n+3], 16, 8)
			raw = append(raw, byte(c))
			n += 3
			if utf8.FullRune(raw) {
				break
			}
		}
		if r, size := utf8.DecodeRune(raw); r != utf8.RuneError && size == len(raw) {
			return r, n
		}
	case len(s) >= 6 && s[0] == '\\' && s[1] == 'u':
		if c, err := strconv.ParseUint(s[2:6], 16, 32); err == nil {
			return rune(c), 6
		}
	case len(s) >= 2 && s[0] == '\\':
		switch s[1] {
		case 'n', 't', 'r':
			return ' ', 2
		case '"', '\\', '/', '\'':
			return rune(s[1]), 2
		}
	}
	return 0, 0
}

func isHex(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

var foldCache sync.Map // rune -> string

// foldRune is one character as the search compares it.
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
	case utf8.RuneError:
		f = string(r)
	default:
		var b strings.Builder
		for _, c := range norm.NFD.String(string(r)) {
			if !unicode.Is(unicode.Mn, c) {
				b.WriteRune(unicode.ToLower(c))
			}
		}
		f = b.String()
	}
	foldCache.Store(r, f)
	return f
}

type privateValue struct {
	fold view
	mark string
	// exactCase: a short name and a till's name count only with their
	// capitals, so that "can" and "the main till" stay.
	exactCase bool
}

// shortName: a person's name this short is an ordinary word too.
const shortName = 4

func (pv PrivateValues) compile(words map[string]bool) []privateValue {
	var out []privateValue
	add := func(values []string, mark func(string) string, exact func(string) bool) {
		for _, v := range values {
			v = strings.TrimSpace(v)
			if utf8.RuneCountInString(v) < minPrivateLen {
				continue
			}
			f := readView(v)
			ws := slicesFromSeq(strings.FieldsFuncSeq(f.text, notWordRune))
			found := len(ws) > 0
			for _, w := range ws {
				found = found && words[w]
			}
			if !found {
				continue // a word of it occurs in no line
			}
			out = append(out, privateValue{fold: f, mark: mark(v), exactCase: exact(v)})
		}
	}
	fixed := func(m string) func(string) string { return func(string) string { return m } }
	never := func(string) bool { return false }
	always := func(string) bool { return true }
	short := func(v string) bool { return utf8.RuneCountInString(v) < shortName }
	var people []string
	for _, p := range pv.People {
		if !roleWords[strings.ToLower(strings.TrimSpace(p))] {
			people = append(people, p)
		}
	}
	add(pv.Vouchers, logging.MaskVoucher, never)
	add(pv.Devices, fixed(logging.MaskedDevice), never)
	add(people, fixed(logging.MaskedName), short)
	add(pv.Customers, fixed(logging.MaskedName), short)
	add(pv.Tills, fixed(logging.MaskedTill), always)
	// Longest first, so "Anna Schmidt" goes before "Anna".
	sort.SliceStable(out, func(i, j int) bool { return len(out[i].fold.text) > len(out[j].fold.text) })
	return out
}

func slicesFromSeq(seq func(func(string) bool)) []string {
	var out []string
	for s := range seq {
		out = append(out, s)
	}
	return out
}

// maskValues replaces every value where it stands alone in line, not inside
// a longer word or number, and not where a mark already stands.
func maskValues(line string, lv view, values []privateValue) string {
	type hit struct {
		from, to int
		mark     string
	}
	var hits []hit
	taken := func(a, b int) bool {
		for _, h := range hits {
			if a < h.to && h.from < b {
				return true
			}
		}
		return false
	}
	for _, v := range values {
		f := v.fold.text
		for at := 0; ; {
			k := strings.Index(lv.text[at:], f)
			if k < 0 {
				break
			}
			a, b := at+k, at+k+len(f)
			at = a + 1
			if !lv.first[a] || b < len(lv.text) && !lv.first[b] {
				continue // inside the fold of one character
			}
			before, _ := utf8.DecodeLastRuneInString(lv.text[:a])
			after, _ := utf8.DecodeRuneInString(lv.text[b:])
			if a > 0 && isWordRune(before) || b < len(lv.text) && isWordRune(after) {
				continue
			}
			from, to := lv.from[a], lv.to[b-1]
			if from > 0 && line[from-1] == '[' && to < len(line) && line[to] == ']' {
				continue // a mark
			}
			if v.exactCase && !sameCapitals(lv, a, b, v.fold) {
				continue
			}
			if !taken(from, to) {
				hits = append(hits, hit{from, to, v.mark})
			}
		}
	}
	if len(hits) == 0 {
		return line
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].from < hits[j].from })
	var b strings.Builder
	last := 0
	for _, h := range hits {
		b.WriteString(line[last:h.from])
		b.WriteString(h.mark)
		last = h.to
	}
	b.WriteString(line[last:])
	return b.String()
}

// sameCapitals compares where the capitals are in lv[a:b] and in the value.
func sameCapitals(lv view, a, b int, v view) bool {
	var got, want []bool
	for k := a; k < b; k++ {
		if lv.first[k] {
			got = append(got, lv.upper[k])
		}
	}
	for k := range v.first {
		if v.first[k] {
			want = append(want, v.upper[k])
		}
	}
	if len(got) != len(want) {
		return true // ß against SS: the letters do not pair up
	}
	for k := range got {
		if got[k] != want[k] {
			return false
		}
	}
	return true
}
