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
// reader's language, a VAT rate as a percentage; anything else as it is.
func reportLibDimValue(loc, dim, v string) string {
	switch dim {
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

func renderReportsLibraryTab(d *common.Deps, w http.ResponseWriter, r *http.Request) {
	loc := httpx.RequestLocale(r)
	entries, err := newReportLibrary(d).List(r.Context())
	if err != nil {
		common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "reports.library.error", "reports_library_list", err)
		return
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
	// ADR-0280 §3.6/§3.7: more reports from the store (for whoever may open
	// it), when the cloud last brought the shop's reports up to date, and on
	// an additional till that only its own sales are here.
	updated := ""
	if v, ok, err := d.Settings.Get(r.Context(), reportlib.KeyFeedSyncedAt); err == nil && ok {
		updated = v
	}
	httpx.RenderPartial("ui/partials/reports_tab_library.html", map[string]any{
		"Items":     items,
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

func registerReportsLibrary(mux *http.ServeMux, d *common.Deps) {
	// The packed templates are seeded once at start (ADR-0280), so a newer
	// template version in this build replaces the stored one.
	if d.Db != nil {
		if err := reportlib.SeedTemplates(context.Background(), data.NewReportDefinitionsRepo(d.Db)); err != nil {
			logging.L().Warnf("reports: seed templates: %v", err)
		}
	}
	mux.HandleFunc("GET /ui/reports/library/run", func(w http.ResponseWriter, r *http.Request) {
		if !requirePage(d, w, r, "reports") {
			return
		}
		loc := httpx.RequestLocale(r)
		id := r.URL.Query().Get("id")
		args := reportLibArgs(r)
		res, err := newReportLibrary(d).Run(r.Context(), id, args)
		switch {
		case errors.Is(err, reportlib.ErrNotFound):
			http.NotFound(w, r)
			return
		case errors.Is(err, reportlib.ErrNotRunnable):
			common.LogAndLocalizedError(w, r, http.StatusForbidden, "reports.library.not_runnable", "reports_library_run", err)
			return
		case errors.Is(err, reportlib.ErrOverBudget) || errors.Is(err, reportspec.ErrTooManyGroups):
			// Over a bound the run is refused whole, never shown in part.
			common.LogAndLocalizedError(w, r, http.StatusBadRequest, "reports.library.too_much", "reports_library_run", err)
			return
		case errors.Is(err, reportspec.ErrInvalidSpec):
			common.LogAndLocalizedError(w, r, http.StatusBadRequest, "reports.library.bad_period", "reports_library_run", err)
			return
		case err != nil:
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "reports.library.error", "reports_library_run", err)
			return
		}
		spec := res.Entry.Def.Spec
		windowed := true // stock is "now": no period to choose
		if ds := reportspec.DatasetByID(spec.Dataset); ds != nil {
			windowed = ds.Windowed()
		}
		gb := res.GroupBy
		cols := make([]string, 0, len(gb)+len(res.Measures))
		for _, g := range gb {
			cols = append(cols, reportLibLabel(loc, g))
		}
		for _, m := range res.Measures {
			cols = append(cols, reportLibLabel(loc, m))
		}
		cell := func(m string, v int64) reportLibCell {
			switch res.Kinds[m] {
			case reportspec.KindMoney:
				return reportLibCell{Money: true, Value: v, M: money.FromMinor(v)}
			case reportspec.KindQtyMilli:
				return reportLibCell{Value: v, Q: float64(v) / 1000}
			}
			return reportLibCell{Value: v, Q: float64(v)}
		}
		rows := make([]reportLibRow, 0, len(res.Rows))
		for _, row := range res.Rows {
			lr := reportLibRow{}
			for i, g := range gb {
				if i == 0 && g == "staff" {
					lr.Staff, lr.StaffID = true, row.Dims["staff_id"]
				}
				if lr.Label != "" {
					lr.Label += " · "
				}
				lr.Label += reportLibDimValue(loc, g, row.Dims[g])
			}
			for _, m := range res.Measures {
				lr.Cells = append(lr.Cells, cell(m, row.Measures[m]))
			}
			rows = append(rows, lr)
		}
		totals := make([]reportLibCell, 0, len(res.Measures))
		for _, m := range res.Measures {
			c := cell(m, res.Totals[m])
			_, known := res.Totals[m]
			c.Blank = !known
			totals = append(totals, c)
		}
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
		httpx.RenderPartial("ui/partials/reports_library_result.html", map[string]any{
			"ID":           id,
			"Title":        res.Entry.Def.Title,
			"Description":  res.Entry.Def.Description,
			"Columns":      cols,
			"Rows":         rows,
			"Totals":       totals,
			"Truncated":    res.Truncated,
			"Chips":        chips,
			"GroupOpts":    groupOpts,
			"From":         res.Window.From,
			"To":           res.Window.To,
			"Custom":       args.From != "" || args.To != "",
			"IsStaff":      spec.Dataset == "sales_staff",
			"Windowed":     windowed,
			"NobodyLines":  res.Nobody.Lines,
			"NobodyNet":    res.Nobody.Net,
			"PeriodQuery":  period.Encode(),
			"StaffGrouped": cur == "staff",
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
