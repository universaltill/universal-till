package pages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/settings"
)

func newShiftsPageTestDeps(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	chdirRoot(t)
	pinCurrency(t, "GBP") // the page tests assert "£…"; don't rely on another test's global
	i18n, err := config.NewI18n(filepath.Join("web", "locales"), "en")
	if err != nil {
		t.Fatalf("load i18n: %v", err)
	}
	httpx.InitI18n(i18n, "en")

	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })
	seedForPages(t, db)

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
	registerShiftsPage(mux, dp)
	return mux, dp
}

func TestShiftsPage_NoOpenShiftShowsNoneOpenAndListsRegisters(t *testing.T) {
	mux, dp := newShiftsPageTestDeps(t)
	if _, err := dp.Db.ExecContext(t.Context(), `INSERT INTO registers(id,name,is_active) VALUES('reg1','Front Till',1)`); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/shifts", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "No open shift") {
		t.Fatalf("expected the no-open-shift banner, got: %s", body)
	}
	if strings.Contains(body, "Current Shift") {
		t.Fatalf("expected no Current Shift card when nothing is open, got: %s", body)
	}
	if !strings.Contains(body, "Front Till") {
		t.Fatalf("expected the open-new-shift form to list the seeded register, got: %s", body)
	}
}

func TestShiftsPage_OpenShiftShowsCurrentAndHistory(t *testing.T) {
	mux, dp := newShiftsPageTestDeps(t)
	ctx := t.Context()
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO registers(id,name,is_active) VALUES('reg1','Front Till',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO shifts(id,register_id,cashier_id,opened_at,opening_cash) VALUES('shift1','reg1','user1','2026-01-01T09:00:00Z',5000)`); err != nil {
		t.Fatal(err)
	}
	// closing_cash and expected_cash are deliberately DIFFERENT (1200 vs
	// 1500) so a template regression that swapped the Counted/Expected
	// columns would actually be caught, and so a non-zero variance is
	// observable.
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO shifts(id,register_id,cashier_id,opened_at,closed_at,opening_cash,closing_cash,expected_cash) VALUES('shift0','reg1','user1','2026-01-01T00:00:00Z','2026-01-01T08:00:00Z',1000,1200,1500)`); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/shifts", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Shift open since") {
		t.Fatalf("expected the open-since banner, got: %s", body)
	}
	if !strings.Contains(body, "Current Shift") {
		t.Fatalf("expected the Current Shift card, got: %s", body)
	}
	if !strings.Contains(body, "reg1") {
		t.Fatalf("expected the open shift's register in the current-shift card, got: %s", body)
	}
	if !strings.Contains(body, "£50.00") {
		t.Fatalf("expected the open shift's opening cash rendered, got: %s", body)
	}
	if !strings.Contains(body, "£12.00") {
		t.Fatalf("expected the closed shift's counted (closing) cash in history, got: %s", body)
	}
	if !strings.Contains(body, "£15.00") {
		t.Fatalf("expected the closed shift's expected cash in history, got: %s", body)
	}
	// Variance = counted(1200) - expected(1500) = -300 minor units;
	// FormatMoney leads with the sign, so GBP renders this "-£3.00" (ut-docs#3880).
	if !strings.Contains(body, "-£3.00") {
		t.Fatalf("expected the closed shift's variance in history, got: %s", body)
	}
}

// ut-docs#1632: the open-shift banner/card and the history table's
// opened_at/closed_at now render through the locale-aware `datetime`
// template func instead of the raw RFC3339 string. time.Local pinned to
// UTC for determinism, same convention as httpx.TestFuncsForExposesDate.
func TestShiftsPage_RendersLocaleFormattedTimestamps(t *testing.T) {
	orig := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = orig })

	mux, dp := newShiftsPageTestDeps(t)
	ctx := t.Context()
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO registers(id,name,is_active) VALUES('reg1','Front Till',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO shifts(id,register_id,cashier_id,opened_at,opening_cash) VALUES('shift1','reg1','user1','2026-01-01T09:15:00Z',5000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO shifts(id,register_id,cashier_id,opened_at,closed_at,opening_cash,closing_cash,expected_cash) VALUES('shift0','reg1','user1','2026-01-01T00:30:00Z','2026-01-01T08:45:00Z',1000,1200,1500)`); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/shifts?lang=de-DE", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, raw := range []string{"2026-01-01T09:15:00Z", "2026-01-01T00:30:00Z", "2026-01-01T08:45:00Z"} {
		if strings.Contains(body, raw) {
			t.Fatalf("shifts page must not show the raw RFC3339 timestamp %q: %s", raw, body)
		}
	}
	for _, want := range []string{"01.01.2026 09:15", "01.01.2026 00:30", "01.01.2026 08:45"} {
		if !strings.Contains(body, want) {
			t.Fatalf("shifts page must show the de-DE-formatted date+time %q: %s", want, body)
		}
	}
}

// ut-docs#940 (follow-up from ut-docs#894's review): before #894, most shops
// had exactly one register so the picker's lack of preselection was
// harmless. After #894, multi-till shops routinely have 2+ active
// registers, so the picker must default to THIS till's own persisted
// sync.till_register_id (pos.ResolveTillRegisterID) rather than leaving the
// browser to pick whichever option happens to be first — mirrors
// TestSettingsPage_TillRegisterPickerRendersAndSelects' pattern.
func TestShiftsPage_OpenShiftPickerPreselectsOwnRegister(t *testing.T) {
	mux, dp := newShiftsPageTestDeps(t)
	ctx := t.Context()
	for _, ins := range []string{
		`INSERT INTO registers(id,name,is_active) VALUES('regA','Front Till',1)`,
		`INSERT INTO registers(id,name,is_active) VALUES('regB','Back Till',1)`,
	} {
		if _, err := dp.Db.ExecContext(ctx, ins); err != nil {
			t.Fatal(err)
		}
	}

	get := func() string {
		req := httptest.NewRequest(http.MethodGet, "/shifts", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /shifts = %d", rec.Code)
		}
		return rec.Body.String()
	}

	// Ambiguous (two active registers, nothing persisted): the picker still
	// renders both options with neither preselected -- same as the
	// Settings picker in this state, no guessing past a real ambiguity.
	body := get()
	if !strings.Contains(body, `value="regA"`) || !strings.Contains(body, `value="regB"`) {
		t.Fatalf("expected both registers as options, got:\n%s", body)
	}
	if strings.Contains(body, `value="regA" selected`) || strings.Contains(body, `value="regB" selected`) {
		t.Fatalf("expected no register pre-selected while this till's identity is ambiguous, got:\n%s", body)
	}

	// This till's own register identity is persisted (regB) -- the picker
	// must default to it, still allowing the other option to be chosen.
	if err := dp.Settings.Set(ctx, pos.SettingsKeyTillRegisterID, "regB"); err != nil {
		t.Fatal(err)
	}
	if body := get(); !strings.Contains(body, `value="regB" selected`) {
		t.Fatalf("expected regB (this till's own register) preselected, got:\n%s", body)
	} else if strings.Contains(body, `value="regA" selected`) {
		t.Fatalf("expected regA NOT preselected once regB is this till's identity, got:\n%s", body)
	}
}

// ut-docs#1274: shifts.html hardcoded "(£)" in field labels and a fixed
// 2-decimal pattern/placeholder regardless of the shop's real configured
// currency -- both must now follow currency.Display/currency.Decimals, the
// same convention #pfand-amount (ut-docs#1249) established. Covers both a
// 2-decimal currency (GBP, unaffected by this fix) and a 0-decimal one
// (IRT), where the old hardcoded pattern/placeholder was simply wrong.
func TestShiftsPage_LabelsAndPatternsAreCurrencyAware(t *testing.T) {
	mux, dp := newShiftsPageTestDeps(t)
	ctx := t.Context()
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO registers(id,name,is_active) VALUES('reg1','Front Till',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO shifts(id,register_id,cashier_id,opened_at,opening_cash) VALUES('shift1','reg1','user1','2026-01-01T09:00:00Z',5000)`); err != nil {
		t.Fatal(err)
	}

	get := func() string {
		req := httptest.NewRequest(http.MethodGet, "/shifts", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /shifts = %d: %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	// GBP (2-decimal): unchanged behavior -- symbol in every label, 2-decimal
	// pattern/placeholder, same as before this fix.
	httpx.InitCurrency("GBP")
	body := get()
	if !strings.Contains(body, "(£)") {
		t.Fatalf("expected the GBP symbol in the counted-cash label, got:\n%s", body)
	}
	if !strings.Contains(body, `pattern="[0-9٠-٩۰-۹]+([.,٫][0-9٠-٩۰-۹]{1,2})?" data-money-local`) { // ut-docs#2925: comma-tolerant
		t.Fatalf("expected the 2-decimal pattern for GBP, got:\n%s", body)
	}
	if !strings.Contains(body, `placeholder="0.00"`) {
		t.Fatalf("expected the 2-decimal placeholder for GBP, got:\n%s", body)
	}
	if !strings.Contains(body, `pattern="-?[0-9٠-٩۰-۹]+([.,٫][0-9٠-٩۰-۹]{1,2})?" data-money-local`) {
		t.Fatalf("expected the signed 2-decimal pattern for the adjustment field, got:\n%s", body)
	}
	if !strings.Contains(body, `placeholder="-50.00"`) {
		t.Fatalf("expected the signed 2-decimal placeholder for the adjustment field, got:\n%s", body)
	}
	// opening-cash specifically (the field HasOpen currently hides -- this
	// GET has an open shift, so this asserts the *closed*-shift form's
	// fields only; TestShiftsPage_CarryForwardDisplayIsCurrencyAware below
	// covers opening-cash's own pattern, on a GET where it actually renders).

	// 0-decimal currency (IRT, toman): the old hardcoded pattern/placeholder
	// was simply wrong here -- "0.00"/"\.[0-9]{1,2}" reject a valid 0-decimal
	// amount like "500". Must now show the toman symbol on every label and
	// an integer-only pattern/placeholder, with NO 2-decimal shape left over
	// anywhere in the page (a partial conversion must fail this).
	httpx.InitCurrency("IRT")
	// ut-docs#5410: these pin the symbol (word) form; auto shows the code.
	httpx.InitCurrencyDisplay("symbol")
	t.Cleanup(func() { httpx.InitCurrencyDisplay("") })
	t.Cleanup(func() { httpx.InitCurrency("GBP") }) // ut-docs#970 convention: process-global, reset for later tests in this package.
	body = get()
	if !strings.Contains(body, "(تومان)") {
		t.Fatalf("expected the IRT symbol in the counted-cash label, got:\n%s", body)
	}
	if strings.Contains(body, "(£)") {
		t.Fatalf("expected NO leftover GBP symbol on any label once currency is 0-decimal, got:\n%s", body)
	}
	if !strings.Contains(body, `pattern="[0-9٠-٩۰-۹]+"`) {
		t.Fatalf("expected the 0-decimal (integer-only) pattern for IRT, got:\n%s", body)
	}
	if strings.Contains(body, `pattern="[0-9٠-٩۰-۹]+([.,٫][0-9٠-٩۰-۹]{1,2})?"`) {
		t.Fatalf("expected NO 2-decimal pattern left over anywhere once currency is 0-decimal, got:\n%s", body)
	}
	if !strings.Contains(body, `placeholder="0"`) {
		t.Fatalf("expected the 0-decimal placeholder for IRT, got:\n%s", body)
	}
	if strings.Contains(body, `placeholder="0.00"`) {
		t.Fatalf("expected NO 2-decimal placeholder left over anywhere once currency is 0-decimal, got:\n%s", body)
	}
	if !strings.Contains(body, `pattern="-?[0-9٠-٩۰-۹]+"`) {
		t.Fatalf("expected the signed 0-decimal pattern for the adjustment field, got:\n%s", body)
	}
	if !strings.Contains(body, `placeholder="-50"`) {
		t.Fatalf("expected the 0-decimal negative placeholder for the adjustment field, got:\n%s", body)
	}
	if strings.Contains(body, `placeholder="-50.00"`) {
		t.Fatalf("expected NO 2-decimal negative placeholder left over once currency is 0-decimal, got:\n%s", body)
	}
}

// ut-docs#1291: the count-protocol cash-count grid (#denom-grid) hardcoded
// GBP physical note/coin denominations (£50..1p) regardless of shop
// currency. Must render from httpx.CurrencyInfo.Denominations instead, with
// no leftover GBP values/labels once a different currency is active.
func TestShiftsPage_DenomGridIsCurrencyAware(t *testing.T) {
	mux, dp := newShiftsPageTestDeps(t)
	ctx := t.Context()
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO registers(id,name,is_active) VALUES('reg1','Front Till',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO shifts(id,register_id,cashier_id,opened_at,opening_cash) VALUES('shift1','reg1','user1','2026-01-01T09:00:00Z',5000)`); err != nil {
		t.Fatal(err)
	}

	get := func() string {
		req := httptest.NewRequest(http.MethodGet, "/shifts", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /shifts = %d: %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	// Scope the label assertions to the #denom-grid block itself. Review of
	// ut-docs#1291: this shift's opening cash is 5000 minor units, so the
	// page renders "£50.00" in the summary above the form regardless of what
	// the grid does — an unscoped strings.Contains(body, "£50.00") passes
	// even against the old hardcoded "£50"/"1p" grid, which would have made
	// the GBP half of this test decorative rather than load-bearing.
	gridOf := func(body string) string {
		t.Helper()
		i := strings.Index(body, `id="denom-grid"`)
		if i < 0 {
			t.Fatalf("no #denom-grid rendered on /shifts:\n%s", body)
		}
		rest := body[i:]
		// The grid holds only <label>/<input> children, so the first
		// closing </div> is the grid's own.
		j := strings.Index(rest, "</div>")
		if j < 0 {
			t.Fatalf("unterminated #denom-grid:\n%s", rest)
		}
		return rest[:j]
	}

	httpx.InitCurrency("GBP")
	body := get()
	grid := gridOf(body)
	// Denomination labels use the same `money`-formatted convention as the
	// rest of this page's currency-aware fields (£X.XX, ut-docs#1274) —
	// not the old two-tier "£50"/"1p" note-vs-coin shorthand.
	if !strings.Contains(grid, `data-denom="5000"`) || !strings.Contains(grid, "£50.00") {
		t.Fatalf("expected the GBP £50.00 denomination in the count-protocol grid, got:\n%s", grid)
	}
	if !strings.Contains(grid, `data-denom="1"`) || !strings.Contains(grid, "£0.01") {
		t.Fatalf("expected the GBP £0.01 denomination in the count-protocol grid, got:\n%s", grid)
	}

	// JPY: 0-decimal, prefix symbol, a different denomination set — must
	// show ¥-labelled JPY denominations and NO leftover GBP symbol
	// anywhere in the grid (the whole page, in fact, since GBP's £ never
	// appears once the shop's currency is JPY).
	httpx.InitCurrency("JPY")
	t.Cleanup(func() { httpx.InitCurrency("GBP") }) // ut-docs#970 convention: process-global, reset for later tests in this package.
	body = get()
	grid = gridOf(body)
	if !strings.Contains(grid, `data-denom="10000"`) || !strings.Contains(grid, "¥10,000") {
		t.Fatalf("expected the JPY ¥10,000 denomination in the count-protocol grid, got:\n%s", grid)
	}
	if !strings.Contains(grid, `data-denom="1"`) || !strings.Contains(grid, "¥1") {
		t.Fatalf("expected the JPY ¥1 denomination in the count-protocol grid, got:\n%s", grid)
	}
	// Deliberately page-wide, not grid-scoped: under a JPY shop the GBP
	// symbol should not survive anywhere on /shifts.
	if strings.Contains(body, "£") {
		t.Fatalf("expected NO leftover GBP symbol once currency is JPY, got:\n%s", body)
	}
	// GBP's £2/200p and £20/2000p denominations have no JPY equivalent
	// (JPY has no 2- or 20-based note/coin) — a leftover hardcoded GBP
	// grid would still show these.
	if strings.Contains(grid, `data-denom="2000"`) || strings.Contains(grid, `data-denom="200"`) {
		t.Fatalf("expected NO leftover GBP-only denominations (2000/200) in the count-protocol grid once currency is JPY, got:\n%s", grid)
	}
}

// ut-docs#1274: CarryForwardDisplay hardcoded `%d.%02d` against `/100`
// (internal/pages/shifts_page.go) -- silently wrong on a 0-decimal currency,
// where minor units ARE major units (500 IRT prefilled as "5.00" instead of
// "500"). Covers the actual rendered <input value> on the open-shift form,
// not just the underlying formatter (that's httpx.TestFormatMajorPlain).
func TestShiftsPage_CarryForwardDisplayIsCurrencyAware(t *testing.T) {
	mux, dp := newShiftsPageTestDeps(t)
	ctx := t.Context()
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO registers(id,name,is_active) VALUES('reg1','Front Till',1)`); err != nil {
		t.Fatal(err)
	}
	// A closed shift leaves a new float this till's next open should carry
	// forward -- pos.LastClosedShiftNewFloat reads new_float, not closing_cash.
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO shifts(id,register_id,cashier_id,opened_at,closed_at,opening_cash,closing_cash,new_float) VALUES('shift0','reg1','user1','2026-01-01T00:00:00Z','2026-01-01T08:00:00Z',0,500,500)`); err != nil {
		t.Fatal(err)
	}
	if err := dp.Settings.Set(ctx, pos.SettingsKeyTillRegisterID, "reg1"); err != nil {
		t.Fatal(err)
	}

	get := func() string {
		req := httptest.NewRequest(http.MethodGet, "/shifts", nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /shifts = %d: %s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	// Assertions are scoped to the actual #opening-cash <input> tag (id +
	// pattern + value together), not a bare `value="…"` substring -- the
	// page also renders a hidden #opening-cash-minor field prefilled
	// straight from CarryForwardMinor (ut-docs#1274 review finding: a
	// formatter that silently returned the wrong major-unit string could
	// still coincidentally satisfy an unscoped `value="500"` check via that
	// OTHER field, since 500 minor units is also this shift's raw minor
	// amount).
	httpx.InitCurrency("GBP")
	body := get()
	if !strings.Contains(body, "(£)") {
		t.Fatalf("expected the GBP symbol in the opening-cash label, got:\n%s", body)
	}
	if !strings.Contains(body, `id="opening-cash" inputmode="decimal" pattern="[0-9٠-٩۰-۹]+([.,٫][0-9٠-٩۰-۹]{1,2})?" data-money-local required value="5.00"`) {
		t.Fatalf("expected #opening-cash's own pattern+value prefilled 5.00 under GBP, got:\n%s", body)
	}

	httpx.InitCurrency("IRT")
	// ut-docs#5410: these pin the symbol (word) form; auto shows the code.
	httpx.InitCurrencyDisplay("symbol")
	t.Cleanup(func() { httpx.InitCurrencyDisplay("") })
	t.Cleanup(func() { httpx.InitCurrency("GBP") })
	body = get()
	if !strings.Contains(body, "(تومان)") {
		t.Fatalf("expected the IRT symbol in the opening-cash label, got:\n%s", body)
	}
	if strings.Contains(body, "(£)") {
		t.Fatalf("expected NO leftover GBP symbol on the opening-cash label once currency is 0-decimal, got:\n%s", body)
	}
	if !strings.Contains(body, `id="opening-cash" inputmode="decimal" pattern="[0-9٠-٩۰-۹]+" data-money-local required value="500"`) {
		t.Fatalf("expected #opening-cash's own pattern+value prefilled 500 (no /100) under a 0-decimal currency, got:\n%s", body)
	}
	if strings.Contains(body, `pattern="[0-9٠-٩۰-۹]+([.,٫][0-9٠-٩۰-۹]{1,2})?"`) || strings.Contains(body, `value="5.00"`) {
		t.Fatalf("expected NO 2-decimal pattern or carry-forward value left over once currency is 0-decimal, got:\n%s", body)
	}
}

// ut-docs#940 review finding: registers must be listed AFTER resolving this
// till's identity, mirroring settings_page.go's own ordering and its
// comment on why -- on a brand-new shop's very first shift-open, with zero
// registers yet, pos.ResolveTillRegisterID self-creates one via
// EnsureRegister (real name "Default Register") and persists it as this
// till's identity. Listing registers BEFORE resolving would capture the
// registers slice empty, miss that self-created register as a real
// <option>, and silently fall through to the template's own hardcoded
// "reg-default"/locale-text fallback -- which only happens to render
// correctly today because its literal id coincidentally matches
// EnsureRegister's. This test fails on that ordering bug: it demands the
// real, listed register (name "Default Register"), not the fallback text.
func TestShiftsPage_OpenShiftPickerBootstrapsAndPreselectsOnZeroRegisters(t *testing.T) {
	mux, _ := newShiftsPageTestDeps(t)

	req := httptest.NewRequest(http.MethodGet, "/shifts", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /shifts = %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `value="reg-default" selected`) {
		t.Fatalf("expected the self-created default register listed and preselected, got:\n%s", body)
	}
	if !strings.Contains(body, "Default Register") {
		t.Fatalf("expected EnsureRegister's real register name (not just the template's locale-text fallback), got:\n%s", body)
	}
}

// ut-docs#5755: the Current Shift card shows the open shift's no-sale drawer
// opens. Times derive from time.Now() (guard-fixed-dates).

// seedNoSaleShift opens a shift on reg1 an hour ago, with users ns-a/ns-b.
func seedNoSaleShift(t *testing.T, dp *common.Deps) {
	t.Helper()
	ctx := t.Context()
	for _, q := range []string{
		`INSERT INTO registers(id,name,is_active) VALUES('reg1','Front Till',1)`,
		`INSERT INTO registers(id,name,is_active) VALUES('reg2','Back Till',1)`,
		`INSERT INTO users(id,username,display_name,pin_hash,role) VALUES('ns-a','alice','Alice','','cashier')`,
		`INSERT INTO users(id,username,display_name,pin_hash,role) VALUES('ns-b','bob','Bob','','cashier')`,
	} {
		if _, err := dp.Db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	opened := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO shifts(id,register_id,cashier_id,opened_at,opening_cash) VALUES('shiftns','reg1','ns-a',?,5000)`, opened); err != nil {
		t.Fatal(err)
	}
}

func addNoSale(t *testing.T, dp *common.Deps, id, reg, actor string) {
	t.Helper()
	at := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	if _, err := data.NewPOSRepo(dp.Db).InsertNoSaleEvent(t.Context(), nil, data.NoSaleEvent{ID: id, CreatedAt: at, RegisterID: reg, ActorID: actor}); err != nil {
		t.Fatal(err)
	}
}

func getShiftsBody(t *testing.T, mux *http.ServeMux) string {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/shifts", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func TestShiftsPage_CurrentShiftListsNoSaleOpensPerCashier(t *testing.T) {
	mux, dp := newShiftsPageTestDeps(t)
	seedNoSaleShift(t, dp)
	addNoSale(t, dp, "n1", "reg1", "ns-a")
	addNoSale(t, dp, "n2", "reg1", "ns-a")
	addNoSale(t, dp, "n3", "reg1", "")
	addNoSale(t, dp, "n4", "reg2", "ns-a") // other register: not counted

	body := getShiftsBody(t, mux)
	if !strings.Contains(body, "<tr><td>No sale (drawer opens)</td><td>3</td></tr>") {
		t.Fatalf("expected the total row with 3, got: %s", body)
	}
	if !strings.Contains(body, "<td>Alice</td><td style=\"text-align:end\">2</td>") {
		t.Fatalf("expected Alice=2, got: %s", body)
	}
	if !strings.Contains(body, "<td>Unattributed</td><td style=\"text-align:end\">1</td>") {
		t.Fatalf("expected Unattributed=1, got: %s", body)
	}
	if strings.Contains(body, "Operator") {
		t.Fatalf("breakdown must use the card's own Cashier label, not Operator")
	}
}

func TestShiftsPage_NoSaleRowShowsZeroWithoutBreakdown(t *testing.T) {
	mux, dp := newShiftsPageTestDeps(t)
	seedNoSaleShift(t, dp)
	addNoSale(t, dp, "n4", "reg2", "ns-a")

	body := getShiftsBody(t, mux)
	if !strings.Contains(body, "<tr><td>No sale (drawer opens)</td><td>0</td></tr>") {
		t.Fatalf("expected the row to show 0, got: %s", body)
	}
	if strings.Contains(body, ">Opens<") {
		t.Fatalf("expected no per-cashier breakdown when 0, got: %s", body)
	}
}

func TestShiftsPage_NoSaleQueryErrorStillRenders(t *testing.T) {
	mux, dp := newShiftsPageTestDeps(t)
	seedNoSaleShift(t, dp)
	if _, err := dp.Db.ExecContext(t.Context(), `DROP TABLE no_sale_events`); err != nil {
		t.Fatal(err)
	}
	body := getShiftsBody(t, mux)
	if !strings.Contains(body, "Current Shift") {
		t.Fatalf("expected the Current Shift card, got: %s", body)
	}
	if strings.Contains(body, "No sale (drawer opens)") {
		t.Fatalf("expected the no-sale row omitted on a query error (never a false 0), got: %s", body)
	}
}

// ut-docs#5755 review: the no-sale counts use the locale's digit shape, like
// the money and dates on the same card ({{ qty }}).
func TestShiftsPage_NoSaleCountsUseLocaleDigits(t *testing.T) {
	mux, dp := newShiftsPageTestDeps(t)
	seedNoSaleShift(t, dp)
	addNoSale(t, dp, "n1", "reg1", "ns-a")
	addNoSale(t, dp, "n2", "reg1", "ns-a")
	addNoSale(t, dp, "n3", "reg1", "ns-b")

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/shifts?lang=ar", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "</td><td>٣</td></tr>") {
		t.Fatalf("expected the total as Arabic-Indic ٣, got: %s", body)
	}
	if !strings.Contains(body, "<td>Alice</td><td style=\"text-align:end\">٢</td>") {
		t.Fatalf("expected Alice=٢, got: %s", body)
	}
	if strings.Contains(body, "<td>3</td>") || strings.Contains(body, "\">2</td>") {
		t.Fatalf("expected no Latin no-sale counts in ar, got: %s", body)
	}
}

// ut-docs#5877: closed History rows carry a per-row "Print slip" button;
// open rows do not; ids are unique per row; 7 columns.
func TestShiftsPage_HistoryRowsHavePrintSlipButtonOnClosedOnly(t *testing.T) {
	mux, dp := newShiftsPageTestDeps(t)
	ctx := t.Context()
	now := time.Now().UTC()
	at := func(d time.Duration) string { return now.Add(d).Format("2006-01-02T15:04:05Z") }
	for _, q := range []string{
		`INSERT INTO registers(id,name,is_active) VALUES('reg1','Front Till',1)`,
		`INSERT INTO users(id,username,display_name,pin_hash,role,is_active) VALUES('u1','alex','Alex','','cashier',1)`,
	} {
		if _, err := dp.Db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO shifts(id,register_id,cashier_id,opened_at,closed_at,opening_cash,closing_cash,expected_cash) VALUES('cl1','reg1','u1',?,?,1000,1200,1500),('cl2','reg1','u1',?,?,1000,1000,1000)`,
		at(-30*time.Hour), at(-26*time.Hour), at(-20*time.Hour), at(-16*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO shifts(id,register_id,cashier_id,opened_at,opening_cash) VALUES('op1','reg1','u1',?,5000)`, at(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/shifts", nil))
	if rec.Code != 200 {
		t.Fatalf("got %d", rec.Code)
	}
	body := rec.Body.String()
	if n := strings.Count(body, `class="btn secondary shift-slip-row-print"`); n != 2 {
		t.Fatalf("print buttons = %d, want 2 (closed rows only)", n)
	}
	for _, id := range []string{"cl1", "cl2"} {
		for _, want := range []string{
			`hx-post="/api/shifts/` + id + `/close-slip/print"`,
			`hx-target="#shift-slip-print-msg-` + id + `"`,
			`id="shift-slip-print-msg-` + id + `"`,
			`id="shift-slip-print-busy-` + id + `"`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("missing %q", want)
			}
		}
	}
	if strings.Contains(body, "/api/shifts/op1/close-slip/print") {
		t.Error("open row must have no print button")
	}
	if !strings.Contains(body, `"reprint":"1"`) && !strings.Contains(body, `&#34;reprint&#34;:&#34;1&#34;`) {
		t.Error("button must post reprint=1")
	}
	if n := strings.Count(body, "<th"); n < 7 {
		t.Errorf("th count = %d", n)
	}
}

func TestShiftsPage_HistoryEmptyRowColspan7(t *testing.T) {
	mux, _ := newShiftsPageTestDeps(t)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/shifts", nil))
	if !strings.Contains(rec.Body.String(), `colspan="7" class="empty"`) {
		t.Error("empty history row must span 7 columns")
	}
}

// ut-docs#5782: the Current Shift card shows the cashier's name, falls back
// to the raw id for a cashier with no users row, and to an em dash for an
// empty id. The two <td> forms are asserted exactly so the id can't leak
// next to a name.
func TestShiftsPage_CurrentShowsCashierName(t *testing.T) {
	cases := []struct {
		name, cashier string
		wantCell      string
		notCell       string
	}{
		{"display name", "user5782", "<td>Alice Jones</td>", "<td>user5782</td>"},
		{"unknown id falls back to raw id", "ghost", "<td>ghost</td>", ""},
		{"empty id renders em dash", "", "<td>—</td>", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mux, dp := newShiftsPageTestDeps(t)
			ctx := t.Context()
			// Pages-test DB has FK enforcement on: drop it for the
			// deleted-user cases (a restored/legacy DB).
			dp.Db.SetMaxOpenConns(1)
			if _, err := dp.Db.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
				t.Fatal(err)
			}
			for _, q := range []string{
				`INSERT INTO registers(id,name,is_active) VALUES('reg1','Front Till',1)`,
				`INSERT INTO users(id,username,display_name,role) VALUES('user5782','alice','Alice Jones','cashier')`,
			} {
				if _, err := dp.Db.ExecContext(ctx, q); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := dp.Db.ExecContext(ctx, `INSERT INTO shifts(id,register_id,cashier_id,opened_at,opening_cash) VALUES('shift1','reg1',?,?,5000)`,
				tc.cashier, time.Now().UTC().Format("2006-01-02T15:04:05Z")); err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/shifts", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d", rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, tc.wantCell) {
				t.Fatalf("expected %s in the Current card, got: %s", tc.wantCell, body)
			}
			if tc.notCell != "" && strings.Contains(body, tc.notCell) {
				t.Fatalf("did not expect %s in: %s", tc.notCell, body)
			}
		})
	}
}

// ut-docs#5782: cheap guard against losing the page-scoped layout hooks the
// CSS and the e2e spec depend on.
func TestShiftsPage_Markup5782(t *testing.T) {
	mux, dp := newShiftsPageTestDeps(t)
	if _, err := dp.Db.ExecContext(t.Context(), `INSERT INTO registers(id,name,is_active) VALUES('reg1','Front Till',1)`); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/shifts", nil))
	body := rec.Body.String()
	for _, want := range []string{
		`class="catalog-layout shifts-layout"`,
		`class="shifts-history-scroll" role="region" tabindex="0" aria-labelledby="shifts-history-title"`,
		`id="shifts-history-title"`,
		`class="card shifts-history-card"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s in /shifts markup", want)
		}
	}
}

// ut-docs#5877 UX F2: the two close-slip error strings must fit both the
// close-result "Print shift slip" button and the History row "Print slip"
// button, so neither may name a button.
func TestShiftsLocale_CloseSlipErrorsDoNotNameAButton(t *testing.T) {
	chdirRoot(t)
	raw, err := os.ReadFile("web/locales/en.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"shifts.close_slip.print_failed", "shifts.close_slip.failed"} {
		if strings.Contains(m[k], "Print shift slip") || strings.Contains(m[k], "Print slip") {
			t.Errorf("%s names a button: %q", k, m[k])
		}
	}
}
