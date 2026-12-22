package pages

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/reportlib"
	"github.com/universaltill/universal-till/reportspec"
)

// Reports → Reports library (ut-docs#7947): report definitions are data,
// run offline over the till's own sales by the shared engine. Every route
// checks the reports permission itself (a cashier is refused, AC10).

func newReportLibrary(d *common.Deps) *reportlib.Library {
	return &reportlib.Library{
		Defs:     data.NewReportDefinitionsRepo(d.Db),
		Plugins:  data.NewPluginRepo(d.Db),
		POS:      data.NewPOSRepo(d.Db),
		Settings: d.Settings,
		Loc:      time.Local,
		Load:     reportlib.LoadOpts{SelfTill: reportLibSelfTill(d), Cache: reportLibCache},
	}
}

// reportLibCache keeps the (day, till) sales rollups between runs: a past day
// is built once, and again only when its sales change (ADR-0280 §3.5).
var reportLibCache = reportlib.NewAggregateCache()

// reportLibSelfTill is the till key of a sale that names no till, the same
// one the cloud upload uses. Empty (the library's fallback) if it cannot be
// read: a report must still run.
func reportLibSelfTill(d *common.Deps) string {
	if d.Db == nil || d.Cfg == nil {
		return ""
	}
	id, err := cloudsync.SelfTillID(context.Background(), d.Cfg, d.Db)
	if err != nil {
		logging.L().Warnf("reports library: till id: %v", err)
		return ""
	}
	return id
}

// Labels for the catalogue's names; a name without one shows as itself.
var reportLibColKeys = map[string]string{
	"staff":           "reports.library.col.staff",
	"day":             "reports.library.col.day",
	"week":            "reports.library.col.week",
	"month":           "reports.library.col.month",
	"weekday":         "reports.library.col.weekday",
	"net_sales_minor": "reports.library.col.net_sales",
	"refunded_minor":  "reports.library.col.refunded",
	"units_sold":      "reports.library.col.units",
	"line_count":      "reports.library.col.lines",
	"sales_minor":     "reports.library.col.sales_value",

	"hour":               "reports.library.col.hour",
	"till":               "reports.library.col.till",
	"item":               "reports.library.col.item",
	"category":           "reports.library.col.category",
	"payment_method":     "reports.library.col.payment_method",
	"tax_rate":           "reports.library.col.tax_rate",
	"location":           "reports.library.col.location",
	"sales_count":        "reports.library.col.sales_count",
	"avg_sale_minor":     "reports.library.col.avg_sale",
	"refund_count":       "reports.library.col.refund_count",
	"void_count":         "reports.library.col.void_count",
	"no_sale_count":      "reports.library.col.no_sale_count",
	"discount_count":     "reports.library.col.discount_count",
	"amount_minor":       "reports.library.col.amount",
	"tips_minor":         "reports.library.col.tips",
	"net_ex_vat_minor":   "reports.library.col.net_ex_vat",
	"vat_minor":          "reports.library.col.vat",
	"on_hand_milli":      "reports.library.col.on_hand",
	"retail_value_minor": "reports.library.col.retail_value",
}

var reportLibWeekdayKeys = map[string]string{
	"monday": "reports.wd_mon", "tuesday": "reports.wd_tue", "wednesday": "reports.wd_wed", "thursday": "reports.wd_thu",
	"friday": "reports.wd_fri", "saturday": "reports.wd_sat", "sunday": "reports.wd_sun",
}

// reportLibDimValue is how a row shows a dimension's value: a weekday in the
// reader's language, a VAT rate as a percentage, a day (and a week, which is
// its Monday) in the shop's date format, a month as month/year in the same
// order; anything else as it is.
func reportLibDimValue(loc, dim, v string) string {
	switch dim {
	case "day", "week":
		if t, ok := httpx.ParseStoredDate(v); ok {
			return httpx.FormatDate(t, loc)
		}
	case "month":
		if t, err := time.Parse("2006-01", v); err == nil {
			return httpx.FormatMonth(t, loc)
		}
	case "weekday":
		if k, ok := reportLibWeekdayKeys[v]; ok {
			return httpx.T(loc, k)
		}
	case "tax_rate":
		if bp, err := strconv.ParseInt(v, 10, 64); err == nil {
			return httpx.FormatPercentBPDisplay(bp, loc)
		}
	}
	return v
}

var reportLibSourceKeys = map[string]string{
	"builtin": "reports.library.source.builtin",
	"shop":    "reports.library.source.shop",
	"plugin":  "reports.library.source.plugin",
}

var reportLibPresets = []struct{ id, key string }{
	{"today", "reports.preset.today"},
	{"yesterday", "reports.preset.yesterday"},
	{"this_week", "reports.preset.this_week"},
	{"last_week", "reports.library.preset.last_week"},
	{"this_month", "reports.preset.this_month"},
	{"last_month", "reports.library.preset.last_month"},
	{"last_7_days", "reports.library.preset.last_7_days"},
	{"last_30_days", "reports.library.preset.last_30_days"},
}

var reportLibPlanKeys = map[string]string{
	"local":      "subscription.plan.local",
	"local_plus": "subscription.plan.local_plus",
	"shop":       "subscription.plan.shop",
	"pro":        "subscription.plan.pro",
	"chain":      "subscription.plan.chain",
}

func reportLibLabel(loc, name string) string {
	if k, ok := reportLibColKeys[name]; ok {
		return httpx.T(loc, k)
	}
	return name
}

type reportLibItem struct {
	ID, Title, Description, Source, Reason string
	Runnable                               bool
}

// reportLibChipList is the report list as the chips partial reads it.
// selected is the report whose chip is marked ("" = the first runnable one).
func reportLibChipList(d *common.Deps, r *http.Request, selected string, oob bool) (map[string]any, error) {
	loc := httpx.RequestLocale(r)
	entries, err := newReportLibrary(d).List(r.Context())
	if err != nil {
		return nil, err
	}
	items := make([]reportLibItem, 0, len(entries))
	first := ""
	for _, e := range entries {
		it := reportLibItem{ID: e.Key(), Title: e.Def.Title, Description: e.Def.Description,
			Source: httpx.T(loc, reportLibSourceKeys[e.Source]), Runnable: e.Status == reportlib.StatusRunnable}
		switch e.Status {
		case reportlib.StatusNeedsUpdate:
			it.Reason = httpx.T(loc, "reports.library.needs_update")
		case reportlib.StatusNeedsPlan:
			it.Reason = fmt.Sprintf(httpx.T(loc, "reports.library.needs_plan"), httpx.T(loc, reportLibPlanKeys[e.NeedPlan]))
		}
		if it.Runnable && first == "" {
			first = it.ID
		}
		items = append(items, it)
	}
	if selected == "" {
		selected = first
	}
	return map[string]any{"Items": items, "Selected": selected, "OOB": oob}, nil
}

func renderReportsLibraryTab(d *common.Deps, w http.ResponseWriter, r *http.Request) {
	chips, err := reportLibChipList(d, r, "", false)
	if err != nil {
		common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "reports.library.error", "reports_library_list", err)
		return
	}
	items, first := chips["Items"].([]reportLibItem), chips["Selected"].(string)
	// ADR-0280 §3.6/§3.7: more reports from the store (for whoever may open
	// it), when the cloud last brought the shop's reports up to date, and on
	// an additional till that only its own sales are here.
	updated := ""
	if v, ok, err := d.Settings.Get(r.Context(), reportlib.KeyFeedSyncedAt); err == nil && ok {
		updated = v
	}
	httpx.RenderPartial("ui/partials/reports_tab_library.html", map[string]any{
		"Items":     items,
		"ChipList":  chips,
		"First":     first,
		"GetMore":   canPerform(d, r, "plugin_management"),
		"UpdatedAt": updated,
		"Replica":   d.SyncPrimaryURL(r.Context()) != "",
	})(w, r)
}

type reportLibCell struct {
	Money bool
	Value int64
	M     money.Money
	Q     float64 // the number to show when not money (a quantity in thousandths is divided)
	Blank bool    // a total that cannot be given (a ratio whose parts are not shown)
}

type reportLibRow struct {
	Label   string
	StaffID string
	Staff   bool
	Cells   []reportLibCell
}

func reportLibArgs(r *http.Request) reportlib.RunArgs {
	q := r.URL.Query()
	return reportlib.RunArgs{Preset: q.Get("preset"), From: q.Get("from"), To: q.Get("to"), GroupBy: q.Get("group_by")}
}

// runReportLib runs the report the request names and answers the request
// itself when it cannot (ok=false): unknown, not runnable here, over a bound,
// or a bad period. One place, so the screen, the receipt and the A4 page
// refuse the same things.
func runReportLib(d *common.Deps, w http.ResponseWriter, r *http.Request) (res reportlib.Result, id string, args reportlib.RunArgs, ok bool) {
	id = r.URL.Query().Get("id")
	args = reportLibArgs(r)
	res, err := newReportLibrary(d).Run(r.Context(), id, args)
	switch {
	case errors.Is(err, reportlib.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, reportlib.ErrNotRunnable):
		common.LogAndLocalizedError(w, r, http.StatusForbidden, "reports.library.not_runnable", "reports_library_run", err)
	case errors.Is(err, reportlib.ErrOverBudget) || errors.Is(err, reportspec.ErrTooManyGroups):
		// Over a bound the run is refused whole, never shown in part.
		common.LogAndLocalizedError(w, r, http.StatusBadRequest, "reports.library.too_much", "reports_library_run", err)
	case errors.Is(err, reportspec.ErrInvalidSpec):
		common.LogAndLocalizedError(w, r, http.StatusBadRequest, "reports.library.bad_period", "reports_library_run", err)
	case err != nil:
		common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "reports.library.error", "reports_library_run", err)
	default:
		return res, id, args, true
	}
	return res, id, args, false
}

// reportLibView is one run as a table in words: what the screen, the receipt
// and the A4 page all show.
type reportLibView struct {
	ID, Title, Description string
	Columns                []string // the group columns, then one per measure
	GroupCols              int      // how many of Columns are group columns
	Rows                   []reportLibRow
	Totals                 []reportLibCell
	Truncated              bool
	Windowed               bool // false: stock is "now", no period
	From, To               string
	IsStaff                bool
	Nobody                 data.StaffSales
}

// reportLibViewOf turns a run into its table. latin: dates with Latin digits
// (the receipt printer's text mode).
func reportLibViewOf(loc, id string, res reportlib.Result, latin bool) reportLibView {
	spec := res.Entry.Def.Spec
	v := reportLibView{ID: id, Title: res.Entry.Def.Title, Description: res.Entry.Def.Description, Truncated: res.Truncated,
		Windowed: true, From: res.Window.From, To: res.Window.To, IsStaff: spec.Dataset == "sales_staff", Nobody: res.Nobody}
	if ds := reportspec.DatasetByID(spec.Dataset); ds != nil {
		v.Windowed = ds.Windowed()
	}
	gb := res.GroupBy
	v.GroupCols = len(gb)
	for _, g := range gb {
		v.Columns = append(v.Columns, reportLibLabel(loc, g))
	}
	for _, m := range res.Measures {
		v.Columns = append(v.Columns, reportLibLabel(loc, m))
	}
	cell := func(m string, x int64) reportLibCell {
		switch res.Kinds[m] {
		case reportspec.KindMoney:
			return reportLibCell{Money: true, Value: x, M: money.FromMinor(x)}
		case reportspec.KindQtyMilli:
			return reportLibCell{Value: x, Q: float64(x) / 1000}
		}
		return reportLibCell{Value: x, Q: float64(x)}
	}
	dimValue := reportLibDimValue
	if latin {
		dimValue = reportLibDimValueLatin
	}
	v.Rows = make([]reportLibRow, 0, len(res.Rows))
	for _, row := range res.Rows {
		lr := reportLibRow{}
		for i, g := range gb {
			if i == 0 && g == "staff" {
				lr.Staff, lr.StaffID = true, row.Dims["staff_id"]
			}
			if lr.Label != "" {
				lr.Label += " · "
			}
			lr.Label += dimValue(loc, g, row.Dims[g])
		}
		for _, m := range res.Measures {
			lr.Cells = append(lr.Cells, cell(m, row.Measures[m]))
		}
		v.Rows = append(v.Rows, lr)
	}
	v.Totals = make([]reportLibCell, 0, len(res.Measures))
	for _, m := range res.Measures {
		c := cell(m, res.Totals[m])
		_, known := res.Totals[m]
		c.Blank = !known
		v.Totals = append(v.Totals, c)
	}
	return v
}

// reportLibDimValueLatin is reportLibDimValue for the receipt printer: dates
// keep Latin digits (ESC/POS text mode, as on the Z report).
func reportLibDimValueLatin(loc, dim, v string) string {
	switch dim {
	case "day", "week":
		if t, ok := httpx.ParseStoredDate(v); ok {
			return httpx.FormatDateLatin(t, loc)
		}
		return v
	case "month":
		return v
	}
	return reportLibDimValue(loc, dim, v)
}

func registerReportsLibrary(mux *http.ServeMux, d *common.Deps) {
	// The packed templates are seeded once at start (ADR-0280), so a newer
	// template version in this build replaces the stored one.
	if d.Db != nil {
		if err := reportlib.SeedTemplates(context.Background(), data.NewReportDefinitionsRepo(d.Db)); err != nil {
			logging.L().Warnf("reports: seed templates: %v", err)
		}
	}
	registerReportsLibraryPrint(mux, d)
	mux.HandleFunc("GET /ui/reports/library/run", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "reports") {
			return
		}
		loc := httpx.RequestLocale(r)
		res, id, args, ok := runReportLib(d, w, r)
		if !ok {
			return
		}
		v := reportLibViewOf(loc, id, res, false)
		spec := res.Entry.Def.Spec
		gb := res.GroupBy
		type chip struct {
			Label, Query string
			Active       bool
		}
		base := url.Values{"id": {id}}
		if args.GroupBy != "" {
			base.Set("group_by", args.GroupBy)
		}
		activePreset := args.Preset
		if activePreset == "" && args.From == "" {
			activePreset = spec.Window.Preset
		}
		chips := make([]chip, 0, len(reportLibPresets))
		for _, p := range reportLibPresets {
			q := url.Values{}
			for k, v := range base {
				q[k] = v
			}
			q.Set("preset", p.id)
			chips = append(chips, chip{Label: httpx.T(loc, p.key), Query: q.Encode(), Active: p.id == activePreset})
		}
		type opt struct {
			Value, Label string
			Selected     bool
		}
		var groupOpts []opt
		cur := ""
		if len(gb) > 0 {
			cur = gb[0]
		}
		for _, o := range spec.GroupByOptions {
			groupOpts = append(groupOpts, opt{Value: o, Label: reportLibLabel(loc, o), Selected: o == cur})
		}
		period := url.Values{}
		if args.From != "" || args.To != "" {
			period.Set("from", res.Window.From)
			period.Set("to", res.Window.To)
		} else {
			period.Set("preset", activePreset)
		}
		// The report list again, with this report marked as the chosen one.
		// A failure here only leaves the mark where it was.
		chipList, err := reportLibChipList(d, r, id, true)
		if err != nil {
			logging.L().Warnf("reports library: list for the chosen chip: %v", err)
			chipList = nil
		}
		// What a Print button reprints: this report, this period, this grouping.
		printQ := url.Values{"id": {id}}
		for k, vals := range period {
			printQ[k] = vals
		}
		if args.GroupBy != "" {
			printQ.Set("group_by", args.GroupBy)
		}
		httpx.RenderPartial("ui/partials/reports_library_result.html", map[string]any{
			"ChipList":     chipList,
			"ID":           id,
			"Title":        v.Title,
			"Description":  v.Description,
			"Columns":      v.Columns,
			"Rows":         v.Rows,
			"Totals":       v.Totals,
			"Truncated":    v.Truncated,
			"Chips":        chips,
			"GroupOpts":    groupOpts,
			"From":         v.From,
			"To":           v.To,
			"Custom":       args.From != "" || args.To != "",
			"IsStaff":      v.IsStaff,
			"Windowed":     v.Windowed,
			"NobodyLines":  v.Nobody.Lines,
			"NobodyNet":    v.Nobody.Net,
			"PeriodQuery":  period.Encode(),
			"StaffGrouped": cur == "staff",
			"PrintReceipt": res.Entry.Def.Prints(reportspec.PrintReceipt),
			"PrintA4":      res.Entry.Def.Prints(reportspec.PrintA4),
			"PrintQuery":   printQ.Encode(),
			"PrintA4URL":   "/reports/library/print?" + printQ.Encode(),
		})(w, r)
	})

	mux.HandleFunc("GET /ui/reports/library/staff-lines", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "reports") {
			return
		}
		lines, win, err := newReportLibrary(d).StaffLines(r.Context(), r.URL.Query().Get("staff"), reportLibArgs(r))
		if errors.Is(err, reportspec.ErrInvalidSpec) {
			common.LogAndLocalizedError(w, r, http.StatusBadRequest, "reports.library.bad_period", "reports_library_lines", err)
			return
		}
		if err != nil {
			logging.L().Warnf("reports library: staff lines: %v", err)
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "reports.library.error", "reports_library_lines", err)
			return
		}
		httpx.RenderPartial("ui/partials/reports_library_lines.html", map[string]any{
			"Lines": lines,
			"From":  win.From,
			"To":    win.To,
			"Max":   len(lines) >= 500,
		})(w, r)
	})
}
