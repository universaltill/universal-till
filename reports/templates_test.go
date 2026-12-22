package reports

import (
	"encoding/json"
	"io/fs"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/reportspec"
)

// ut-docs#7947 (owner 2026-12-22): a report template is one JSON file in
// templates/, packed into the till at build time. Every file must pass the
// shared Validate, name itself after its file and say its plans and shop
// types, so a bad file fails here, never on a till.
func TestTemplates_EveryFileIsAValidDefinition(t *testing.T) {
	files, err := fs.Glob(Files, "templates/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no templates: %v", err)
	}
	all, err := Templates()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != len(files) {
		t.Fatalf("Templates() = %d, files %d", len(all), len(files))
	}
	for _, f := range files {
		raw, _ := fs.ReadFile(Files, f)
		var probe map[string]json.RawMessage
		if err := json.Unmarshal(raw, &probe); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for _, k := range []string{"plans", "shop_types"} {
			if _, ok := probe[k]; !ok {
				t.Errorf("%s: %q must be written out", f, k)
			}
		}
		d, err := reportspec.DecodeDefinition(raw)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if err := d.Validate(); err != nil {
			t.Errorf("%s: %v", f, err)
		}
		if want := strings.TrimSuffix(strings.TrimPrefix(f, "templates/"), ".json"); d.ID != want {
			t.Errorf("%s: id %q must equal the file name", f, d.ID)
		}
	}
}

func TestTemplates_SalesByStaffForEveryPlanAndShop(t *testing.T) {
	all, err := Templates()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range all {
		if d.ID != "sales_by_staff" {
			continue
		}
		if d.Plans != reportspec.PlansAll || !d.ForShopType("barber") || !d.ForShopType("cafe") || d.Spec.Dataset != "sales_staff" {
			t.Fatalf("sales_by_staff = %+v", d)
		}
		return
	}
	t.Fatal("sales_by_staff template missing")
}
