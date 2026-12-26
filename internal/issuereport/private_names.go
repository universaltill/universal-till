package issuereport

import (
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/logging"
)

// How a stored name is found in a log line (ut-docs#8773): both are read the
// same way, logging.ReadFolded. So "IŞIK", "isik" and "%C4%B1%C5%9F%C4%B1k"
// all find "Işık", and "GROSS" finds "Groß". No regular expression is built
// from a stored value: a broken character in it (an old Latin-1 import) is one
// more letter, never a panic.

func notWordRune(r rune) bool { return !isWordRune(r) }

func isWordRune(r rune) bool {
	return r != utf8.RuneError && (unicode.IsLetter(r) || unicode.IsDigit(r))
}

// unspaced scripts write words without a space between them, so a name can
// stand in the middle of a run of letters, and two letters are a full name.
func unspaced(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

// lineWords is what stands in the lines of one report, so that a name that
// cannot occur is left out early.
type lineWords struct {
	words map[string]bool
	pairs map[[2]rune]bool // two letters of an unspaced script in a row
}

func newLineWords() lineWords {
	return lineWords{words: map[string]bool{}, pairs: map[[2]rune]bool{}}
}

func (lw lineWords) add(text string) {
	for w := range strings.FieldsFuncSeq(text, notWordRune) {
		lw.words[w] = true
	}
	var last rune
	for _, r := range text {
		if r == ' ' {
			continue
		}
		if unspaced(last) && unspaced(r) {
			lw.pairs[[2]rune{last, r}] = true
		}
		last = r
	}
}

// has reports whether the folded value can occur.
func (lw lineWords) has(fold string) bool {
	var last rune
	for _, r := range fold {
		if r == ' ' {
			continue
		}
		if unspaced(last) && unspaced(r) {
			return lw.pairs[[2]rune{last, r}]
		}
		last = r
	}
	found := false
	for w := range strings.FieldsFuncSeq(fold, notWordRune) {
		if !lw.words[w] {
			return false
		}
		found = true
	}
	return found
}

type privateValue struct {
	fold logging.View
	mark string
	// exactCase: a short name and a till's name count only with their
	// capitals, so that "can" and "the main till" stay.
	exactCase bool
	// asName, with exactCase: all in capitals, or with a capital only at the
	// start, counts too.
	asName bool
}

// shortName: a person's name this short is an ordinary word too.
const shortName = 4

func isGap(r rune) bool { return unicode.IsSpace(r) || r == '-' || r == '_' || r == '+' }

func (pv PrivateValues) compile(lw lineWords) []privateValue {
	var out []privateValue
	add := func(values []string, mark func(string) string, exact, asName func(string) bool) {
		for _, v := range values {
			v = strings.TrimFunc(v, isGap)
			n := utf8.RuneCountInString(v)
			if n < minPrivateLen && (n < minUnspacedLen || strings.ContainsFunc(v, func(r rune) bool { return !unspaced(r) })) {
				continue
			}
			f := logging.ReadFolded(v)
			if !lw.has(f.Text) {
				continue
			}
			out = append(out, privateValue{fold: f, mark: mark(v), exactCase: exact(v), asName: asName(v)})
		}
	}
	fixed := func(m string) func(string) string { return func(string) string { return m } }
	never := func(string) bool { return false }
	always := func(string) bool { return true }
	short := func(v string) bool { return utf8.RuneCountInString(v) < shortName }
	// A customer can be called Bill or Test: one word counts only as a name.
	oneWord := func(v string) bool { return short(v) || !strings.ContainsFunc(v, isGap) }
	add(pv.Vouchers, logging.MaskVoucher, never, never)
	add(pv.Devices, fixed(logging.MaskedDevice), never, never)
	add(pv.Emails, fixed(logging.MaskedEmail), never, never)
	add(noRoles(pv.People), fixed(logging.MaskedName), short, always)
	add(noRoles(pv.Customers), fixed(logging.MaskedName), oneWord, always)
	add(pv.Tills, fixed(logging.MaskedTill), always, never)
	// Longest first, so "Anna Schmidt" goes before "Anna".
	sort.SliceStable(out, func(i, j int) bool { return len(out[i].fold.Text) > len(out[j].fold.Text) })
	return out
}

func noRoles(names []string) []string {
	var out []string
	for _, n := range names {
		if !roleWords[strings.ToLower(strings.TrimSpace(n))] {
			out = append(out, n)
		}
	}
	return out
}

// maskValues replaces every value where it stands alone in line, not inside
// a longer word or number, and not where a mark already stands.
func maskValues(line string, lv logging.View, values []privateValue) string {
	var hits []logging.Hit
	for _, v := range values {
		f := v.fold.Text
		start, _ := utf8.DecodeRuneInString(f)
		end, _ := utf8.DecodeLastRuneInString(f)
		for at := 0; ; {
			k := strings.Index(lv.Text[at:], f)
			if k < 0 {
				break
			}
			a, b := at+k, at+k+len(f)
			at = a + 1
			if !lv.First[a] || b < len(lv.Text) && !lv.First[b] {
				continue // inside the fold of one character
			}
			before, _ := utf8.DecodeLastRuneInString(lv.Text[:a])
			after, _ := utf8.DecodeRuneInString(lv.Text[b:])
			if a > 0 && isWordRune(before) && !unspaced(start) || b < len(lv.Text) && isWordRune(after) && !unspaced(end) {
				continue
			}
			from, to := lv.From[a], lv.To[b-1]
			if from > 0 && line[from-1] == '[' && to < len(line) && line[to] == ']' {
				continue // a mark
			}
			if v.exactCase && !sameCapitals(lv, a, b, v) {
				continue
			}
			hits = append(hits, logging.Hit{From: a, To: b, Mark: v.mark})
		}
	}
	return lv.Replace(line, hits)
}

// sameCapitals compares where the capitals are in lv[a:b] and in the value.
func sameCapitals(lv logging.View, a, b int, v privateValue) bool {
	var got, want []bool
	all := true
	for k := a; k < b; k++ {
		if lv.First[k] {
			got = append(got, lv.Upper[k])
			r, _ := utf8.DecodeRuneInString(lv.Text[k:])
			all = all && (lv.Upper[k] || !unicode.IsLetter(r))
		}
	}
	if v.asName && len(got) > 0 && (all || got[0] && !slices.Contains(got[1:], true)) {
		return true
	}
	for k := range v.fold.First {
		if v.fold.First[k] {
			want = append(want, v.fold.Upper[k])
		}
	}
	if len(got) != len(want) {
		return true // ß against SS: the letters do not pair up
	}
	return slices.Equal(got, want)
}
