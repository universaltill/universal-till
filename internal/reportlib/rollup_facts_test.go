package reportlib

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/reportspec"
)

// The shared fixtures (reportspec/testdata, ADR-0280): one day's rollup in the
// upload shape and the facts every dataset must yield from it. ut-cloud's
// reportdata loader is tested against the same two files, so the till and the
// cloud cannot drift.
type fixtureCase struct {
	Dataset string   `json:"dataset"`
	Uses    []string `json:"uses"`
	Facts   []struct {
		Dims     map[string]string `json:"dims"`
		Names    map[string]string `json:"names"`
		Measures map[string]int64  `json:"measures"`
	} `json:"facts"`
}

func sharedFixture(t *testing.T) (Rollup, []fixtureCase) {
	t.Helper()
	var r Rollup
	raw, err := os.ReadFile("../../reportspec/testdata/rollup_day.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatalf("rollup_day.json: %v", err)
	}
	raw, err = os.ReadFile("../../reportspec/testdata/rollup_day_facts.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []fixtureCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("rollup_day_facts.json: %v", err)
	}
	return r, cases
}

func TestRollupFacts_MatchSharedFixture(t *testing.T) {
	r, cases := sharedFixture(t)
	seen := map[string]bool{}
	for _, c := range cases {
		seen[c.Dataset] = true
		t.Run(c.Dataset+"/"+strings.Join(c.Uses, "+"), func(t *testing.T) {
			uses := map[string]bool{}
			for _, u := range c.Uses {
				uses[u] = true
			}
			got := RollupFacts(c.Dataset, uses, r, nil)
			if len(got) != len(c.Facts) {
				t.Fatalf("%d facts, want %d: %+v", len(got), len(c.Facts), got)
			}
			for i, want := range c.Facts {
				g := got[i]
				if !reflect.DeepEqual(g.Dims, want.Dims) {
					t.Errorf("fact %d dims = %v, want %v", i, g.Dims, want.Dims)
				}
				if !reflect.DeepEqual(g.Measures, want.Measures) {
					t.Errorf("fact %d measures = %v, want %v", i, g.Measures, want.Measures)
				}
				if len(g.Names) != len(want.Names) || (len(want.Names) > 0 && !reflect.DeepEqual(g.Names, want.Names)) {
					t.Errorf("fact %d names = %v, want %v", i, g.Names, want.Names)
				}
			}
		})
	}
	// Every dataset the tills' rollup feeds is in the fixture.
	for _, ds := range reportspec.Datasets {
		if ds.Windowed() && !seen[ds.ID] {
			t.Errorf("dataset %s has no case in rollup_day_facts.json", ds.ID)
		}
	}
}

// With the till's own catalogue at hand, sales_items facts carry the item's
// name and category, and an item the catalogue no longer has is named the way
// the cloud names it.
func TestRollupFacts_ItemNamesFromTheLocalCatalogue(t *testing.T) {
	r, _ := sharedFixture(t)
	idx := ItemIndex{"it-1": {Name: "Flat white", CategoryID: "c-hot", Category: "Hot drinks"}}
	got := RollupFacts("sales_items", map[string]bool{"category": true}, r, idx)
	if len(got) != 2 {
		t.Fatalf("facts %+v", got)
	}
	if got[0].Names["item"] != "Flat white" || got[0].Dims["category"] != "c-hot" || got[0].Names["category"] != "Hot drinks" {
		t.Errorf("known item: %+v", got[0])
	}
	if got[1].Names["item"] != UnknownItem || got[1].Dims["category"] != Uncategorised || got[1].Names["category"] != Uncategorised {
		t.Errorf("unknown item: %+v", got[1])
	}
}
