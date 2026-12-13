package countries

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"
)

func TestCodesSortedUniqueUpper(t *testing.T) {
	if !sort.StringsAreSorted(Codes) {
		t.Fatal("Codes must be sorted (Known uses binary search)")
	}
	seen := map[string]bool{}
	for _, c := range Codes {
		if len(c) != 2 || c != strings.ToUpper(c) || seen[c] {
			t.Fatalf("bad or duplicate code %q", c)
		}
		seen[c] = true
	}
	if len(Codes) < 249 {
		t.Fatalf("only %d countries, want the full ISO 3166-1 list", len(Codes))
	}
}

// Every code has an English name in en.json and a description in the
// metadata: one table, no hardcoded English anywhere.
func TestEveryCodeHasAnEnglishName(t *testing.T) {
	var en map[string]string
	var meta map[string]any
	for path, v := range map[string]any{"../../web/locales/en.json": &en, "../../web/i18n-meta/en.meta.json": &meta} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, v); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range Codes {
		k := NameKey(c)
		if strings.TrimSpace(en[k]) == "" {
			t.Errorf("%s: no English name under %q", c, k)
		}
		if _, ok := meta[k]; !ok {
			t.Errorf("%s: no metadata for %q", c, k)
		}
	}
}

func TestKnownAndNameKey(t *testing.T) {
	if !Known("GB") || Known("gb") || Known("ZZ") || Known("OTHER") {
		t.Fatal("Known wrong")
	}
	if NameKey(" de ") != "country.iso.de" || NameKey("ZZ") != "" {
		t.Fatalf("NameKey: %q %q", NameKey(" de "), NameKey("ZZ"))
	}
}

func TestSortByNameUsesLocaleCollation(t *testing.T) {
	names := map[string]string{"AT": "Österreich", "AU": "Australien", "ZA": "Südafrika", "SE": "Schweden"}
	codes := []string{"ZA", "AT", "SE", "AU"}
	SortByName(codes, "de", func(c string) string { return names[c] })
	// German collation sorts Ö with O: Australien, Österreich, Schweden, Südafrika.
	if got := strings.Join(codes, ","); got != "AU,AT,SE,ZA" {
		t.Fatalf("de order = %s", got)
	}
}
