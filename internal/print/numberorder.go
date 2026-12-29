package print

import (
	"strings"
	"unicode"
)

const (
	lrm = '\u200e' // left-to-right mark: invisible, counts as a Latin letter
	rlm = '\u200f' // right-to-left mark
)

// keepNumberOrder keeps phone numbers, dates, codes, handles and web addresses
// readable inside a line with Arabic text (ADR-0294). After an Arabic letter
// the Unicode bidi rules place every group of digits separately, right to left:
// "هاتف: +974 4444 1234" would print "1234 4444 974+", another number. A
// left-to-right mark in front of such a value makes it read as it was typed.
//
// Marked are: numbers side by side, a number whose groups are joined by
// anything but one decimal, time or date separator (2026-08-15), a number with
// Latin letters in it, and a value that starts or ends with a symbol
// (-5.00, @shop, SIG==). A single plain number, a percentage and Arabic words
// are left to the Unicode rules. A word that already holds a direction mark is
// left alone.
func keepNumberOrder(s string) string {
	if !strings.ContainsFunc(s, isArabic) {
		return s
	}
	words := strings.Split(s, " ")
	joined := func(i int) bool { // words i and i+1 are one number in groups
		return i >= 0 && i+1 < len(words) && endsNumber(words[i]) && startsNumber(words[i+1])
	}
	out := make([]string, len(words))
	for i, w := range words {
		out[i] = markWord(w, joined(i-1) || joined(i), joined(i))
	}
	marked := strings.Join(out, " ")
	if marked != s && startsArabic(s) {
		// Keep the direction of a cell that takes it from its first letter.
		marked = string(rlm) + marked
	}
	return marked
}

func isArabicIndicDigit(r rune) bool { return r >= '٠' && r <= '٩' }

// isPlainWord reports a word with a digit or a letter, none of them written
// right to left, and no direction mark of its own.
func isPlainWord(w string) bool {
	some := false
	for _, r := range w {
		switch {
		case unicode.IsLetter(r) && (isArabic(r) || unicode.Is(unicode.Hebrew, r)), unicode.Is(unicode.Cf, r):
			return false
		case unicode.IsLetter(r), unicode.IsDigit(r):
			some = true
		}
	}
	return some
}

func isNumber(w string) bool { return isPlainWord(w) && !strings.ContainsFunc(w, unicode.IsLetter) }

func startsNumber(w string) bool {
	r := []rune(strings.TrimLeft(w, "(+-−"))
	return isNumber(w) && len(r) > 0 && unicode.IsDigit(r[0])
}

func endsNumber(w string) bool {
	r := []rune(strings.TrimRight(w, ")"))
	return isNumber(w) && len(r) > 0 && unicode.IsDigit(r[len(r)-1])
}

// startsArabic reports whether the first letter or direction mark of s is
// Arabic.
func startsArabic(s string) bool {
	for _, r := range s {
		if r == lrm || r == rlm || r == '\u061c' {
			return false
		}
		if unicode.IsLetter(r) {
			return isArabic(r)
		}
	}
	return false
}

// markWord adds the marks one word needs. grouped: it is part of a number
// written in several words; more: the number goes on in the next word.
func markWord(w string, grouped, more bool) string {
	if !isPlainWord(w) {
		return w
	}
	open, body := "", w
	if !grouped { // a bracket around one value belongs to the line, not to it
		body = strings.TrimLeft(w, "([{\"'«")
		open = w[:len(w)-len(body)]
	}
	r := []rune(body)
	letters := strings.ContainsFunc(body, unicode.IsLetter)
	front := grouped || strings.ContainsRune("+-−@#$€£₺~/\\_&*", r[0]) ||
		unicode.IsDigit(r[0]) && (letters || digitGroups(r) > 1)
	back := more || letters && strings.ContainsRune("=+-/\\_#*&@", r[len(r)-1])
	var b strings.Builder
	b.WriteString(open)
	if front {
		b.WriteRune(lrm)
	}
	// ٠-٩ reorder even beside Latin letters: mark both sides of every symbol.
	split := front && strings.ContainsFunc(body, isArabicIndicDigit)
	for _, c := range r {
		if split && !unicode.IsDigit(c) {
			b.WriteString(string(lrm) + string(c) + string(lrm))
			continue
		}
		b.WriteRune(c)
	}
	if back {
		b.WriteRune(lrm)
	}
	return b.String()
}

// digitGroups counts the groups of digits the bidi rules would place
// separately: one separator of a decimal, a time or a date keeps two together.
func digitGroups(r []rune) (n int) {
	last := -1 // index of the last digit
	for i, c := range r {
		if !unicode.IsDigit(c) {
			continue
		}
		switch {
		case last < 0:
			n = 1
		case i-last == 1, i-last == 2 && strings.ContainsRune(".,:/٫٬", r[i-1]):
		default:
			n++
		}
		last = i
	}
	return n
}
