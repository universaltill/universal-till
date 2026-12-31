package pages

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/settings"
)

func newReportsPageTestDeps(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	chdirRoot(t)
	i18n, err := config.NewI18n(filepath.Join("web", "locales"), "en")
	if err != nil {
		t.Fatalf("load i18n: %v", err)
	}
	httpx.InitI18n(i18n, "en")

	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })
	seedForPages(t, db)
	// audit_log.actor_id has a real FK to users(id); several tests inject
	// the manager session via auth.WithUser without a real login.
	if _, err := db.Exec(`INSERT INTO users(id, username, display_name, role) VALUES ('mgr1', 'mgr1', 'Manager One', 'manager')`); err != nil {
		t.Fatalf("seed test manager: %v", err)
	}

	cfg := &config.Config{Theme: "default", Locales: config.Locales{Currency: "GBP", TaxRateBP: 2000}}
	pm, err := plugins.Init(t.Context(), cfg, db)
	if err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	state := common.LoadState(t.Context(), settings.NewStore(db), cfg)
	dp := &common.Deps{
		Cfg:      cfg,
		Db:       db,
		State:    state,
		Menu:     []common.MenuItem{{Href: "/", Label: "Home"}},
		Pm:       pm,
		Settings: settings.NewStore(db),
		AuthSvc:  auth.NewService(db),
	}
	mux := http.NewServeMux()
	registerReportsPage(mux, dp)
	return mux, dp
}

func getReportsPage(t *testing.T, mux *http.ServeMux, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/reports"+query, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func getReportsTab(t *testing.T, mux *http.ServeMux, name, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/ui/reports/tab/"+name+query, nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestReportsPage_DaysParamValidAndInvalidValues(t *testing.T) {
	t.Setenv("UT_AUTH", "off") // ut-docs#3079: /reports is reports-gated; this test is about the days param.
	mux, _ := newReportsPageTestDeps(t)

	// No days param -> the 14-day default is selected.
	rec := getReportsPage(t, mux, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `value="14" selected`) {
		t.Fatalf("expected the 14-day default selected, got: %s", rec.Body.String())
	}

	// A valid days value is honored.
	rec = getReportsPage(t, mux, "?days=30")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `value="30" selected`) {
		t.Fatalf("expected 30 days selected, got: %s", rec.Body.String())
	}

	// Out-of-range/garbage values fall back to the 14-day default rather
	// than erroring or hammering the DB with an unbounded window.
	for _, bad := range []string{"?days=0", "?days=-5", "?days=9999", "?days=notanumber"} {
		rec = getReportsPage(t, mux, bad)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d: %s", bad, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), `value="14" selected`) {
			t.Fatalf("%s: expected fallback to the 14-day default, got: %s", bad, rec.Body.String())
		}
	}
}

func TestReportsPage_GrandTotalsSumDailySales(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()
	// Two completed sales within the default 14-day window, on different
	// (relative) days so SalesByDay groups them into separate rows that
	// the handler must sum back together into GrandTotal/GrandTax/GrandCount.
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('s1','R001','completed','sale','GBP',100,0,20,120,datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('s2','R002','completed','sale','GBP',200,0,40,240,datetime('now','-1 day'))`); err != nil {
		t.Fatal(err)
	}

	rec := getReportsPage(t, mux, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	// GrandTotal = 120 + 240 = 360 minor units = £3.60.
	if !strings.Contains(body, "£3.60") {
		t.Fatalf("expected the summed grand total £3.60, got: %s", body)
	}
}

// TestReportsPage_RunningOutChipSingularWording is ut-docs#2648's Reports-page
// counterpart to inventory_prediction_test.go's singular/plural assertions:
// the header chip shares the exact same LowStockItem.IsRunningOut decision
// as /inventory (reports_page.go's own comment above runningOut says so), so
// with exactly one fast-selling, low-stock item it must read
// "1 item predicted to run out within a week", never the old un-pluralized
// "item(s)" wording.
func TestReportsPage_RunningOutChipSingularWording(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := dp.Db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("exec: %v (%s)", err, q)
		}
	}
	// Same fixture shape as inventory_prediction_test.go's "Fast Cola": 2/day
	// over the 28-day sell-rate window with only 6 in stock (~3 days' cover).
	mustExec(`INSERT INTO items (id, name, sku, base_price, is_active) VALUES ('it-cola','Fast Cola','COLA',100,1)`)
	mustExec(`INSERT INTO inventory (id, item_id, location_id, quantity) VALUES ('inv-cola','it-cola','loc_main',6)`)
	for i := 0; i < 14; i++ {
		saleID := "s-run-" + string(rune('a'+i))
		mustExec(`INSERT INTO sales (id, receipt_no, status, sale_type, subtotal, tax_total, total, created_at)
		          VALUES (?, ?, 'completed', 'sale', 400, 0, 400, datetime('now', ?))`,
			saleID, "R-"+saleID, "-"+string(rune('0'+i%9))+" days")
		mustExec(`INSERT INTO sale_lines (id, sale_id, line_no, item_id, name_snapshot, quantity, unit_price, line_discount, tax_rate_bp, tax_amount, total_before_tax, total_after_tax)
		          VALUES (?, ?, 1, 'it-cola', 'Fast Cola', 4, 100, 0, 0, 0, 400, 400)`, "l-"+saleID, saleID)
	}

	rec := getReportsPage(t, mux, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "1 item predicted to run out within a week") {
		t.Fatalf("expected singular wording for exactly one running-out item, got: %s", body)
	}
	if strings.Contains(body, "item(s)") {
		t.Fatal("running-out chip must not render the old un-pluralized \"item(s)\" wording")
	}
}

func TestReportsPage_AvgSaleKPI(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()
	// Two completed sales within the default 14-day window: £3.60 + £2.40 =
	// £6.00 total across 2 sales, so Avg sale = £3.00.
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('s1','R001','completed','sale','GBP',300,0,60,360,datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('s2','R002','completed','sale','GBP',200,0,40,240,datetime('now','-1 day'))`); err != nil {
		t.Fatal(err)
	}

	rec := getReportsPage(t, mux, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "£3.00") {
		t.Fatalf("expected the avg sale KPI £3.00 (360+240=600 / 2 sales), got: %s", body)
	}
	if !strings.Contains(body, `kpi-label">Avg sale`) {
		t.Fatalf("expected an 'Avg sale' KPI tile label, got: %s", body)
	}
}

func TestReportsPage_AvgSaleKPIZeroSafeWithNoSales(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newReportsPageTestDeps(t)
	// No sales at all in the window: the avg-sale KPI must render £0.00,
	// not divide by zero (panic) or omit the tile.
	rec := getReportsPage(t, mux, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `kpi-label">Avg sale`) {
		t.Fatalf("expected an 'Avg sale' KPI tile even with zero sales, got: %s", body)
	}
	if !strings.Contains(body, "£0.00") {
		t.Fatalf("expected the avg sale KPI to be zero-safe (£0.00) with no sales, got: %s", body)
	}
}

func TestReportsPage_RefundsAndNetKPIs(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()
	// A £3.60 sale (tax £0.60) and a £1.00 completed return (tax £0.17)
	// within the default 14-day window: Refunds must show the return total,
	// Net = Revenue - Refunds - (sale tax - refund tax), ut-docs#7774.
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('s1','R001','completed','sale','GBP',300,0,60,360,datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('r1','R002','completed','return','GBP',0,0,17,100,datetime('now'))`); err != nil {
		t.Fatal(err)
	}

	rec := getReportsPage(t, mux, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "£3.60") {
		t.Fatalf("expected revenue £3.60 (gross of returns), got: %s", body)
	}
	if !strings.Contains(body, "£1.00") {
		t.Fatalf("expected the £1.00 refund total, got: %s", body)
	}
	// Net = 360 - 100 - (60 - 17) = 217 minor units = £2.17.
	if !strings.Contains(body, netTile("£2.17")) {
		t.Fatalf("expected net £2.17 (360 - 100 - (60 - 17)), got: %s", body)
	}
}

func TestReportsPage_DiscountsKPI(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()
	// s1: a whole-sale discount (£0.50) — the sales.discount_total case.
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('s1','R001','completed','sale','GBP',400,50,60,360,datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sale_discounts(id,sale_id,line_id,type,value,amount,reason) VALUES('d1','s1',NULL,'fixed',50,50,'sale_discount')`); err != nil {
		t.Fatal(err)
	}
	// s2: a per-line discount (£1.00) with sales.discount_total left at its
	// default 0 — the case a whole-sale-only aggregate would miss entirely
	// (ut-docs#1975 review finding). itm1 comes from seedForPages.
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('s2','R002','completed','sale','GBP',200,0,20,120,datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sale_lines(id,sale_id,line_no,item_id,name_snapshot,quantity,unit_price,line_discount,tax_rate_bp,tax_amount,total_before_tax,total_after_tax) VALUES('s2-l1','s2',1,'itm1','Apple',1,100,100,2000,20,100,120)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sale_discounts(id,sale_id,line_id,type,value,amount,reason) VALUES('d2','s2','s2-l1','fixed',100,100,'line_discount')`); err != nil {
		t.Fatal(err)
	}

	rec := getReportsPage(t, mux, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	// £1.50 = £0.50 (sale-level) + £1.00 (line-level) — a value no other
	// KPI on this page renders.
	if !strings.Contains(body, "£1.50") {
		t.Fatalf("expected discounts total £1.50 (0.50 sale-level + 1.00 line-level), got: %s", body)
	}
}

func TestReportsPage_NetGoesNegativeWhenRefundsExceedSales(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()
	// A refund with no matching sale in the window (e.g. the sale happened
	// before the window started): Net must go negative rather than the
	// handler crashing or the template garbling it, and the KPI must carry
	// the same "stock-low" negative-value treatment as the YoY tile.
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('r1','R001','completed','return','GBP',0,0,17,100,datetime('now'))`); err != nil {
		t.Fatal(err)
	}

	rec := getReportsPage(t, mux, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	// ex-tax: 0 - 100 - (0 - 17) = -83 (AC12, ut-docs#7774).
	if !strings.Contains(body, "-£0.83") {
		t.Fatalf("expected the negative net -£0.83, got: %s", body)
	}
	if !strings.Contains(body, `kpi-value stock-low">-£0.83`) {
		t.Fatalf("expected the negative net KPI to carry the stock-low treatment, got: %s", body)
	}
}

func TestReportsPage_CashAdjustmentsByReasonSectionHiddenUntilThereAreAny(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	// No cash_adjustment audit entries yet -- the section must not render
	// at all (mirrors the Tills section's hidden-when-not-applicable rule).
	rec := getReportsTab(t, mux, "payments", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "Cash adjustments by reason") {
		t.Fatalf("expected the cash-adjustments section hidden with no adjustments, got: %s", rec.Body.String())
	}

	// Two Pfandrückgabe payouts (ut-docs#267's motivating case) plus a
	// float top-up under a different reason, written the same way
	// RecordCashAdjustment (internal/pos/shifts.go) does.
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO audit_log(id, actor_id, entity_type, entity_id, action, data_json, created_at) VALUES
('a1','user1','shift','shift1','cash_adjustment','{"amount":-500,"reason":"Pfandrückgabe"}',datetime('now')),
('a2','user1','shift','shift1','cash_adjustment','{"amount":-300,"reason":"Pfandrückgabe"}',datetime('now')),
('a3','user1','shift','shift1','cash_adjustment','{"amount":2000,"reason":"float top-up"}',datetime('now'))`); err != nil {
		t.Fatal(err)
	}

	rec = getReportsTab(t, mux, "payments", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Cash adjustments by reason") {
		t.Fatalf("expected the cash-adjustments section shown once there are adjustments, got: %s", body)
	}
	if !strings.Contains(body, "Pfandrückgabe") || !strings.Contains(body, "float top-up") {
		t.Fatalf("expected both reasons listed, got: %s", body)
	}
}

// The only other surface for this data, /audit, is manager/admin-only
// ("this reads system-wide history" — audit_page.go) because a reason is
// staff free text. The reporting shortcut must not widen that: gated on
// the same "audit" action, not just "reports" (which a cashier also
// holds), per the independent review of this card.
func TestReportsPage_CashAdjustmentsByReasonGatedOnAuditPermission(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO audit_log(id, actor_id, entity_type, entity_id, action, data_json, created_at) VALUES
('a1','user1','shift','shift1','cash_adjustment','{"amount":-500,"reason":"Pfandrückgabe"}',datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	// ut-docs#3079: /reports and its tabs 403 a role without "reports" (a
	// cashier by default is sale-only). This test is about the FINER gate
	// inside the page, so the cashier role is granted "reports" here the way
	// an admin would in Users → Permissions.
	if _, err := dp.Db.Exec(`INSERT OR REPLACE INTO role_permissions(role, action, granted) VALUES('cashier','reports',1)`); err != nil {
		t.Fatal(err)
	}

	roleReq := func(role string) *httptest.ResponseRecorder {
		req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/reports/tab/payments", nil), auth.User{ID: "u1", Role: role})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// A cashier holds "reports" (sees the tab and its other cards) but not
	// "audit" -- the cash-adjustments card must stay hidden for them.
	rec := roleReq("cashier")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "Cash adjustments by reason") {
		t.Fatalf("expected the cash-adjustments card hidden for a cashier (no audit permission), got: %s", rec.Body.String())
	}

	// A manager holds "audit" and must see it.
	rec = roleReq("manager")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Cash adjustments by reason") {
		t.Fatalf("expected the cash-adjustments card shown for a manager, got: %s", rec.Body.String())
	}
}

func TestReportsPage_TillsSectionHiddenUnlessMultipleRegisters(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	// A single till (the implicit primary, till_id='') -- the per-till
	// breakdown is meaningless for a one-register shop and must be hidden.
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,till_id,created_at) VALUES('s1','R001','completed','sale','GBP',100,0,0,100,'',datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	rec := getReportsTab(t, mux, "payments", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "Sales by till") {
		t.Fatalf("expected the per-till section hidden for a single till, got: %s", rec.Body.String())
	}

	// A second till's sale makes the breakdown meaningful -- it must appear.
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO tills(id,name,bearer_hash) VALUES('t2','Register 2','h2')`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,till_id,created_at) VALUES('s2','R002','completed','sale','GBP',900,0,0,900,'t2',datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	rec = getReportsTab(t, mux, "payments", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Sales by till") {
		t.Fatalf("expected the per-till section shown once a second till has sales, got: %s", body)
	}
	if !strings.Contains(body, "Register 2") {
		t.Fatalf("expected Register 2 listed in the per-till breakdown, got: %s", body)
	}
}

func TestReportsPage_EODRowsOnlyIncludeEODKind(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2026-01-01','{"day":"2026-01-01","sales_count":3,"net":500}')`); err != nil {
		t.Fatal(err)
	}
	// A non-EOD archived report must never leak into the EOD table, even
	// though ListArchivedReports returns both kinds.
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r2','some_other_kind','2026-01-02','{"day":"2026-01-02","sales_count":999,"net":999999}')`); err != nil {
		t.Fatal(err)
	}

	rec := getReportsTab(t, mux, "eod", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "2026-01-01") {
		t.Fatalf("expected the eod row's period, got: %s", body)
	}
	if !strings.Contains(body, "£5.00") {
		t.Fatalf("expected the eod row's net rendered, got: %s", body)
	}
	if strings.Contains(body, "999999") || strings.Contains(body, "2026-01-02") {
		t.Fatalf("expected the non-eod archived report excluded, got: %s", body)
	}
}

// ut-docs#1529: EODReport.Tips (ut-docs#1007) is already broken out on the
// PRINTED Z-report and the JSON export, but the on-screen Reports tab's
// day-row table only ever showed Sales/Net — a manager glancing at the tab
// without printing or downloading had no visibility into tips at all. Pins
// a Tips total column alongside Sales/Net, gated the same way (CanRunEOD).
func TestReportsPage_EODRowShowsTipsTotal(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2026-01-01','{"day":"2026-01-01","sales_count":3,"net":500,"tips":[{"method":"card","count":2,"amount":150},{"method":"cash","count":1,"amount":50}]}')`); err != nil {
		t.Fatal(err)
	}

	rec := getReportsTab(t, mux, "eod", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "£2.00") {
		t.Fatalf("expected the eod row's tip total (150+50 minor units) rendered, got: %s", body)
	}
}

// Complements the positive case above: a report with no tipped payments for
// the period (an empty/absent Tips slice — e.g. tipping disabled) must not
// render a stray tip total, same "nothing to show" convention the printed
// Z-report's own TIPS footer already follows (buildEODDoc).
func TestReportsPage_EODRowTipsTotalZeroWhenNoTips(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2026-01-01','{"day":"2026-01-01","sales_count":3,"net":500}')`); err != nil {
		t.Fatal(err)
	}

	rec := getReportsTab(t, mux, "eod", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "£0.00") {
		t.Fatalf("expected a zero tip total rendered for a report with no tips, got: %s", body)
	}
}

// ut-docs#2410: an archived "eod" report carrying fiscal_device (Türkiye's
// YN ÖKC evidence) renders the heading + counts on the Reports tab, gated
// the same CanRunEOD way as ArticleGroups/OrderTypes above.
//
// Asymmetric, distinctive counts (review finding: a report using the same
// small number for two fields can't catch them being swapped) — MaliFis 7,
// IadeFisi 2, TillOKCTenders 9, Total 10 (mismatch vs the 9 till tenders,
// so the mismatch sentence is exercised too).
func TestReportsPage_EODRowShowsFiscalDeviceWhenPresent(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2026-01-01',
'{"day":"2026-01-01","sales_count":3,"net":500,"fiscal_device":{"serial":"AV0001234","maker":"beko","z_nos":[7],"mali_fis":7,"iade_fisi":2,"bilgi_fisi":0,"other":0,"total":10,"till_okc_tenders":9}}')`); err != nil {
		t.Fatal(err)
	}

	rec := getReportsTab(t, mux, "eod", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		"AV0001234",
		`<td style="text-align:end">7</td>`,
		`<td style="text-align:end">2</td>`,
		`<td style="text-align:end">9</td>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected fiscal device block rendered (%q), got: %s", want, body)
		}
	}
	if !strings.Contains(body, "device recorded 10 receipts, the till recorded 9 tenders on it") {
		t.Fatalf("expected the mismatch sentence with both numbers in order (device 10, till 9), got: %s", body)
	}
}

// Complements the positive case: an archived report with no fiscal_device
// (every non-TR shop, or one archived before this card) renders no fiscal
// device heading at all.
func TestReportsPage_EODRowOmitsFiscalDeviceWhenAbsent(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2026-01-01','{"day":"2026-01-01","sales_count":3,"net":500}')`); err != nil {
		t.Fatal(err)
	}

	rec := getReportsTab(t, mux, "eod", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "AV0001234") {
		t.Fatalf("expected no fiscal device serial rendered when absent, got: %s", body)
	}
}

// ut-docs#2410 review finding: a FiscalDeviceWindow with no device receipts
// AND no till tenders (e.g. the plugin never ran in this window) must
// render the explicit "no activity" text, not a false MATCH — the "none"
// text is present and the "match" text is absent.
func TestReportsPage_EODRowShowsFiscalDeviceEmptyState(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2026-01-01',
'{"day":"2026-01-01","sales_count":0,"net":0,"fiscal_device":{"serial":"","maker":"","z_nos":null,"mali_fis":0,"iade_fisi":0,"bilgi_fisi":0,"other":0,"total":0,"till_okc_tenders":0}}')`); err != nil {
		t.Fatal(err)
	}

	rec := getReportsTab(t, mux, "eod", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "No device receipts and no till tenders") {
		t.Fatalf("expected the empty-state text rendered, got: %s", body)
	}
	if strings.Contains(body, "Device receipts match the till's tenders") {
		t.Fatalf("expected no MATCH text for an empty window, got: %s", body)
	}
}

func TestReportsPage_ManagerOnlySectionsGatedByRole(t *testing.T) {
	// Set explicitly (not just left ambient/unset) so this test can't
	// silently pass or fail depending on the developer's shell environment.
	t.Setenv("UT_AUTH", "on")
	mux, _ := newReportsPageTestDeps(t)
	// ut-docs#3079: a request without "reports" (no session here) is now
	// refused by the page gate itself — 403 — rather than rendered with the
	// manager-only EOD tab hidden (that finer gate is still exercised for a
	// reports-granted cashier in TestReportsPage_CanViewShrinkageGatesTabButton).
	rec := getReportsPage(t, mux, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "/ui/reports/tab/eod") {
		t.Fatalf("expected the manager-only EOD tab hidden for a non-manager, got: %s", rec.Body.String())
	}
	// …and the fragment itself stays gated even when requested directly.
	rec = getReportsTab(t, mux, "eod", "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `name="time"`) {
		t.Fatalf("expected the manager-only EOD settings form hidden for a non-manager, got: %s", rec.Body.String())
	}
}

// Complements TestReportsPage_ManagerOnlySectionsGatedByRole's no-session
// negative case with the positive one: a REAL manager session (ut-docs#709 —
// canPerform()/Auth.Can(), not just the no-session short-circuit) must see
// the EOD tab and its settings form. Also covers super_admin (#554/#555's
// noted broadening vs. the old isManagerOrAuthOff gate, which only
// recognized manager/admin) — accepted and inert since nothing today
// creates a super_admin-role user.
func TestReportsPage_ManagerAndSuperAdminSessionsSeeEODTab(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	for _, role := range []string{"manager", "admin", "super_admin"} {
		t.Run(role, func(t *testing.T) {
			mux, _ := newReportsPageTestDeps(t)
			req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/reports", nil), auth.User{ID: "u1", Role: role})
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "/ui/reports/tab/eod") {
				t.Fatalf("expected the EOD tab offered to role=%s, got: %s", role, rec.Body.String())
			}

			req = auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/reports/tab/eod", nil), auth.User{ID: "u1", Role: role})
			rec = httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), `name="time"`) {
				t.Fatalf("expected the EOD settings form shown to role=%s, got: %s", role, rec.Body.String())
			}
		})
	}
}

// ut-docs#794 review finding (blocker): before this card, the EOD tab's
// entire body — including the Run/Print/Settings buttons checkOrElevate now
// gates — was hidden behind eod_report itself, the SAME action. A shop that
// grants `reports` to a role without also granting `eod_report` (exactly
// what the permission matrix, ut-docs#557's own sibling feature, exists to
// let a shop do) would see the elevation dialog become unreachable dead
// code: no button, nothing to click, nothing to approve. This pins the fix
// — the view gate (`reports`) and the run gate (`eod_report`) are
// independent, and a viewer without eod_report still gets the buttons
// (checkOrElevate is what actually stops them), but not the archived
// report rows (real money figures stay behind eod_report specifically).
func TestReportsPage_EODTabButtonsVisibleWithoutEODReportPermission(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()
	authRepo := data.NewAuthRepo(dp.Db)

	// A role that can view Reports but is explicitly NOT trusted to run/
	// approve EOD on its own — grant `reports`, leave `eod_report` denied
	// (cashier's default).
	if err := authRepo.SetRolePermission(ctx, nil, "cashier", "reports", true); err != nil {
		t.Fatal(err)
	}
	if err := dp.Settings.Set(ctx, keyEODEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	if err := dp.Settings.Set(ctx, keyEODTime, "22:30"); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2026-01-01','{"day":"2026-01-01","sales_count":3,"net":500}')`); err != nil {
		t.Fatal(err)
	}

	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/reports/tab/eod", nil), auth.User{ID: "u1", Role: "cashier"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `hx-post="/api/reports/eod/run"`) {
		t.Fatalf("expected the Run button visible to a reports-only viewer (checkOrElevate is the real gate, not this render), got: %s", body)
	}
	if !strings.Contains(body, `name="time"`) {
		t.Fatalf("expected the schedule form visible, got: %s", body)
	}
	if !strings.Contains(body, "22:30") {
		t.Fatalf("expected the REAL current schedule time shown (operational, not sensitive), got: %s", body)
	}
	if strings.Contains(body, "500") || strings.Contains(body, "£5.00") {
		t.Fatalf("expected the archived report's money figures NOT shown to a role without eod_report, got: %s", body)
	}
	// ut-docs#794 review finding (residual): the Reprint button is the
	// ONLY trigger for checkOrElevate on print/{period} — without this,
	// that site's elevation dialog is exactly as unreachable as the whole
	// tab was before the main fix.
	if !strings.Contains(body, `hx-post="/api/reports/eod/print/2026-01-01"`) {
		t.Fatalf("expected the Reprint button visible (without money columns) so print/{period}'s elevation dialog stays reachable, got: %s", body)
	}
}

func TestReportsPage_SeasonalCardRendersLunarBadgeAndCategoryRollup(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	// A categorized solar-window seller and an uncategorized lunar-window
	// one (-330d: inside lunar k=1 [-354,-326), outside solar [-365,-337)).
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO categories(id,name) VALUES('c1','Bakery')`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO items(id,sku,name,base_price,is_active,category_id) VALUES('bread','SKU-b','Sourdough',100,1,'c1')`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO items(id,sku,name,base_price,is_active) VALUES('dates','SKU-d','Fresh Dates',100,1)`); err != nil {
		t.Fatal(err)
	}
	seedSeasonalSale := func(saleID, itemID string, qty float64, daysAgo int) {
		t.Helper()
		if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES(?,?,'completed','sale','GBP',100,0,0,100,datetime('now',?))`,
			saleID, "R-"+saleID, fmt.Sprintf("-%d days", daysAgo)); err != nil {
			t.Fatal(err)
		}
		if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sale_lines(id,sale_id,line_no,item_id,name_snapshot,quantity,unit_price,line_discount,tax_rate_bp,tax_amount,total_before_tax,total_after_tax) VALUES(?,?,1,?,?,?,100,0,0,0,100,100)`,
			saleID+"-l1", saleID, itemID, "Line "+itemID, qty); err != nil {
			t.Fatal(err)
		}
	}
	seedSeasonalSale("sy1", "bread", 10, 360)
	seedSeasonalSale("sy2", "dates", 9, 330)

	rec := getReportsTab(t, mux, "forecast", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	// The lunar-window item renders with the lunar badge; the solar one doesn't.
	if !strings.Contains(body, "🌙") || !strings.Contains(body, "lunar") {
		t.Fatalf("expected the lunar badge on the lunar-window item, got: %s", body)
	}
	// Category rollup: heading, the real category, and the uncategorized bucket.
	if !strings.Contains(body, "By category") || !strings.Contains(body, "Bakery") || !strings.Contains(body, "Uncategorized") {
		t.Fatalf("expected the category rollup with Bakery + Uncategorized, got: %s", body)
	}
}

// The reports header's low-stock chip links straight to /inventory, so it
// must never disagree with what that page itself warns about
// (universaltill/ut-docs#85 — this duplicated flat-7-day check was found
// still un-updated by an independent review after inventory_page.go and
// alerts.go had already been made lead-time-aware). Same fixture shape as
// inventory_prediction_test.go's TestInventoryLeadTimeAwareWarnAndReorder:
// rate 2/day, 16 on hand → DaysLeft=8, a 10-day lead time — the flat
// "<=7" check misses this (8 > 7); the shared EffectiveWarnDays doesn't
// (8 <= 10).
func TestReportsPage_LowStockChipMatchesInventoryPageLeadTime(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO items(id,sku,name,base_price,is_active,lead_time_days) VALUES('it-slow','SKU-ship','Slow Ship',100,1,10)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO stock_locations(id,name) VALUES('loc-1','Shop floor')`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO inventory(id,item_id,location_id,quantity,updated_at) VALUES('inv-1','it-slow','loc-1',16,datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 14; i++ {
		saleID := fmt.Sprintf("s-%d", i)
		if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES(?,?,'completed','sale','GBP',400,0,0,400,datetime('now',?))`,
			saleID, "R-"+saleID, fmt.Sprintf("-%d days", i%9)); err != nil {
			t.Fatal(err)
		}
		if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sale_lines(id,sale_id,line_no,item_id,name_snapshot,quantity,unit_price,line_discount,tax_rate_bp,tax_amount,total_before_tax,total_after_tax) VALUES(?,?,1,'it-slow','Slow Ship',4,100,0,0,0,400,400)`,
			saleID+"-l1", saleID); err != nil {
			t.Fatal(err)
		}
	}

	rec := getReportsPage(t, mux, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `⚠ 1 `) || !strings.Contains(body, "chip-warn") {
		t.Fatalf("expected the reports header's low-stock chip to warn on exactly 1 item (DaysLeft=8 within its own 10-day lead time), got: %s", body)
	}
}

func TestReportsPage_SeasonalCategoryRollupHiddenWhenOnlyUncategorized(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO items(id,sku,name,base_price,is_active) VALUES('loose','SKU-l','Loose Leaf',100,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('sy1','R-sy1','completed','sale','GBP',100,0,0,100,datetime('now','-360 days'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sale_lines(id,sale_id,line_no,item_id,name_snapshot,quantity,unit_price,line_discount,tax_rate_bp,tax_amount,total_before_tax,total_after_tax) VALUES('sy1-l1','sy1',1,'loose','Loose Leaf',5,100,0,0,0,100,100)`); err != nil {
		t.Fatal(err)
	}

	rec := getReportsTab(t, mux, "forecast", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	// The seasonal card itself shows…
	if !strings.Contains(body, "Loose Leaf") {
		t.Fatalf("expected the seasonal card with the item, got: %s", body)
	}
	// …but a rollup that would only restate "Uncategorized" is suppressed.
	if strings.Contains(body, "By category") {
		t.Fatalf("expected the category rollup hidden when every item is uncategorized, got: %s", body)
	}
}

func TestReportsPage_WeekdayBarsNormalizeToBusiestAsFullWidth(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()
	// Weekday buckets derive from strftime('%w', created_at, 'localtime')
	// -- deterministic and timezone-stable relative to "now" (unlike the
	// hour buckets, which the review flagged as too UTC/localtime-fragile
	// to seed deterministically). Two sales today vs. one sale yesterday
	// (a DIFFERENT weekday, still within the 14-day window) makes "today"
	// busiest at 100% and "yesterday" at 50%.
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('s1','R001','completed','sale','GBP',100,0,0,100,datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('s2','R002','completed','sale','GBP',100,0,0,100,datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('s3','R003','completed','sale','GBP',100,0,0,100,datetime('now','-1 day'))`); err != nil {
		t.Fatal(err)
	}

	rec := getReportsTab(t, mux, "sales-trend", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "inline-size:100%") {
		t.Fatalf("expected the busiest weekday bar normalized to 100%%, got: %s", body)
	}
	if !strings.Contains(body, "inline-size:50%") {
		t.Fatalf("expected the less-busy weekday bar normalized to 50%%, got: %s", body)
	}
}

// The whole point of ut-docs#401: heavy report queries must NOT run on page
// load. A distinctively-named top seller proves it — its name can only reach
// the response body via TopItems, so it must be absent from GET /reports and
// present only in the items tab fragment.
func TestReportsPage_TopItemsDeferredToItemsTab(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO items(id,sku,name,base_price,is_active) VALUES('zz1','SKU-zz','Zzyzx Distinctive Top Item',100,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('s1','R001','completed','sale','GBP',100,0,0,100,datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sale_lines(id,sale_id,line_no,item_id,name_snapshot,quantity,unit_price,line_discount,tax_rate_bp,tax_amount,total_before_tax,total_after_tax) VALUES('s1-l1','s1',1,'zz1','Zzyzx Distinctive Top Item',3,100,0,0,0,100,100)`); err != nil {
		t.Fatal(err)
	}

	rec := getReportsPage(t, mux, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "Zzyzx Distinctive Top Item") {
		t.Fatalf("expected the top-items query deferred (item name absent from the initial page), got: %s", rec.Body.String())
	}

	rec = getReportsTab(t, mux, "items", "?days=14")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Zzyzx Distinctive Top Item") {
		t.Fatalf("expected the top seller in the items tab fragment, got: %s", rec.Body.String())
	}
}

func TestReportsTabs_AllNamedTabsReturn200(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newReportsPageTestDeps(t)
	for _, name := range []string{"sales-trend", "items", "tax", "forecast", "payments", "eod", "tips", "shrinkage", "online-channels"} {
		rec := getReportsTab(t, mux, name, "?days=14")
		if rec.Code != http.StatusOK {
			t.Fatalf("tab %q: expected 200, got %d: %s", name, rec.Code, rec.Body.String())
		}
	}
}

func TestReportsTabs_DaysParamHonored(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	// A sale 5 days ago: inside a 14-day window, outside a 2-day one.
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO items(id,sku,name,base_price,is_active) VALUES('zz1','SKU-zz','Zzyzx Windowed Item',100,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('s1','R001','completed','sale','GBP',100,0,0,100,datetime('now','-5 days'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sale_lines(id,sale_id,line_no,item_id,name_snapshot,quantity,unit_price,line_discount,tax_rate_bp,tax_amount,total_before_tax,total_after_tax) VALUES('s1-l1','s1',1,'zz1','Zzyzx Windowed Item',3,100,0,0,0,100,100)`); err != nil {
		t.Fatal(err)
	}

	rec := getReportsTab(t, mux, "items", "?days=14")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Zzyzx Windowed Item") {
		t.Fatalf("expected the 5-day-old sale inside the 14-day window, got: %s", rec.Body.String())
	}

	rec = getReportsTab(t, mux, "items", "?days=2")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "Zzyzx Windowed Item") {
		t.Fatalf("expected the 5-day-old sale outside the 2-day window, got: %s", rec.Body.String())
	}
}

// ut-docs#519: ?period=month&anchor=... resolves a real calendar month
// end-to-end, independent of the rolling ?days= window — a sale from three
// months ago (outside any sane ?days= value) must still show up when its
// own month is anchored, and a sale just outside that month must not.
func TestReportsTabs_PeriodMonthAnchorSelectsCalendarMonth(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO items(id,sku,name,base_price,is_active) VALUES('jul1','SKU-jul','July Only Item',100,1)`); err != nil {
		t.Fatal(err)
	}
	// Inside July 2026: the 15th at noon.
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('s-jul','R-JUL','completed','sale','GBP',100,0,0,100,'2026-07-15 12:00:00')`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sale_lines(id,sale_id,line_no,item_id,name_snapshot,quantity,unit_price,line_discount,tax_rate_bp,tax_amount,total_before_tax,total_after_tax) VALUES('s-jul-l1','s-jul',1,'jul1','July Only Item',1,100,0,0,0,100,100)`); err != nil {
		t.Fatal(err)
	}
	// Just outside July: August 1st, 00:00:00 (the exclusive boundary itself).
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('s-aug','R-AUG','completed','sale','GBP',100,0,0,100,'2026-08-01 00:00:00')`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sale_lines(id,sale_id,line_no,item_id,name_snapshot,quantity,unit_price,line_discount,tax_rate_bp,tax_amount,total_before_tax,total_after_tax) VALUES('s-aug-l1','s-aug',1,'jul1','July Only Item',1,100,0,0,0,100,100)`); err != nil {
		t.Fatal(err)
	}

	rec := getReportsTab(t, mux, "items", "?period=month&anchor=2026-07-15")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "July Only Item") {
		t.Fatalf("expected July's own sale inside the anchored month, got: %s", body)
	}
	// Only ONE of the two sales (qty 1) should count, not both — the August
	// row (sitting exactly on the exclusive month boundary) must not leak
	// in and double the quantity to ×2.
	if strings.Contains(body, "×2") {
		t.Fatalf("expected qty 1 (July only, August excluded at the boundary), got a doubled ×2: %s", body)
	}
}

// ut-docs#519: the reports.business_day_start setting shifts a "day"
// period's boundary — a sale just after midnight but before the configured
// boundary counts toward the PREVIOUS business day, not "today".
func TestReportsPage_BusinessDayStart_ShiftsDayPeriodBoundary(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if err := dp.Settings.Set(ctx, keyReportsBusinessDayStart, "06:00"); err != nil {
		t.Fatal(err)
	}

	// A sale at 02:00 local "today" — with a 06:00 boundary this belongs to
	// YESTERDAY's business day, so anchor=yesterday (period=day) must show
	// it and anchor=today (i.e. no anchor, "now") must not.
	twoAM := time.Date(time.Now().Year(), time.Now().Month(), time.Now().Day(), 2, 0, 0, 0, time.Local)
	if twoAM.After(time.Now()) {
		// Guard: only meaningful if "now" is actually past 02:00 local.
		t.Skip("test needs to run after 02:00 local time")
	}
	yesterday := twoAM.AddDate(0, 0, -1).Format("2006-01-02")
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO items(id,sku,name,base_price,is_active) VALUES('lt1','SKU-lt','Late Night Item',100,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES('s-lt','R-LT','completed','sale','GBP',100,0,0,100,?)`,
		twoAM.UTC().Format("2006-01-02 15:04:05")); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sale_lines(id,sale_id,line_no,item_id,name_snapshot,quantity,unit_price,line_discount,tax_rate_bp,tax_amount,total_before_tax,total_after_tax) VALUES('s-lt-l1','s-lt',1,'lt1','Late Night Item',1,100,0,0,0,100,100)`); err != nil {
		t.Fatal(err)
	}

	rec := getReportsTab(t, mux, "items", "?period=day&anchor="+yesterday)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Late Night Item") {
		t.Fatalf("02:00 sale with a 06:00 business-day boundary must count toward the PREVIOUS business day, got: %s", rec.Body.String())
	}
}

func TestReportsTabs_UnknownNameReturns404(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newReportsPageTestDeps(t)
	rec := getReportsTab(t, mux, "nonsense", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for an unknown tab, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestReportsPage_TabNavWiredToFragmentRoutes(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newReportsPageTestDeps(t)
	rec := getReportsPage(t, mux, "?days=30")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, name := range []string{"sales-trend", "items", "tax", "forecast", "payments", "eod", "tips"} {
		want := `hx-get="/ui/reports/tab/` + name + `?days=30"`
		if !strings.Contains(body, want) {
			t.Fatalf("expected the tab nav to contain %s, got: %s", want, body)
		}
	}
	if !strings.Contains(body, `id="report-tab-panel"`) {
		t.Fatalf("expected the empty tab panel container, got: %s", body)
	}
	// No tab may auto-fire on page load — a load trigger would defeat the
	// entire deferral. (The base layout has its own unrelated load-triggered
	// elements, so only inspect elements pointing at the tab fragments.)
	for _, line := range strings.Split(body, "\n") {
		if strings.Contains(line, "/ui/reports/tab/") && strings.Contains(line, "hx-trigger") {
			t.Fatalf("expected no explicit hx-trigger on tab buttons (click is the default; load would defeat deferral), got: %s", line)
		}
	}
}

// ut-docs#519 review finding (blocking): the picker's date input and the
// tab buttons' ?anchor= query string used to be computed by two independent
// functions (reportAnchorParam vs. parseReportWindow's own internal
// anchorDate) that could disagree once a business-day boundary was
// configured — the picker showing one date while every tab silently queried
// a different (often not-yet-started, empty) window. Both now read the same
// resolved reportWindow.Anchor, so this asserts they can never drift apart
// again, independent of what the actual date happens to be.
func TestReportsPage_PickerAnchorMatchesTabQueryStringAnchor(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newReportsPageTestDeps(t)

	// ut-docs#1976: an anchor-less ?period=day is the "Today" preset, so
	// the anchor the header shows lives on the active chip rather than the
	// date input; ?period=year (Custom) still renders the date input. Both
	// must agree with the anchor the tabs query.
	for _, c := range []struct {
		period string
		anchor *regexp.Regexp
	}{
		{"day", regexp.MustCompile(`href="/reports\?period=day&(?:amp;)?anchor=([0-9-]+)"\s+aria-current="true"`)},
		{"year", regexp.MustCompile(`name="anchor" value="([^"]+)"`)},
	} {
		rec := getReportsPage(t, mux, "?period="+c.period)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		body := rec.Body.String()

		m := c.anchor.FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("period=%s: expected the header's anchor, got: %s", c.period, body)
		}
		pickerAnchor := m[1]

		tabM := regexp.MustCompile(`/ui/reports/tab/items\?period=` + c.period + `&amp;anchor=([0-9-]+)`).FindStringSubmatch(body)
		if tabM == nil {
			t.Fatalf("expected the items tab's hx-get to carry period=%s&anchor=..., got: %s", c.period, body)
		}
		tabAnchor := tabM[1]

		if pickerAnchor != tabAnchor {
			t.Fatalf("period=%s: header anchor %q and tab query-string anchor %q must agree — a mismatch means clicking a tab queries a different window than the KPIs above it", c.period, pickerAnchor, tabAnchor)
		}
	}
}

// ut-docs#519 review finding (blocking): the eod tab's business_day_start
// setting was validated and saved on write, but never read back on render —
// the input always showed blank, so saving the Day-end settings panel for
// any reason (even just toggling the auto-run checkbox) silently wiped the
// boundary back to midnight the next time the form posted its blank field.
func TestReportsTabs_EOD_BusinessDayStartRoundTrips(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if err := dp.Settings.Set(ctx, keyReportsBusinessDayStart, "06:30"); err != nil {
		t.Fatal(err)
	}

	rec := getReportsTab(t, mux, "eod", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `name="business_day_start" value="06:30"`) {
		t.Fatalf("expected the saved business_day_start to round-trip into the rendered field, got: %s", body)
	}
}

// ut-docs#1650: the printed-article settings round-trip into the EOD tab's
// form the same way business_day_start does above — both the mode select's
// "selected" option and the cap number input's value.
func TestReportsTabs_EOD_ArticlePrintSettingsRoundTrip(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if err := dp.Settings.Set(ctx, keyEODArticlePrintMode, "off"); err != nil {
		t.Fatal(err)
	}
	if err := dp.Settings.Set(ctx, keyEODArticlePrintCap, "45"); err != nil {
		t.Fatal(err)
	}

	rec := getReportsTab(t, mux, "eod", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `<option value="off" selected>`) {
		t.Fatalf("expected the saved article_print_mode (off) selected in the rendered field, got: %s", body)
	}
	if !strings.Contains(body, `name="article_print_cap" min="1" max="999" style="width:5rem" value="45"`) {
		t.Fatalf("expected the saved article_print_cap to round-trip into the rendered field, got: %s", body)
	}
}

// ut-docs#964: the "tips" tab's received-vs-allocated summary — "received"
// (payments.tip_amount on a completed sale, tip_recipient='employee') and
// "allocated" (worker_allocations, this ADR-0063 ledger) are two
// independent figures, so this seeds both sides distinctly and checks each
// renders, not just that the tab returns 200.
func TestReportsPage_TipsTabShowsReceivedVsAllocated(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('worker1','worker1','Worker One','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,cashier_id,created_at) VALUES('s1','R001','completed','sale','GBP',1000,0,0,1000,'worker1',datetime('now'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO payments(id,sale_id,method_id,amount,currency,change_given,tip_amount,tip_recipient,paid_at,local_date) VALUES('p1','s1','cash',1000,'GBP',0,500,'employee',datetime('now'),date('now','localtime'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note,local_date) VALUES('wa1','tip','','worker1',300,datetime('now'),'shift payout',date('now','localtime'))`); err != nil {
		t.Fatal(err)
	}

	rec := getReportsTab(t, mux, "tips", "?days=14")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "£5.00") {
		t.Fatalf("expected tip received (£5.00) rendered, got: %s", body)
	}
	if !strings.Contains(body, "£3.00") {
		t.Fatalf("expected tip allocated (£3.00) rendered, got: %s", body)
	}
}

// ut-docs#1894: the tips tab's allocation-detail AllocatedAt column now
// renders through the locale-aware `datetime` template func instead of the
// raw RFC3339 string, same pattern as journal's #1632 fix.
func TestReportsPage_TipsTabRendersLocaleFormattedAllocatedAt(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	orig := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = orig })

	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('worker1','worker1','Worker One','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	// Within the tab's default 14-day window (relative to "now") rather
	// than a fixed calendar date, so this test doesn't go stale.
	allocatedAt := time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Minute)
	localDate := allocatedAt.Format("2006-01-02")
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note,local_date) VALUES('wa1','tip','','worker1',300,?,'shift payout',?)`,
		allocatedAt.Format(time.RFC3339), localDate); err != nil {
		t.Fatal(err)
	}

	rec := getReportsTab(t, mux, "tips", "?days=14&lang=de-DE")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	rawTimestamp := allocatedAt.Format(time.RFC3339)
	if strings.Contains(body, rawTimestamp) {
		t.Fatalf("tips tab must not show the raw RFC3339 timestamp: %s", body)
	}
	wantFormatted := allocatedAt.Format("02.01.2006 15:04")
	if !strings.Contains(body, wantFormatted) {
		t.Fatalf("tips tab must show the de-DE-formatted AllocatedAt (%s): %s", wantFormatted, body)
	}
}

// ut-docs#1274: reports_tab_tips.html's #tips-amount field hardcoded a fixed
// 2-decimal pattern/placeholder regardless of the shop's real configured
// currency, same defect class as shifts.html (see
// TestShiftsPage_LabelsAndPatternsAreCurrencyAware) -- on a 0-decimal
// currency the old pattern rejected a valid integer amount like "500".
func TestReportsPage_TipsTabRecordFieldPatternIsCurrencyAware(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newReportsPageTestDeps(t)

	httpx.InitCurrency("GBP")
	body := getReportsTab(t, mux, "tips", "?days=14").Body.String()
	if !strings.Contains(body, "(£)") {
		t.Fatalf("expected the GBP symbol in the tips-amount label, got:\n%s", body)
	}
	if !strings.Contains(body, `pattern="[0-9٠-٩۰-۹]+([.,٫][0-9٠-٩۰-۹]{1,2})?" data-money-local`) {
		t.Fatalf("expected the 2-decimal pattern for GBP, got:\n%s", body)
	}
	if !strings.Contains(body, `placeholder="0.00"`) {
		t.Fatalf("expected the 2-decimal placeholder for GBP, got:\n%s", body)
	}

	httpx.InitCurrency("IRT")
	// ut-docs#5410: these pin the symbol (word) form; auto shows the code.
	httpx.InitCurrencyDisplay("symbol")
	t.Cleanup(func() { httpx.InitCurrencyDisplay("") })
	t.Cleanup(func() { httpx.InitCurrency("GBP") }) // ut-docs#970 convention: process-global, reset for later tests in this package.
	body = getReportsTab(t, mux, "tips", "?days=14").Body.String()
	if !strings.Contains(body, "(تومان)") {
		t.Fatalf("expected the IRT symbol in the tips-amount label, got:\n%s", body)
	}
	if strings.Contains(body, "(£)") {
		t.Fatalf("expected NO leftover GBP symbol on the tips-amount label once currency is 0-decimal, got:\n%s", body)
	}
	if !strings.Contains(body, `pattern="[0-9٠-٩۰-۹]+"`) {
		t.Fatalf("expected the 0-decimal (integer-only) pattern for IRT, got:\n%s", body)
	}
	if strings.Contains(body, `pattern="[0-9٠-٩۰-۹]+([.,٫][0-9٠-٩۰-۹]{1,2})?"`) {
		t.Fatalf("expected NO 2-decimal pattern left over once currency is 0-decimal, got:\n%s", body)
	}
	if !strings.Contains(body, `placeholder="0"`) {
		t.Fatalf("expected the 0-decimal placeholder for IRT, got:\n%s", body)
	}
	if strings.Contains(body, `placeholder="0.00"`) {
		t.Fatalf("expected NO 2-decimal placeholder left over once currency is 0-decimal, got:\n%s", body)
	}
}

// A role holding `reports` but not `worker_allocation` (the cashier default)
// must still see the tab's totals — same visibility split EOD's own
// IsManager/CanRunEOD gating uses — but not the row-level detail table, the
// record-a-payout form, or the export link, since those expose or let
// someone write individual workers' payout records.
func TestReportsPage_TipsTabRecordFormGatedOnWorkerAllocationPermission(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()
	authRepo := data.NewAuthRepo(dp.Db)

	// A role that can view Reports but is not trusted to record/export
	// worker payouts -- grant `reports`, leave `worker_allocation` denied
	// (cashier's default).
	if err := authRepo.SetRolePermission(ctx, nil, "cashier", "reports", true); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note,local_date) VALUES('wa1','tip','','u1',300,datetime('now'),'',date('now','localtime'))`); err != nil {
		t.Fatal(err)
	}

	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/reports/tab/tips", nil), auth.User{ID: "u1", Role: "cashier"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "£3.00") {
		t.Fatalf("expected the allocated total visible under `reports` alone, got: %s", body)
	}
	if strings.Contains(body, `hx-post="/api/reports/worker-allocations"`) {
		t.Fatalf("expected the record-payout form hidden without worker_allocation, got: %s", body)
	}
	if strings.Contains(body, "/api/reports/worker-allocations/export") {
		t.Fatalf("expected the export link hidden without worker_allocation, got: %s", body)
	}

	// A manager holds worker_allocation (migration 066) and must see both.
	req = auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/reports/tab/tips", nil), auth.User{ID: "m1", Role: "manager"})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body = rec.Body.String()
	if !strings.Contains(body, `hx-post="/api/reports/worker-allocations"`) {
		t.Fatalf("expected the record-payout form visible for a manager, got: %s", body)
	}
	if !strings.Contains(body, "/api/reports/worker-allocations/export") {
		t.Fatalf("expected the export link visible for a manager, got: %s", body)
	}
}

// ut-docs#1273: the record-payout form targets #report-tab-panel (a full
// tab re-render on success), so htmx's default "never swap a non-2xx
// response" behavior would otherwise drop every validation/save error
// silently instead of surfacing it — the button would appear to do
// nothing. Pins the rendered wiring that fixes this: a dedicated result
// element plus a `htmx:responseError` listener scoped to the form itself.
func TestReportsPage_TipsTabRecordFormWiresResponseErrorHandler(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, _ := newReportsPageTestDeps(t)

	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/reports/tab/tips", nil), auth.User{ID: "m1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `id="tips-record-form"`) {
		t.Fatalf("expected the record-payout form to carry a stable id for the error handler to bind to, got: %s", body)
	}
	if !strings.Contains(body, `id="tips-result"`) {
		t.Fatalf("expected a dedicated result element for surfacing a save/validation error, got: %s", body)
	}
	if !strings.Contains(body, "htmx:responseError") {
		t.Fatalf("expected a htmx:responseError handler wired for the record-payout form, got: %s", body)
	}
}

// Independent review, ut-docs#964 blocker 2: a role holding `reports` but
// not `worker_allocation` must NOT be able to read one named worker's
// totals via ?cashier=, even though the tab renders a worker picker
// populated with every user for a worker_allocation-holding session — a
// reports-only session gets the shop-wide total regardless of what it puts
// on the query string. Confirms the fix pins the exact leak the review
// reproduced ("read worker2's £42.42 payout total via ?cashier=worker2" as
// a `reports`-only session, two clicks in the normal UI).
func TestReportsPage_TipsTabCashierFilterIgnoredWithoutWorkerAllocationPermission(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()
	authRepo := data.NewAuthRepo(dp.Db)

	if err := authRepo.SetRolePermission(ctx, nil, "cashier", "reports", true); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note,local_date) VALUES('wa1','tip','','worker1',300,datetime('now'),'',date('now','localtime'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note,local_date) VALUES('wa2','tip','','worker2',4242,datetime('now'),'',date('now','localtime'))`); err != nil {
		t.Fatal(err)
	}

	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/reports/tab/tips?cashier=worker2", nil), auth.User{ID: "u1", Role: "cashier"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	// Shop-wide total (£3.00 + £42.42 = £45.42), NOT worker2's isolated
	// £42.42 -- proves ?cashier= was ignored, not honored.
	if !strings.Contains(body, "£45.42") {
		t.Fatalf("expected the shop-wide total (?cashier= ignored for a reports-only session), got: %s", body)
	}
	if strings.Contains(body, "£42.42") {
		t.Fatalf("LEAK: expected worker2's isolated total NOT shown to a reports-only session via ?cashier=, got: %s", body)
	}
	// The picker itself must also be absent (it's gated under CanRecord in
	// the template now, not just its effect on the query).
	if strings.Contains(body, `name="cashier"`) {
		t.Fatalf("expected the worker filter picker hidden without worker_allocation, got: %s", body)
	}
}

func workerAllocationCount(t *testing.T, dp *common.Deps) int {
	t.Helper()
	var n int
	if err := dp.Db.QueryRowContext(t.Context(), `SELECT count(*) FROM worker_allocations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A valid POST persists a row and the re-rendered tab reflects the updated
// allocated total immediately (the htmx swap target).
func TestReportsPage_RecordWorkerAllocation_ValidPayoutPersistsAndRefreshesTab(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('worker1','worker1','Worker One','cashier',1)`); err != nil {
		t.Fatal(err)
	}

	today := time.Now().Format("2006-01-02")
	form := url.Values{
		"date":        {today},
		"cashier_id":  {"worker1"},
		"source_type": {"tip"},
		"amount":      {"1234"},
		"note":        {"shift-end payout"},
	}
	rec := postForm(mux, "/api/reports/worker-allocations", form, &auth.User{ID: "mgr1", Role: "manager"})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "£12.34") {
		t.Fatalf("expected the refreshed tab to show the new allocated total (£12.34), got: %s", rec.Body.String())
	}

	if n := workerAllocationCount(t, dp); n != 1 {
		t.Fatalf("expected 1 worker_allocations row, got %d", n)
	}
	var sourceType, cashierID, note string
	var amount int64
	if err := dp.Db.QueryRowContext(ctx, `SELECT source_type, cashier_id, amount_minor, note FROM worker_allocations`).
		Scan(&sourceType, &cashierID, &amount, &note); err != nil {
		t.Fatal(err)
	}
	if sourceType != "tip" || cashierID != "worker1" || amount != 1234 || note != "shift-end payout" {
		t.Fatalf("unexpected persisted row: type=%s cashier=%s amount=%d note=%s", sourceType, cashierID, amount, note)
	}

	// The write must also be audited (ADR-0063/#964's own record-keeping
	// point — a payout with no audit trail is not a usable statutory record).
	var auditCount int
	if err := dp.Db.QueryRowContext(ctx, `SELECT count(*) FROM audit_log WHERE action = 'worker_allocation_recorded'`).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if auditCount != 1 {
		t.Fatalf("expected 1 worker_allocation_recorded audit entry, got %d", auditCount)
	}
}

// Each of these is rejected with 400 and writes nothing — a future date (a
// payout record documents money already paid, never a promise), an unknown
// cashier_id, a source_type outside the accepted set, a pool distribution
// with a missing or unknown pool_id (ut-docs#988), and a non-positive
// amount.
func TestReportsPage_RecordWorkerAllocation_InvalidInputsRejectedAndWriteNothing(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('worker1','worker1','Worker One','cashier',1)`); err != nil {
		t.Fatal(err)
	}

	today := time.Now().Format("2006-01-02")
	tomorrow := time.Now().AddDate(0, 0, 1).Format("2006-01-02")
	manager := &auth.User{ID: "mgr1", Role: "manager"}

	cases := []struct {
		name string
		form url.Values
	}{
		{"future date", url.Values{"date": {tomorrow}, "cashier_id": {"worker1"}, "source_type": {"tip"}, "amount": {"100"}}},
		{"unknown cashier", url.Values{"date": {today}, "cashier_id": {"does-not-exist"}, "source_type": {"tip"}, "amount": {"100"}}},
		{"bad source_type", url.Values{"date": {today}, "cashier_id": {"worker1"}, "source_type": {"gift"}, "amount": {"100"}}},
		// ut-docs#988: "yuzde_usulu_pool" is now an ACCEPTED source_type
		// (this case used to prove it was rejected outright), but only
		// with a pool_id naming a real recorded collection — a
		// distribution must never point at a pool that doesn't exist.
		{"pool distribution with no pool_id", url.Values{"date": {today}, "cashier_id": {"worker1"}, "source_type": {"yuzde_usulu_pool"}, "amount": {"100"}}},
		{"pool distribution with unknown pool_id", url.Values{"date": {today}, "cashier_id": {"worker1"}, "source_type": {"yuzde_usulu_pool"}, "amount": {"100"}, "pool_id": {"does-not-exist"}}},
		{"zero amount", url.Values{"date": {today}, "cashier_id": {"worker1"}, "source_type": {"tip"}, "amount": {"0"}}},
		{"negative amount", url.Values{"date": {today}, "cashier_id": {"worker1"}, "source_type": {"tip"}, "amount": {"-50"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := postForm(mux, "/api/reports/worker-allocations", c.form, manager)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
			}
		})
	}
	if n := workerAllocationCount(t, dp); n != 0 {
		t.Fatalf("expected no rows written by any rejected request, got %d", n)
	}
}

// The CSV export returns the right headers and contains a recorded row's
// data — mirrors eod_api.go's own archive/export CSV precedent.
func TestReportsPage_WorkerAllocationExport_ReturnsCSVWithRecordedRow(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('worker1','worker1','Worker One','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note,local_date) VALUES('wa1','tip','','worker1',1234,'2026-08-25T18:00:00Z','shift payout',date('2026-08-25T18:00:00Z','localtime'))`); err != nil {
		t.Fatal(err)
	}

	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/api/reports/worker-allocations/export?from=2026-08-25&to=2026-08-25", nil), auth.User{ID: "mgr1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/csv" {
		t.Fatalf("expected Content-Type text/csv, got %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment") {
		t.Fatalf("expected Content-Disposition attachment, got %q", cd)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Worker One") {
		t.Fatalf("expected the worker's display name in the export, got: %s", body)
	}
	if !strings.Contains(body, "1234") {
		t.Fatalf("expected the raw minor-unit amount in the export, got: %s", body)
	}
	if !strings.Contains(body, "shift payout") {
		t.Fatalf("expected the note in the export, got: %s", body)
	}

	var auditCount int
	if err := dp.Db.QueryRowContext(ctx, `SELECT count(*) FROM audit_log WHERE action = 'worker_allocation_exported'`).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if auditCount != 1 {
		t.Fatalf("expected 1 worker_allocation_exported audit entry, got %d", auditCount)
	}
}

// A session lacking `worker_allocation` gets 403 from both the record POST
// and the export GET — the same permission gates both, per #964's brief.
func TestReportsPage_WorkerAllocation_ForbiddenWithoutPermission(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('worker1','worker1','Worker One','cashier',1)`); err != nil {
		t.Fatal(err)
	}

	cashier := &auth.User{ID: "u1", Role: "cashier"}
	today := time.Now().Format("2006-01-02")
	form := url.Values{"date": {today}, "cashier_id": {"worker1"}, "source_type": {"tip"}, "amount": {"100"}}
	rec := postForm(mux, "/api/reports/worker-allocations", form, cashier)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 from POST, got %d: %s", rec.Code, rec.Body.String())
	}
	if n := workerAllocationCount(t, dp); n != 0 {
		t.Fatalf("expected no row written by a forbidden POST, got %d", n)
	}

	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/api/reports/worker-allocations/export?from=2026-08-25&to=2026-08-25", nil), *cashier)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 from export GET, got %d: %s", rec.Code, rec.Body.String())
	}
}

// A regression guard on the window round-trip: parseReportWindow/
// renderTipsTab read r.URL.Query() (the GET-tab route's own convention),
// which would be empty on this POST's body-encoded fields if the handler
// didn't explicitly copy them onto r.URL.RawQuery before re-rendering —
// silently resetting the just-posted-from window/cashier filter back to
// the 14-day/all-workers default instead of keeping what the operator had
// open. Seeds an allocation outside the default 14-day window but inside a
// wider one, and a second worker's allocation, to prove the SAME period and
// cashier filter the record form re-submitted are honored on the refresh.
func TestReportsPage_RecordWorkerAllocation_RefreshedTabKeepsWindowAndCashierFilter(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('worker1','worker1','Worker One','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('worker2','worker2','Worker Two','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	// 30 days ago: outside the 14-day default, inside a 90-day window.
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note,local_date) VALUES('wa-old','tip','','worker1',700,datetime('now','-30 days'),'',date('now','-30 days','localtime'))`); err != nil {
		t.Fatal(err)
	}
	// Today, but a DIFFERENT worker -- must be excluded by the cashier filter.
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note,local_date) VALUES('wa-other','tip','','worker2',999,datetime('now'),'',date('now','localtime'))`); err != nil {
		t.Fatal(err)
	}

	today := time.Now().Format("2006-01-02")
	form := url.Values{
		"date":        {today},
		"cashier_id":  {"worker1"},
		"source_type": {"tip"},
		"amount":      {"100"},
		"days":        {"90"},
		"cashier":     {"worker1"},
	}
	rec := postForm(mux, "/api/reports/worker-allocations", form, &auth.User{ID: "mgr1", Role: "manager"})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	// £8.00 = 700 (30-days-ago) + 100 (just posted) for worker1 only, over a
	// 90-day window -- proves BOTH the wider window and the cashier filter
	// survived the refresh, not just one of the two.
	if !strings.Contains(body, "£8.00") {
		t.Fatalf("expected the refreshed tab to keep the 90-day window and worker1 filter (£8.00 = £7.00 + £1.00), got: %s", body)
	}
	if strings.Contains(body, "£9.99") {
		t.Fatalf("expected worker2's allocation excluded by the re-submitted cashier filter, got: %s", body)
	}
}

// Independent review, ut-docs#964 blocker 1: pins workerAllocationRequestedAt
// against a fixed, non-UTC nowLocal so this is deterministic regardless of
// the host's real TZ or wall clock at test time (the original inline
// version mixed a UTC "today" comparison with a local instant construction,
// so a manager's own local "today" could be rejected as future, or a real
// local tomorrow silently accepted, depending on which side of UTC midnight
// the shop's offset put them on).
func TestWorkerAllocationRequestedAt_LocalTodayNotRejectedAsFuture(t *testing.T) {
	// UTC+3 (Turkey/ADR-0063's own named market) at 01:30 local -- UTC is
	// still 22:30 the PREVIOUS day, so a UTC-based "today" check would see
	// this local date as tomorrow and reject it.
	loc, err := time.LoadLocation("Europe/Istanbul")
	if err != nil {
		t.Skipf("tzdata for Europe/Istanbul unavailable: %v", err)
	}
	nowLocal := time.Date(2026, 8, 25, 1, 30, 0, 0, loc)

	allocatedAt, isFuture, err := workerAllocationRequestedAt("2026-08-25", nowLocal)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if isFuture {
		t.Fatal("the shop's own local today must not be rejected as future")
	}

	// The stored instant, read back through the SAME local location (the
	// repo's date(allocated_at,'localtime') equivalent for this offset),
	// must resolve to exactly the picked date -- not a neighbouring day.
	parsed, err := time.Parse(time.RFC3339, allocatedAt)
	if err != nil {
		t.Fatalf("stored allocatedAt %q did not parse as RFC3339: %v", allocatedAt, err)
	}
	if got := parsed.In(loc).Format("2006-01-02"); got != "2026-08-25" {
		t.Fatalf("allocatedAt %s resolves to local date %s, want 2026-08-25", allocatedAt, got)
	}
}

func TestWorkerAllocationRequestedAt_LocalTomorrowRejectedAsFuture(t *testing.T) {
	// UTC-7 (Pacific, an Americas market on the other side of the same
	// bug): at 20:00 local, UTC is already 03:00 the NEXT day, so a
	// UTC-based "today" check would let a real local tomorrow through.
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Skipf("tzdata for America/Los_Angeles unavailable: %v", err)
	}
	nowLocal := time.Date(2026, 8, 24, 20, 0, 0, 0, loc)

	_, isFuture, err := workerAllocationRequestedAt("2026-08-25", nowLocal)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !isFuture {
		t.Fatal("the shop's own local tomorrow must be rejected as future")
	}
}

func TestWorkerAllocationRequestedAt_MalformedDateRejected(t *testing.T) {
	if _, _, err := workerAllocationRequestedAt("not-a-date", time.Now()); err == nil {
		t.Fatal("expected an error for a malformed date")
	}
}

// TestWorkerAllocationDateRange_MapsThroughBusinessDayBoundary is the
// regression test for ut-docs#1020 item 6: workerAllocationDateRange used
// to format window.To.Add(-time.Second) directly, which is only correct
// when the business day starts at midnight. With any other start (e.g.
// 06:00), a single ?period=day report's window resolves to
// [day 06:00, day+1 06:00) and formatting the decremented upper bound
// directly yields "day+1", not "day" — so a one-day report's own date
// range spanned TWO calendar days, and a ?period=month report spilled one
// day into the following month. Every payout on that spillover day was
// then double-counted: present in both the report it belongs to and the
// next one. Fixed by mapping both ends through businessDateFor — the SAME
// boundary parseReportWindow itself built the window from.
func TestWorkerAllocationDateRange_MapsThroughBusinessDayBoundary(t *testing.T) {
	cases := []struct {
		name             string
		query            string
		bizStart         string
		wantFrom, wantTo string
	}{
		{"day at midnight", "?period=day&anchor=2026-08-25", "", "2026-08-25", "2026-08-25"},
		{"day at 06:00", "?period=day&anchor=2026-08-25", "06:00", "2026-08-25", "2026-08-25"},
		{"month at midnight", "?period=month&anchor=2026-08-25", "", "2026-08-01", "2026-08-31"},
		{"month at 06:00", "?period=month&anchor=2026-08-25", "06:00", "2026-08-01", "2026-08-31"},
		{"week at 06:00", "?period=week&anchor=2026-08-25", "06:00", "2026-08-24", "2026-08-30"},
		{"year at 06:00", "?period=year&anchor=2026-08-25", "06:00", "2026-01-01", "2026-12-31"}, // fixed-date:ok expected window for fixed anchor 2026-08-25, no clock
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/ui/reports/tab/tips"+c.query, nil)
			window := parseReportWindow(req, c.bizStart, time.Monday)
			gotFrom, gotTo := workerAllocationDateRange(window)
			if gotFrom != c.wantFrom || gotTo != c.wantTo {
				t.Fatalf("window [%s, %s) -> dates %s..%s, want %s..%s",
					window.From.Format(time.RFC3339), window.To.Format(time.RFC3339), gotFrom, gotTo, c.wantFrom, c.wantTo)
			}
		})
	}
}

// TestReportsPage_WorkerAllocationExport_EscapesFormulaInjection is the
// regression test for ut-docs#1020 item 2: encoding/csv quotes correctly
// (not a parsing bug), but a manager-typed note or a worker's own display
// name starting with =, +, -, or @ becomes a LIVE FORMULA when the export
// is opened in Excel/Sheets — the help text explicitly frames this export
// as for "a worker, an accountant, or anyone else" to open. csvSafe
// prefixes such a field with a leading apostrophe, defusing it while
// keeping the value readable.
func TestReportsPage_WorkerAllocationExport_EscapesFormulaInjection(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('worker1','worker1','=cmd|''/c calc''!A1','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note,local_date) VALUES('wa1','tip','','worker1',500,'2026-08-25T18:00:00Z','+SUM(A1:A9)',date('2026-08-25T18:00:00Z','localtime'))`); err != nil {
		t.Fatal(err)
	}

	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/api/reports/worker-allocations/export?from=2026-08-25&to=2026-08-25", nil), auth.User{ID: "mgr1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `'=cmd`) {
		t.Fatalf("expected the worker display name defused with a leading apostrophe, got: %s", body)
	}
	if !strings.Contains(body, `'+SUM(A1:A9)`) {
		t.Fatalf("expected the note defused with a leading apostrophe, got: %s", body)
	}
}

// ---------------------------------------------------------------------------
// Türkiye "yüzde usulü" pool tab (ut-docs#988, ADR-0063 step 2/2)
// ---------------------------------------------------------------------------

func yuzdeUsuluCollectionCount(t *testing.T, dp *common.Deps) int {
	t.Helper()
	var n int
	if err := dp.Db.QueryRowContext(t.Context(), `SELECT count(*) FROM yuzde_usulu_pool_collections`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// setReportsCountry points the shop at one country and reloads the runtime
// state the page reads it from — the same two-step
// settings.Set + common.LoadState other page tests use
// (admin_page_test.go's own TR case).
func setReportsCountry(t *testing.T, dp *common.Deps, code string) {
	t.Helper()
	if err := settings.NewStore(dp.Db).Set(t.Context(), "store.country", code); err != nil {
		t.Fatalf("set store.country: %v", err)
	}
	dp.State = common.LoadState(t.Context(), settings.NewStore(dp.Db), dp.Cfg)
}

// The whole point of this card: a pool COLLECTION and the DISTRIBUTIONS
// made out of it are two independent records, so the tab can show a pool
// that has been collected but not yet fully paid out. Records one of each
// through the real endpoints and asserts both persist, that the
// distribution carries the pool's id as its source_id (ADR-0063 Decision
// 3's pool-batch link, now a real row), and that the refreshed fragment
// shows Collected ≠ Distributed.
func TestReportsPage_YuzdeUsulu_RecordCollectionThenDistributionPersistBoth(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()
	setReportsCountry(t, dp, "TR")

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('worker1','worker1','Worker One','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	manager := &auth.User{ID: "mgr1", Role: "manager"}
	today := time.Now().Format("2006-01-02")

	rec := postForm(mux, "/api/reports/worker-allocations/pool-collections", url.Values{
		"date":       {today},
		"amount":     {"1000"},
		"basis_note": {"kitchen 30% / floor 70%"},
	}, manager)
	if rec.Code != http.StatusOK {
		t.Fatalf("collection POST: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if n := yuzdeUsuluCollectionCount(t, dp); n != 1 {
		t.Fatalf("expected 1 yuzde_usulu_pool_collections row, got %d", n)
	}

	var poolID, basisNote, recordedBy string
	var collectedMinor int64
	if err := dp.Db.QueryRowContext(ctx, `SELECT id, amount_minor, basis_note, recorded_by FROM yuzde_usulu_pool_collections`).
		Scan(&poolID, &collectedMinor, &basisNote, &recordedBy); err != nil {
		t.Fatal(err)
	}
	if collectedMinor != 1000 || basisNote != "kitchen 30% / floor 70%" || recordedBy != "mgr1" {
		t.Fatalf("unexpected collection row: amount=%d basis=%q recorded_by=%q", collectedMinor, basisNote, recordedBy)
	}
	// A collection with no bill line is still a statutory record — it must
	// be audited, same as a payout is.
	var auditCount int
	if err := dp.Db.QueryRowContext(ctx, `SELECT count(*) FROM audit_log WHERE action = 'yuzde_usulu_pool_collection_recorded'`).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if auditCount != 1 {
		t.Fatalf("expected 1 yuzde_usulu_pool_collection_recorded audit entry, got %d", auditCount)
	}

	// Distribute only part of the pool, through the EXISTING endpoint.
	rec = postForm(mux, "/api/reports/worker-allocations", url.Values{
		"date":        {today},
		"cashier_id":  {"worker1"},
		"source_type": {"yuzde_usulu_pool"},
		"pool_id":     {poolID},
		"amount":      {"600"},
		"note":        {"floor share"},
	}, manager)
	if rec.Code != http.StatusOK {
		t.Fatalf("distribution POST: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if n := workerAllocationCount(t, dp); n != 1 {
		t.Fatalf("expected 1 worker_allocations row, got %d", n)
	}
	var sourceType, sourceID string
	var allocated int64
	if err := dp.Db.QueryRowContext(ctx, `SELECT source_type, source_id, amount_minor FROM worker_allocations`).
		Scan(&sourceType, &sourceID, &allocated); err != nil {
		t.Fatal(err)
	}
	if sourceType != "yuzde_usulu_pool" || allocated != 600 {
		t.Fatalf("unexpected allocation row: type=%s amount=%d", sourceType, allocated)
	}
	if sourceID != poolID {
		t.Fatalf("expected source_id to carry the pool id %q (ADR-0063 Decision 3), got %q", poolID, sourceID)
	}

	// The re-rendered fragment is the yuzde-usulu tab (not the tips tab)
	// and shows both sides — £10.00 collected against £6.00 distributed,
	// the received-vs-allocated difference that was impossible to express
	// before this card.
	body := rec.Body.String()
	if !strings.Contains(body, "/api/reports/worker-allocations/pool-collections") {
		t.Fatalf("expected the yuzde-usulu tab re-rendered after a pool distribution, got: %s", body)
	}
	if !strings.Contains(body, "£10.00") || !strings.Contains(body, "£6.00") {
		t.Fatalf("expected Collected £10.00 and Distributed £6.00 in the refreshed tab, got: %s", body)
	}
}

// The summary the tab renders must read Received from the collection
// record and Allocated from the ledger — a distribution recorded with NO
// collection behind it shows zero collected, which the old tautological
// query could not express (it would have echoed the allocation back).
func TestReportsPage_YuzdeUsuluTab_ReceivedComesFromCollectionsNotAllocations(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	setReportsCountry(t, dp, "TR")

	if _, err := dp.Db.ExecContext(t.Context(), `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note,local_date) VALUES('wa1','yuzde_usulu_pool','','worker1',4242,datetime('now'),'',date('now','localtime'))`); err != nil {
		t.Fatal(err)
	}

	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/reports/tab/yuzde-usulu", nil), auth.User{ID: "mgr1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "£42.42") {
		t.Fatalf("expected the distributed total (£42.42), got: %s", body)
	}
	if !strings.Contains(body, "£0.00") {
		t.Fatalf("expected Collected £0.00 with no collection record behind the distribution, got: %s", body)
	}
}

// Same CanView/CanRecord split as the Tips tab, on the SAME
// `worker_allocation` permission (ADR-0063 Decision 2: one ledger, two
// filtered views): a `reports`-only session sees the totals but neither
// form nor the export link.
func TestReportsPage_YuzdeUsuluTab_RecordFormsGatedOnWorkerAllocationPermission(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()
	setReportsCountry(t, dp, "TR")
	authRepo := data.NewAuthRepo(dp.Db)

	if err := authRepo.SetRolePermission(ctx, nil, "cashier", "reports", true); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO yuzde_usulu_pool_collections(id,amount_minor,collected_at,basis_note,recorded_by,local_date) VALUES('pc1',1000,datetime('now'),'kitchen 30%','mgr1',date('now','localtime'))`); err != nil {
		t.Fatal(err)
	}

	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/reports/tab/yuzde-usulu", nil), auth.User{ID: "u1", Role: "cashier"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "£10.00") {
		t.Fatalf("expected the collected total visible under `reports` alone, got: %s", body)
	}
	if strings.Contains(body, `hx-post="/api/reports/worker-allocations/pool-collections"`) {
		t.Fatalf("expected the record-collection form hidden without worker_allocation, got: %s", body)
	}
	if strings.Contains(body, `hx-post="/api/reports/worker-allocations"`) {
		t.Fatalf("expected the record-distribution form hidden without worker_allocation, got: %s", body)
	}
	if strings.Contains(body, "/api/reports/worker-allocations/export") {
		t.Fatalf("expected the export link hidden without worker_allocation, got: %s", body)
	}

	req = auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/reports/tab/yuzde-usulu", nil), auth.User{ID: "mgr1", Role: "manager"})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	body = rec.Body.String()
	if !strings.Contains(body, `hx-post="/api/reports/worker-allocations/pool-collections"`) {
		t.Fatalf("expected the record-collection form visible for a manager, got: %s", body)
	}
	if !strings.Contains(body, `hx-post="/api/reports/worker-allocations"`) {
		t.Fatalf("expected the record-distribution form visible for a manager, got: %s", body)
	}
	if !strings.Contains(body, "/api/reports/worker-allocations/export") {
		t.Fatalf("expected the export link visible for a manager, got: %s", body)
	}
	// The pool picker must be populated from the period's own collections
	// — without it there is nothing to distribute from.
	if !strings.Contains(body, `<option value="pc1">`) {
		t.Fatalf("expected the pool picker populated with the period's collections, got: %s", body)
	}
}

// The collection endpoint is gated on the same `worker_allocation`
// permission as the payout endpoint, and a forbidden request writes
// nothing (mirrors TestReportsPage_WorkerAllocation_ForbiddenWithoutPermission).
func TestReportsPage_YuzdeUsuluPoolCollection_ForbiddenWithoutPermission(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	setReportsCountry(t, dp, "TR")

	today := time.Now().Format("2006-01-02")
	rec := postForm(mux, "/api/reports/worker-allocations/pool-collections",
		url.Values{"date": {today}, "amount": {"1000"}}, &auth.User{ID: "u1", Role: "cashier"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	if n := yuzdeUsuluCollectionCount(t, dp); n != 0 {
		t.Fatalf("expected no row written by a forbidden POST, got %d", n)
	}
}

// Invalid input is rejected with 400 and writes nothing — a future date (a
// collection records money already taken), a non-positive amount, and a
// malformed date.
func TestReportsPage_YuzdeUsuluPoolCollection_InvalidInputsRejected(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	setReportsCountry(t, dp, "TR")

	today := time.Now().Format("2006-01-02")
	tomorrow := time.Now().AddDate(0, 0, 1).Format("2006-01-02")
	manager := &auth.User{ID: "mgr1", Role: "manager"}

	cases := []struct {
		name string
		form url.Values
	}{
		{"future date", url.Values{"date": {tomorrow}, "amount": {"1000"}}},
		{"malformed date", url.Values{"date": {"25-08-2026"}, "amount": {"1000"}}},
		{"zero amount", url.Values{"date": {today}, "amount": {"0"}}},
		{"negative amount", url.Values{"date": {today}, "amount": {"-50"}}},
		{"non-numeric amount", url.Values{"date": {today}, "amount": {"lots"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := postForm(mux, "/api/reports/worker-allocations/pool-collections", c.form, manager)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
			}
		})
	}
	if n := yuzdeUsuluCollectionCount(t, dp); n != 0 {
		t.Fatalf("expected no rows written by any rejected request, got %d", n)
	}
}

// The tab BUTTON is Türkiye-only: a GB shop must not be offered a tab for
// an obligation that does not apply to it (the tab fragment itself stays
// permission-gated, not country-gated, so this is about what's offered).
func TestReportsPage_YuzdeUsuluTabButtonOnlyForTurkey(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)

	setReportsCountry(t, dp, "GB")
	body := getReportsPage(t, mux, "").Body.String()
	if strings.Contains(body, `id="report-tab-yuzde-usulu"`) {
		t.Fatalf("expected no yüzde usulü tab button for a GB shop, got: %s", body)
	}

	setReportsCountry(t, dp, "TR")
	body = getReportsPage(t, mux, "").Body.String()
	if !strings.Contains(body, `id="report-tab-yuzde-usulu"`) {
		t.Fatalf("expected the yüzde usulü tab button for a TR shop, got: %s", body)
	}
	if !strings.Contains(body, `hx-get="/ui/reports/tab/yuzde-usulu?`) {
		t.Fatalf("expected the tab button to load the yuzde-usulu fragment, got: %s", body)
	}
}

// The existing export is the single export for this ledger (ADR-0063
// Decision 2), so it must now also carry yuzde_usulu_pool rows alongside
// tip/service_charge ones — merged and sorted together, not a separate
// endpoint.
func TestReportsPage_WorkerAllocationExport_IncludesYuzdeUsuluPoolRows(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('worker1','worker1','Worker One','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note,local_date) VALUES('wa1','tip','','worker1',1234,'2026-08-25T10:00:00Z','shift payout',date('2026-08-25T10:00:00Z','localtime'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note,local_date) VALUES('wa2','yuzde_usulu_pool','pc1','worker1',600,'2026-08-25T11:00:00Z','floor share',date('2026-08-25T11:00:00Z','localtime'))`); err != nil {
		t.Fatal(err)
	}

	from := "2026-08-25"
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/api/reports/worker-allocations/export?from="+from+"&to="+from, nil), auth.User{ID: "mgr1", Role: "manager"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "yuzde_usulu_pool") || !strings.Contains(body, "floor share") {
		t.Fatalf("expected the pool distribution row in the export, got: %s", body)
	}
	// The tip row (existing behavior) must still be there, unchanged.
	if !strings.Contains(body, "shift payout") {
		t.Fatalf("expected the tip row still in the export, got: %s", body)
	}
	// Merged into one sorted feed, most recent first — the pool row
	// (11:00Z) before the tip row (10:00Z).
	if strings.Index(body, "floor share") > strings.Index(body, "shift payout") {
		t.Fatalf("expected rows merged and sorted by date DESC across source types, got: %s", body)
	}
}

// ut-docs#1976: the header's chip row replaces the period/days selects;
// the selects survive only under the Custom chip.
func TestReportsPage_PresetChipRow(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newReportsPageTestDeps(t)
	today := businessDateFor(reportNow(), 0, 0).Format("2006-01-02")

	// A preset is active: its chip carries aria-current, the Custom chip
	// doesn't, and neither legacy select renders.
	rec := getReportsPage(t, mux, "?period=day&anchor="+today)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	activeToday := regexp.MustCompile(`<a class="chip" href="/reports\?period=day&(?:amp;)?anchor=` + today + `"\s+aria-current="true"`)
	if !activeToday.MatchString(body) {
		t.Fatalf("expected the Today chip linked and aria-current, got: %s", body)
	}
	if n := strings.Count(body, `aria-current="true"`); n != 1 {
		t.Fatalf("expected exactly one active chip, got %d: %s", n, body)
	}
	if strings.Contains(body, `<select name="period"`) || strings.Contains(body, `<select name="days"`) {
		t.Fatalf("legacy selects must be hidden while a preset chip is active, got: %s", body)
	}
	for _, label := range []string{"Today", "Yesterday", "This week", "This month", "Custom"} {
		if !strings.Contains(body, label+"</a>") {
			t.Fatalf("expected a %q chip, got: %s", label, body)
		}
	}

	// Default (rolling ?days=) → Custom is active and the existing
	// controls stay reachable underneath it, unchanged.
	rec = getReportsPage(t, mux, "")
	body = rec.Body.String()
	activeCustom := regexp.MustCompile(`<a class="chip" href="/reports"\s+aria-current="true"`)
	if !activeCustom.MatchString(body) {
		t.Fatalf("expected the Custom chip active by default, got: %s", body)
	}
	if !strings.Contains(body, `<select name="period"`) || !strings.Contains(body, `<select name="days"`) {
		t.Fatalf("Custom must keep the period/days controls, got: %s", body)
	}
	if !strings.Contains(body, `<option value="year"`) {
		t.Fatalf("Custom must keep the Year period, got: %s", body)
	}

	// Tapping the already-active Custom chip must not throw away the
	// operator's custom selection (review finding): it links to itself.
	body = getReportsPage(t, mux, "?period=year&anchor=2025-03-04").Body.String()
	if !regexp.MustCompile(`<a class="chip" href="/reports\?period=year&amp;anchor=2025-03-04"\s+aria-current="true"`).MatchString(body) {
		t.Fatalf("active Custom chip must keep the current selection, got: %s", body)
	}
	// With a preset active, Custom opens the rolling window as before.
	body = getReportsPage(t, mux, "?period=month").Body.String()
	if !strings.Contains(body, `<a class="chip" href="/reports?days=14"`) {
		t.Fatalf("inactive Custom chip must link to the rolling window, got: %s", body)
	}
}

// ut-docs#2851: "Ask your till" comes only from the AI Assistant plugin's
// reports.panels panel. The built-in Ask card is gone — even with the old
// UT_AI_* text env set, Reports renders the plugin slot and no core
// question form.
func TestReportsPage_OnlyPluginAskPanel_2851(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	t.Setenv("UT_AI_ENDPOINT", "http://127.0.0.1:1")
	t.Setenv("UT_AI_PROVIDER", "ollama")
	mux, _ := newReportsPageTestDeps(t)
	rec := getReportsPage(t, mux, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `/ui/slot/reports.panels`) {
		t.Fatal("the reports.panels plugin slot must render")
	}
	for _, gone := range []string{`/api/reports/ask`, `name="question"`, `id="ask-answer"`} {
		if strings.Contains(body, gone) {
			t.Fatalf("built-in Ask card markup %q rendered (removed in ut-docs#2851)", gone)
		}
	}
}

// ut-docs#4134: the Reports header's running-out chip is suppressed when the
// shop sells without tracking stock, and shown (same data) when it does not.
func TestReportsPage_RunningOutChipHiddenWhenStockUntracked(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := dp.Db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("exec: %v (%s)", err, q)
		}
	}
	mustExec(`INSERT INTO items (id, name, sku, base_price, is_active) VALUES ('it-cola','Fast Cola','COLA',100,1)`)
	mustExec(`INSERT INTO inventory (id, item_id, location_id, quantity) VALUES ('inv-cola','it-cola','loc_main',6)`)
	for i := 0; i < 14; i++ {
		saleID := "s-unt-" + string(rune('a'+i))
		mustExec(`INSERT INTO sales (id, receipt_no, status, sale_type, subtotal, tax_total, total, created_at)
		          VALUES (?, ?, 'completed', 'sale', 400, 0, 400, datetime('now', ?))`,
			saleID, "R-"+saleID, "-"+string(rune('0'+i%9))+" days")
		mustExec(`INSERT INTO sale_lines (id, sale_id, line_no, item_id, name_snapshot, quantity, unit_price, line_discount, tax_rate_bp, tax_amount, total_before_tax, total_after_tax)
		          VALUES (?, ?, 1, 'it-cola', 'Fast Cola', 4, 100, 0, 0, 0, 400, 400)`, "l-"+saleID, saleID)
	}

	rec := getReportsPage(t, mux, "")
	if !strings.Contains(rec.Body.String(), "predicted to run out") {
		t.Fatal("control: with stock tracked the chip must show")
	}

	dp.UpdateState(func(s *common.RuntimeState) { s.AllowNegativeInventory = true })
	rec = getReportsPage(t, mux, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "predicted to run out") {
		t.Fatal("untracked shop must not show the running-out chip")
	}
}

// ut-docs#2672: the Custom range's rolling "1 day" option must not read
// "Today" — that word belongs to the business-day chip alone.
func TestReportsPage_CustomDaysSelect_NoSecondToday_2672(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newReportsPageTestDeps(t)

	for _, query := range []string{"", "?days=1"} {
		body := getReportsPage(t, mux, query).Body.String()
		start := strings.Index(body, `<select name="days"`)
		if start < 0 {
			t.Fatalf("%q: expected the days select, got: %s", query, body)
		}
		end := strings.Index(body[start:], "</select>")
		sel := body[start : start+end]
		if !regexp.MustCompile(`<option value="1"[^>]*>Last 24 hours</option>`).MatchString(sel) {
			t.Fatalf("%q: expected a 'Last 24 hours' option for value 1, got: %s", query, sel)
		}
		if strings.Contains(sel, "Today") {
			t.Fatalf("%q: days select must not say Today, got: %s", query, sel)
		}
		if query == "?days=1" && !regexp.MustCompile(`<option value="1"\s+selected>Last 24 hours</option>`).MatchString(sel) {
			t.Fatalf("%q: expected the 24-hour option selected, got: %s", query, sel)
		}
	}

	// Exactly one control says Today: the chip.
	body := getReportsPage(t, mux, "?period=day").Body.String()
	if n := strings.Count(body, "Today</a>"); n != 1 {
		t.Fatalf("expected exactly one Today chip, got %d: %s", n, body)
	}
}

// ut-docs#5753: the archived EOD detail row shows the no-sale drawer opens.
func TestReportsPage_EODRowShowsNoSale(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	if _, err := dp.Db.ExecContext(t.Context(), `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2026-01-01',
'{"day":"2026-01-01","sales_count":3,"net":500,"no_sale_count":3,"no_sale_operators":[{"cashier_id":"a","display_name":"Alice","count":2},{"cashier_id":"","display_name":"","count":1}]}')`); err != nil {
		t.Fatal(err)
	}
	body := getReportsTab(t, mux, "eod", "").Body.String()
	for _, want := range []string{"No sale (drawer opens)", "Alice", `<td style="text-align:end">2</td>`, "Unattributed", `<strong>3</strong>`} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected %q in the archived detail, got: %s", want, body)
		}
	}
}

// A no-sale-only archive (no other breakdowns) still opens the detail row.
func TestReportsPage_EODRowNoSaleOnlyOpensDetail(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	if _, err := dp.Db.ExecContext(t.Context(), `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2026-01-01',
'{"day":"2026-01-01","sales_count":0,"net":0,"no_sale_count":1}')`); err != nil {
		t.Fatal(err)
	}
	body := getReportsTab(t, mux, "eod", "").Body.String()
	if !strings.Contains(body, "No sale (drawer opens)") {
		t.Fatalf("expected the no-sale section for a no-sale-only archive, got: %s", body)
	}
}

// An archive without the fields renders no no-sale section.
func TestReportsPage_EODRowOmitsNoSaleWhenAbsent(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	if _, err := dp.Db.ExecContext(t.Context(), `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2026-01-01','{"day":"2026-01-01","sales_count":3,"net":500}')`); err != nil {
		t.Fatal(err)
	}
	body := getReportsTab(t, mux, "eod", "").Body.String()
	if strings.Contains(body, "No sale") {
		t.Fatalf("expected no no-sale text when absent, got: %s", body)
	}
}

// Without eod_report the per-archive figures stay hidden, no-sale included.
func TestReportsPage_EODRowNoSaleHiddenWithoutEODReport(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()
	if err := data.NewAuthRepo(dp.Db).SetRolePermission(ctx, nil, "cashier", "reports", true); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2026-01-01',
'{"day":"2026-01-01","sales_count":3,"net":500,"no_sale_count":3,"no_sale_operators":[{"cashier_id":"a","display_name":"Alice","count":3}]}')`); err != nil {
		t.Fatal(err)
	}
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/reports/tab/eod", nil), auth.User{ID: "u1", Role: "cashier"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	if strings.Contains(body, "No sale (drawer opens)") || strings.Contains(body, "Alice") {
		t.Fatalf("no-sale detail must stay behind eod_report, got: %s", body)
	}
}

// A range archive carries the no-sale total only: no Operator|Opens header
// over a lone Total row (ut-docs#5753 UX S1).
func TestReportsPage_EODRowNoSaleRangeHasNoOperatorHeader(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	if _, err := dp.Db.ExecContext(t.Context(), `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2026-01-01..2026-01-03',
'{"from":"2026-01-01","to":"2026-01-03","sales_count":3,"net":500,"no_sale_count":4}')`); err != nil {
		t.Fatal(err)
	}
	body := getReportsTab(t, mux, "eod", "").Body.String()
	if !strings.Contains(body, "No sale (drawer opens)") || !strings.Contains(body, `<strong>4</strong>`) {
		t.Fatalf("expected the no-sale total for a range archive, got: %s", body)
	}
	if strings.Contains(body, "Opens</th>") {
		t.Fatalf("range archive must not show the Operator|Opens header, got: %s", body)
	}
}

// ut-docs#5776: the archived EOD detail row shows the "recorded late from
// other tills" note.
const lateNoteJSON = `{"day":"2026-01-01","sales_count":3,"net":500,"gross":500,"late_entries":{"earliest_origin":"2026-01-05T09:30:00Z","tills":[` +
	`{"till_id":"till-a","name":"Bar till","sales_count":2,"gross":750,"refund_count":1,"refund_total":40,"no_sale_count":1,"cleared_basket_count":1,"cleared_basket_total":250,"earliest_origin":"2026-01-05T09:30:00Z"},` +
	`{"till_id":"abcdefgh-1234","name":"","sales_count":1,"gross":100}]}}`

func TestReportsPage_EODRowShowsLateNote(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	if _, err := dp.Db.ExecContext(t.Context(), `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2026-01-01',?)`, lateNoteJSON); err != nil {
		t.Fatal(err)
	}
	body := getReportsTab(t, mux, "eod", "").Body.String()
	for _, want := range []string{"Recorded late from other tills", "Already included in this report", "Bar till", "£7.50", "-£0.40", "£2.50",
		"Other till abcdefgh", `<td style="text-align:end">5</td>`, "Earliest entry made"} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected %q in the late note, got: %s", want, body)
		}
	}
	if strings.Contains(body, "Earliest entry made: ") {
		t.Fatalf("per-till earliest present: the overall line must not repeat it, got: %s", body)
	}
}

func TestReportsPage_EODRowLateNoteOnlyOpensDetail(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	if _, err := dp.Db.ExecContext(t.Context(), `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2026-01-01',
'{"day":"2026-01-01","sales_count":0,"net":0,"late_entries":{"earliest_origin":"2026-01-05T09:30:00Z","tills":[{"till_id":"t","name":"Bar","no_sale_count":1,"cleared_basket_count":2}]}}')`); err != nil {
		t.Fatal(err)
	}
	body := getReportsTab(t, mux, "eod", "").Body.String()
	// slice-A shape: overall earliest line, cleared as a count (no amount).
	for _, want := range []string{"Recorded late from other tills", "Earliest entry made: ", "Bar"} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected %q for a late-only archive, got: %s", want, body)
		}
	}
	// 2 cleared + 1 drawer open: the cleared cell is the bare count "2", not money.
	if !strings.Contains(body, `<td style="text-align:end">2</td>`) {
		t.Fatalf("an unrecorded cleared total must render as a count, not an amount: %s", body)
	}
}

func TestReportsPage_EODRowOmitsLateNoteWhenAbsent(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	if _, err := dp.Db.ExecContext(t.Context(), `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2026-01-01','{"day":"2026-01-01","sales_count":3,"net":500}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(t.Context(), `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r2','eod','2026-01-02','{"day":"2026-01-02","sales_count":3,"net":500,"late_entries":{"tills":[]}}')`); err != nil {
		t.Fatal(err)
	}
	body := getReportsTab(t, mux, "eod", "").Body.String()
	if strings.Contains(body, "Recorded late") {
		t.Fatalf("expected no late note when absent/empty, got: %s", body)
	}
}

func TestReportsPage_EODRowLateNoteHiddenWithoutEODReport(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()
	if err := data.NewAuthRepo(dp.Db).SetRolePermission(ctx, nil, "cashier", "reports", true); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2026-01-01',?)`, lateNoteJSON); err != nil {
		t.Fatal(err)
	}
	req := auth.WithUser(httptest.NewRequest(http.MethodGet, "/ui/reports/tab/eod", nil), auth.User{ID: "u1", Role: "cashier"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	body := rec.Body.String()
	if strings.Contains(body, "Recorded late") || strings.Contains(body, "Bar till") || strings.Contains(body, "£7.50") {
		t.Fatalf("late note must stay behind eod_report, got: %s", body)
	}
}

// ut-docs#6691: the late table scrolls in its own box, and a till with no
// late sales leaves the Sales cell blank.
func lateNoteBody(t *testing.T, tillsJSON string) string {
	t.Helper()
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	if _, err := dp.Db.ExecContext(t.Context(), `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2001-01-01',
'{"day":"2001-01-01","sales_count":0,"net":0,"late_entries":{"tills":`+tillsJSON+`}}')`); err != nil {
		t.Fatal(err)
	}
	return getReportsTab(t, mux, "eod", "").Body.String()
}

func TestReportsPage_LateNoteWrapperAndBlankSales6691(t *testing.T) {
	body := lateNoteBody(t, `[{"till_id":"a","name":"Alpha","sales_count":2,"gross":750},{"till_id":"b","name":"Bravo","no_sale_count":1}]`)
	for _, want := range []string{`class="eod-late-scroll"`, `class="eod-late-till"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q: %s", want, body)
		}
	}
	i := strings.Index(body, "Bravo")
	row := body[i : i+strings.Index(body[i:], "</tr>")]
	if !strings.Contains(row, `<td style="text-align:end"></td>`) || strings.Contains(row, "0.00") {
		t.Fatalf("Bravo's Sales cell must be blank: %s", row)
	}
}

func TestReportsPage_LateNoteNoSalesColumn6691(t *testing.T) {
	body := lateNoteBody(t, `[{"till_id":"b","name":"Bravo","no_sale_count":1}]`)
	i := strings.Index(body, "eod-late-scroll")
	if i < 0 {
		t.Fatal("no late table")
	}
	if strings.Contains(body[i:i+strings.Index(body[i:], "</thead>")], ">Sales<") {
		t.Fatalf("no till has sales, so no Sales header: %s", body[i:])
	}
}

func TestReportsPage_LateNoteZeroGrossSale6691(t *testing.T) {
	body := lateNoteBody(t, `[{"till_id":"a","name":"Alpha","sales_count":1,"gross":0}]`)
	i := strings.Index(body, "Alpha")
	row := body[i : i+strings.Index(body[i:], "</tr>")]
	if !strings.Contains(row, "0.00") {
		t.Fatalf("a sale with zero gross shows 0.00: %s", row)
	}
}

// netTile is the exact Net KPI markup for a rendered amount (ut-docs#7774).
func netTile(amount string) string {
	return `kpi-label">Net</div><div class="kpi-value ">` + amount + `</div>`
}

func reportsInsertSale(t *testing.T, dp *common.Deps, id, typ string, subtotal, discount, tax, total int64) {
	t.Helper()
	if _, err := dp.Db.ExecContext(t.Context(), `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,discount_total,tax_total,total,created_at) VALUES(?,?,'completed',?,'GBP',?,?,?,?,datetime('now'))`,
		id, "R-"+id, typ, subtotal, discount, tax, total); err != nil {
		t.Fatal(err)
	}
}

// ut-docs#7774 AC1: Net excludes tax; Revenue and Tax tiles unchanged.
func TestReportsPage_NetKPIExcludesTax_7774(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	reportsInsertSale(t, dp, "s1", "sale", 16246, 0, 3254, 19500)
	body := getReportsPage(t, mux, "").Body.String()
	if !strings.Contains(body, netTile("£162.46")) {
		t.Fatalf("Net tile should be £162.46: %s", body)
	}
	for _, want := range []string{"£195.00", "£32.54"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s", want)
		}
	}
}

// AC5: refund tax is deducted too; Refunds tile unchanged.
func TestReportsPage_NetKPIRefundTaxDeducted_7774(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	reportsInsertSale(t, dp, "s1", "sale", 10000, 0, 2000, 12000)
	reportsInsertSale(t, dp, "r1", "return", 0, 0, 200, 1200)
	body := getReportsPage(t, mux, "").Body.String()
	// 12000 - 1200 - (2000 - 200) = 9000
	if !strings.Contains(body, netTile("£90.00")) {
		t.Fatalf("Net tile should be £90.00: %s", body)
	}
	if !strings.Contains(body, `kpi-label">Refunds</div><div class="kpi-value">£12.00`) {
		t.Fatalf("Refunds tile should stay £12.00")
	}
}

// AC6: a tax-exclusive sale row (subtotal 10000 + 2000 tax = 12000).
func TestReportsPage_NetKPITaxExclusiveSale_7774(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	reportsInsertSale(t, dp, "s1", "sale", 10000, 0, 2000, 12000)
	body := getReportsPage(t, mux, "").Body.String()
	if !strings.Contains(body, netTile("£100.00")) {
		t.Fatalf("Net tile should be £100.00: %s", body)
	}
}

// AC7: the discount is already out of sales.total; not subtracted again.
func TestReportsPage_NetKPIDiscountNotDoubleCounted_7774(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	reportsInsertSale(t, dp, "s1", "sale", 5500, 500, 833, 5000)
	if _, err := dp.Db.ExecContext(t.Context(), `INSERT INTO sale_discounts(id,sale_id,line_id,type,value,amount,reason) VALUES('d1','s1',NULL,'fixed',500,500,'sale_discount')`); err != nil {
		t.Fatal(err)
	}
	body := getReportsPage(t, mux, "").Body.String()
	if !strings.Contains(body, netTile("£41.67")) {
		t.Fatalf("Net tile should be £41.67: %s", body)
	}
	if !strings.Contains(body, `kpi-label">Discounts</div><div class="kpi-value">£5.00`) {
		t.Fatalf("Discounts tile should stay £5.00")
	}
}

// AC2/AC9: an archived (pre-#7774) day row shows net - tax_net.
func TestReportsPage_EODRowNetExcludesTax_7774(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	if _, err := dp.Db.ExecContext(t.Context(), `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2026-01-01','{"day":"2026-01-01","sales_count":3,"gross":19500,"refund_total":0,"net":19500,"tax_net":3254}')`); err != nil {
		t.Fatal(err)
	}
	body := getReportsTab(t, mux, "eod", "").Body.String()
	if !strings.Contains(body, "£162.46") || strings.Contains(body, "£195.00") {
		t.Fatalf("EOD row should show £162.46 and not £195.00: %s", body)
	}
}

// AC11: a range row follows the same rule.
func TestReportsPage_EODRangeRowNetExcludesTax_7774(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	if _, err := dp.Db.ExecContext(t.Context(), `INSERT INTO report_archive(id,kind,period,content_json) VALUES('r1','eod','2026-01-01_2026-01-03','{"from":"2026-01-01","to":"2026-01-03","sales_count":5,"gross":12000,"refund_total":1200,"net":10800,"tax_net":1800}')`); err != nil {
		t.Fatal(err)
	}
	body := getReportsTab(t, mux, "eod", "").Body.String()
	if !strings.Contains(body, "£90.00") || strings.Contains(body, "£108.00") {
		t.Fatalf("range row should show £90.00 and not £108.00: %s", body)
	}
}

// ut-docs#8701: the Power panel's "End of day" opens /reports?tab=eod, and
// the Day-end tab then loads by itself (no second tap to find it).
func TestReportsPage_TabEODOpensTheDayEndTab(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newReportsPageTestDeps(t)
	tabBtn := regexp.MustCompile(`<button id="report-tab-eod"[^>]*>`)
	plain := tabBtn.FindString(getReportsPage(t, mux, "").Body.String())
	if plain == "" || strings.Contains(plain, `hx-trigger`) {
		t.Fatalf("without ?tab the Day-end tab must wait for a tap: %q", plain)
	}
	opened := tabBtn.FindString(getReportsPage(t, mux, "?tab=eod").Body.String())
	if !strings.Contains(opened, `hx-trigger="load, click"`) || !strings.Contains(opened, `aria-selected="true"`) {
		t.Fatalf("?tab=eod must load and select the Day-end tab: %q", opened)
	}
}
