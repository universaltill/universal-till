package allergens

import (
	"encoding/json"
	"reflect"
	"testing"
)

func mustNew(t *testing.T, contains, may, dietary []string) *Declaration {
	t.Helper()
	d, err := New(contains, may, dietary)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// The three states never collapse into each other, in either direction.
func TestThreeStatesRoundTrip(t *testing.T) {
	for name, tc := range map[string]struct {
		d    *Declaration
		want string
	}{
		"not declared": {nil, ""},
		"none":         {mustNew(t, nil, nil, nil), `{"allergens":[],"may_contain":[],"dietary":[]}`},
		"list":         {mustNew(t, []string{"nuts", "milk", "milk"}, []string{"eggs"}, []string{"halal"}), `{"allergens":["milk","nuts"],"may_contain":["eggs"],"dietary":["halal"]}`},
	} {
		if got := tc.d.Encode(); got != tc.want {
			t.Errorf("%s: Encode = %q, want %q", name, got, tc.want)
		}
		if back := Parse(tc.d.Encode()); !reflect.DeepEqual(back, tc.d) {
			t.Errorf("%s: round trip = %+v, want %+v", name, back, tc.d)
		}
	}
}

// Food safety: whatever cannot be read is "not declared", never "none".
func TestParseDamagedIsNotDeclared(t *testing.T) {
	for _, raw := range []string{"", "null", "[]", "{}", `{"allergens":null}`, `{"allergens":"milk"}`, `{"allergens":["milk"`,
		`{"may_contain":["milk"]}`, `{"allergens":["Milk and eggs"]}`, `{"allergens":[],"may_contain":[7]}`, `{"allergens":[]}`, `{"allergens":[],"may_contain":[]}`,
		`{"allergens":[],"dietary":[]}`, `{"allergens":["milk"],"may_contain":null,"dietary":[]}`, `{"allergens":[""]}`} {
		if d := Parse(raw); d != nil {
			t.Errorf("Parse(%q) = %+v, want not declared", raw, d)
		}
	}
}

// A code this build does not know is kept: dropping it would turn "contains
// X" into "none".
func TestUnknownCodeIsKept(t *testing.T) {
	d := Parse(`{"allergens":["future_allergen"],"may_contain":[],"dietary":[]}`)
	if d == nil || !reflect.DeepEqual(d.Allergens, []string{"future_allergen"}) {
		t.Fatalf("got %+v", d)
	}
}

// "Contains" is stronger than "may contain": a code in both is contained.
func TestContainsWinsOverMayContain(t *testing.T) {
	d := mustNew(t, []string{"milk"}, []string{"milk", "eggs"}, nil)
	if !reflect.DeepEqual(d.MayContain, []string{"eggs"}) {
		t.Fatalf("may_contain = %v", d.MayContain)
	}
}

func TestNewRefuses(t *testing.T) {
	for name, in := range map[string][3][]string{
		"malformed code":        {{"Milk!"}, nil, nil},
		"unknown dietary claim": {nil, nil, {"allergen_free"}},
		"vegan with milk":       {{"milk"}, nil, {"vegan"}},
		"vegetarian with fish":  {{"fish"}, nil, {"vegetarian"}},
	} {
		if d, err := New(in[0], in[1], in[2]); err == nil {
			t.Errorf("%s: accepted as %+v", name, d)
		}
	}
}

func TestReferenceListPerJurisdiction(t *testing.T) {
	want := []string{"cereals_gluten", "crustaceans", "eggs", "fish", "peanuts", "soybeans", "milk", "nuts", "celery", "mustard", "sesame", "sulphites", "lupin", "molluscs"}
	for _, c := range []string{"GB", "DE", "FR"} {
		l := ListFor(c)
		if !reflect.DeepEqual(l.Allergens, want) {
			t.Errorf("%s: %v", c, l.Allergens)
		}
		if l.Source == "" || !l.Verified {
			t.Errorf("%s: a list we rely on must cite its source: %+v", c, l)
		}
	}
	if ListFor("GB").ID == ListFor("DE").ID {
		t.Error("the UK and the EU keep separate lists: they can diverge")
	}
	if l := ListFor("XX"); l.Verified || len(l.Allergens) != 14 {
		t.Errorf("unknown jurisdiction: %+v, want the default list marked unverified", l)
	}
}

// Conflict rule: two different edits of the same declaration are never
// merged and neither wins; the result is "not declared".
func TestResolve(t *testing.T) {
	milk, eggs, none := mustNew(t, []string{"milk"}, nil, nil), mustNew(t, []string{"eggs"}, nil, nil), mustNew(t, nil, nil, nil)
	for name, tc := range map[string]struct {
		cur, seen, next, want *Declaration
		conflict              bool
	}{
		"untouched since seen":       {milk, milk, eggs, eggs, false},
		"replay":                     {eggs, milk, eggs, eggs, false},
		"first declaration":          {nil, nil, none, none, false},
		"clear":                      {milk, milk, nil, nil, false},
		"changed elsewhere":          {milk, nil, eggs, nil, true},
		"none must not beat a list":  {milk, nil, none, nil, true},
		"cleared elsewhere, then []": {nil, milk, none, nil, true},
	} {
		got, conflict := Resolve(tc.cur, tc.seen, tc.next)
		if !got.Equal(tc.want) || conflict != tc.conflict {
			t.Errorf("%s: got %q conflict=%v", name, got.Encode(), conflict)
		}
	}
}

func TestReferenceJSONIsValid(t *testing.T) {
	if !json.Valid(referenceJSON) {
		t.Fatal("reference.json is not valid JSON")
	}
}
