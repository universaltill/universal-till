// Package reportspec is the shared report engine (ut-docs#7947): a copy of
// ut-cloud's internal/aitools/report (ADR-0175 §3, §13; ut-docs#4189), kept
// behaviour-identical so the till runs the same definitions offline and
// ut-cloud can import this module instead (slice 2). It holds a fixed catalogue of datasets, measures, dimensions and
// filters, a declarative Spec validated against it, a window resolver in the
// shop's calendar, and a pure group/sum/sort engine. A report is DATA (a Spec),
// never code and never SQL: the built-in templates are an embedded JSON file,
// and an AI-authored or shared template (later slices) is the same Spec
// validated by the same Validate, so everything it can ask for is whatever
// this catalogue lists. Required data classes are COMPUTED from the Spec
// (RequiredClasses), and the caller compares them with the connection's
// effective classes at RUN time, whoever authored the template.
package reportspec

import (
	"fmt"
	"sort"
)

// Kind is how a measure's integer is to be read.
type Kind string

const (
	KindMoney    Kind = "money_minor" // currency minor units (380 = 3.80)
	KindCount    Kind = "count"       // a whole number of things
	KindQtyMilli Kind = "quantity_milli"
)

// Dim is a dimension a report may group or filter by.
type Dim struct {
	Name  string
	Class Class // the class of the values this dimension shows
	Desc  string
	// Derive: the value is computed from the fact's "day" (week, month,
	// weekday); empty = the source supplies it.
	Derive string
	// Named: the source supplies an id (Fact.Dims) and a name (Fact.Names);
	// rows show the name under Name and the id under Name+"_id".
	Named bool
	// Since is the catalogue version that added it (0 = 1).
	Since int
}

// Measure is a number a report may sum.
type Measure struct {
	Name  string
	Kind  Kind
	Class Class
	Desc  string
	// Derived measures are computed after grouping from two summed ones
	// (a whitelist of exactly one formula: Num/Den, truncated).
	Num, Den string
	// NotWith lists dimensions this measure cannot be grouped by (its source
	// numbers do not exist at that grain).
	NotWith []string
	// Since is the catalogue version that added it (0 = 1).
	Since int
}

// Dataset is one fixed source of facts.
type Dataset struct {
	ID       string
	Class    Class
	Desc     string
	Dims     []Dim
	Measures []Measure
	// Filterable are the dimensions an equality/in filter may name.
	Filterable []string
	// Since is the catalogue version that added it (0 = 1).
	Since int
}

// since reads a Since field: zero means catalogue version 1.
func since(v int) int { return max(v, 1) }

// MinCatalogueVersion is the lowest catalogue that knows every name s uses
// (ADR-0280): the cloud stamps a definition's catalogue_version with it, so
// a catalogue bump does not make old reports demand a new till. An unknown
// dataset or name counts as this build's version (Validate refuses it).
func (s Spec) MinCatalogueVersion() int {
	ds := DatasetByID(s.Dataset)
	if ds == nil {
		return CatalogueVersion
	}
	v := since(ds.Since)
	use := func(x int) { v = max(v, since(x)) }
	for _, n := range s.Measures {
		if m := ds.measure(n); m != nil {
			use(m.Since)
		}
	}
	dims := append(append([]string(nil), s.GroupBy...), s.GroupByOptions...)
	for _, f := range s.Filters {
		dims = append(dims, f.Dim)
	}
	for _, n := range dims {
		if d := ds.dim(n); d != nil {
			use(d.Since)
		}
	}
	return v
}

var timeDims = []Dim{
	{Name: "day", Class: ClassSales, Desc: "Business date, YYYY-MM-DD, in the shop's calendar."},
	{Name: "week", Class: ClassSales, Derive: "week", Desc: "The Monday (YYYY-MM-DD) of the week."},
	{Name: "month", Class: ClassSales, Derive: "month", Desc: "Calendar month, YYYY-MM."},
	{Name: "weekday", Class: ClassSales, Derive: "weekday", Desc: "monday ... sunday."},
}

func withTime(extra ...Dim) []Dim { return append(append([]Dim(nil), timeDims...), extra...) }

var tillDim = Dim{Name: "till", Class: ClassSales, Desc: "An opaque till id."}

// Datasets is the whole catalogue. A dataset or measure that is not here
// cannot be reported on.
var Datasets = []Dataset{
	{ID: "sales", Class: ClassSales,
		Desc: "Completed sales per business day, hour and till, from the till's end-of-day rollups. Money is VAT-inclusive; refunds are counted, not netted.",
		Dims: withTime(Dim{Name: "hour", Class: ClassSales, Desc: "Hour of day 00-23 in the shop's clock."}, tillDim),
		Measures: []Measure{
			{Name: "net_sales_minor", Kind: KindMoney, Class: ClassSales, Desc: "Sales total of completed sales, VAT-inclusive, returns not netted."},
			{Name: "sales_count", Kind: KindCount, Class: ClassSales, Desc: "Number of completed sales."},
			{Name: "avg_sale_minor", Kind: KindMoney, Class: ClassSales, Num: "net_sales_minor", Den: "sales_count", Desc: "Average sale (net_sales_minor / sales_count)."},
			{Name: "refund_count", Kind: KindCount, Class: ClassSales, NotWith: []string{"hour"}, Desc: "Number of refunds."},
			{Name: "void_count", Kind: KindCount, Class: ClassSales, NotWith: []string{"hour"}, Desc: "Number of voided sales."},
			{Name: "no_sale_count", Kind: KindCount, Class: ClassSales, NotWith: []string{"hour"}, Desc: "Number of no-sale drawer opens."},
			{Name: "discount_count", Kind: KindCount, Class: ClassSales, NotWith: []string{"hour"}, Desc: "Number of discounts given."},
		},
		Filterable: []string{"till", "weekday"}},
	{ID: "sales_items", Class: ClassSales,
		Desc: "Units sold and sales value per item (a product or a service), per business day and till. Money is VAT-inclusive, refund lines subtracted; a discount on the whole basket is not split over its items. No cost, so no profit or margin.",
		Dims: withTime(
			Dim{Name: "item", Class: ClassCatalog, Named: true, Desc: "The item (name; item_id alongside)."},
			Dim{Name: "category", Class: ClassCatalog, Named: true, Desc: "The item's category (name; category_id alongside)."},
			tillDim),
		Measures: []Measure{
			{Name: "units_sold", Kind: KindCount, Class: ClassSales, Desc: "Units sold (refunded units are not subtracted; weighed goods are rounded per day by the till)."},
			{Name: "sales_minor", Kind: KindMoney, Class: ClassSales, Since: 2, Desc: "Sales value of the item: its sale lines minus its refund lines, VAT-inclusive, after line discounts. Days sent by a till from before this figure existed have none and are left out."},
		},
		Filterable: []string{"item", "category", "till", "weekday"}},
	{ID: "sales_payments", Class: ClassSales,
		Desc: "Takings per payment method (returns netted, tips included).",
		Dims: withTime(Dim{Name: "payment_method", Class: ClassSales, Desc: "Payment method id as the till reports it."}, tillDim),
		Measures: []Measure{
			{Name: "amount_minor", Kind: KindMoney, Class: ClassSales, Desc: "Taken minus change, returns netted, tips included."},
			{Name: "tips_minor", Kind: KindMoney, Class: ClassSales, Desc: "Of which tips."},
		},
		Filterable: []string{"payment_method", "till", "weekday"}},
	{ID: "sales_vat", Class: ClassSales,
		Desc: "Sales and VAT per VAT rate, from the till's own end-of-day tax bands (the Z report's banding), per business day and till.",
		Dims: withTime(Dim{Name: "tax_rate", Class: ClassSales, Desc: "The VAT rate in basis points as text (2000 = 20%)."}, tillDim),
		Measures: []Measure{
			{Name: "net_ex_vat_minor", Kind: KindMoney, Class: ClassSales, Desc: "Sales excluding VAT in this tax band."},
			{Name: "vat_minor", Kind: KindMoney, Class: ClassSales, Desc: "VAT charged in this tax band."},
		},
		Filterable: []string{"tax_rate", "till", "weekday"}},
	{ID: "sales_staff", Class: ClassSales,
		Desc: "Sales per staff member: who did the work, from the staff each sale line names (names only). Owner connections only. Money is VAT-inclusive, refund lines subtracted.",
		Dims: withTime(Dim{Name: "staff", Class: ClassStaff, Named: true, Desc: "The staff member (name; staff_id alongside)."}),
		Measures: []Measure{
			{Name: "net_sales_minor", Kind: KindMoney, Class: ClassSales, Desc: "Value of the person's sale lines minus their refund lines, VAT-inclusive."},
			{Name: "refunded_minor", Kind: KindMoney, Class: ClassSales, Desc: "Value of the person's refund lines, VAT-inclusive."},
			{Name: "units_sold", Kind: KindCount, Class: ClassSales, Desc: "Units done (sold minus refunded; weighed goods are rounded per day by the till)."},
			{Name: "line_count", Kind: KindCount, Class: ClassSales, Desc: "Number of sale lines the person did (refund lines not counted)."},
		},
		Filterable: []string{"staff", "weekday"}},
	{ID: "stock", Class: ClassStock,
		Desc: "On-hand stock now, per item and location (no date window). Value is at SELLING price; cost is not held, so no margin.",
		Dims: []Dim{
			{Name: "item", Class: ClassCatalog, Named: true, Desc: "The item (name; item_id alongside)."},
			{Name: "category", Class: ClassCatalog, Named: true, Desc: "The item's category (name; category_id alongside)."},
			{Name: "location", Class: ClassStock, Desc: "The stock location id."},
		},
		Measures: []Measure{
			{Name: "on_hand_milli", Kind: KindQtyMilli, Class: ClassStock, Desc: "On-hand quantity times 1000 (2500 = 2.5)."},
			{Name: "retail_value_minor", Kind: KindMoney, Class: ClassStock, Desc: "On-hand quantity at the current selling price (not cost)."},
		},
		Filterable: []string{"item", "category", "location"}},
}

// DatasetByID returns the dataset or nil.
func DatasetByID(id string) *Dataset {
	for i := range Datasets {
		if Datasets[i].ID == id {
			return &Datasets[i]
		}
	}
	return nil
}

func (d *Dataset) dim(n string) *Dim {
	for i := range d.Dims {
		if d.Dims[i].Name == n {
			return &d.Dims[i]
		}
	}
	return nil
}

func (d *Dataset) measure(n string) *Measure {
	for i := range d.Measures {
		if d.Measures[i].Name == n {
			return &d.Measures[i]
		}
	}
	return nil
}

// Windowed reports whether the dataset has a date window (stock is "now").
func (d *Dataset) Windowed() bool { return d.dim("day") != nil }

// Catalogue sanity, checked by tests and at init: every class is valid, names
// are unique, derived measures reference real ones.
func checkCatalogue() error {
	for _, d := range Datasets {
		if !d.Class.Valid() {
			return fmt.Errorf("report: dataset %s: bad class", d.ID)
		}
		seen := map[string]bool{}
		for _, x := range d.Dims {
			if seen[x.Name] || !x.Class.Valid() {
				return fmt.Errorf("report: dataset %s: dimension %q duplicate or unclassified", d.ID, x.Name)
			}
			seen[x.Name] = true
		}
		for _, m := range d.Measures {
			if seen[m.Name] || !m.Class.Valid() {
				return fmt.Errorf("report: dataset %s: measure %q duplicate or unclassified", d.ID, m.Name)
			}
			seen[m.Name] = true
			if m.Num != "" && (d.measure(m.Num) == nil || d.measure(m.Den) == nil) {
				return fmt.Errorf("report: dataset %s: derived %q references an unknown measure", d.ID, m.Name)
			}
			for _, nw := range m.NotWith {
				if d.dim(nw) == nil {
					return fmt.Errorf("report: dataset %s: %q NotWith unknown %q", d.ID, m.Name, nw)
				}
			}
		}
		for _, f := range d.Filterable {
			if d.dim(f) == nil {
				return fmt.Errorf("report: dataset %s: filterable %q unknown", d.ID, f)
			}
		}
	}
	return nil
}

func init() {
	if err := checkCatalogue(); err != nil {
		panic(err)
	}
}

func sortedClasses(m map[Class]bool) []Class {
	out := make([]Class, 0, len(m))
	for c := range m {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// MeasureKind returns the kind of a measure ("" if unknown).
func (d *Dataset) MeasureKind(name string) Kind {
	if m := d.measure(name); m != nil {
		return m.Kind
	}
	return ""
}
