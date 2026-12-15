package channel

import (
	"encoding/json"
	"strings"
	"testing"
)

// ut-docs#7848: the additive category keys of a listing round-trip, and an old
// listing (none of them) stays byte-identical on the wire.
func TestListingCategoryKeysRoundTrip(t *testing.T) {
	in := Listing{
		Title:          "Alpine Board",
		CategoryPath:   []string{"Sporting Goods", "Snowboards"},
		CategorySource: "standard",
		AlsoIn:         []string{"Winter", "Sale"},
		CategoryLegacy: []string{"Boards"},
		CategoryNotes:  []string{"not_in_collection"},
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"category_source":"standard"`, `"also_in":["Winter","Sale"]`, `"category_legacy":["Boards"]`, `"category_notes":["not_in_collection"]`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %s in %s", want, b)
		}
	}
	var out Listing
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.CategorySource != "standard" || len(out.AlsoIn) != 2 || out.CategoryLegacy[0] != "Boards" || out.CategoryNotes[0] != "not_in_collection" {
		t.Errorf("round trip lost keys: %+v", out)
	}
}

func TestListingCategoryKeysOmittedWhenEmpty(t *testing.T) {
	b, _ := json.Marshal(Listing{Title: "x"})
	for _, k := range []string{"category_source", "also_in", "category_legacy", "category_notes"} {
		if strings.Contains(string(b), k) {
			t.Errorf("%s must be omitted when empty: %s", k, b)
		}
	}
}
