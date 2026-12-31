// Package numtext reads numbers an operator typed with Arabic or Persian
// digits (ut-docs#9013). Standard library only, so any package that reads a
// typed number can import it without a cycle.
//
// Money and percent text does not come through here first: it goes to
// httpx.ParseMoneyMajorIn / ParsePercentBP, which call Latin themselves with
// the locale's own decimal mark.
package numtext

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

const (
	arabicZero    = '\u0660' // ٠
	persianZero   = '\u06F0' // ۰
	arabicDecimal = '\u066B' // ٫
)

// ownDigit is the 0-9 value of an Arabic-Indic or Persian digit.
func ownDigit(r rune) (byte, bool) {
	switch {
	case r >= arabicZero && r <= arabicZero+9:
		return byte(r - arabicZero), true
	case r >= persianZero && r <= persianZero+9:
		return byte(r - persianZero), true
	}
	return 0, false
}

// Latin rewrites ٠-٩ and ۰-۹ to 0-9 and ٫ (U+066B) to decimal. Everything
// else, ٬ (U+066C) and ، (U+060C) included, stays as it is, so the reader's own
// grammar refuses it. Returns s itself when there is nothing to rewrite.
func Latin(s string, decimal byte) string {
	rewrite := func(r rune) rune {
		if d, ok := ownDigit(r); ok {
			return rune('0' + d)
		}
		if r == arabicDecimal {
			return rune(decimal)
		}
		return r
	}
	return strings.Map(rewrite, s)
}

// ParseQuantity reads a typed quantity: TrimSpace, Latin(s, '.'), then
// strconv.ParseFloat over digits, one sign, '.' and an exponent only. NaN, Inf,
// hex ("0x1p4" is 16 to ParseFloat) and digit-separating underscores ("1_0"
// is 10) are errors. The exponent stays: the till's own hidden fields print a
// large float as "1e+06". Sign and range are the caller's.
func ParseQuantity(raw string) (float64, error) {
	s := Latin(strings.TrimSpace(raw), '.')
	if strings.Trim(s, "0123456789+-.eE") != "" || !strings.ContainsAny(s, "0123456789") {
		return 0, fmt.Errorf("invalid quantity %q", raw)
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, fmt.Errorf("invalid quantity %q", raw)
	}
	return f, nil
}
