package reportlib

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/reportspec"
)

// Local fact sources (ADR-0280 §3.5): one loader per catalogue dataset, all
// over the till's own database, never the network (ADR-0003).
//
//   - sales_staff: the sale lines themselves (Library.facts, reportlib.go);
//   - sales, sales_items, sales_payments, sales_vat: the (day, till) rollups
//     the cloud upload is built from (rollup_facts.go), cached per day;
//   - stock: on hand now, from the stock tables.
//
// A run reads everything it needs or nothing: past the fact budget or the
// time budget it is refused with ErrOverBudget, never answered in part.

func init() {
	for _, ds := range []string{"sales", "sales_items", "sales_payments", "sales_vat", "stock"} {
		loaders[ds] = true
	}
}

// HasLoader reports whether this till can read dataset. A definition on a
// dataset without one is listed as needing a till update.
func HasLoader(dataset string) bool { return loaders[dataset] }

// ErrOverBudget refuses a run that would read more than one report may: the
// period holds too many facts, or reading them took too long. It wraps
// reportspec.ErrInvalidSpec: the answer is a shorter period or a filter.
var ErrOverBudget = fmt.Errorf("%w: too much data for one report; choose a shorter period", reportspec.ErrInvalidSpec)

// DefaultBudget is how long one run may spend reading facts.
const DefaultBudget = 5 * time.Second

// SelfTillFallback keys sales that name no till when LoadOpts.SelfTill is not
// set (tests; the till always sets it).
const SelfTillFallback = "this-till"

// LoadOpts tunes the fact loaders. The zero value works.
type LoadOpts struct {
	// SelfTill is the till key of a sale that carries neither a till nor a
	// register: this till's own id, as in the cloud upload.
	SelfTill string
	// Cache keeps (day, till) rollups between runs; nil builds them each time.
	Cache *AggregateCache
	// Budget is the time one run may spend reading facts (0 = DefaultBudget).
	Budget time.Duration
	// MaxFacts caps the facts of one run (0 = reportspec.MaxFacts).
	MaxFacts int
}

func (o LoadOpts) maxFacts() int {
	if o.MaxFacts > 0 {
		return o.MaxFacts
	}
	return reportspec.MaxFacts
}

func (o LoadOpts) selfTill() string {
	if o.SelfTill != "" {
		return o.SelfTill
	}
	return SelfTillFallback
}

// AggregateCache holds built rollups in memory, one per (day, till, part),
// each beside the fingerprint of the source rows it was built from
// (data.POSRepo.SalesAggregateFingerprints). A past day is built once; a late
// sale, a refund or a void moves the day's fingerprint and the day is built
// again. Safe for concurrent use.
type AggregateCache struct {
	mu     sync.Mutex
	m      map[aggKey]aggEntry
	builds int
}

type aggKey struct {
	day, till string
	vat       bool
}

type aggEntry struct {
	fp string
	r  Rollup
}

// maxCachedRollups bounds the cache (a year of days for a handful of tills);
// past it the cache starts again.
const maxCachedRollups = 4096

// NewAggregateCache returns an empty cache.
func NewAggregateCache() *AggregateCache { return &AggregateCache{m: map[aggKey]aggEntry{}} }

// Builds is how many rollups were built (not served from the cache).
func (c *AggregateCache) Builds() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.builds
}

func (c *AggregateCache) get(k aggKey, fp string) (Rollup, bool) {
	if c == nil {
		return Rollup{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[k]
	return e.r, ok && e.fp == fp
}

func (c *AggregateCache) put(k aggKey, fp string, r Rollup) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.m[k]; !ok && len(c.m) >= maxCachedRollups {
		c.m = map[aggKey]aggEntry{}
	}
	c.m[k] = aggEntry{fp: fp, r: r}
	c.builds++
}

// uses lists the dimensions a run groups or filters by.
func uses(spec reportspec.Spec, groupBy []string) map[string]bool {
	u := map[string]bool{}
	for _, g := range spec.GroupBy {
		u[g] = true
	}
	for _, g := range groupBy {
		u[g] = true
	}
	for _, f := range spec.Filters {
		u[f.Dim] = true
	}
	return u
}

// factsFor loads every fact a run of spec needs (groupBy is the run's own
// group-by when it replaces the spec's), within the budget. It returns all of
// them or an error: ErrOverBudget when a bound was passed.
func (l *Library) factsFor(ctx context.Context, spec reportspec.Spec, groupBy []string, w reportspec.Window) ([]reportspec.Fact, data.StaffSales, error) {
	budget := l.Load.Budget
	if budget <= 0 {
		budget = DefaultBudget
	}
	bctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	facts, nobody, err := l.load(bctx, spec, groupBy, w)
	if err != nil {
		// Out of time, and not because the caller went away.
		if errors.Is(bctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			err = ErrOverBudget
		}
		return nil, data.StaffSales{}, err
	}
	if len(facts) > l.Load.maxFacts() {
		return nil, data.StaffSales{}, ErrOverBudget
	}
	return facts, nobody, nil
}

func (l *Library) load(ctx context.Context, spec reportspec.Spec, groupBy []string, w reportspec.Window) ([]reportspec.Fact, data.StaffSales, error) {
	var nobody data.StaffSales
	max := l.Load.maxFacts()
	switch spec.Dataset {
	case "sales_staff":
		return l.facts(ctx, spec.Dataset, w)
	case "stock":
		rows, more, err := l.POS.StockFacts(ctx, max)
		if err != nil {
			return nil, nobody, err
		}
		if more {
			return nil, nobody, ErrOverBudget
		}
		facts := make([]reportspec.Fact, 0, len(rows))
		for _, s := range rows {
			catID, catName := s.CategoryID, s.CategoryName
			if catID == "" || catName == "" {
				catID, catName = Uncategorised, Uncategorised
			}
			facts = append(facts, reportspec.Fact{
				Dims:     map[string]string{"item": s.ItemID, "category": catID, "location": s.LocationID},
				Names:    map[string]string{"item": s.ItemName, "category": catName},
				Measures: map[string]int64{"on_hand_milli": s.OnHandMilli, "retail_value_minor": s.RetailValue.Minor()}})
		}
		return facts, nobody, nil
	case "sales", "sales_items", "sales_payments", "sales_vat":
		u := uses(spec, groupBy)
		var items ItemIndex
		if spec.Dataset == "sales_items" && (u["item"] || u["category"]) {
			idx, more, err := l.POS.ReportItemIndex(ctx, max)
			if err != nil {
				return nil, nobody, err
			}
			if more {
				return nil, nobody, ErrOverBudget
			}
			items = idx
		}
		self := l.Load.selfTill()
		// Fingerprints are read before the builds: a row landing in between
		// leaves an older fingerprint beside newer figures, which costs one
		// more build next run; the reverse could pin stale figures.
		sources, err := l.POS.SalesAggregateFingerprints(ctx, w.From, w.To, self)
		if err != nil {
			return nil, nobody, err
		}
		vat := spec.Dataset == "sales_vat"
		// The local date salts the fingerprint, so every cached day is built
		// again once a day: what the source fingerprint misses is stale for a
		// day at most (the upload's rule).
		salt := l.now().In(l.loc()).Format("2006-01-02") + "|" + self + "|"
		var facts []reportspec.Fact
		for _, src := range sources {
			if err := ctx.Err(); err != nil {
				return nil, nobody, err
			}
			k, fp := aggKey{day: src.BusinessDate, till: src.TillID, vat: vat}, salt+src.Fingerprint
			r, ok := l.Load.Cache.get(k, fp)
			if !ok {
				if r, err = buildRollupPart(ctx, l.POS, src.SalesAggregateKey, self, vat); err != nil {
					return nil, nobody, err
				}
				l.Load.Cache.put(k, fp, r)
			}
			facts = append(facts, RollupFacts(spec.Dataset, u, r, items)...)
			if len(facts) > max {
				return nil, nobody, ErrOverBudget
			}
		}
		return facts, nobody, nil
	}
	return nil, nobody, ErrNotRunnable
}

// ratioTotals fixes the total of every derived measure (a ratio such as the
// average sale): it is the ratio of the two totals, never the sum of each
// row's ratio. When the two parts are not both among the report's measures the
// total is unknown and is removed, so the page leaves it empty.
func ratioTotals(ds *reportspec.Dataset, totals map[string]int64) {
	if ds == nil {
		return
	}
	for _, m := range ds.Measures {
		if m.Num == "" {
			continue
		}
		if _, shown := totals[m.Name]; !shown {
			continue
		}
		num, okN := totals[m.Num]
		den, okD := totals[m.Den]
		switch {
		case !okN || !okD:
			delete(totals, m.Name)
		case den > 0:
			totals[m.Name] = num / den
		default:
			totals[m.Name] = 0
		}
	}
}
