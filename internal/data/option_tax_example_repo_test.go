package data

import (
	"path/filepath"
	"testing"

	dbpkg "github.com/universaltill/universal-till/internal/db"
)

// The example is an item that is really sold with the group: linked directly
// first, else through its category unless it opted out; active and priced.
func TestOptionTaxExampleItems(t *testing.T) {
	d, err := dbpkg.Open(filepath.Join(t.TempDir(), "till.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, q := range []string{
		`INSERT INTO categories (id, name) VALUES ('c1', 'Coffee'), ('c2', 'Tea')`,
		`INSERT INTO tax_codes (id, name, rate_basis_points) VALUES ('tx', 'Standard', 1900)`,
		`INSERT INTO items (id, sku, name, base_price, category_id, tax_code_id, is_active) VALUES
			('i-out', '1', 'A opted out', 300, 'c1', 'tx', 1), ('i-free', '2', 'B no price', 0, 'c1', 'tx', 1),
			('i-off', '3', 'C switched off', 300, 'c1', 'tx', 0), ('i-ok', '4', 'D sold', 380, 'c1', 'tx', 1),
			('i-direct', '5', 'Z linked', 420, NULL, NULL, 1), ('i-tea', '6', 'Tea', 200, 'c2', 'tx', 1)`,
		`INSERT INTO item_modifier_groups (id, name) VALUES ('g-cat', 'Milk'), ('g-both', 'Size'), ('g-out', 'Lemon'), ('g-none', 'Unused')`,
		`INSERT INTO category_modifier_group_links (category_id, group_id) VALUES ('c1', 'g-cat'), ('c1', 'g-both'), ('c2', 'g-out')`,
		`INSERT INTO item_modifier_group_links (item_id, group_id) VALUES ('i-direct', 'g-both')`,
		`INSERT INTO item_modifier_group_opt_outs (item_id, group_id) VALUES ('i-out', 'g-cat'), ('i-tea', 'g-out'),
			('i-ok', 'g-both')`, /* another group: still the example of g-cat */
	} {
		if _, err := d.DB.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	got, err := NewModifierRepo(d.DB).OptionTaxExampleItems(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if want := (OptionTaxExampleItem{ItemID: "i-ok", Name: "D sold", TaxCodeID: "tx", PriceMinor: 380, TaxRateBP: 1900}); got["g-cat"] != want {
		t.Errorf("through the category: %+v", got["g-cat"])
	}
	if got["g-both"].ItemID != "i-direct" {
		t.Errorf("a direct link goes first: %+v", got["g-both"])
	}
	if _, ok := got["g-out"]; ok {
		t.Errorf("the only item opted out: %+v", got["g-out"])
	}
	if len(got) != 2 {
		t.Errorf("groups with an example: %v", got)
	}
}
