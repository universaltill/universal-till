package reportspec

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Bounds on what one report may cost (checked by Validate and the engine).
const (
	MaxMeasures      = 8
	MaxGroupBy       = 2
	MaxFilters       = 3
	MaxFilterValues  = 20
	MaxFilterValue   = 64
	MaxRows          = 200
	MaxGroups        = 2000 // distinct groups before sort/limit
	MaxWindowDays    = 366
	MaxFacts         = 250_000
	MaxIDRunes       = 64
	MaxTitleRunes    = 80
	MaxDescRunes     = 300
	MaxSpecJSONBytes = 4 << 10
)

// ErrInvalidSpec wraps every Validate refusal (the text is safe to show a model).
var ErrInvalidSpec = errors.New("invalid report")

func bad(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidSpec, fmt.Sprintf(format, a...))
}

// Filter keeps facts whose dimension is one of Values.
type Filter struct {
	Dim    string   `json:"dim"`
	Values []string `json:"values"`
}

// Having keeps groups whose summed measure compares true to Value.
type Having struct {
	Measure string `json:"measure"`
	Op      string `json:"op"` // lt | lte | gt | gte
	Value   int64  `json:"value"`
}

// Sort orders the groups; By is a group dimension or a measure.
type Sort struct {
	By   string `json:"by"`
	Desc bool   `json:"desc"`
}

// WindowSpec is the date window: a preset resolved in the shop's calendar at
// run time. (A saved template never stores absolute dates unless the owner
// asked for a fixed period; custom dates are a run argument.)
type WindowSpec struct {
	Preset string `json:"preset"`
}

// Spec is a declarative report. It carries no SQL and no expression beyond
// the catalogue's one whitelisted ratio.
type Spec struct {
	Dataset  string     `json:"dataset"`
	Measures []string   `json:"measures"`
	GroupBy  []string   `json:"group_by"`
	Filters  []Filter   `json:"filters,omitempty"`
	Having   *Having    `json:"having,omitempty"`
	Window   WindowSpec `json:"window"`
	Sort     Sort       `json:"sort"`
	Limit    int        `json:"limit"`
	Chart    string     `json:"chart"` // none | table | bar | line | pie (a hint only)
	// GroupByOptions: dimensions a caller may swap the first group-by for
	// at run time (each must be valid for the dataset).
	GroupByOptions []string `json:"group_by_options,omitempty"`
}

var charts = map[string]bool{"none": true, "table": true, "bar": true, "line": true, "pie": true}
var havingOps = map[string]bool{"lt": true, "lte": true, "gt": true, "gte": true}

// Validate checks s against the catalogue and every bound. It is the single
// gate for built-in, AI-authored and shared specs alike.
func (s Spec) Validate() error {
	ds := DatasetByID(s.Dataset)
	if ds == nil {
		return bad("unknown dataset")
	}
	if len(s.Measures) < 1 || len(s.Measures) > MaxMeasures {
		return bad("measures: 1 to %d", MaxMeasures)
	}
	if len(s.GroupBy) > MaxGroupBy {
		return bad("group_by: at most %d", MaxGroupBy)
	}
	seen := map[string]bool{}
	for _, g := range s.GroupBy {
		if ds.dim(g) == nil || seen[g] {
			return bad("group_by: %q is not a dimension of %s (or repeated)", short(g), ds.ID)
		}
		seen[g] = true
	}
	seenM := map[string]bool{}
	for _, m := range s.Measures {
		def := ds.measure(m)
		if def == nil || seenM[m] {
			return bad("measures: %q is not a measure of %s (or repeated)", short(m), ds.ID)
		}
		seenM[m] = true
		for _, nw := range def.NotWith {
			if seen[nw] {
				return bad("measure %s cannot be grouped by %s", m, nw)
			}
		}
	}
	for _, o := range s.GroupByOptions {
		if ds.dim(o) == nil {
			return bad("group_by_options: %q unknown", short(o))
		}
		for _, m := range s.Measures {
			if contains(ds.measure(m).NotWith, o) {
				return bad("measure %s cannot be grouped by %s", m, o)
			}
		}
	}
	if len(s.Filters) > MaxFilters {
		return bad("filters: at most %d", MaxFilters)
	}
	fseen := map[string]bool{}
	for _, f := range s.Filters {
		if !contains(ds.Filterable, f.Dim) || fseen[f.Dim] {
			return bad("filters: %q is not filterable on %s (or repeated)", short(f.Dim), ds.ID)
		}
		fseen[f.Dim] = true
		if len(f.Values) < 1 || len(f.Values) > MaxFilterValues {
			return bad("filters: 1 to %d values", MaxFilterValues)
		}
		for _, v := range f.Values {
			if v == "" || utf8.RuneCountInString(v) > MaxFilterValue || !utf8.ValidString(v) {
				return bad("filters: a value is empty or longer than %d characters", MaxFilterValue)
			}
		}
	}
	if h := s.Having; h != nil {
		if !seenM[h.Measure] || !havingOps[h.Op] {
			return bad("having: needs one of the report's measures and op lt, lte, gt or gte")
		}
	}
	if ds.Windowed() {
		if !PresetValid(s.Window.Preset) {
			return bad("window.preset: unknown")
		}
	} else if s.Window.Preset != "" {
		return bad("%s has no date window", ds.ID)
	}
	if s.Sort.By != "" && !seen[s.Sort.By] && !seenM[s.Sort.By] {
		return bad("sort.by: must be a group_by dimension or a measure of the report")
	}
	if s.Limit < 1 || s.Limit > MaxRows {
		return bad("limit: 1 to %d", MaxRows)
	}
	if !charts[s.Chart] {
		return bad("chart: none, table, bar, line or pie")
	}
	return nil
}

// RequiredClasses is every data class the spec reads or shows: the dataset's,
// each measure's, each group-by and filter dimension's. Computed, never
// declared, so a template cannot understate it.
func (s Spec) RequiredClasses() (ClassSet, error) {
	ds := DatasetByID(s.Dataset)
	if ds == nil {
		return nil, bad("unknown dataset")
	}
	m := map[Class]bool{ds.Class: true}
	for _, n := range s.Measures {
		if d := ds.measure(n); d != nil {
			m[d.Class] = true
		}
	}
	dims := append(append([]string(nil), s.GroupBy...), s.GroupByOptions...)
	for _, f := range s.Filters {
		dims = append(dims, f.Dim)
	}
	for _, n := range dims {
		if d := ds.dim(n); d != nil {
			m[d.Class] = true
		}
	}
	return NewClassSet(sortedClasses(m)...), nil
}

// ID rules for template ids.
func ValidID(id string) bool {
	if id == "" || len(id) > MaxIDRunes {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func short(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) > 24 {
		return string([]rune(s)[:24]) + "..."
	}
	return s
}
