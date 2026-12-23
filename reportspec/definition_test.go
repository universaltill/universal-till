package reportspec

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
)

const staffDef = `{"id":"sales_by_staff","version":1,"title":"Sales by staff","description":"Who did what.",
 "plans":"all","shop_types":["all"],"catalogue_version":1,
 "spec":{"dataset":"sales_staff","measures":["net_sales_minor","units_sold","line_count","refunded_minor"],
  "group_by":["staff"],"group_by_options":["staff","day","week","month"],"window":{"preset":"today"},
  "sort":{"by":"net_sales_minor","desc":true},"limit":200,"chart":"bar"}}`

func TestDecodeDefinition_StaffBuiltinIsValid(t *testing.T) {
	d, err := DecodeDefinition([]byte(staffDef))
	if err != nil {
		t.Fatal(err)
	}
	if d.ID != "sales_by_staff" || d.Version != 1 || d.Plans != PlansAll || d.Spec.Dataset != "sales_staff" {
		t.Fatalf("decoded %+v", d)
	}
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	need, _ := d.Spec.RequiredClasses()
	if !need.Has(ClassStaff) || !need.Has(ClassSales) {
		t.Fatalf("staff report must need staff and sales: %v", need.Sorted())
	}
}

func TestDefinition_PlansValues(t *testing.T) {
	for _, p := range []string{"all", "local", "local_plus", "shop", "pro", "chain"} {
		d, _ := DecodeDefinition([]byte(staffDef))
		d.Plans = p
		if err := d.Validate(); err != nil {
			t.Errorf("plans %q: %v", p, err)
		}
	}
	for _, p := range []string{"", "free", "ALL", "enterprise"} {
		d, _ := DecodeDefinition([]byte(staffDef))
		d.Plans = p
		if err := d.Validate(); !errors.Is(err, ErrInvalidSpec) {
			t.Errorf("plans %q must be refused, got %v", p, err)
		}
	}
}

func TestDecodeDefinition_NewerCatalogueIsNotRunPartly(t *testing.T) {
	// A definition from a newer catalogue names a dataset (and a spec key)
	// this build does not know: it decodes its header, says "needs a newer
	// catalogue", and never validates as runnable.
	raw := strings.Replace(staffDef, `"catalogue_version":1`, fmt.Sprintf(`"catalogue_version":%d`, CatalogueVersion+1), 1)
	raw = strings.Replace(raw, `"dataset":"sales_staff"`, `"dataset":"sales_staff_hours","colour":"red"`, 1)
	d, err := DecodeDefinition([]byte(raw))
	if !errors.Is(err, ErrNeedsNewerCatalogue) {
		t.Fatalf("want ErrNeedsNewerCatalogue, got %v", err)
	}
	if d.ID != "sales_by_staff" || d.Title != "Sales by staff" || !d.NeedsNewerCatalogue() {
		t.Fatalf("header must still decode: %+v", d)
	}
	if err := d.Validate(); err == nil {
		t.Fatal("a newer-catalogue definition must never validate as runnable")
	}
}

func TestDecodeDefinition_RefusesBadInput(t *testing.T) {
	for name, raw := range map[string]string{
		"unknown key":   strings.Replace(staffDef, `"plans":"all"`, `"plans":"all","sql":"x"`, 1),
		"trailing":      staffDef + `{}`,
		"zero catalog":  strings.Replace(staffDef, `"catalogue_version":1`, `"catalogue_version":0`, 1),
		"bad spec":      strings.Replace(staffDef, `"limit":200`, `"limit":0`, 1),
		"bad id":        strings.Replace(staffDef, `"sales_by_staff"`, `"Sales By Staff"`, 1),
		"zero version":  strings.Replace(staffDef, `"version":1`, `"version":0`, 1),
		"unknown field": strings.Replace(staffDef, `"chart":"bar"`, `"chart":"bar","raw":"x"`, 1),
	} {
		d, err := DecodeDefinition([]byte(raw))
		if err == nil {
			err = d.Validate()
		}
		if err == nil {
			t.Errorf("%s: must be refused", name)
		}
	}
	if _, err := DecodeDefinition(bytes.Repeat([]byte(" "), MaxDefinitionJSONBytes+1)); err == nil {
		t.Error("oversize must be refused before decoding")
	}
}

func TestCanonicalDefinition_RoundTrips(t *testing.T) {
	d, _ := DecodeDefinition([]byte(staffDef))
	c1, err := CanonicalDefinition(d)
	if err != nil {
		t.Fatal(err)
	}
	d2, err := DecodeDefinition(c1)
	if err != nil {
		t.Fatal(err)
	}
	c2, _ := CanonicalDefinition(d2)
	if !bytes.Equal(c1, c2) || bytes.ContainsAny(c1, "\n\t") {
		t.Fatalf("not stable:\n%s\n%s", c1, c2)
	}
}

func TestDefinition_ShopTypes(t *testing.T) {
	d, _ := DecodeDefinition([]byte(staffDef))
	if !d.ForShopType("barber") || !d.ForShopType("") {
		t.Fatal(`"all" must match every shop type, an unset one included`)
	}
	d.ShopTypes = []string{"barber", "service"}
	if err := d.Validate(); err != nil {
		t.Fatal(err)
	}
	if !d.ForShopType("service") || d.ForShopType("cafe") || d.ForShopType("") {
		t.Fatalf("listed types only: %v", d.ShopTypes)
	}
	d.ShopTypes = nil
	if !d.ForShopType("cafe") {
		t.Fatal("no shop_types means every shop type")
	}
	for _, bad := range [][]string{{"all", "barber"}, {"Barber"}, {""}, {"a b"}, {"barber", "barber"}} {
		d.ShopTypes = bad
		if err := d.Validate(); !errors.Is(err, ErrInvalidSpec) {
			t.Errorf("shop_types %q must be refused, got %v", bad, err)
		}
	}
}
