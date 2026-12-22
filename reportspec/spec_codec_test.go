package reportspec

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const topItemsSpec = `{"dataset":"sales_items","measures":["units_sold"],"group_by":["item"],"window":{"preset":"last_30_days"},"sort":{"by":"units_sold","desc":true},"limit":10,"chart":"bar"}`

// padSpec pads a valid spec with trailing spaces inside the JSON to an exact
// byte length, so the cap test hits 4096 and 4097 precisely.
func padSpec(t *testing.T, n int) []byte {
	t.Helper()
	if len(topItemsSpec) > n {
		t.Fatalf("base spec longer than %d", n)
	}
	return []byte(topItemsSpec + strings.Repeat(" ", n-len(topItemsSpec)))
}

func TestDecodeSpec_CapExactAndOver(t *testing.T) {
	if CatalogueVersion != 1 {
		t.Fatalf("CatalogueVersion = %d", CatalogueVersion)
	}
	if _, err := DecodeSpec(padSpec(t, MaxSpecJSONBytes)); err != nil {
		t.Fatalf("exactly %d bytes must decode: %v", MaxSpecJSONBytes, err)
	}
	if _, err := DecodeSpec(padSpec(t, MaxSpecJSONBytes+1)); err == nil {
		t.Fatalf("%d bytes must be refused before decoding", MaxSpecJSONBytes+1)
	}
	if _, err := DecodeSpec([]byte(strings.Replace(topItemsSpec, `"limit":10`, `"limit":10,"sql":"x"`, 1))); err == nil {
		t.Fatal("an unknown key must be refused")
	}
	if _, err := DecodeSpec([]byte(topItemsSpec + `{"x":1}`)); err == nil {
		t.Fatal("trailing data must be refused")
	}
	if _, err := DecodeSpec([]byte(topItemsSpec + " x")); err == nil {
		t.Fatal("trailing garbage must be refused")
	}
}

func TestCanonical_RoundTripStable(t *testing.T) {
	// Key order, whitespace and an HTML-sensitive character in a filter value.
	in := `{ "limit": 10, "chart":"bar", "window":{"preset":"last_30_days"}, "sort":{"desc":true,"by":"units_sold"},
	 "group_by":["item"], "measures":["units_sold"], "dataset":"sales_items",
	 "filters":[{"dim":"category","values":["a<b&c"]}] }`
	s, err := DecodeSpec([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	c1, err := Canonical(s)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.ContainsAny(c1, "\n\t") || bytes.Contains(c1, []byte(`\u003c`)) || !bytes.Contains(c1, []byte("a<b&c")) {
		t.Fatalf("canonical form must be compact and not HTML-escaped: %s", c1)
	}
	s2, err := DecodeSpec(c1)
	if err != nil {
		t.Fatal(err)
	}
	c2, _ := Canonical(s2)
	if !bytes.Equal(c1, c2) || !reflect.DeepEqual(s, s2) {
		t.Fatalf("not stable:\n%s\n%s", c1, c2)
	}
	if !json.Valid(c1) {
		t.Fatal("invalid JSON")
	}
}

func TestDerivedParts(t *testing.T) {
	s, err := DecodeSpec([]byte(`{"dataset":"sales_items","measures":["units_sold"],"group_by":["item"],
	 "filters":[{"dim":"category","values":["x","y"]}],"window":{"preset":"last_30_days"},
	 "sort":{"by":"units_sold","desc":true},"limit":10,"chart":"bar"}`))
	if err != nil {
		t.Fatal(err)
	}
	p, err := DerivedParts(s)
	if err != nil {
		t.Fatal(err)
	}
	if p.Dataset != "sales_items" || !reflect.DeepEqual(p.Measures, []string{"units_sold"}) || !reflect.DeepEqual(p.GroupBy, []string{"item"}) ||
		!reflect.DeepEqual(p.Filters, []string{"category=x", "category=y"}) || p.Window != "last_30_days" || p.Chart != "bar" {
		t.Fatalf("parts: %+v", p)
	}
	if !reflect.DeepEqual(p.NeedsClasses, []string{"catalog", "sales"}) {
		t.Fatalf("needs_classes: %v", p.NeedsClasses)
	}
	// A dataset without a window has an empty Window; nil lists become empty, never nil.
	st, err := DecodeSpec([]byte(`{"dataset":"stock","measures":["on_hand_milli"],"group_by":[],"sort":{"by":"","desc":false},"limit":5,"chart":"table","window":{"preset":""}}`))
	if err != nil {
		t.Fatal(err)
	}
	pt, err := DerivedParts(st)
	if err != nil {
		t.Fatal(err)
	}
	if pt.Window != "" || pt.GroupBy == nil || pt.Filters == nil {
		t.Fatalf("parts: %+v", pt)
	}
	if _, err := DerivedParts(Spec{Dataset: "nope"}); err == nil {
		t.Fatal("unknown dataset must fail")
	}
}
