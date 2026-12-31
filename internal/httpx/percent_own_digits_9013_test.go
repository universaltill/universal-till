package httpx

import (
	"testing"

	"github.com/universaltill/universal-till/internal/taxrate"
)

// Percent has no browser reader, so its own-digit cases (ut-docs#9013) are one
// table run through both server readers.
func TestPercentReaders_OwnDigits(t *testing.T) {
	const refused = -1
	for _, c := range []struct {
		text string
		bp   int64 // refused when neither reader may read it
	}{
		{"٧٫٥", 750}, {"۷٫۵", 750}, {"٧.٥", 750}, {"٧,٥", 750}, {"7٫5", 750},
		{"١٠٠", 10000}, {"٠", 0}, {" ٨٫١٠ ", 810},
		{"١٬٠", refused}, {"٧،٥", refused}, {"٧٫٥٥٥", refused}, {"٫٥", refused},
		{"-٧", refused}, {"١٫٢٫٣", refused},
	} {
		got, err := ParsePercentBP(c.text)
		tax, ok := taxrate.ParsePercent(c.text)
		if c.bp == refused {
			if err == nil {
				t.Errorf("ParsePercentBP(%q) = %d, want a refusal", c.text, got)
			}
			if ok {
				t.Errorf("taxrate.ParsePercent(%q) = %d, want a refusal", c.text, tax)
			}
			continue
		}
		if err != nil || got != c.bp {
			t.Errorf("ParsePercentBP(%q) = %d, %v; want %d", c.text, got, err, c.bp)
		}
		if !ok || int64(tax) != c.bp {
			t.Errorf("taxrate.ParsePercent(%q) = %d, %v; want %d", c.text, tax, ok, c.bp)
		}
	}
	// Above 100 % is the tax reader's refusal only; the range is otherwise the
	// caller's.
	if tax, ok := taxrate.ParsePercent("١٠١"); ok {
		t.Errorf("taxrate.ParsePercent(١٠١) = %d, want a refusal", tax)
	}
	if got, err := ParsePercentBP("١٠١"); err != nil || got != 10100 {
		t.Errorf("ParsePercentBP(١٠١) = %d, %v; want 10100", got, err)
	}
}
