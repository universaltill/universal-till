package reportspec

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// ADR-0280 §2.1: a spec needs the catalogue version of the newest name it
// uses, so a catalogue bump does not make old reports demand a new till.
func TestMinCatalogueVersion(t *testing.T) {
	tpl, _ := BuiltinByID("sales_over_time")
	if got := tpl.Spec.MinCatalogueVersion(); got != 1 {
		t.Fatalf("v1 spec = %d, want 1", got)
	}
	ds := DatasetByID("sales")
	old := ds.Measures[0].Since
	ds.Measures[0].Since = 2 // net_sales_minor, as if added in v2
	defer func() { ds.Measures[0].Since = old }()
	if got := tpl.Spec.MinCatalogueVersion(); got != 2 {
		t.Fatalf("spec using a v2 measure = %d, want 2", got)
	}
	d := Definition{ID: "x", Version: 1, Title: "X", Plans: "all", CatalogueVersion: 1, Spec: tpl.Spec}
	if err := d.Validate(); err == nil {
		t.Fatal("a definition stating catalogue 1 but using a v2 name must not validate")
	}
}

// Catalogue v2 (ut-docs#7947): revenue per item. A report that uses it needs
// a v2 till; a units-only item report still runs on a v1 till.
func TestSalesItems_SalesMinorIsCatalogueV2(t *testing.T) {
	if CatalogueVersion != 2 {
		t.Fatalf("CatalogueVersion = %d, want 2", CatalogueVersion)
	}
	ds := DatasetByID("sales_items")
	m := ds.measure("sales_minor")
	if m == nil {
		t.Fatal("sales_items has no sales_minor measure")
	}
	if m.Kind != KindMoney || m.Since != 2 || m.Class != ClassSales {
		t.Fatalf("sales_minor = %+v", *m)
	}
	if strings.Contains(ds.Desc, "quantity only") {
		t.Fatalf("the dataset still says it has no revenue: %q", ds.Desc)
	}
	s := Spec{Dataset: "sales_items", Measures: []string{"sales_minor", "units_sold"}, GroupBy: []string{"item"},
		Window: WindowSpec{Preset: "last_30_days"}, Sort: Sort{By: "sales_minor", Desc: true}, Limit: 20, Chart: "bar"}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := s.MinCatalogueVersion(); got != 2 {
		t.Fatalf("a report on sales_minor needs catalogue %d, want 2", got)
	}
	units, _ := BuiltinByID("top_items")
	if got := units.Spec.MinCatalogueVersion(); got != 1 {
		t.Fatalf("the units-only built-in needs catalogue %d, want 1", got)
	}
	res, err := Run(s, nil, []Fact{
		{Dims: map[string]string{"day": "2025-03-04", "item": "cut"}, Names: map[string]string{"item": "Haircut"}, Measures: map[string]int64{"units_sold": 3, "sales_minor": 4500}},
		{Dims: map[string]string{"day": "2025-03-05", "item": "cut"}, Names: map[string]string{"item": "Haircut"}, Measures: map[string]int64{"units_sold": 1, "sales_minor": 1500}},
		{Dims: map[string]string{"day": "2025-03-05", "item": "wax"}, Names: map[string]string{"item": "Wax"}, Measures: map[string]int64{"units_sold": 2, "sales_minor": 1800}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 2 || res.Rows[0].Dims["item"] != "Haircut" || res.Rows[0].Measures["sales_minor"] != 6000 || res.Rows[1].Measures["sales_minor"] != 1800 {
		t.Fatalf("rows %+v", res.Rows)
	}
}

type lockedDataset struct {
	Dims       []string `json:"dims"`
	Measures   []string `json:"measures"`
	Filterable []string `json:"filterable"`
}

func catalogueAt(v int) map[string]lockedDataset {
	out := map[string]lockedDataset{}
	for _, d := range Datasets {
		if since(d.Since) > v {
			continue
		}
		l := lockedDataset{Dims: []string{}, Measures: []string{}, Filterable: []string{}}
		for _, x := range d.Dims {
			if since(x.Since) <= v {
				l.Dims = append(l.Dims, x.Name)
			}
		}
		for _, m := range d.Measures {
			if since(m.Since) <= v {
				l.Measures = append(l.Measures, m.Name)
			}
		}
		for _, f := range d.Filterable {
			if contains(l.Dims, f) {
				l.Filterable = append(l.Filterable, f)
			}
		}
		sort.Strings(l.Dims)
		sort.Strings(l.Measures)
		sort.Strings(l.Filterable)
		out[d.ID] = l
	}
	return out
}

// ADR-0280 §2.2: the catalogue at version N is frozen in
// testdata/catalogue_vN.json. Adding a name without bumping
// CatalogueVersion (and giving it Since = the new version) fails here.
func TestCatalogueLock(t *testing.T) {
	for v := 1; v <= CatalogueVersion; v++ {
		raw, err := os.ReadFile(filepath.Join("testdata", fmt.Sprintf("catalogue_v%d.json", v)))
		if err != nil {
			t.Fatalf("catalogue v%d has no lock file: %v", v, err)
		}
		var want map[string]lockedDataset
		if err := json.Unmarshal(raw, &want); err != nil {
			t.Fatal(err)
		}
		got := catalogueAt(v)
		if !reflect.DeepEqual(got, want) {
			b, _ := json.MarshalIndent(got, "", "  ")
			t.Fatalf("catalogue v%d differs from testdata/catalogue_v%d.json; bump CatalogueVersion for a change. Live:\n%s", v, v, b)
		}
	}
	if _, err := os.Stat(filepath.Join("testdata", fmt.Sprintf("catalogue_v%d.json", CatalogueVersion+1))); err == nil {
		t.Fatal("a lock file exists for a catalogue version this build does not have")
	}
}

// ADR-0280 §2.3 (ADR-0175 §13.10): a definition that leaves one shop may
// filter only on the fixed vocabulary, so it cannot carry a shop's names or ids.
func TestShareable_OnlyFixedVocabularyFilters(t *testing.T) {
	base := func() Spec {
		tpl, _ := BuiltinByID("sales_over_time")
		return tpl.Spec
	}
	if err := base().Shareable(); err != nil {
		t.Fatalf("no filter: %v", err)
	}
	s := base()
	s.Filters = []Filter{{Dim: "weekday", Values: []string{"monday"}}}
	if err := s.Shareable(); err != nil {
		t.Fatalf("weekday filter: %v", err)
	}
	for _, f := range []Filter{{Dim: "till", Values: []string{"till-7"}}} {
		s := base()
		s.Filters = []Filter{f}
		if err := s.Shareable(); err == nil || !errors.Is(err, ErrNotShareable) || !strings.Contains(err.Error(), f.Dim) {
			t.Fatalf("filter on %s: %v", f.Dim, err)
		}
	}
	items, _ := BuiltinByID("top_items")
	s = items.Spec
	s.Filters = []Filter{{Dim: "item", Values: []string{"it-1"}}}
	if err := s.Shareable(); !errors.Is(err, ErrNotShareable) {
		t.Fatalf("filter on item: %v", err)
	}
}

func staffDefinition(t *testing.T) Definition {
	t.Helper()
	raw, err := os.ReadFile("../reports/templates/sales_by_staff.json")
	if err != nil {
		t.Fatal(err)
	}
	d, err := DecodeDefinition(raw)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// ADR-0280 §2.4: a report plugin entry's config holds exactly "definition",
// in the template-file shape, decoded strictly.
func TestDefinitionFromEntryConfig_Strict(t *testing.T) {
	d := staffDefinition(t)
	cfg, err := EntryConfig(d)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg) != 1 || cfg[PluginConfigKey] == nil {
		t.Fatalf("config = %v", cfg)
	}
	raw, _ := json.Marshal(cfg)
	back, err := DefinitionFromEntryConfig(raw)
	if err != nil || !reflect.DeepEqual(back, d) {
		t.Fatalf("round trip: %v\n%+v\n%+v", err, back, d)
	}
	def, _ := CanonicalDefinition(d)
	for name, bad := range map[string]string{
		"extra key":       `{"definition":` + string(def) + `,"x":1}`,
		"no definition":   `{}`,
		"not an object":   `[]`,
		"trailing":        `{"definition":` + string(def) + `} {}`,
		"bad definition":  `{"definition":{"id":"x"}}`,
		"unknown def key": `{"definition":` + strings.Replace(string(def), `"id"`, `"evil":1,"id"`, 1) + `}`,
	} {
		if _, err := DefinitionFromEntryConfig([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if PluginEntryType != "report" {
		t.Fatal("entry type")
	}
}

func TestDefinitionFromEntryConfig_NewerCatalogueKeepsHeader(t *testing.T) {
	raw := `{"definition":{"id":"later","version":2,"title":"Later","description":"","plans":"pro","shop_types":["all"],"catalogue_version":99,"spec":{"dataset":"not_yet"}}}`
	d, err := DefinitionFromEntryConfig([]byte(raw))
	if !errors.Is(err, ErrNeedsNewerCatalogue) || d.ID != "later" || d.Title != "Later" || d.Plans != "pro" {
		t.Fatalf("newer catalogue: %+v %v", d, err)
	}
}

// ADR-0280 §2.6: title and description refuse control, direction and
// invisible characters (the rule ut-cloud applied to AI proposals).
func TestCleanText(t *testing.T) {
	for _, ok := range []string{"", "Sales by staff", "Ventes · été", "مبيعات", "Umsatz – Woche"} {
		if err := CleanText(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"a\x00b", "a\nb", "a\u202eb", "a\u200bb", "a\u2028b", "a\u2029b", "a\u2066b", "a\ufeffb", "a\x7fb"} {
		if err := CleanText(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	d := staffDefinition(t)
	d.Title = "Sales\u202e by staff"
	if err := d.Validate(); err == nil {
		t.Fatal("Definition.Validate must apply CleanText to the title")
	}
	d = staffDefinition(t)
	d.Description = "x\u200by"
	if err := d.Validate(); err == nil {
		t.Fatal("Definition.Validate must apply CleanText to the description")
	}
}

// ADR-0280 §2.8 (amends ADR-0249 §4): the built-ins include Sales by staff,
// with the same spec as the till's template file; a built-in that needs an
// owner-only class is listed only for a caller holding it.
func TestBuiltin_StaffTemplateNeedsStaffClass(t *testing.T) {
	tpl, ok := BuiltinByID("sales_by_staff")
	if !ok {
		t.Fatal("sales_by_staff is not a built-in")
	}
	if !reflect.DeepEqual(tpl.Spec, staffDefinition(t).Spec) {
		t.Fatal("built-in sales_by_staff differs from reports/templates/sales_by_staff.json")
	}
	has := func(ts []Template, id string) bool {
		for _, x := range ts {
			if x.ID == id {
				return true
			}
		}
		return false
	}
	sales := NewClassSet(ClassSales, ClassCatalog, ClassStock)
	if has(BuiltinFor(sales), "sales_by_staff") {
		t.Fatal("listed for a caller without the staff class")
	}
	if !has(BuiltinFor(sales), "sales_over_time") {
		t.Fatal("ordinary built-in missing")
	}
	if !has(BuiltinFor(NewClassSet(ClassSales, ClassCatalog, ClassStock, ClassStaff)), "sales_by_staff") {
		t.Fatal("not listed for a caller holding the staff class")
	}
}

// ADR-0280 §2.7: one day's rollup in the upload shape and the facts each
// dataset must yield; the till's and the cloud's loaders test against it.
// Here: both files parse and every fact names only catalogue names.
func TestRollupFixture_FactsUseCatalogueNames(t *testing.T) {
	var day map[string]any
	raw, err := os.ReadFile("testdata/rollup_day.json")
	if err != nil || json.Unmarshal(raw, &day) != nil || day["business_date"] == nil {
		t.Fatalf("rollup_day.json: %v", err)
	}
	var cases []struct {
		Dataset string   `json:"dataset"`
		Uses    []string `json:"uses"`
		Facts   []struct {
			Dims     map[string]string `json:"dims"`
			Names    map[string]string `json:"names"`
			Measures map[string]int64  `json:"measures"`
		} `json:"facts"`
	}
	raw, err = os.ReadFile("testdata/rollup_day_facts.json")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cases); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range cases {
		ds := DatasetByID(c.Dataset)
		if ds == nil || ds.ID == "stock" {
			t.Fatalf("case dataset %q", c.Dataset)
		}
		seen[c.Dataset] = true
		for _, f := range c.Facts {
			for k := range f.Dims {
				if ds.dim(k) == nil {
					t.Errorf("%s: dim %q", c.Dataset, k)
				}
			}
			for k := range f.Measures {
				if m := ds.measure(k); m == nil || m.Num != "" {
					t.Errorf("%s: measure %q", c.Dataset, k)
				}
			}
		}
	}
	for _, d := range Datasets {
		if d.Windowed() && !seen[d.ID] {
			t.Errorf("no fixture case for %s", d.ID)
		}
	}
}

// ADR-0280 §3.1/§3.4: one check for a report plugin entry, used by the
// install rules and by the reports library on every list.
func TestEntryDefinition_ChecksKeyValidateAndShareable(t *testing.T) {
	d := staffDefinition(t)
	cfg, _ := EntryConfig(d)
	raw, _ := json.Marshal(cfg)
	if got, err := EntryDefinition(d.ID, raw); err != nil || got.ID != d.ID {
		t.Fatalf("good entry: %+v %v", got, err)
	}
	if _, err := EntryDefinition("other", raw); err == nil {
		t.Fatal("key differs from id")
	}
	s := d
	s.Spec.Filters = []Filter{{Dim: "staff", Values: []string{"st-a"}}}
	cfg, _ = EntryConfig(s)
	raw, _ = json.Marshal(cfg)
	if _, err := EntryDefinition(d.ID, raw); !errors.Is(err, ErrNotShareable) {
		t.Fatalf("unshareable: %v", err)
	}
	later := `{"definition":{"id":"later","version":1,"title":"Later","description":"","plans":"pro","catalogue_version":99,"spec":{"dataset":"x"}}}`
	if got, err := EntryDefinition("later", []byte(later)); !errors.Is(err, ErrNeedsNewerCatalogue) || got.Title != "Later" {
		t.Fatalf("newer catalogue: %+v %v", got, err)
	}
	if _, err := EntryDefinition("later", []byte(strings.Replace(later, `"Later"`, `"La\u202eter"`, 1))); err == nil || errors.Is(err, ErrNeedsNewerCatalogue) {
		t.Fatalf("newer catalogue with a bad title: %v", err)
	}
}
