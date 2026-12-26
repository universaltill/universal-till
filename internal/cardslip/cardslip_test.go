package cardslip

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The shared card-number guard vectors (ADR-0276 Amendment 2026-12-24 item
// 4). testdata/slip-pan-guard-v1.json is a byte-for-byte copy of ut-docs
// reference/contracts/fixtures/slip-pan-guard-v1/vectors.json; ut-cloud runs
// the same file, so both sides withhold exactly the same slips.
func TestWithheldMatchesSharedVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/slip-pan-guard-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Version int `json:"version"`
		Cases   []struct {
			Name     string `json:"name"`
			Text     string `json:"text"`
			Withheld bool   `json:"withheld"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if v.Version != 1 || len(v.Cases) == 0 {
		t.Fatalf("vectors version %d with %d cases", v.Version, len(v.Cases))
	}
	for _, c := range v.Cases {
		if got := Withheld(c.Text); got != c.Withheld {
			// The name only: a vector's text is test data, but the habit of
			// never printing a slip holds here too.
			t.Errorf("%s: Withheld = %v, want %v", c.Name, got, c.Withheld)
		}
	}
}

func TestShareableBoundsAndControls(t *testing.T) {
	ascii4096 := strings.Repeat("a", 4096)
	multi4096 := strings.Repeat("€", 4096) // 3 bytes each: the bound is runes, not bytes
	for _, c := range []struct {
		name string
		in   string
		ok   bool
	}{
		{"4,096 runes", ascii4096, true},
		{"4,097 runes", ascii4096 + "a", false},
		{"4,096 multi-byte runes", multi4096, true},
		{"4,097 multi-byte runes", multi4096 + "€", false},
		{"line feed", "CARDHOLDER COPY\nAUTH 123456", true},
		{"tab", "A\tB", false},
		{"carriage return", "A\r\nB", false},
		{"NUL", "A\x00B", false},
		{"escape", "A\x1bB", false},
		{"DEL", "A\x7fB", false},
		{"C1 control", "A\u0085B", false},
		{"invalid UTF-8", "A\xffB", false},
		{"card number", "VISA 4111111111111111", false},
		{"empty", "", false},
	} {
		got, ok := Shareable(c.in)
		if ok != c.ok {
			t.Errorf("%s: ok = %v, want %v", c.name, ok, c.ok)
			continue
		}
		if ok && got != c.in {
			t.Errorf("%s: Shareable changed the text", c.name)
		}
		if !ok && got != "" {
			t.Errorf("%s: a refused slip returned text", c.name)
		}
	}
}

// Reviewer, ut-docs#8722: the edges of clause (a) that the shared vectors do
// not reach (changing 2 to 3, 6 to 9 or 19 to 20 in the rule left all 41
// green). Every number here passes the Luhn check, so only the first digit
// or the length decides. To be added to the shared vectors in ut-docs.
func TestWithheldBrandRangeAndLengthEdges(t *testing.T) {
	for _, c := range []struct {
		name, text string
		want       bool
	}{
		{"first digit 2 (lowest brand digit)", "MC 2223000048400011", true},
		{"first digit 6 (highest brand digit)", "UP 6222000000000009", true},
		{"first digit 7", "ID 7000000000000005", false},
		{"first digit 1", "ID 1000000000000008", false},
		{"one unbroken group of 20 digits, Luhn valid as a whole", "ID 40000000000000000002", false},
	} {
		if got := Withheld(c.text); got != c.want {
			t.Errorf("%s: Withheld = %v, want %v", c.name, got, c.want)
		}
	}
}
