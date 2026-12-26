// Package cardslip decides whether a card payment's slip text (the text a
// payment plugin returns and the till prints under the tender lines,
// payments.receipt_text) may leave this till: to the cloud sales journal and
// in the LAN sales copy (ADR-0276 Amendment 2026-12-24).
//
// One rule, shared with ut-cloud through the test vectors in
// testdata/slip-pan-guard-v1.json (a byte-for-byte copy of ut-docs
// reference/contracts/fixtures/slip-pan-guard-v1/vectors.json). A slip that
// fails it is withheld whole, never masked, and the sale travels without it.
// Callers never log the text.
//
// Deliberately not internal/logging's card-number redaction: that one has a
// 13-digit floor and a date exemption, and the cloud must give exactly the
// same answer as the till for every vector.
package cardslip

import (
	"regexp"
	"unicode"
	"unicode/utf8"
)

// MaxRunes bounds a shareable slip (Unicode code points), the same cap the
// till applies when it stores the plugin's answer.
const MaxRunes = 4096

var (
	// digitRun is a run of whole digit groups joined by one space or one
	// dash (mixed allowed). ASCII digits only: card numbers on a slip are.
	digitRun = regexp.MustCompile(`[0-9]+(?:[ -][0-9]+)*`)
	digitGrp = regexp.MustCompile(`[0-9]+`)
	// maskedLeading is a masked card number that shows at least one digit
	// before its mask: digits, mask characters, digits (counted in runes:
	// the bullet is three bytes).
	maskedLeading = regexp.MustCompile(`[0-9](?:[ -]?[0-9])*[ -]?[*Xx#•](?:[ -]?[*Xx#•])*[ -]?[0-9](?:[ -]?[0-9])*`)
)

// Withheld reports whether s holds (a) a full card number: a span of whole
// digit groups with 12 to 19 digits in all, first digit 2 to 6, passing the
// Luhn check (tried from every group start; one unbroken group of more than
// 19 digits is an id, never a candidate); or (b) a masked card number that
// shows a digit before its mask, 12 characters (runes) or more without
// separators; no upper limit, so one glued to another number is still found.
// Separators are exactly one space or one dash; digits are ASCII 0-9 only.
func Withheld(s string) bool {
	return fullNumber(s) || leadingDigitsShown(s)
}

func fullNumber(s string) bool {
	for _, run := range digitRun.FindAllStringIndex(s, -1) {
		text := s[run[0]:run[1]]
		groups := digitGrp.FindAllStringIndex(text, -1)
		for i := range groups {
			n := 0
			for j := i; j < len(groups); j++ {
				n += groups[j][1] - groups[j][0]
				if n > 19 {
					break
				}
				if n < 12 {
					continue
				}
				digits := make([]byte, 0, n)
				for _, c := range []byte(text[groups[i][0]:groups[j][1]]) {
					if c >= '0' && c <= '9' {
						digits = append(digits, c)
					}
				}
				if digits[0] >= '2' && digits[0] <= '6' && luhn(digits) {
					return true
				}
			}
		}
	}
	return false
}

func leadingDigitsShown(s string) bool {
	for _, m := range maskedLeading.FindAllString(s, -1) {
		n := 0
		for _, r := range m {
			if r != ' ' && r != '-' {
				n++
			}
		}
		if n >= 12 {
			return true
		}
	}
	return false
}

func luhn(digits []byte) bool {
	sum := 0
	double := false
	for i := len(digits) - 1; i >= 0; i-- {
		v := int(digits[i] - '0')
		if double {
			v *= 2
			if v > 9 {
				v -= 9
			}
		}
		sum += v
		double = !double
	}
	return sum%10 == 0
}

// Shareable returns s and true when the slip may travel: not empty, valid
// UTF-8, at most MaxRunes code points, no control character except line
// feed, and not Withheld. Otherwise it returns "" and false.
func Shareable(s string) (string, bool) {
	if s == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > MaxRunes {
		return "", false
	}
	for _, r := range s {
		if r != '\n' && unicode.IsControl(r) {
			return "", false
		}
	}
	if Withheld(s) {
		return "", false
	}
	return s, true
}
