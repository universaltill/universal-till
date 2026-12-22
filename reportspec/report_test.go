package reportspec

import (
	"errors"
	"fmt"
	"math"
	"testing"
	"time"
)

func TestBuiltinTemplatesValid(t *testing.T) {
	if len(Builtin()) < 9 {
		t.Fatalf("expected the slice-1 templates, got %d", len(Builtin()))
	}
	for _, tpl := range Builtin() {
		if err := tpl.Validate(); err != nil {
			t.Errorf("%s: %v", tpl.ID, err)
		}
		if _, err := tpl.Spec.RequiredClasses(); err != nil {
			t.Errorf("%s: %v", tpl.ID, err)
		}
	}
}

func TestRequiredClassesComputed(t *testing.T) {
	cases := map[string][]Class{
		"sales_summary":     {ClassSales},
		"sales_over_time":   {ClassSales},
		"top_items":         {ClassCatalog, ClassSales},
		"stock_low":         {ClassCatalog, ClassStock},
		"sales_by_category": {ClassCatalog, ClassSales},
	}
	for id, want := range cases {
		tpl, _ := BuiltinByID(id)
		got, _ := tpl.Spec.RequiredClasses()
		if len(got) != len(want) {
			t.Errorf("%s: got %v want %v", id, got.Sorted(), want)
		}
		for _, c := range want {
			if !got.Has(c) {
				t.Errorf("%s: missing %s", id, c)
			}
		}
	}
	// ADR-0280 amends ADR-0249 §4: a built-in may need the staff class (it is
	// then listed only for a caller holding it, BuiltinFor); never customers.
	for _, tpl := range Builtin() {
		c, _ := tpl.Spec.RequiredClasses()
		if c.Has(ClassCustomers) || (c.Has(ClassStaff) && tpl.ID != "sales_by_staff") {
			t.Errorf("%s needs an owner-only class", tpl.ID)
		}
	}
}

func TestValidateRejects(t *testing.T) {
	base := func() Spec {
		return Spec{Dataset: "sales", Measures: []string{"net_sales_minor"}, GroupBy: []string{"day"},
			Window: WindowSpec{Preset: "today"}, Sort: Sort{By: "day"}, Limit: 10, Chart: "bar"}
	}
	if err := base().Validate(); err != nil {
		t.Fatal(err)
	}
	mut := map[string]func(*Spec){
		"unknown dataset":    func(s *Spec) { s.Dataset = "customers" },
		"unknown measure":    func(s *Spec) { s.Measures = []string{"cost_minor"} },
		"sql-ish measure":    func(s *Spec) { s.Measures = []string{"net_sales_minor; DROP TABLE x"} },
		"dup measure":        func(s *Spec) { s.Measures = []string{"sales_count", "sales_count"} },
		"no measures":        func(s *Spec) { s.Measures = nil },
		"too many group":     func(s *Spec) { s.GroupBy = []string{"day", "hour", "till"} },
		"unknown dim":        func(s *Spec) { s.GroupBy = []string{"cashier"} },
		"staff-ish dim":      func(s *Spec) { s.GroupBy = []string{"staff_id"} },
		"notwith":            func(s *Spec) { s.Measures = []string{"refund_count"}; s.GroupBy = []string{"hour"}; s.Sort.By = "hour" },
		"filter not allowed": func(s *Spec) { s.Filters = []Filter{{Dim: "hour", Values: []string{"01"}}} },
		"filter no values":   func(s *Spec) { s.Filters = []Filter{{Dim: "till"}} },
		"having bad measure": func(s *Spec) { s.Having = &Having{Measure: "sales_count", Op: "lt", Value: 1} },
		"having bad op":      func(s *Spec) { s.Having = &Having{Measure: "net_sales_minor", Op: "like", Value: 1} },
		"bad preset":         func(s *Spec) { s.Window.Preset = "forever" },
		"sort not in report": func(s *Spec) { s.Sort.By = "till" },
		"limit zero":         func(s *Spec) { s.Limit = 0 },
		"limit too big":      func(s *Spec) { s.Limit = MaxRows + 1 },
		"bad chart":          func(s *Spec) { s.Chart = "<script>" },
		"window on stock": func(s *Spec) {
			*s = Spec{Dataset: "stock", Measures: []string{"on_hand_milli"}, Window: WindowSpec{Preset: "today"}, Limit: 1, Chart: "none"}
		},
		"no window on sales": func(s *Spec) { s.Window.Preset = "" },
	}
	for name, m := range mut {
		s := base()
		m(&s)
		err := s.Validate()
		if !errors.Is(err, ErrInvalidSpec) {
			t.Errorf("%s: want ErrInvalidSpec, got %v", name, err)
		}
	}
}

func london(t *testing.T) *time.Location {
	l, err := time.LoadLocation("Europe/London")
	if err != nil {
		t.Skip("no tzdata")
	}
	return l
}

func TestResolveUsesShopCalendar(t *testing.T) {
	loc := london(t)
	// 23:30 UTC on 30 Jun is already 00:30 on 1 Jul in London (BST).
	now := time.Date(2026, 6, 30, 23, 30, 0, 0, time.UTC)
	w, err := Resolve("today", "", "", now, loc, false)
	if err != nil || w.From != "2026-07-01" || w.To != "2026-07-01" {
		t.Fatalf("today in London: %+v %v", w, err)
	}
	u, _ := Resolve("today", "", "", now, time.UTC, false)
	if u.From != "2026-06-30" {
		t.Fatalf("UTC control: %+v", u)
	}
	cases := map[string][2]string{ // now = Wed 2026-11-04
		"yesterday":   {"2026-11-03", "2026-11-03"},
		"this_week":   {"2026-11-02", "2026-11-04"},
		"last_week":   {"2026-10-26", "2026-11-01"},
		"this_month":  {"2026-11-01", "2026-11-04"},
		"last_month":  {"2026-10-01", "2026-10-31"},
		"last_7_days": {"2026-10-29", "2026-11-04"},
		"last_year":   {"2025-01-01", "2025-12-31"},
	}
	n := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	for p, want := range cases {
		got, err := Resolve(p, "", "", n, time.UTC, false)
		if err != nil || got.From != want[0] || got.To != want[1] {
			t.Errorf("%s: got %+v (%v) want %v", p, got, err, want)
		}
	}
	jan := time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
	if g, _ := Resolve("last_month", "", "", jan, time.UTC, false); g.From != "2025-12-01" || g.To != "2025-12-31" {
		t.Errorf("last_month across year: %+v", g)
	}
}

func TestResolveCustomBounds(t *testing.T) {
	n := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	for name, a := range map[string][3]string{
		"only from":   {"", "2026-10-01", ""},
		"both+preset": {"today", "2026-10-01", "2026-10-02"},
		"reversed":    {"", "2026-10-05", "2026-10-01"},
		"too long":    {"", "2025-01-01", "2026-01-02"},
		"future":      {"", "2026-11-01", "2026-12-25"}, // fixed-date:ok injected clock, no real-clock read
		"not a date":  {"", "2026-13-01", "2026-13-02"},
		"slashes":     {"", "2026/10/01", "2026/10/02"},
		"unknown":     {"someday", "", ""},
	} {
		if _, err := Resolve(a[0], a[1], a[2], n, time.UTC, false); !errors.Is(err, ErrInvalidSpec) {
			t.Errorf("%s: want ErrInvalidSpec, got %v", name, err)
		}
	}
	if w, err := Resolve("", "2025-11-04", "2026-11-04", n, time.UTC, false); err != nil || w.From != "2025-11-04" {
		t.Errorf("366 days must pass: %+v %v", w, err)
	}
}

func f(day, hour string, net, cnt int64) Fact {
	return Fact{Dims: map[string]string{"day": day, "hour": hour, "till": "t1"}, Measures: map[string]int64{"net_sales_minor": net, "sales_count": cnt}}
}

func TestRunGroupSumDerive(t *testing.T) {
	tpl, _ := BuiltinByID("sales_over_time")
	facts := []Fact{f("2026-11-02", "09", 1000, 2), f("2026-11-02", "10", 500, 1), f("2026-11-04", "09", 900, 3)}
	w := &Window{From: "2026-11-02", To: "2026-11-04"}
	res, err := Run(tpl.Spec, nil, facts, w)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 3 { // 02, 03 (gap filled), 04
		t.Fatalf("rows %+v", res.Rows)
	}
	if r := res.Rows[0]; r.Dims["day"] != "2026-11-02" || r.Measures["net_sales_minor"] != 1500 || r.Measures["sales_count"] != 3 || r.Measures["avg_sale_minor"] != 500 {
		t.Errorf("day 1 %+v", r)
	}
	if r := res.Rows[1]; r.Dims["day"] != "2026-11-03" || r.Measures["avg_sale_minor"] != 0 || r.Measures["net_sales_minor"] != 0 {
		t.Errorf("gap day %+v", r)
	}
}

func TestRunWeekMonthWeekdayAndFilter(t *testing.T) {
	tpl, _ := BuiltinByID("sales_over_time")
	facts := []Fact{f("2026-11-02", "09", 100, 1), f("2026-11-08", "09", 200, 1), f("2026-11-09", "09", 400, 1)}
	for gb, want := range map[string][]string{
		"week":    {"2026-11-02", "2026-11-09"},
		"month":   {"2026-11"},
		"weekday": {"monday", "sunday"},
	} {
		s := tpl.Spec
		s.Sort = Sort{By: gb}
		res, err := Run(s, []string{gb}, facts, nil)
		if err != nil || len(res.Rows) != len(want) {
			t.Fatalf("%s: %+v %v", gb, res.Rows, err)
		}
		for i, w := range want {
			if res.Rows[i].Dims[gb] != w {
				t.Errorf("%s row %d: %v want %s", gb, i, res.Rows[i].Dims, w)
			}
		}
	}
	s := tpl.Spec
	s.Filters = []Filter{{Dim: "weekday", Values: []string{"monday"}}}
	res, _ := Run(s, []string{"month"}, facts, nil)
	if len(res.Rows) != 1 || res.Rows[0].Measures["net_sales_minor"] != 500 {
		t.Errorf("filter monday: %+v", res.Rows)
	}
}

func TestRunHourFillsAllTwentyFour(t *testing.T) {
	tpl, _ := BuiltinByID("sales_by_hour")
	res, _ := Run(tpl.Spec, nil, []Fact{f("2026-11-02", "13", 700, 2)}, &Window{})
	if len(res.Rows) != 24 || res.Rows[13].Measures["net_sales_minor"] != 700 || res.Rows[0].Dims["hour"] != "00" {
		t.Errorf("rows %d %+v", len(res.Rows), res.Rows[13])
	}
}

func TestRunEmptySummaryIsZeros(t *testing.T) {
	tpl, _ := BuiltinByID("sales_summary")
	res, _ := Run(tpl.Spec, nil, nil, &Window{})
	if len(res.Rows) != 1 || res.Rows[0].Measures["sales_count"] != 0 {
		t.Errorf("%+v", res.Rows)
	}
}

func TestRunTopItemsOrderLimitNamed(t *testing.T) {
	tpl, _ := BuiltinByID("top_items")
	var facts []Fact
	for i, n := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"} {
		facts = append(facts, Fact{Dims: map[string]string{"day": "2026-11-02", "item": "id-" + n}, Names: map[string]string{"item": "Item " + n},
			Measures: map[string]int64{"units_sold": int64(i + 1)}})
	}
	res, _ := Run(tpl.Spec, nil, facts, nil)
	if len(res.Rows) != 10 || !res.Truncated || res.TotalRows != 12 {
		t.Fatalf("rows %d trunc %v total %d", len(res.Rows), res.Truncated, res.TotalRows)
	}
	if r := res.Rows[0]; r.Dims["item"] != "Item l" || r.Dims["item_id"] != "id-l" || r.Measures["units_sold"] != 12 {
		t.Errorf("%+v", r)
	}
}

func TestRunHavingAndTooManyGroups(t *testing.T) {
	tpl, _ := BuiltinByID("stock_low")
	mk := func(id string, q int64) Fact {
		return Fact{Dims: map[string]string{"item": id}, Names: map[string]string{"item": id}, Measures: map[string]int64{"on_hand_milli": q}}
	}
	res, _ := Run(tpl.Spec, nil, []Fact{mk("a", 9000), mk("b", 5000), mk("c", -1000), mk("d", 0)}, nil)
	if len(res.Rows) != 3 || res.Rows[0].Dims["item"] != "c" || res.Rows[2].Dims["item"] != "b" {
		t.Errorf("low stock order: %+v", res.Rows)
	}
	var many []Fact
	for i := 0; i <= MaxGroups; i++ {
		many = append(many, Fact{Dims: map[string]string{"item": string(rune('A'+i%50)) + string(rune('a'+i/50%50)) + string(rune(0x100+i))}, Measures: map[string]int64{"on_hand_milli": 1}})
	}
	if _, err := Run(tpl.Spec, nil, many, nil); !errors.Is(err, ErrInvalidSpec) {
		t.Errorf("want too many groups, got %v", err)
	}
}

// Tester (#5368): sums saturate instead of wrapping.
func TestRunSumSaturates(t *testing.T) {
	tpl, _ := BuiltinByID("stock_value_by_category")
	mk := func(v int64) Fact {
		return Fact{Dims: map[string]string{"category": "c"}, Names: map[string]string{"category": "C"},
			Measures: map[string]int64{"on_hand_milli": 1, "retail_value_minor": v}}
	}
	res, err := Run(tpl.Spec, nil, []Fact{mk(math.MaxInt64), mk(math.MaxInt64), mk(5)}, nil)
	if err != nil || res.Rows[0].Measures["retail_value_minor"] != math.MaxInt64 {
		t.Fatalf("%+v %v", res.Rows, err)
	}
	if satAdd(math.MinInt64, -1) != math.MinInt64 || satAdd(-3, 5) != 2 {
		t.Error("satAdd")
	}
}

// The shop's "today" across the Europe/London clock changes: the date is the
// wall-clock date in the zone, whatever the UTC date or the length of the day.
func TestResolveAcrossDST(t *testing.T) {
	loc := london(t)
	utc := func(y int, m time.Month, d, h, mi int) time.Time { return time.Date(y, m, d, h, mi, 0, 0, time.UTC) }
	cases := []struct {
		name   string
		now    time.Time
		preset string
		from   string
		to     string
	}{
		// spring forward 2026-03-29 01:00 UTC (00:59 GMT -> 02:00 BST)
		{"spring: just before change", utc(2026, 3, 29, 0, 59), "today", "2026-03-29", "2026-03-29"},
		{"spring: just after change", utc(2026, 3, 29, 1, 0), "today", "2026-03-29", "2026-03-29"},
		{"spring: 23:30 UTC on the 28th is still the 28th (GMT)", utc(2026, 3, 28, 23, 30), "today", "2026-03-28", "2026-03-28"},
		{"spring: 23:30 UTC on the 29th is the 30th in BST", utc(2026, 3, 29, 23, 30), "today", "2026-03-30", "2026-03-30"},
		{"spring: yesterday across the short day", utc(2026, 3, 30, 12, 0), "yesterday", "2026-03-29", "2026-03-29"},
		{"spring: last_7_days spans the 23h day", utc(2026, 3, 30, 12, 0), "last_7_days", "2026-03-24", "2026-03-30"},
		// fall back 2026-10-25 01:00 UTC (02:00 BST -> 01:00 GMT)
		{"autumn: 23:30 UTC on 24th is 00:30 BST on the 25th", utc(2026, 10, 24, 23, 30), "today", "2026-10-25", "2026-10-25"},
		{"autumn: 23:30 UTC on the 25th is still the 25th (GMT)", utc(2026, 10, 25, 23, 30), "today", "2026-10-25", "2026-10-25"},
		{"autumn: yesterday of the long day", utc(2026, 10, 26, 0, 30), "yesterday", "2026-10-25", "2026-10-25"},
		{"autumn: this_week from Monday 19th", utc(2026, 10, 26, 0, 30), "this_week", "2026-10-26", "2026-10-26"},
		{"autumn: last_week", utc(2026, 10, 26, 0, 30), "last_week", "2026-10-19", "2026-10-25"},
	}
	for _, c := range cases {
		w, err := Resolve(c.preset, "", "", c.now, loc, false)
		if err != nil || w.From != c.from || w.To != c.to {
			t.Errorf("%s: got %+v (%v), want %s..%s", c.name, w, err, c.from, c.to)
		}
	}
	// a custom range over the whole short and long day counts calendar days
	n := utc(2026, 11, 4, 12, 0)
	w, err := Resolve("", "2026-03-28", "2026-03-30", n, loc, false)
	if err != nil || w.From != "2026-03-28" || w.To != "2026-03-30" {
		t.Errorf("custom over DST: %+v %v", w, err)
	}
}

// Weeks (Monday start) and months/years around New Year, 2026/2027 (a 53rd-week year boundary).
func TestWeeksAcrossYearEnd(t *testing.T) {
	n := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC) // a Friday
	for p, want := range map[string][2]string{
		"this_week":  {"2026-12-28", "2027-01-01"}, // fixed-date:ok injected clock, no real-clock read
		"last_week":  {"2026-12-21", "2026-12-27"}, // fixed-date:ok injected clock, no real-clock read
		"this_month": {"2027-01-01", "2027-01-01"}, // fixed-date:ok injected clock, no real-clock read
		"last_month": {"2026-12-01", "2026-12-31"}, // fixed-date:ok injected clock, no real-clock read
		"this_year":  {"2027-01-01", "2027-01-01"}, // fixed-date:ok injected clock, no real-clock read
		"last_year":  {"2026-01-01", "2026-12-31"}, // fixed-date:ok injected clock, no real-clock read
		"yesterday":  {"2026-12-31", "2026-12-31"}, // fixed-date:ok injected clock, no real-clock read
	} {
		got, err := Resolve(p, "", "", n, time.UTC, false)
		if err != nil || got.From != want[0] || got.To != want[1] {
			t.Errorf("%s: %+v %v want %v", p, got, err, want)
		}
	}
	// Sunday 2027-01-03 belongs to the week that started Monday 2026-12-28
	for day, want := range map[string]string{"2026-12-28": "2026-12-28", "2027-01-03": "2026-12-28", "2027-01-04": "2027-01-04", "2024-02-29": "2024-02-26"} { // fixed-date:ok injected clock, no real-clock read
		if g, ok := derive("week", day); !ok || g != want {
			t.Errorf("week of %s = %s (%v), want %s", day, g, ok, want)
		}
	}
	// grouped by week the engine puts the straddling days in the same group
	tpl, _ := BuiltinByID("sales_over_time")
	spec := tpl.Spec
	spec.GroupBy, spec.GroupByOptions = []string{"week"}, nil
	spec.Sort = Sort{By: "week"}
	var facts []Fact
	for _, d := range []string{"2026-12-30", "2027-01-02", "2027-01-05"} { // fixed-date:ok injected clock, no real-clock read
		facts = append(facts, Fact{Dims: map[string]string{"day": d}, Measures: map[string]int64{"net_sales_minor": 100, "sales_count": 1}})
	}
	res, err := Run(spec, nil, facts, &Window{From: "2026-12-30", To: "2027-01-05"})                                                    // fixed-date:ok injected clock, no real-clock read
	if err != nil || len(res.Rows) != 2 || res.Rows[0].Dims["week"] != "2026-12-28" || res.Rows[0].Measures["net_sales_minor"] != 200 { // fixed-date:ok injected clock, no real-clock read
		t.Fatalf("by week: %+v %v", res.Rows, err)
	}
}

// A day-gap-filled range over the DST change has one row per calendar date, no skipped or doubled day.
func TestDayGapFillAcrossDST(t *testing.T) {
	tpl, _ := BuiltinByID("sales_over_time")
	res, _ := Run(tpl.Spec, nil, nil, &Window{From: "2026-03-27", To: "2026-03-31"})
	var days []string
	for _, r := range res.Rows {
		days = append(days, r.Dims["day"])
	}
	if got := fmt.Sprint(days); got != "[2026-03-27 2026-03-28 2026-03-29 2026-03-30 2026-03-31]" {
		t.Errorf("days: %s", got)
	}
	res, _ = Run(tpl.Spec, nil, nil, &Window{From: "2026-10-23", To: "2026-10-27"})
	if len(res.Rows) != 5 {
		t.Errorf("autumn days: %d", len(res.Rows))
	}
}
