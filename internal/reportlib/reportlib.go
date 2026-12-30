// Package reportlib is the till's report library (ut-docs#7947): report
// definitions are data (reportspec.Definition), stored in report_definitions,
// and run offline by the shared engine over the till's own sales.
//
// Sources (ADR-0280), each keyed "<source>:<id>" so two sources never clash:
//   - builtin: the templates packed into this build (package reports),
//     stored by Ingest/Seed; runs on the plans its file names;
//   - shop: the shop's own reports from my., over the till's authenticated
//     feed (feed.go, switched off), stored as one full set;
//   - plugin: `report` plugins' entries (runtime none), read from
//     plugin_entries on every list and never copied, so uninstall, disable,
//     rollback and revocation need no hook.
//
// Every source but builtin needs at least Local Plus (reportspec.PaidFloor).
// Nothing stored is trusted: List and Run decode, validate and gate each
// definition (shop type, plan, catalogue version, dataset) every time.
package reportlib

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/reports"
	"github.com/universaltill/universal-till/reportspec"
)

// Status is what the till can do with a listed definition.
type Status string

const (
	StatusRunnable    Status = "runnable"
	StatusNeedsUpdate Status = "needs_update" // newer catalogue, or a dataset this till cannot read yet
	StatusNeedsPlan   Status = "needs_plan"
)

// KeyShopType is the till's shop type setting (shopdetails.KeyShopType).
const KeyShopType = "shop.type"

var (
	ErrNotFound    = errors.New("report not found")
	ErrNotRunnable = errors.New("report cannot run on this till")
)

// Sources stored in report_definitions.
const (
	SourceBuiltin = "builtin"
	SourceShop    = "shop"
	// SourcePlugin is not stored: read from plugin_entries.
	SourcePlugin = "plugin"
)

// Entry is one listed definition.
type Entry struct {
	Def      reportspec.Definition
	Source   string
	Status   Status
	NeedPlan string // the plan floor when Status is StatusNeedsPlan
	// PluginID and PluginName name the report plugin (SourcePlugin only).
	PluginID, PluginName string
}

// Key is the entry's id in routes: "<source>:<id>", or for a report plugin
// "plugin:<plugin id>:<id>" (two plugins may carry the same report id).
func (e Entry) Key() string {
	if e.Source == SourcePlugin {
		return SourcePlugin + ":" + e.PluginID + ":" + e.Def.ID
	}
	return e.Source + ":" + e.Def.ID
}

// PlanFloor is the lowest plan that may run the entry.
func (e Entry) PlanFloor() string {
	if e.Source == SourceBuiltin {
		return e.Def.Plans
	}
	return reportspec.PaidFloor(e.Def.Plans)
}

// Library lists and runs the stored definitions.
type Library struct {
	Defs     *data.ReportDefinitionsRepo
	Plugins  *data.PluginRepo // report plugins; nil = none
	POS      *data.POSRepo
	Settings entitlement.Reader
	Now      func() time.Time
	Loc      *time.Location // the shop's zone ("today"); nil = time.Local
	Load     LoadOpts       // fact loaders (loaders.go); the zero value works
}

// loaders are the datasets this till can read. A definition on any other
// dataset is listed as needing a till update.
var loaders = map[string]bool{"sales_staff": true}

// Ingest validates and stores definitions from one stored source: builtin
// (each seeded, upgraded only to a higher version) or shop (defs become the
// full set). A definition that fails Validate (at this build's catalogue) is
// dropped and logged. Plugin definitions are never stored: they are read from
// plugin_entries, so uninstall, disable and revocation need no hook.
func Ingest(ctx context.Context, repo *data.ReportDefinitionsRepo, source string, defs []reportspec.Definition) error {
	if source != SourceBuiltin && source != SourceShop {
		return fmt.Errorf("reports: source %q is not stored", source)
	}
	rows := make([]data.ReportDefinition, 0, len(defs))
	for _, d := range defs {
		row, err := toRow(d, source)
		if err != nil {
			logging.L().Warnf("reports: %s definition %q dropped: %v", source, d.ID, err)
			continue
		}
		rows = append(rows, row)
	}
	if source == SourceShop {
		return repo.ReplaceShop(ctx, rows)
	}
	for _, row := range rows {
		if err := repo.Seed(ctx, row); err != nil {
			return err
		}
	}
	return nil
}

func toRow(d reportspec.Definition, source string) (data.ReportDefinition, error) {
	if err := d.Validate(); err != nil {
		return data.ReportDefinition{}, err
	}
	spec, err := reportspec.Canonical(d.Spec)
	if err != nil {
		return data.ReportDefinition{}, err
	}
	types := d.ShopTypes
	if len(types) == 0 {
		types = []string{reportspec.ShopTypeAll}
	}
	st, _ := json.Marshal(types)
	return data.ReportDefinition{ID: d.ID, Source: source, Version: d.Version, Title: d.Title, Description: d.Description,
		SpecJSON: string(spec), Plans: d.Plans, ShopTypes: string(st), CatalogueVersion: d.CatalogueVersion, Print: printJSON(d.Print)}, nil
}

// printJSON is how a definition's print list is stored.
func printJSON(p []string) string {
	if len(p) == 0 {
		return `[]`
	}
	b, _ := json.Marshal(p)
	return string(b)
}

// SeedTemplates stores this build's packed templates (idempotent). Called once
// at start; List calls it only while no built-in is stored.
func SeedTemplates(ctx context.Context, repo *data.ReportDefinitionsRepo) error {
	defs, err := reports.Templates()
	if err != nil {
		return err
	}
	return Ingest(ctx, repo, SourceBuiltin, defs)
}

// fromRow rebuilds a Definition from a stored row. ok=false: hide it.
func fromRow(r data.ReportDefinition) (reportspec.Definition, bool) {
	d := reportspec.Definition{ID: r.ID, Version: r.Version, Title: r.Title, Description: r.Description,
		Plans: r.Plans, CatalogueVersion: r.CatalogueVersion}
	if r.ShopTypes != "" && json.Unmarshal([]byte(r.ShopTypes), &d.ShopTypes) != nil {
		return d, false
	}
	if d.NeedsNewerCatalogue() {
		return d, true
	}
	s, err := reportspec.DecodeSpec([]byte(r.SpecJSON))
	if err != nil {
		logging.L().Warnf("reports: stored definition %q hidden: %v", r.ID, err)
		return d, false
	}
	d.Spec = s
	// How it prints is not trusted from the store either: a value the
	// catalogue refuses leaves the report listed and not printable.
	var print []string
	if r.Print != "" && json.Unmarshal([]byte(r.Print), &print) == nil && reportspec.ValidPrint(print, s) == nil {
		d.Print = print
	}
	if err := d.Validate(); err != nil {
		logging.L().Warnf("reports: stored definition %q hidden: %v", r.ID, err)
		return d, false
	}
	return d, true
}

func (l *Library) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

func (l *Library) loc() *time.Location {
	if l.Loc != nil {
		return l.Loc
	}
	return time.Local
}

func (l *Library) setting(ctx context.Context, key string) string {
	v, _, err := l.Settings.Get(ctx, key)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(v)
}

// List returns every definition this till offers, with what it can do with
// each. It seeds the packed templates only when none is stored yet.
func (l *Library) List(ctx context.Context) ([]Entry, error) {
	if has, err := l.Defs.HasBuiltin(ctx); err == nil && !has {
		if err := SeedTemplates(ctx, l.Defs); err != nil {
			logging.L().Warnf("reports: seed templates: %v", err)
		}
	}
	rows, err := l.Defs.List(ctx)
	if err != nil {
		return nil, err
	}
	cands := make([]Entry, 0, len(rows))
	for _, r := range rows {
		if d, ok := fromRow(r); ok {
			cands = append(cands, Entry{Def: d, Source: r.Source})
		}
	}
	cands = append(cands, l.pluginEntries(ctx)...)
	shopType := l.setting(ctx, KeyShopType)
	plan := entitlement.EffectivePlan(ctx, l.Settings, l.now())
	staffInUse := -1
	out := make([]Entry, 0, len(cands))
	for _, e := range cands {
		d := e.Def
		if !d.ForShopType(shopType) {
			continue
		}
		e.Status = StatusRunnable
		if !d.NeedsNewerCatalogue() {
			need, err := d.Spec.RequiredClasses()
			if err != nil || need.Has(reportspec.ClassCustomers) {
				continue // no customers dataset on the till (ut-docs#7947 D-D)
			}
			if d.Spec.Dataset == "sales_staff" {
				if staffInUse < 0 {
					staffInUse = 0
					if in, err := l.POS.StaffInUse(ctx); err == nil && in {
						staffInUse = 1
					}
				}
				if staffInUse == 0 {
					continue // owner 2026-12-22: only where "who did it" is in use
				}
			}
		}
		switch {
		case d.NeedsNewerCatalogue() || !HasLoader(d.Spec.Dataset):
			e.Status = StatusNeedsUpdate
		default:
			if floor := e.PlanFloor(); floor != reportspec.PlansAll && !entitlement.PlanAtLeast(plan, entitlement.Plan(floor)) {
				e.Status, e.NeedPlan = StatusNeedsPlan, floor
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// pluginEntries reads the report plugins' entries and checks each one again
// (reportspec.EntryDefinition: strict decode, id == key, Validate,
// Shareable). A failing entry is hidden and logged.
func (l *Library) pluginEntries(ctx context.Context) []Entry {
	if l.Plugins == nil {
		return nil
	}
	rows, err := l.Plugins.ListReportEntries(ctx)
	if err != nil {
		logging.L().Warnf("reports: report plugins unreadable: %v", err)
		return nil
	}
	out := make([]Entry, 0, len(rows))
	for _, r := range rows {
		d, err := reportspec.EntryDefinition(r.Key, []byte(r.ConfigJSON))
		if err != nil && !errors.Is(err, reportspec.ErrNeedsNewerCatalogue) {
			logging.L().Warnf("reports: report plugin %s entry %q hidden: %v", r.PluginID, r.Key, err)
			continue
		}
		out = append(out, Entry{Def: d, Source: SourcePlugin, PluginID: r.PluginID, PluginName: r.PluginName})
	}
	return out
}

// RunArgs are a run's choices: a period preset, or custom from/to dates
// (YYYY-MM-DD), and a group-by from the report's group_by_options.
type RunArgs struct {
	Preset, From, To, GroupBy string
}

// Result is one run.
type Result struct {
	Entry  Entry
	Window reportspec.Window
	reportspec.Result
	// Totals sums each base measure over every group (derived ratios are left out).
	Totals map[string]int64
	// Nobody is the window's lines without a staff member (sales_staff only):
	// not a row (cloud parity), shown apart.
	Nobody data.StaffSales
	Kinds  map[string]reportspec.Kind
}

// Window resolves a run's period against the report's own preset.
func (l *Library) window(ctx context.Context, d reportspec.Definition, a RunArgs) (reportspec.Window, error) {
	if ds := reportspec.DatasetByID(d.Spec.Dataset); ds != nil && !ds.Windowed() {
		return reportspec.Window{}, nil // stock is "now": no period
	}
	preset := a.Preset
	if a.From != "" || a.To != "" {
		preset = ""
	} else if preset == "" {
		preset = d.Spec.Window.Preset
	}
	return reportspec.ResolveWeek(preset, a.From, a.To, l.now(), l.loc(), false, l.weekStart(ctx))
}

// weekStart is the shop's first day of the week (ut-docs#8933); Monday when
// there are no settings to read.
func (l *Library) weekStart(ctx context.Context) reportspec.WeekStart {
	if l.Settings == nil {
		return 0
	}
	return reportspec.WeekStartOn(data.ShopWeekStart(ctx, l.Settings))
}

func (l *Library) runnable(ctx context.Context, key string) (Entry, error) {
	es, err := l.List(ctx)
	if err != nil {
		return Entry{}, err
	}
	for _, e := range es {
		if e.Key() == key {
			if e.Status != StatusRunnable {
				return e, ErrNotRunnable
			}
			return e, nil
		}
	}
	return Entry{}, ErrNotFound
}

// Run runs one definition, by its Key ("<source>:<id>"), over the till's own
// data. The gate is List's, so a definition that is not listed as runnable is
// refused here too.
func (l *Library) Run(ctx context.Context, key string, a RunArgs) (Result, error) {
	e, err := l.runnable(ctx, key)
	if err != nil {
		return Result{Entry: e}, err
	}
	d := e.Def
	spec := d.Spec
	var gb []string
	if a.GroupBy != "" && (len(spec.GroupBy) == 0 || a.GroupBy != spec.GroupBy[0]) {
		ok := false
		for _, o := range spec.GroupByOptions {
			ok = ok || o == a.GroupBy
		}
		if !ok {
			return Result{Entry: e}, fmt.Errorf("%w: group by %q is not offered", reportspec.ErrInvalidSpec, a.GroupBy)
		}
		gb = append([]string{a.GroupBy}, spec.GroupBy[min(1, len(spec.GroupBy)):]...)
		if isTimeDim(a.GroupBy) {
			spec.Sort = reportspec.Sort{By: a.GroupBy}
		}
	}
	w, err := l.window(ctx, d, a)
	if err != nil {
		return Result{Entry: e}, err
	}
	facts, nobody, err := l.factsFor(ctx, spec, gb, w)
	if err != nil {
		return Result{Entry: e}, err
	}
	res, err := reportspec.Run(spec, gb, facts, &w)
	if err != nil {
		return Result{Entry: e}, err
	}
	if res.GroupBy == nil {
		res.GroupBy = spec.GroupBy
	}
	out := Result{Entry: e, Window: w, Result: res, Nobody: nobody, Totals: map[string]int64{}, Kinds: map[string]reportspec.Kind{}}
	ds := reportspec.DatasetByID(spec.Dataset)
	for _, m := range spec.Measures {
		out.Kinds[m] = ds.MeasureKind(m)
	}
	// Totals over every group, not only the shown rows.
	all, err := reportspec.RunUpTo(spec, gb, facts, &w, reportspec.MaxGroups)
	if err == nil {
		for _, r := range all.Rows {
			for m, v := range r.Measures {
				out.Totals[m] = satAdd(out.Totals[m], v)
			}
		}
		ratioTotals(ds, out.Totals)
	}
	return out, nil
}

func isTimeDim(d string) bool { return d == "day" || d == "week" || d == "month" || d == "weekday" }

func satAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	if b < 0 && a < math.MinInt64-b {
		return math.MinInt64
	}
	return a + b
}

// facts loads a dataset's facts for w from the till's own database.
func (l *Library) facts(ctx context.Context, dataset string, w reportspec.Window) ([]reportspec.Fact, data.StaffSales, error) {
	var nobody data.StaffSales
	switch dataset {
	case "sales_staff":
		rows, err := l.POS.StaffSalesByDay(ctx, w.From, w.To)
		if err != nil {
			return nil, nobody, err
		}
		facts := make([]reportspec.Fact, 0, len(rows))
		for _, r := range rows {
			if r.StaffID == "" {
				nobody.Net = nobody.Net.Add(r.Net)
				nobody.Refunded = nobody.Refunded.Add(r.Refunded)
				nobody.Qty += r.Qty
				nobody.Lines += r.Lines
				continue
			}
			facts = append(facts, reportspec.Fact{
				Dims:  map[string]string{"day": r.Day, "staff": r.StaffID},
				Names: map[string]string{"staff": r.Name},
				Measures: map[string]int64{"net_sales_minor": r.Net.Minor(), "refunded_minor": r.Refunded.Minor(),
					"units_sold": int64(math.Round(r.Qty)), "line_count": int64(r.Lines)},
			})
		}
		if len(facts) > reportspec.MaxFacts {
			return nil, nobody, fmt.Errorf("%w: too much data; choose a shorter period", reportspec.ErrInvalidSpec)
		}
		return facts, nobody, nil
	}
	return nil, nobody, ErrNotRunnable
}

// StaffLines is the drill-down: one staff member's lines for a run's period
// (the definition's own default preset is today's). staffID "" = Nobody.
func (l *Library) StaffLines(ctx context.Context, staffID string, a RunArgs) ([]data.StaffLine, reportspec.Window, error) {
	preset := a.Preset
	if preset == "" && a.From == "" && a.To == "" {
		preset = "today"
	}
	if a.From != "" || a.To != "" {
		preset = ""
	}
	w, err := reportspec.ResolveWeek(preset, a.From, a.To, l.now(), l.loc(), false, l.weekStart(ctx))
	if err != nil {
		return nil, w, err
	}
	lines, err := l.POS.StaffLines(ctx, staffID, w.From, w.To, 500)
	return lines, w, err
}
