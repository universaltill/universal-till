package addresslookup

import (
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// TidyRows tidies a lookup's rows whatever their source: identical lines are
// kept once, and rows are ordered by street, then house number (numerically,
// so 2 comes before 10), then its letter (122 before 122A), then the flat
// (Flat 2 before Flat 10). It never drops a distinct row: no cap is applied.
func TidyRows(rows []Address) []Address {
	type keyed struct {
		a      Address
		street string
		house  int
		suffix string
		flat   int
	}
	seen := map[string]bool{}
	ks := make([]keyed, 0, len(rows))
	for _, a := range rows {
		id := strings.ToLower(a.Street + "\x00" + a.Number + "\x00" + a.City + "\x00" + a.Postcode)
		if seen[id] {
			continue
		}
		seen[id] = true
		h, suf, fl := parseBuilding(a.Number)
		ks = append(ks, keyed{a, strings.ToLower(a.Street), h, suf, fl})
	}
	sort.SliceStable(ks, func(i, j int) bool {
		x, y := ks[i], ks[j]
		switch {
		case x.street != y.street:
			return x.street < y.street
		case x.house != y.house:
			return x.house < y.house
		case x.suffix != y.suffix:
			return x.suffix < y.suffix
		case x.flat != y.flat:
			return x.flat < y.flat
		}
		return x.a.Number < y.a.Number
	})
	out := make([]Address, len(ks))
	for i, k := range ks {
		out[i] = k.a
	}
	return out
}

// parseBuilding splits a building string such as "124", "122A", "Flat 3, 122A"
// or "3/122" into house number, house letter and flat number. A part that is
// not understood sorts last (house = max).
func parseBuilding(s string) (house int, suffix string, flat int) {
	const none = 1 << 30
	house, flat = none, 0
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '/' })
	for _, p := range parts {
		p = strings.TrimSpace(p)
		low := strings.ToLower(p)
		isFlat := false
		for _, w := range []string{"flat ", "apartment ", "apt ", "apt. ", "unit ", "suite ", "room "} {
			if strings.HasPrefix(low, w) {
				p, isFlat = strings.TrimSpace(p[len(w):]), true
				break
			}
		}
		n, rest := leadingInt(p)
		if n < 0 {
			continue
		}
		if isFlat || (len(parts) > 1 && flat == 0 && house == none && strings.HasPrefix(low, "flat")) {
			flat = n
			continue
		}
		if house == none {
			house, suffix = n, strings.ToLower(rest)
		} else if flat == 0 {
			flat = n // "3/122": the first number was the flat
			house, suffix = n, strings.ToLower(rest)
		}
	}
	if len(parts) > 1 && house != none && flat == 0 {
		// "3, 122": first number is the flat when two plain numbers are given.
		n1, _ := leadingInt(strings.TrimSpace(parts[0]))
		n2, r2 := leadingInt(strings.TrimSpace(parts[len(parts)-1]))
		if n1 >= 0 && n2 >= 0 {
			flat, house, suffix = n1, n2, strings.ToLower(r2)
		}
	}
	return house, suffix, flat
}

func leadingInt(s string) (int, string) {
	i := 0
	for i < len(s) && unicode.IsDigit(rune(s[i])) {
		i++
	}
	if i == 0 || i > 9 {
		return -1, s
	}
	n, err := strconv.Atoi(s[:i])
	if err != nil {
		return -1, s
	}
	return n, strings.TrimSpace(s[i:])
}

// StreetOnly reports whether no row carries a building: the list is streets
// only (or empty), so the page offers the house number / flat box.
func StreetOnly(rows []Address) bool {
	for _, a := range rows {
		if strings.TrimSpace(a.Number) != "" {
			return false
		}
	}
	return true
}

// DedupeRows removes identical lines and keeps the rest in the given order
// (a search answer is ordered by relevance).
func DedupeRows(rows []Address) []Address {
	seen := map[string]bool{}
	out := make([]Address, 0, len(rows))
	for _, a := range rows {
		id := strings.ToLower(a.Line + "\x00" + a.Street + "\x00" + a.Number + "\x00" + a.City + "\x00" + a.Postcode)
		if !seen[id] {
			seen[id] = true
			out = append(out, a)
		}
	}
	return out
}
