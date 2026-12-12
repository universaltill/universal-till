package data

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// The customer field rules, shared by the catalogue import and the Customers
// page form (ut-docs#8120) so the two can never disagree.
const (
	MaxCustomerNameRunes     = 200
	MaxCustomerEmailRunes    = 254
	MaxCustomerPhoneRunes    = 40
	MaxCustomerAddressRunes  = 500
	MaxCustomerPostcodeRunes = 16
)

// InvalidCustomerFields names the fields of f (already trimmed) that break the
// rules, in CustomerImportFieldNames order. Never returns a value.
func InvalidCustomerFields(f CustomerFields) []string {
	var bad []string
	add := func(n string, cond bool) {
		if cond {
			bad = append(bad, n)
		}
	}
	long := func(s string, n int) bool { return utf8.RuneCountInString(s) > n }
	// A name is one line: the till's admin rule (ut-docs#5858, #5861).
	_, nameErr := CheckSingleLineName(f.Name)
	add("name", f.Name == "" || long(f.Name, MaxCustomerNameRunes) || nameErr != nil)
	at := strings.Index(f.Email, "@")
	add("email", f.Email != "" && (at < 1 || at == len(f.Email)-1 || strings.ContainsAny(f.Email, " \t\r\n") || long(f.Email, MaxCustomerEmailRunes) || hasControlChar(f.Email)))
	add("phone", f.Phone != "" && (long(f.Phone, MaxCustomerPhoneRunes) || hasControlChar(f.Phone) || !hasDigitRune(f.Phone)))
	add("address", long(f.Address, MaxCustomerAddressRunes) || hasControlChar(f.Address))
	add("postcode", long(f.Postcode, MaxCustomerPostcodeRunes) || hasControlChar(f.Postcode))
	return bad
}

// hasControlChar reports a control character other than \n and \t.
func hasControlChar(s string) bool {
	for _, r := range s {
		if r < ' ' && r != '\n' && r != '\t' || r == 0x7f {
			return true
		}
	}
	return false
}

func hasDigitRune(s string) bool {
	for _, r := range s {
		if unicode.IsDigit(r) {
			return true
		}
	}
	return false
}
