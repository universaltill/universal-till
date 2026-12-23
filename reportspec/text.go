package reportspec

import (
	"errors"
	"unicode"
)

// errBadText is CleanText's refusal.
var errBadText = errors.New("must not contain control, invisible or direction characters")

// CleanText refuses (never strips) control characters, format characters
// (bidi controls, zero-width characters, the byte-order mark) and the line
// and paragraph separators U+2028/U+2029 in a report's title or description
// (ADR-0280): text another shop or a till screen shows must read as it looks.
// ut-cloud applies the same rule to AI proposals.
func CleanText(s string) error {
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return errBadText
		}
	}
	return nil
}
