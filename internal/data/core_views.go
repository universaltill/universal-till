package data

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Core read views (ADR-0121 §5, ut-docs#3158): the only way a WASM plugin
// reads core data. Each view is a named, versioned, read-only query over an
// existing repository method, gated by a view:<class> permission and the
// plugin's manifest views_used, with bounded integer arguments and a byte
// cap on the JSON result. The contract is ut-docs
// reference/contracts/plugin-views.md: a changed argument or result shape is
// a new .vN, and the old one stays until no signed plugin lists it.
//
// The registry below is the ADR's "core table": the views are code, so they
// are registered in code rather than in a database table.

// CoreViewDeadline bounds one view query (ADR-0121 §5).
const CoreViewDeadline = 5 * time.Second

// CoreViewMaxResult is the largest JSON result a view returns (ADR-0121 §5).
const CoreViewMaxResult = 256 << 10

// ErrCoreViewTooLarge: the view's JSON result is over the caller's byte cap.
// Never truncated — a partial aggregate would read as a complete one.
var ErrCoreViewTooLarge = errors.New("core view result over its byte cap")

// CoreViewArg is one integer argument with inclusive bounds. A missing
// argument takes Default; anything outside [Min, Max] is refused.
type CoreViewArg struct {
	Name     string
	Min, Max int
	Default  int
}

// AI data classes (ADR-0153 Decision 1, ut-docs#2837): a closed list, one
// admin checkbox each. An ai.agent plugin's view_query needs the view's
// view:<name> grant AND ai.send.<DataClass>. A view that returns data of
// two classes takes the more sensitive one (customers > staff > sales >
// stock, catalog > till_health).
const (
	DataClassSales      = "sales"       // receipts, payments, refunds, shifts, sales totals
	DataClassCatalog    = "catalog"     // items, prices, categories, modifiers, item photos
	DataClassStock      = "stock"       // stock levels, movements, suppliers
	DataClassCustomers  = "customers"   // customer personal data
	DataClassStaff      = "staff"       // staff names and roles
	DataClassTillHealth = "till_health" // devices, sync, errors, activity

	// DataClassShop is shop facts (name, currency, locale): not personal or
	// commercial data, so it has no checkbox and needs no ai.send.* grant.
	DataClassShop = "shop"
)

// AIDataClasses is the six grantable classes in display order. DataClassShop
// is deliberately absent: it is always available.
var AIDataClasses = []string{
	DataClassSales, DataClassCatalog, DataClassStock,
	DataClassCustomers, DataClassStaff, DataClassTillHealth,
}

// aiReadRolePermission is the role permission the operator behind an
// ai.agent plugin's request needs for a view of each data class (ADR-0153
// Decision 1, "The operator's role still applies to reads", ut-docs#4143):
// the permission the till's own screen for that data checks. "" = any
// signed-in operator. A cashier (sale-only) holds none of them. customers
// is absent on purpose: no customer view exists yet, and its rule is
// decided with the first one (#2842) — until then it is refused (fail
// closed). Custom roles (#2841) go through the same HasPermission check.
var aiReadRolePermission = map[string]string{
	DataClassShop:       "",
	DataClassCatalog:    "",
	DataClassStock:      "",
	DataClassSales:      "reports",
	DataClassStaff:      "user_management",
	DataClassTillHealth: "audit",
}

// AIReadRolePermission returns the role permission an ai.agent read of a
// view of class needs ("" = none); ok is false for a class with no rule,
// which is refused.
func AIReadRolePermission(class string) (perm string, ok bool) {
	perm, ok = aiReadRolePermission[class]
	return perm, ok
}

// CoreView is one registered read view.
type CoreView struct {
	Name       string // versioned, e.g. sales.by_day.v1
	Permission string // view:<class>
	// DataClass is one of AIDataClasses or DataClassShop (ADR-0153
	// Decision 1). Every registered view must set it: an ai.agent plugin is
	// refused a view with none (fail closed).
	DataClass string
	Args      []CoreViewArg
	// Run executes the view. args holds every declared argument, already
	// bounds-checked by ParseArgs. The result marshals to a JSON array.
	Run func(ctx context.Context, db *sql.DB, args map[string]int) (any, error)
}

// ParseArgs validates a view's JSON argument object: empty input or null
// means all defaults; otherwise a JSON object whose keys are declared
// arguments and whose values are integers within bounds. Anything else —
// an unknown key, a string, a fraction, an out-of-range value — is an
// error, so a plugin learns it asked for something it can't have instead
// of silently getting a default.
func (v CoreView) ParseArgs(raw []byte) (map[string]int, error) {
	var in map[string]json.RawMessage
	if len(bytes.TrimSpace(raw)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		if err := dec.Decode(&in); err != nil {
			return nil, fmt.Errorf("view %s: arguments must be a JSON object: %w", v.Name, err)
		}
		if _, err := dec.Token(); err != io.EOF {
			return nil, fmt.Errorf("view %s: trailing data after the arguments object", v.Name)
		}
	}
	out := make(map[string]int, len(v.Args))
	declared := make(map[string]CoreViewArg, len(v.Args))
	for _, a := range v.Args {
		declared[a.Name] = a
		out[a.Name] = a.Default
	}
	for k, rawVal := range in {
		a, ok := declared[k]
		if !ok {
			return nil, fmt.Errorf("view %s: unknown argument %q", v.Name, k)
		}
		n, err := strictInt(rawVal)
		if err != nil {
			return nil, fmt.Errorf("view %s: argument %s: %w", v.Name, k, err)
		}
		if n < int64(a.Min) || n > int64(a.Max) {
			return nil, fmt.Errorf("view %s: argument %s = %d is outside %d-%d", v.Name, k, n, a.Min, a.Max)
		}
		out[k] = int(n)
	}
	return out, nil
}

// strictInt accepts a JSON number with no fractional part (7 or 7.0), and
// no exponent (1e2 is refused, so the contract's "integer" means one form).
func strictInt(raw json.RawMessage) (int64, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" || (s[0] != '-' && (s[0] < '0' || s[0] > '9')) || strings.ContainsAny(s, "eE") {
		return 0, fmt.Errorf("must be an integer")
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) || f != math.Trunc(f) || math.Abs(f) > 1<<31 {
		return 0, fmt.Errorf("must be an integer")
	}
	return int64(f), nil
}

// RunCoreView runs v under CoreViewDeadline and returns its JSON result —
// "[]" when nothing matches — or ErrCoreViewTooLarge when the result is
// over maxBytes.
func RunCoreView(ctx context.Context, db *sql.DB, v CoreView, args map[string]int, maxBytes int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, CoreViewDeadline)
	defer cancel()
	res, err := v.Run(ctx, db, args)
	if err != nil {
		return nil, err
	}
	if rv := reflect.ValueOf(res); res == nil || (rv.Kind() == reflect.Slice && rv.IsNil()) {
		res = []struct{}{}
	}
	out, err := json.Marshal(res)
	if err != nil {
		return nil, fmt.Errorf("view %s: encode result: %w", v.Name, err)
	}
	if len(out) > maxBytes {
		return nil, ErrCoreViewTooLarge
	}
	return out, nil
}

// LookupCoreView returns the registered view called name.
func LookupCoreView(name string) (CoreView, bool) {
	v, ok := coreViews[name]
	return v, ok
}

// businessDayStartRe matches a "reports.business_day_start" value — the same
// HH:MM pattern the EOD schedule time uses (pages' eodTimeRe).
var businessDayStartRe = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

// ParseBusinessDayStart parses a "reports.business_day_start" setting value
// ("HH:MM"). Empty or malformed input defaults to midnight (0, 0) —
// calendar-midnight behaviour, unchanged from before this setting existed.
func ParseBusinessDayStart(hhmm string) (hour, minute int) {
	if hhmm == "" || !businessDayStartRe.MatchString(hhmm) {
		return 0, 0
	}
	h, err1 := strconv.Atoi(hhmm[:2])
	m, err2 := strconv.Atoi(hhmm[3:])
	if err1 != nil || err2 != nil {
		return 0, 0
	}
	return h, m
}

// lastDays is the rolling [from, to) window ending now that the Ask tools
// use (pages' daysArgWindow): +1s pad because SQL window comparisons
// truncate to whole seconds.
func lastDays(days int) (time.Time, time.Time) {
	to := time.Now().Add(time.Second)
	return to.Add(-time.Duration(days) * 24 * time.Hour), to
}

var (
	argDays  = CoreViewArg{Name: "days", Min: 1, Max: 365, Default: 14}
	argLimit = CoreViewArg{Name: "limit", Min: 1, Max: 50, Default: 10}
)

// catalog.items.v1 pages through the catalog so a large one stays under
// CoreViewMaxResult: 500 rows fit in 256 KiB unless names average over
// ~300 bytes (item names have no length cap); then the plugin pages smaller.
var (
	argOffset       = CoreViewArg{Name: "offset", Min: 0, Max: 1_000_000, Default: 0}
	argCatalogLimit = CoreViewArg{Name: "limit", Min: 1, Max: 500, Default: 500}
)

// catalog.gaps.v1 (ut-docs#4128): which gaps to look for (a bitmask, see
// GapBarcode…) and a capped page of the result.
var (
	argGapMissing = CoreViewArg{Name: "missing", Min: 1, Max: GapAll, Default: GapAll}
	argGapLimit   = CoreViewArg{Name: "limit", Min: 1, Max: 100, Default: 50}
)

// sales.receipts.v1 reads one business date — today or up to a month back
// — a page at a time: a receipt with its lines and payments is ~1–3 KiB, so
// 100 stay under CoreViewMaxResult unless a receipt has many long lines;
// then the plugin pages smaller. newest_first (ut-docs#7271) is 0 or 1:
// 1 reverses the page order, 0 or absent keeps oldest first.
var (
	argDaysAgo      = CoreViewArg{Name: "days_ago", Min: 0, Max: 31, Default: 0}
	argReceiptLimit = CoreViewArg{Name: "limit", Min: 1, Max: 100, Default: 50}
	argNewestFirst  = CoreViewArg{Name: "newest_first", Min: 0, Max: 1, Default: 0}
)

// auditSummaryRows is the Ask tool's fixed row cap for audit.summary.v1.
const auditSummaryRows = 100

// ShopContextRow is the one row of shop.context.v1 and .v2 (ut-docs#4034, #4045): what a plugin
// needs to read the sales views' minor units (amount / 10^currency_decimals)
// and to name the shop. The names are "" when unset — the plugin picks its
// own fallback; core never sends English placeholder text.
type ShopContextRow struct {
	StoreName        string `json:"store_name"`
	TillName         string `json:"till_name"` // this till's own name, a joined till's included
	CurrencyCode     string `json:"currency_code"`
	CurrencyDecimals int    `json:"currency_decimals"`
	Locale           string `json:"locale"` // the shop's default locale
}

// ShopContextV2Row is shop.context.v2's row (ut-docs#7231, ADR-0149 amendment
// item 4): the v1 fields plus the shop's country and the till's current
// business day. v1 keeps ShopContextRow, so its five fields never change.
type ShopContextV2Row struct {
	ShopContextRow
	Country      string `json:"country"`       // ISO 3166-1 alpha-2, upper case; "" when unset
	BusinessDate string `json:"business_date"` // YYYY-MM-DD, honouring reports.business_day_start
}

// ShopContextFunc resolves the shop.context.vN row.
type ShopContextFunc func(ctx context.Context, db *sql.DB) (ShopContextRow, error)

// shopContextSource is installed by internal/pages, which owns the currency
// registry (httpx) and this till's name (enroll.DeviceName) — both import
// data, so data cannot resolve them itself.
var shopContextSource atomic.Pointer[ShopContextFunc]

// SetCoreViewShopContext installs (nil: removes) the shop.context.vN source
// and returns the previous one, so a test stub can put it back.
func SetCoreViewShopContext(f ShopContextFunc) (prev ShopContextFunc) {
	var p *ShopContextFunc
	if f != nil {
		p = &f
	}
	if old := shopContextSource.Swap(p); old != nil {
		prev = *old
	}
	return prev
}

// coreViews is the first set (ADR-0121 §5) — the read surface the AI
// Assistant plugin's "Ask your till" uses, with the arguments, bounds and
// caps of the built-in Ask tools it replaced (ut-docs#2851) — plus the
// views ADR-0149 §6 adds.
var coreViews = map[string]CoreView{
	"sales.by_day.v1": {
		Name: "sales.by_day.v1", Permission: "view:sales", DataClass: DataClassSales, Args: []CoreViewArg{argDays},
		Run: func(ctx context.Context, db *sql.DB, args map[string]int) (any, error) {
			v, _, err := NewSettingsRepo(db).Get(ctx, "reports.business_day_start")
			if err != nil {
				return nil, err
			}
			hh, mm := ParseBusinessDayStart(v)
			from, to := lastDays(args["days"])
			return NewPOSRepo(db).SalesByDay(ctx, from, to, hh, mm)
		},
	},
	"items.top.v1": {
		Name: "items.top.v1", Permission: "view:sales", DataClass: DataClassSales, Args: []CoreViewArg{argDays, argLimit},
		Run: func(ctx context.Context, db *sql.DB, args map[string]int) (any, error) {
			from, to := lastDays(args["days"])
			return NewPOSRepo(db).TopItems(ctx, from, to, args["limit"])
		},
	},
	"payments.breakdown.v1": {
		Name: "payments.breakdown.v1", Permission: "view:sales", DataClass: DataClassSales, Args: []CoreViewArg{argDays},
		Run: func(ctx context.Context, db *sql.DB, args map[string]int) (any, error) {
			from, to := lastDays(args["days"])
			return NewPOSRepo(db).PaymentBreakdown(ctx, from, to)
		},
	},
	"stock.levels.v1": {
		Name: "stock.levels.v1", Permission: "view:inventory", DataClass: DataClassStock,
		Run: func(ctx context.Context, db *sql.DB, _ map[string]int) (any, error) {
			return NewPOSRepo(db).ListStockLevels(ctx)
		},
	},
	// Class staff, not till_health (ADR-0153 Decision 1's "more sensitive
	// class wins"): activity rows carry actor_id, which names staff.
	"audit.summary.v1": {
		Name: "audit.summary.v1", Permission: "view:audit", DataClass: DataClassStaff, Args: []CoreViewArg{argDays},
		Run: func(ctx context.Context, db *sql.DB, args map[string]int) (any, error) {
			return NewPOSRepo(db).AuditActionSummary(ctx, args["days"], auditSummaryRows)
		},
	},
	// ADR-0149 §6 (ut-docs#3698), with sku added for camera identify's
	// add_to_basket (ut-docs#2851).
	"catalog.items.v1": {
		Name: "catalog.items.v1", Permission: "view:inventory", DataClass: DataClassCatalog, Args: []CoreViewArg{argOffset, argCatalogLimit},
		Run: func(ctx context.Context, db *sql.DB, args map[string]int) (any, error) {
			return NewCatalogRepo(db).ListCatalogViewItems(ctx, args["offset"], args["limit"])
		},
	},
	// ut-docs#4094: which active items have a reference photo, confirmed
	// photos first, newest first — so a camera-identify plugin spends its
	// 64 item_image_open calls on items that have one.
	"catalog.photos.v1": {
		Name: "catalog.photos.v1", Permission: "view:inventory", DataClass: DataClassCatalog, Args: []CoreViewArg{argOffset, argCatalogLimit},
		Run: func(ctx context.Context, db *sql.DB, args map[string]int) (any, error) {
			return NewCatalogRepo(db).ListCatalogPhotoViewRows(ctx, args["offset"], args["limit"])
		},
	},
	// ut-docs#4128: active items missing a barcode, own photo, price or
	// category (missing = bitmask 1 barcode, 2 image, 4 price, 8 category),
	// so the AI assistant answers "which items have no barcode?" without
	// paging the whole catalog.
	"catalog.gaps.v1": {
		Name: "catalog.gaps.v1", Permission: "view:inventory", DataClass: DataClassCatalog, Args: []CoreViewArg{argGapMissing, argOffset, argGapLimit},
		Run: func(ctx context.Context, db *sql.DB, args map[string]int) (any, error) {
			return NewCatalogRepo(db).ListCatalogGapRows(ctx, args["missing"], args["offset"], args["limit"])
		},
	},
	// ADR-0149 §6 (ut-docs#3976): the staff list — id, display name,
	// active; never a username, PIN or role.
	"users.list.v1": {
		Name: "users.list.v1", Permission: "view:users", DataClass: DataClassStaff,
		Run: func(ctx context.Context, db *sql.DB, _ map[string]int) (any, error) {
			return NewAuthRepo(db).ListUserViewRows(ctx)
		},
	},
	// ADR-0149 §6 (ut-docs#3976): one business date's completed receipts,
	// with lines, applied payments, tip and currency. The business date
	// honours reports.business_day_start like sales.by_day.v1.
	"sales.receipts.v1": {
		Name: "sales.receipts.v1", Permission: "view:sales", DataClass: DataClassSales, Args: []CoreViewArg{argDaysAgo, argOffset, argReceiptLimit, argNewestFirst},
		Run: func(ctx context.Context, db *sql.DB, args map[string]int) (any, error) {
			v, _, err := NewSettingsRepo(db).Get(ctx, "reports.business_day_start")
			if err != nil {
				return nil, err
			}
			hh, mm := ParseBusinessDayStart(v)
			date, from, to := receiptsBusinessDay(coreViewNow().In(time.Local), hh, mm, args["days_ago"])
			return NewPOSRepo(db).ListReceiptViewRows(ctx, date, from, to, args["offset"], args["limit"], args["newest_first"] == 1)
		},
	},
	// ut-docs#3707: the MAIN till's receipts for today, for a replica's
	// phone-link picker. One row {receipts, truncated, unavailable?}; on a
	// replica it asks the main till (2 s, one cached answer) only while
	// sync.receipts_to_replicas is on, else unavailable with no request.
	"sales.receipts.main.v1": {
		Name: "sales.receipts.main.v1", Permission: "view:sales", DataClass: DataClassSales, Args: []CoreViewArg{argOffset, argReceiptLimit},
		Run: runSalesReceiptsMain,
	},
	// ut-docs#4034: the shop facts that make the sales views' minor units
	// readable (JPY has 0 decimals, not 2), so it shares their class.
	"shop.context.v1": {
		Name: "shop.context.v1", Permission: "view:sales", DataClass: DataClassShop, Run: runShopContext("shop.context.v1"),
	},
	// ut-docs#4129: every Settings region as the assistant explains it
	// (label, help, deep link, whether it may change it, the current value
	// when readable). Shop facts, no secrets: the catalogue has no entry
	// for one (agent_settings.go).
	"settings.describe.v1": {
		Name: "settings.describe.v1", Permission: "view:shop", DataClass: DataClassShop, Run: runSettingsDescribe,
	},
	// ut-docs#7467: the shop's tills and the stock location each belongs
	// to (ids, names, the location's address), so a plugin page can list
	// or pick a till. Its own class, view:registers, never view:sales;
	// data class till_health (devices) so an ai.agent plugin needs
	// ai.send.till_health and the audit role permission.
	"shop.registers.v1": {
		Name: "shop.registers.v1", Permission: "view:registers", DataClass: DataClassTillHealth,
		Run: func(ctx context.Context, db *sql.DB, _ map[string]int) (any, error) {
			return NewPOSRepo(db).ListRegisterViewRows(ctx)
		},
	},
	// ut-docs#4045 (ADR-0121 §5 amendment): the same row under view:shop, a
	// non-★ class, so a plugin that only shows prices (catalog.items.v1's
	// price_minor) learns the decimals without view:sales, which also opens
	// every receipt. v1 keeps view:sales until no signed plugin lists it.
	"shop.context.v2": {
		Name: "shop.context.v2", Permission: "view:shop", DataClass: DataClassShop, Run: runShopContextV2,
	},
}

// runShopContext is shop.context.vN's Run: one row from the provider
// internal/pages installs, or an error naming the view when none is.
func runShopContext(name string) func(context.Context, *sql.DB, map[string]int) (any, error) {
	return func(ctx context.Context, db *sql.DB, _ map[string]int) (any, error) {
		src := shopContextSource.Load()
		if src == nil {
			return nil, errors.New(name + ": no shop context provider installed")
		}
		row, err := (*src)(ctx, db)
		if err != nil {
			return nil, err
		}
		return []ShopContextRow{row}, nil
	}
}

// runShopContextV2 is shop.context.v2's Run: the v1 row plus country and
// business_date, both read on every call (a plugin must not cache them).
func runShopContextV2(ctx context.Context, db *sql.DB, args map[string]int) (any, error) {
	out, err := runShopContext("shop.context.v2")(ctx, db, args)
	if err != nil {
		return nil, err
	}
	base := out.([]ShopContextRow)[0]
	kv := NewSettingsRepo(db)
	country, _, err := kv.Get(ctx, StoreCountrySettingsKey)
	if err != nil {
		return nil, err
	}
	start, _, err := kv.Get(ctx, "reports.business_day_start")
	if err != nil {
		return nil, err
	}
	hh, mm := ParseBusinessDayStart(start)
	date, _, _ := receiptsBusinessDay(coreViewNow().In(time.Local), hh, mm, 0)
	return []ShopContextV2Row{{
		ShopContextRow: base,
		Country:        strings.ToUpper(strings.TrimSpace(country)),
		BusinessDate:   date,
	}}, nil
}
