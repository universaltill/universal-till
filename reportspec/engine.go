package reportspec

import (
	"math"
	"sort"
	"strings"
	"time"
)

// Fact is one source row at the dataset's finest grain: dimension values and
// additive measures. Names holds the display name of a Named dimension.
type Fact struct {
	Dims     map[string]string
	Names    map[string]string
	Measures map[string]int64
}

// Row is one result group.
type Row struct {
	Dims     map[string]string
	Measures map[string]int64
}

// Result is the engine's answer.
type Result struct {
	Rows      []Row
	TotalRows int  // groups after filters/having, before the limit
	Truncated bool // TotalRows > len(Rows)
	GroupBy   []string
	Measures  []string
}

// ErrTooManyGroups is returned when grouping exceeds MaxGroups.
var ErrTooManyGroups = bad("too many groups; choose a shorter period, a coarser grouping or a filter")

var weekdayNames = []string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"}
var weekdayOrder = map[string]int{"monday": 1, "tuesday": 2, "wednesday": 3, "thursday": 4, "friday": 5, "saturday": 6, "sunday": 7}

func derive(kind, day string, ws WeekStart) (string, bool) {
	t, err := time.Parse(dateLayout, day)
	if err != nil {
		return "", false
	}
	switch kind {
	case "week":
		return t.AddDate(0, 0, -ws.back(t.Weekday())).Format(dateLayout), true
	case "month":
		return t.Format("2006-01"), true
	case "weekday":
		return weekdayNames[t.Weekday()], true
	}
	return "", false
}

func dimValue(ds *Dataset, d *Dim, f Fact, ws WeekStart) (string, bool) {
	if d.Derive != "" {
		return derive(d.Derive, f.Dims["day"], ws)
	}
	v, ok := f.Dims[d.Name]
	return v, ok
}

// Run folds facts into the spec's groups: filter, group, sum, derive, having,
// sort, limit. Pure and deterministic (ties break on the group key). The
// window and the facts' tenant scope are the caller's.
func Run(s Spec, groupBy []string, facts []Fact, w *Window) (Result, error) {
	limit := s.Limit
	if limit < 1 || limit > MaxRows {
		limit = MaxRows
	}
	return run(s, groupBy, facts, w, limit)
}

// RunUpTo is Run with the row limit lifted to limit (at most MaxGroups): the
// owner's export, and the comparison period, which must not be cut at the
// shown limit or a row could look new. The group cap and every other bound
// stand.
func RunUpTo(s Spec, groupBy []string, facts []Fact, w *Window, limit int) (Result, error) {
	return run(s, groupBy, facts, w, min(max(limit, 1), MaxGroups))
}

func run(s Spec, groupBy []string, facts []Fact, w *Window, limit int) (Result, error) {
	ds := DatasetByID(s.Dataset)
	if ds == nil {
		return Result{}, bad("unknown dataset")
	}
	gb := groupBy
	if gb == nil {
		gb = s.GroupBy
	}
	type acc struct {
		dims map[string]string
		sums map[string]int64
	}
	groups := map[string]*acc{}
	var ws WeekStart // Monday without a window
	if w != nil {
		ws = w.WeekStart
	}
	var order []string
	need := map[string]bool{} // base measures to sum
	for _, mn := range s.Measures {
		m := ds.measure(mn)
		if m.Num != "" {
			need[m.Num], need[m.Den] = true, true
		} else {
			need[mn] = true
		}
	}
	if s.Having != nil {
		if m := ds.measure(s.Having.Measure); m.Num != "" {
			need[m.Num], need[m.Den] = true, true
		} else {
			need[s.Having.Measure] = true
		}
	}
facts:
	for _, f := range facts {
		for _, fl := range s.Filters {
			d := ds.dim(fl.Dim)
			v, ok := dimValue(ds, d, f, ws)
			if !ok || !contains(fl.Values, v) {
				continue facts
			}
		}
		var key strings.Builder
		dims := make(map[string]string, len(gb)*2)
		for _, g := range gb {
			d := ds.dim(g)
			v, ok := dimValue(ds, d, f, ws)
			if !ok {
				continue facts
			}
			key.WriteString(v)
			key.WriteByte(0x1f)
			if d.Named {
				dims[g+"_id"] = v
				dims[g] = f.Names[g]
				if dims[g] == "" {
					dims[g] = v
				}
			} else {
				dims[g] = v
			}
		}
		k := key.String()
		a := groups[k]
		if a == nil {
			if len(groups) >= MaxGroups {
				return Result{}, ErrTooManyGroups
			}
			a = &acc{dims: dims, sums: map[string]int64{}}
			groups[k] = a
			order = append(order, k)
		}
		for n := range need {
			a.sums[n] = satAdd(a.sums[n], f.Measures[n])
		}
	}
	// day / hour gap filling for a single time grouping with no filter
	if w != nil && len(gb) == 1 && len(s.Filters) == 0 {
		switch gb[0] {
		case "hour":
			for h := 0; h < 24; h++ {
				k := hh(h) + "\x1f"
				if groups[k] == nil {
					groups[k] = &acc{dims: map[string]string{"hour": hh(h)}, sums: map[string]int64{}}
					order = append(order, k)
				}
			}
		case "day":
			f, e1 := parseDate("from", w.From)
			t, e2 := parseDate("to", w.To)
			if e1 == nil && e2 == nil {
				for d := f; !d.After(t); d = d.AddDate(0, 0, 1) {
					ds := d.Format(dateLayout)
					k := ds + "\x1f"
					if groups[k] == nil {
						groups[k] = &acc{dims: map[string]string{"day": ds}, sums: map[string]int64{}}
						order = append(order, k)
					}
				}
			}
		}
	}
	if len(gb) == 0 && len(order) == 0 {
		groups[""] = &acc{dims: map[string]string{}, sums: map[string]int64{}}
		order = append(order, "")
	}
	res := Result{GroupBy: gb, Measures: s.Measures}
	rows := make([]Row, 0, len(order))
	keys := make([]string, 0, len(order))
	value := func(a *acc, mn string) int64 {
		m := ds.measure(mn)
		if m.Num != "" {
			if den := a.sums[m.Den]; den > 0 {
				return a.sums[m.Num] / den
			}
			return 0
		}
		return a.sums[mn]
	}
	for _, k := range order {
		a := groups[k]
		if h := s.Having; h != nil {
			v := value(a, h.Measure)
			ok := map[string]bool{"lt": v < h.Value, "lte": v <= h.Value, "gt": v > h.Value, "gte": v >= h.Value}[h.Op]
			if !ok {
				continue
			}
		}
		r := Row{Dims: a.dims, Measures: make(map[string]int64, len(s.Measures))}
		for _, mn := range s.Measures {
			r.Measures[mn] = value(a, mn)
		}
		rows = append(rows, r)
		keys = append(keys, k)
	}
	idx := make([]int, len(rows))
	for i := range idx {
		idx[i] = i
	}
	by, desc := s.Sort.By, s.Sort.Desc
	sort.SliceStable(idx, func(x, y int) bool {
		i, j := idx[x], idx[y]
		if by != "" {
			if mv, isM := rows[i].Measures[by]; isM {
				if mv != rows[j].Measures[by] {
					return (mv > rows[j].Measures[by]) == desc
				}
			} else if by == "weekday" {
				// Days after the shop's first day of the week.
				after := func(day string) int { return (weekdayOrder[day] - 1 - int(ws%7) + 7) % 7 }
				a, b := after(rows[i].Dims[by]), after(rows[j].Dims[by])
				if a != b {
					return (a > b) == desc
				}
			} else if a, b := rows[i].Dims[by], rows[j].Dims[by]; a != b {
				return (a > b) == desc
			}
		}
		return keys[i] < keys[j]
	})
	res.TotalRows = len(rows)
	if limit < 1 || limit > MaxGroups {
		limit = MaxRows
	}
	for n, i := range idx {
		if n >= limit {
			res.Truncated = true
			break
		}
		res.Rows = append(res.Rows, rows[i])
	}
	if res.Rows == nil {
		res.Rows = []Row{}
	}
	return res, nil
}

// satAdd adds without wrapping: a sum that would leave int64 saturates, so a
// huge figure can never turn into a small or negative one.
func satAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	if b < 0 && a < math.MinInt64-b {
		return math.MinInt64
	}
	return a + b
}

func hh(h int) string {
	return string([]byte{byte('0' + h/10), byte('0' + h%10)})
}
