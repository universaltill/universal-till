package config

import (
	"errors"
	"strings"
	"testing"
)

// ut-docs#7717 (ADR-0238 d1): a town or city, a till name and a contact name
// follow the shop-name character rules (NormalizeStoreName) except that a
// placeholder is not refused: "My Store" is a strange city, not a refused one.
func TestNormalizePlaceName(t *testing.T) {
	long := strings.Repeat("ä", MaxStoreNameRunes)
	cases := []struct {
		name, in, want string
		err            error
	}{
		{"plain", "Leeds", "Leeds", nil},
		{"trimmed", "  Köln \t", "Köln", nil},
		{"80 runes", long, long, nil},
		{"persian with zwnj", "خرم‌آباد", "خرم‌آباد", nil},
		{"placeholder allowed", "My Store", "My Store", nil},
		{"blank", "", "", ErrStoreNameRequired},
		{"spaces", "   ", "", ErrStoreNameRequired},
		{"zwj only", "‍‌", "", ErrStoreNameRequired},
		{"81 runes", long + "x", "", ErrStoreNameTooLong},
		{"invalid utf8", "Leeds\xff", "", ErrStoreNameInvalidChars},
		{"newline", "Leeds\nYork", "", ErrStoreNameInvalidChars},
		{"rlo", "Leeds‮sdeel", "", ErrStoreNameInvalidChars},
		{"lri isolate", "Leeds⁦x⁩", "", ErrStoreNameInvalidChars},
		{"zero-width space", "Le​eds", "", ErrStoreNameInvalidChars},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizePlaceName(tc.in)
			if !errors.Is(err, tc.err) {
				t.Fatalf("NormalizePlaceName(%q) err = %v, want %v", tc.in, err, tc.err)
			}
			if got != tc.want {
				t.Fatalf("NormalizePlaceName(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
