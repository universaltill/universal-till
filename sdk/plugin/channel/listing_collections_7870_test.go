package channel

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

// ut-docs#7870: Listing.Collections is additive within contract v1.

func TestListingCollectionsRoundTrip(t *testing.T) {
	in := Listing{
		Identity:     Identity{ExternalID: "p-1"},
		Title:        "Sun hat",
		CategoryPath: []string{"Hats"},
		Collections:  []string{"Hats", "Summer", "Gifts"},
	}
	raw, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if want := []byte(`"collections":["Hats","Summer","Gifts"]`); !bytes.Contains(raw, want) {
		t.Fatalf("listing JSON = %s, want it to carry %s", raw, want)
	}
	var out Listing
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out.Collections, in.Collections) {
		t.Errorf("collections = %v, want %v", out.Collections, in.Collections)
	}
	if want := []string{"Hats"}; !reflect.DeepEqual(out.CategoryPath, want) {
		t.Errorf("category_path = %v, want %v: collections never replace the primary category", out.CategoryPath, want)
	}
}

// An adapter that sends no collections writes no key, so the bytes an older
// cloud receives are the bytes it always received.
func TestListingWithoutCollectionsHasNoKey(t *testing.T) {
	raw, err := json.Marshal(Listing{Identity: Identity{ExternalID: "p-1"}, Title: "Sun hat"})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("collections")) {
		t.Errorf("listing JSON = %s, want no collections key", raw)
	}
}

// listingBefore7870 is the Listing a build without the field parses with.
type listingBefore7870 struct {
	Identity
	Title        string    `json:"title"`
	CategoryPath []string  `json:"category_path,omitempty"`
	Variants     []Variant `json:"variants,omitempty"`
}

func TestListingCollectionsIgnoredByOlderParse(t *testing.T) {
	raw, err := json.Marshal(Listing{
		Identity:     Identity{ExternalID: "p-1"},
		Title:        "Sun hat",
		CategoryPath: []string{"Hats"},
		Collections:  []string{"Hats", "Summer"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var old listingBefore7870
	if err := json.Unmarshal(raw, &old); err != nil {
		t.Fatalf("an older reader refuses a listing with collections: %v", err)
	}
	if old.ExternalID != "p-1" || old.Title != "Sun hat" || !reflect.DeepEqual(old.CategoryPath, []string{"Hats"}) {
		t.Errorf("older parse = %+v, want id p-1, title Sun hat, category [Hats]", old)
	}
}
