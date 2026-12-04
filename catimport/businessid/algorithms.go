package businessid

import "strings"

// algorithms is the fixed, neutral check-algorithm set a rules.json form may
// name (ADR-0240 D4). A function returns "" when the digits pass, else the
// FieldError code. "none" always passes.
var algorithms = map[string]func(digits string) string{
	"none":         func(string) string { return "" },
	"mod97_gb_vat": checkMod97GBVAT,
	// A company number whose digits are all zero was never issued.
	"not_all_zero": func(digits string) string {
		if strings.Trim(digits, "0") == "" {
			return CodeAllZero
		}
		return ""
	},
}

func checkMod97GBVAT(digits string) string {
	if len(digits) != 9 {
		return CodeFormat
	}
	allZero := true
	for i := 0; i < 9; i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return CodeFormat
		}
		if digits[i] != '0' {
			allZero = false
		}
	}
	if allZero {
		// 0 mod 97 is 0, so the arithmetic accepts it; it is not a number.
		return CodeAllZero
	}
	if !mod97GBVAT(digits) {
		return CodeChecksum
	}
	return ""
}

// mod97GBVAT: weights 8..2 over the first 7 digits plus the last two digits
// as a number; valid when the total is a multiple of 97, or total+55 is (the
// 9755 scheme).
func mod97GBVAT(digits string) bool {
	if len(digits) != 9 {
		return false
	}
	total := 0
	for i := 0; i < 7; i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return false
		}
		total += int(digits[i]-'0') * (8 - i)
	}
	if digits[7] < '0' || digits[7] > '9' || digits[8] < '0' || digits[8] > '9' {
		return false
	}
	total += int(digits[7]-'0')*10 + int(digits[8]-'0')
	return total%97 == 0 || (total+55)%97 == 0
}
