package reportspec

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// ut-docs#8933: the first day of the week is a shop's choice.

func TestWeekStartOn_ZeroIsMonday(t *testing.T) {
	var zero WeekStart
	if got := WeekStartOn(time.Monday); got != zero {
		t.Fatalf("WeekStartOn(Monday) = %d, want the zero value", got)
	}
	for d, want := range map[time.Weekday]WeekStart{
		time.Tuesday: 1, time.Wednesday: 2, time.Thursday: 3,
		time.Friday: 4, time.Saturday: 5, time.Sunday: 6,
	} {
		if got := WeekStartOn(d); got != want {
			t.Errorf("WeekStartOn(%s) = %d, want %d", d, got, want)
		}
	}
}

func TestResolveWeek_ThisAndLastWeek(t *testing.T) {
	cases := []struct {
		name     string
		start    time.Weekday
		today    string
		thisFrom string
		lastFrom string
		lastTo   string
	}{
		// 2026-07-13 is a Monday.
		{"monday, first day", time.Monday, "2026-07-13", "2026-07-13", "2026-07-06", "2026-07-12"},      // fixed-date:ok injected clock, no real-clock read
		{"monday, middle day", time.Monday, "2026-07-15", "2026-07-13", "2026-07-06", "2026-07-12"},     // fixed-date:ok injected clock, no real-clock read
		{"monday, last day", time.Monday, "2026-07-19", "2026-07-13", "2026-07-06", "2026-07-12"},       // fixed-date:ok injected clock, no real-clock read
		{"sunday, first day", time.Sunday, "2026-07-12", "2026-07-12", "2026-07-05", "2026-07-11"},      // fixed-date:ok injected clock, no real-clock read
		{"sunday, middle day", time.Sunday, "2026-07-15", "2026-07-12", "2026-07-05", "2026-07-11"},     // fixed-date:ok injected clock, no real-clock read
		{"sunday, last day", time.Sunday, "2026-07-18", "2026-07-12", "2026-07-05", "2026-07-11"},       // fixed-date:ok injected clock, no real-clock read
		{"saturday, first day", time.Saturday, "2026-07-11", "2026-07-11", "2026-07-04", "2026-07-10"},  // fixed-date:ok injected clock, no real-clock read
		{"saturday, middle day", time.Saturday, "2026-07-15", "2026-07-11", "2026-07-04", "2026-07-10"}, // fixed-date:ok injected clock, no real-clock read
		{"saturday, last day", time.Saturday, "2026-07-17", "2026-07-11", "2026-07-04", "2026-07-10"},   // fixed-date:ok injected clock, no real-clock read
	}
	for _, c := range cases {
		now, err := time.Parse(dateLayout, c.today)
		if err != nil {
			t.Fatal(err)
		}
		now = now.Add(12 * time.Hour)
		ws := WeekStartOn(c.start)
		w, err := ResolveWeek("this_week", "", "", now, time.UTC, false, ws)
		if err != nil || w.From != c.thisFrom || w.To != c.today || w.WeekStart != ws {
			t.Errorf("%s this_week: %+v (%v), want %s..%s", c.name, w, err, c.thisFrom, c.today)
		}
		w, err = ResolveWeek("last_week", "", "", now, time.UTC, false, ws)
		if err != nil || w.From != c.lastFrom || w.To != c.lastTo || w.WeekStart != ws {
			t.Errorf("%s last_week: %+v (%v), want %s..%s", c.name, w, err, c.lastFrom, c.lastTo)
		}
		// A custom range keeps its own dates but carries the week start, so
		// grouping by week follows the shop.
		w, err = ResolveWeek("", "2026-07-01", "2026-07-02", now, time.UTC, false, ws)         // fixed-date:ok injected clock, no real-clock read
		if err != nil || w.From != "2026-07-01" || w.To != "2026-07-02" || w.WeekStart != ws { // fixed-date:ok injected clock, no real-clock read
			t.Errorf("%s custom: %+v (%v)", c.name, w, err)
		}
	}
}

// Resolve is what ut-cloud calls: it must stay Monday for every preset, which
// for a UK shop is exactly what it did before week starts existed.
func TestResolve_EqualsResolveWeekMonday(t *testing.T) {
	start := time.Date(2026, 7, 6, 12, 0, 0, 0, time.UTC) // fixed-date:ok injected clock, no real-clock read
	for offset := 0; offset < 400; offset++ {
		now := start.AddDate(0, 0, offset)
		// The Monday arithmetic as it was before this change.
		today := dayOf(now)
		oldMonday := today.AddDate(0, 0, -((int(today.Weekday()) + 6) % 7))
		for _, p := range Presets() {
			a, errA := Resolve(p, "", "", now, time.UTC, false)
			b, errB := ResolveWeek(p, "", "", now, time.UTC, false, WeekStartOn(time.Monday))
			if errA != nil || errB != nil || a != b {
				t.Fatalf("%s at %s: %+v (%v) != %+v (%v)", p, now, a, errA, b, errB)
			}
			var from, to string
			switch p {
			case "this_week":
				from, to = oldMonday.Format(dateLayout), today.Format(dateLayout)
			case "last_week":
				from, to = oldMonday.AddDate(0, 0, -7).Format(dateLayout), oldMonday.AddDate(0, 0, -1).Format(dateLayout)
			default:
				continue
			}
			if a.From != from || a.To != to {
				t.Fatalf("%s at %s: %s..%s, want the old %s..%s", p, now, a.From, a.To, from, to)
			}
		}
	}
}

func weekFacts(days ...string) []Fact {
	var out []Fact
	for _, d := range days {
		out = append(out, Fact{Dims: map[string]string{"day": d}, Measures: map[string]int64{"net_sales_minor": 100, "sales_count": 1}})
	}
	return out
}

func TestRun_GroupByWeekUsesWindowWeekStart(t *testing.T) {
	tpl, _ := BuiltinByID("sales_over_time")
	spec := tpl.Spec
	spec.GroupBy, spec.GroupByOptions = []string{"week"}, nil
	spec.Sort = Sort{By: "week"}
	// Saturday, Sunday, Monday.
	facts := weekFacts("2026-07-11", "2026-07-12", "2026-07-13") // fixed-date:ok injected clock, no real-clock read
	keys := func(w *Window) []string {
		t.Helper()
		res, err := Run(spec, nil, facts, w)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range res.Rows {
			out = append(out, r.Dims["week"])
		}
		up, err := RunUpTo(spec, nil, facts, w, MaxGroups)
		if err != nil || len(up.Rows) != len(out) {
			t.Fatalf("RunUpTo: %+v %v", up.Rows, err)
		}
		return out
	}
	monday := []string{"2026-07-06", "2026-07-13"} // fixed-date:ok injected clock, no real-clock read
	for name, c := range map[string]struct {
		w    *Window
		want []string
	}{
		"no window":  {nil, monday},
		"zero value": {&Window{}, monday},
		"sunday":     {&Window{WeekStart: WeekStartOn(time.Sunday)}, []string{"2026-07-05", "2026-07-12"}}, // fixed-date:ok injected clock, no real-clock read
		"saturday":   {&Window{WeekStart: WeekStartOn(time.Saturday)}, []string{"2026-07-11"}},             // fixed-date:ok injected clock, no real-clock read
	} {
		if got := keys(c.w); strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("%s: weeks = %v, want %v", name, got, c.want)
		}
	}
}

func TestRun_WeekdaySortStartsOnWeekStart(t *testing.T) {
	tpl, _ := BuiltinByID("sales_over_time")
	spec := tpl.Spec
	spec.GroupBy, spec.GroupByOptions = []string{"weekday"}, nil
	// One sale on every day of one week.
	var days []string
	first := time.Date(2026, 7, 13, 0, 0, 0, 0, time.UTC) // fixed-date:ok injected clock, no real-clock read
	for i := 0; i < 7; i++ {
		days = append(days, first.AddDate(0, 0, i).Format(dateLayout))
	}
	facts := weekFacts(days...)
	for start, want := range map[time.Weekday]string{
		time.Monday:   "monday,tuesday,wednesday,thursday,friday,saturday,sunday",
		time.Sunday:   "sunday,monday,tuesday,wednesday,thursday,friday,saturday",
		time.Saturday: "saturday,sunday,monday,tuesday,wednesday,thursday,friday",
	} {
		for _, desc := range []bool{false, true} {
			spec.Sort = Sort{By: "weekday", Desc: desc}
			res, err := Run(spec, nil, facts, &Window{WeekStart: WeekStartOn(start)})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range res.Rows {
				got = append(got, r.Dims["weekday"])
			}
			exp := strings.Split(want, ",")
			if desc {
				slices.Reverse(exp)
			}
			if strings.Join(got, ",") != strings.Join(exp, ",") {
				t.Errorf("%s desc=%v: %v, want %v", start, desc, got, exp)
			}
		}
	}
}

// A Monday shop's week keys are what they were before week starts existed.
func TestDeriveWeek_MondayMatchesOldArithmetic(t *testing.T) {
	start := time.Date(2023, 12, 25, 0, 0, 0, 0, time.UTC)
	for offset := 0; offset < 800; offset++ {
		d := start.AddDate(0, 0, offset)
		old := d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7)).Format(dateLayout)
		if got, ok := derive("week", d.Format(dateLayout), WeekStartOn(time.Monday)); !ok || got != old {
			t.Fatalf("week of %s = %s (%v), want %s", d.Format(dateLayout), got, ok, old)
		}
	}
}
