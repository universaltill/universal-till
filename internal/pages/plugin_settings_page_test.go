package pages

import (
	"context"
	"database/sql"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/bgremove"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/secrets"
	"github.com/universaltill/universal-till/internal/settings"
)

// The page masks on plugins.IsSecretSettingKey — the very same rule
// internal/data seals on (ADR-0082); this pins the page-side expectations
// that predate the move out of this package.
func TestIsSecretSettingKey(t *testing.T) {
	secret := []string{
		"api_key", "apikey", "API_KEY", "my_secret_value", "token",
		"password", "passwd", "auth_value", "private_key", "webhook_key", "key",
	}
	for _, k := range secret {
		if !plugins.IsSecretSettingKey(k) {
			t.Errorf("expected %q to be classified as secret", k)
		}
	}
	plain := []string{"endpoint_url", "model_name", "currency", "timeout_seconds", ""}
	for _, k := range plain {
		if plugins.IsSecretSettingKey(k) {
			t.Errorf("expected %q to NOT be classified as secret", k)
		}
	}
}

func newPluginSettingsTestDeps(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	chdirRoot(t)
	initPagesI18n(t)
	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })
	seedForPages(t, db)

	cfg := &config.Config{
		Theme:   "default",
		Locales: config.Locales{Currency: "GBP", Locale: "en", TaxRateBP: 2000},
	}
	pm, err := plugins.Init(t.Context(), cfg, db)
	if err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	state := common.LoadState(t.Context(), settings.NewStore(db), cfg)
	dp := &common.Deps{
		Cfg:      cfg,
		Db:       db,
		State:    state,
		Menu:     []common.MenuItem{{Href: "/plugins", Label: "Plugins"}},
		Pm:       pm,
		Settings: settings.NewStore(db),
		AuthSvc:  auth.NewService(db),
	}
	// What pages.Init does: settingNoticeKey resolves "is this the AI
	// provider?" through this DB (ut-docs#3180 6a).
	setAIProviderDB(db)
	t.Cleanup(func() { setAIProviderDB(nil) })
	mux := http.NewServeMux()
	registerPluginSettings(mux, dp)
	return mux, dp
}

func seedPluginSetting(t *testing.T, db *common.Deps, pluginID, key, value, scope string) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := data.NewPluginRepo(db.Db).UpsertPluginSettingScoped(context.Background(), pluginID, key, string(raw), scope, false); err != nil {
		t.Fatalf("seed plugin setting %s: %v", key, err)
	}
}

func TestPluginSettingsPage_GET_RequiresManager(t *testing.T) {
	mux, _ := newPluginSettingsTestDeps(t)
	req := httptest.NewRequest(http.MethodGet, "/plugins/p1/settings", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("expected a 303 redirect without a manager session, got %d", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "/plugins" {
		t.Fatalf("expected redirect to /plugins, got %q", loc)
	}
}

func TestPluginSettingsPage_GET_RendersPlainValueAndMasksSecret(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	seedPluginSetting(t, dp, "p1", "endpoint_url", "https://plugin.example/api", "global")
	seedPluginSetting(t, dp, "p1", "api_key", "sk-super-secret-value", "global")

	req := httptest.NewRequest(http.MethodGet, "/plugins/p1/settings", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /plugins/p1/settings: code %d body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "https://plugin.example/api") {
		t.Fatalf("expected the plain setting's value rendered in the page, got %q", body)
	}
	if strings.Contains(body, "sk-super-secret-value") {
		t.Fatalf("a secret setting's actual value must never be sent to the page, got %q", body)
	}
}

func TestPluginSettingsAPI_POST_RequiresManager(t *testing.T) {
	mux, _ := newPluginSettingsTestDeps(t)
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", strings.NewReader("setting_endpoint_url=x"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without a manager session, got %d", rec.Code)
	}
}

// Positive counterpart to the two RequiresManager tests above (ut-docs#706 —
// canPerform()/Auth.Can(), not just the no-session short-circuit): a REAL
// session for cashier/manager/admin/super_admin must gate exactly as
// isManagerOrAuthOff did for manager/admin, with super_admin now also
// granted (#554/#555's noted broadening, accepted and inert since nothing
// today creates that role).
func TestPluginSettingsPages_RealSessionGatesByRole(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	for role, wantGET := range map[string]int{
		"cashier": http.StatusSeeOther, "manager": http.StatusOK,
		"admin": http.StatusOK, "super_admin": http.StatusOK,
	} {
		t.Run(role, func(t *testing.T) {
			mux, _ := newPluginSettingsTestDeps(t)

			getReq := auth.WithUser(httptest.NewRequest(http.MethodGet, "/plugins/p1/settings", nil), auth.User{ID: "u1", Role: role})
			getRec := httptest.NewRecorder()
			mux.ServeHTTP(getRec, getReq)
			if getRec.Code != wantGET {
				t.Fatalf("GET role=%s: got %d, want %d", role, getRec.Code, wantGET)
			}

			postReq := auth.WithUser(httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", strings.NewReader("setting_endpoint_url=x")), auth.User{ID: "u1", Role: role})
			postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			postReq.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
			postRec := httptest.NewRecorder()
			mux.ServeHTTP(postRec, postReq)
			wantPOST := http.StatusOK
			if role == "cashier" {
				wantPOST = http.StatusForbidden
			}
			if postRec.Code != wantPOST {
				t.Fatalf("POST role=%s: got %d, want %d", role, postRec.Code, wantPOST)
			}
		})
	}
}

func TestPluginSettingsAPI_POST_UpdatesDeclaredKeyIgnoresUndeclaredAndKeepsBlankSecret(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	ctx := context.Background()
	seedPluginSetting(t, dp, "p1", "endpoint_url", "https://old.example", "global")
	seedPluginSetting(t, dp, "p1", "api_key", "original-secret", "global")

	form := "setting_endpoint_url=https%3A%2F%2Fnew.example" +
		"&setting_api_key=" + // blank secret submission -> keep current value
		"&setting_not_declared=should-be-ignored"
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/plugins/p1/settings: code %d body %s", rec.Code, rec.Body.String())
	}

	rows, err := data.NewPluginRepo(dp.Db).ListPluginSettings(ctx, "p1")
	if err != nil {
		t.Fatalf("list plugin settings: %v", err)
	}
	got := map[string]string{}
	for _, row := range rows {
		var v string
		if json.Unmarshal([]byte(row.ValueJSON), &v) == nil {
			got[row.Key] = v
		}
	}
	if got["endpoint_url"] != "https://new.example" {
		t.Fatalf("expected endpoint_url updated, got %q", got["endpoint_url"])
	}
	if got["api_key"] != "original-secret" {
		t.Fatalf("expected a blank secret submission to keep the current value, got %q", got["api_key"])
	}
	if _, ok := got["not_declared"]; ok {
		t.Fatalf("expected an undeclared setting key to be silently ignored, not created")
	}

	var auditCount int
	if err := dp.Db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action = 'plugin_settings_saved'`).Scan(&auditCount); err != nil {
		t.Fatalf("query audit log: %v", err)
	}
	if auditCount != 1 {
		t.Fatalf("expected one plugin_settings_saved audit row, got %d", auditCount)
	}
}

func TestPluginSettingsAPI_POST_PerTillScopeStaysPerTillOnUpdate(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	ctx := context.Background()
	seedPluginSetting(t, dp, "p1", "reader_id", "reader-A", "register")

	form := "setting_reader_id=reader-B"
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST: code %d body %s", rec.Code, rec.Body.String())
	}

	rows, err := data.NewPluginRepo(dp.Db).ListPluginSettings(ctx, "p1")
	if err != nil {
		t.Fatalf("list plugin settings: %v", err)
	}
	found := false
	for _, row := range rows {
		if row.Key != "reader_id" {
			continue
		}
		found = true
		if row.Scope != "register" {
			t.Fatalf("expected the updated setting to stay register-scoped, got %q", row.Scope)
		}
	}
	if !found {
		t.Fatalf("expected reader_id in the settings list")
	}
}

// seedTaxCode inserts a minimal active tax_codes row for the takeaway
// overrides editor tests.
func seedTaxCode(t *testing.T, db *common.Deps, id, name string, rateBP int, takeawayBP *int) {
	t.Helper()
	_, err := db.Db.ExecContext(context.Background(),
		`INSERT INTO tax_codes (id, name, rate_basis_points, is_active, takeaway_rate_basis_points) VALUES (?, ?, ?, 1, ?)`,
		id, name, rateBP, takeawayBP)
	if err != nil {
		t.Fatalf("seed tax code %s: %v", id, err)
	}
}

func TestPluginSettingsPage_GET_RendersTakeawayOverridesEditor(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	seedTaxCode(t, dp, "tax_19", "Standard VAT", 1900, nil)
	// ut-docs#1676: "Reduced VAT" alone collides with 001_init.sql's own
	// tax_red seed row now that openPagesTestDB runs real migrations —
	// tax_codes.name is UNIQUE. Appending the rate keeps the
	// strings.Contains(body, "Reduced VAT") assertion below satisfied.
	seedTaxCode(t, dp, "tax_reduced", "Reduced VAT (7%)", 700, nil)
	seedPluginSetting(t, dp, "p1", "takeaway_rate_overrides", `{"tax_19":700}`, "global")

	req := httptest.NewRequest(http.MethodGet, "/plugins/p1/settings", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET: code %d body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "takeaway_pct_tax_19") {
		t.Fatalf("expected a takeaway_pct_tax_19 input, got %s", body)
	}
	// ut-docs#2974: a text input (not type=number, whose osk.js .value=""
	// trap #1275/#2954 removed elsewhere) with the comma-tolerant pattern.
	for _, want := range []string{`type="text"`, `inputmode="decimal"`, `data-money-local="percent"`} {
		if !takeawayInputTag(t, body, "takeaway_pct_tax_19", want) {
			t.Errorf("takeaway_pct_tax_19 input lacks %s: %s", want, body)
		}
	}
	if !strings.Contains(body, "takeaway_pct_tax_reduced") {
		t.Fatalf("expected a takeaway_pct_tax_reduced input, got %s", body)
	}
	if !strings.Contains(body, `value="7"`) {
		t.Fatalf("expected the pre-filled override (7%%) in the page, got %s", body)
	}
	// Exact names, not "Reduced VAT" alone -- 001_init.sql's own seeded
	// tax_red row is also named exactly "Reduced VAT" (ut-docs#1676), so a
	// bare substring match here would pass even if this test's own
	// tax_reduced row never rendered.
	if !strings.Contains(body, "Standard VAT") || !strings.Contains(body, "Reduced VAT (7%)") {
		t.Fatalf("expected tax code names in the page, got %s", body)
	}
}

func TestPluginSettingsPage_GET_RendersOrphanOverrideEntry(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	// An override referencing "tax_gone", a tax code id that doesn't exist
	// (the real migration seeds its own active tax codes now, ut-docs#1676,
	// but none with this id) -- an orphaned override for a deleted one.
	seedPluginSetting(t, dp, "p1", "takeaway_rate_overrides", `{"tax_gone":500}`, "global")

	req := httptest.NewRequest(http.MethodGet, "/plugins/p1/settings", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET: code %d body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "takeaway_pct_tax_gone") {
		t.Fatalf("expected an orphan takeaway_pct_tax_gone input, got %s", body)
	}
	if !strings.Contains(body, `value="5"`) {
		t.Fatalf("expected the orphan's current override (5%%), got %s", body)
	}
}

func TestPluginSettingsPage_GET_FallsBackToRawInputWhenNoTaxCodesOrOverrides(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	// 001_init.sql seeds three active tax codes (tax_std/tax_red/tax_zero)
	// now that openPagesTestDB runs real migrations (ut-docs#1676) --
	// deactivate all of them so this test genuinely reaches the "no active
	// tax codes" state, not just "one of three deactivated".
	if _, err := dp.Db.ExecContext(context.Background(), `UPDATE tax_codes SET is_active = 0`); err != nil {
		t.Fatal(err)
	}
	seedPluginSetting(t, dp, "p1", "takeaway_rate_overrides", `{}`, "global")

	req := httptest.NewRequest(http.MethodGet, "/plugins/p1/settings", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET: code %d body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `name="setting_takeaway_rate_overrides"`) {
		t.Fatalf("expected fallback to the plain text input, got %s", body)
	}
	if strings.Contains(body, "takeaway_pct_") {
		t.Fatalf("did not expect a typed row with no tax codes and no overrides, got %s", body)
	}
}

// settingsGetRoundTrip performs exactly the unwrap the settings_get WASM
// host fn does (internal/plugins/wasm_hostfns.go hostSettingsGet): a stored
// value_json is JSON-string-unwrapped, then the caller (the tax.de plugin's
// handleTaxRateAsk) json.Unmarshals the plain text into map[string]int.
func settingsGetRoundTrip(t *testing.T, valueJSON string) map[string]int {
	t.Helper()
	out := []byte(valueJSON)
	var str string
	if json.Unmarshal(out, &str) == nil {
		out = []byte(str)
	}
	var m map[string]int
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("round-trip unmarshal of %q: %v", valueJSON, err)
	}
	return m
}

func TestPluginSettingsAPI_POST_TypedTakeawayOverrides_StoresAndBumpsGeneration(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	ctx := context.Background()
	seedTaxCode(t, dp, "tax_19", "Standard VAT", 1900, nil)
	seedPluginSetting(t, dp, "p1", "takeaway_rate_overrides", `{}`, "global")

	genBefore := plugins.SharedBus(dp.Db).Generation()

	form := "setting_takeaway_typed=1&takeaway_pct_tax_19=7"
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST: code %d body %s", rec.Code, rec.Body.String())
	}

	rows, err := data.NewPluginRepo(dp.Db).ListPluginSettings(ctx, "p1")
	if err != nil {
		t.Fatalf("list plugin settings: %v", err)
	}
	var stored string
	for _, row := range rows {
		if row.Key == "takeaway_rate_overrides" {
			stored = row.ValueJSON
		}
	}
	got := settingsGetRoundTrip(t, stored)
	want := map[string]int{"tax_19": 700}
	if got["tax_19"] != want["tax_19"] || len(got) != len(want) {
		t.Fatalf("round-tripped overrides = %+v, want %+v (raw stored: %s)", got, want, stored)
	}

	genAfter := plugins.SharedBus(dp.Db).Generation()
	if genAfter <= genBefore {
		t.Fatalf("expected BumpGeneration to run, generation before=%d after=%d", genBefore, genAfter)
	}
}

func TestPluginSettingsAPI_POST_TypedTakeawayOverrides_BlankClearsEntry(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	ctx := context.Background()
	seedTaxCode(t, dp, "tax_19", "Standard VAT", 1900, nil)
	seedPluginSetting(t, dp, "p1", "takeaway_rate_overrides", `{"tax_19":700}`, "global")

	form := "setting_takeaway_typed=1&takeaway_pct_tax_19="
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST: code %d body %s", rec.Code, rec.Body.String())
	}

	rows, err := data.NewPluginRepo(dp.Db).ListPluginSettings(ctx, "p1")
	if err != nil {
		t.Fatalf("list plugin settings: %v", err)
	}
	var stored string
	for _, row := range rows {
		if row.Key == "takeaway_rate_overrides" {
			stored = row.ValueJSON
		}
	}
	got := settingsGetRoundTrip(t, stored)
	if _, ok := got["tax_19"]; ok {
		t.Fatalf("expected tax_19 cleared, got %+v (raw: %s)", got, stored)
	}
}

func TestPluginSettingsAPI_POST_TypedTakeawayOverrides_InvalidRateRejected(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	ctx := context.Background()
	seedTaxCode(t, dp, "tax_19", "Standard VAT", 1900, nil)
	seedPluginSetting(t, dp, "p1", "takeaway_rate_overrides", `{}`, "global")

	form := "setting_takeaway_typed=1&takeaway_pct_tax_19=150"
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity { // ut-docs#4157: a field error on the re-rendered form
		t.Fatalf("expected 422 for an out-of-range rate, got %d body %s", rec.Code, rec.Body.String())
	}

	rows, err := data.NewPluginRepo(dp.Db).ListPluginSettings(ctx, "p1")
	if err != nil {
		t.Fatalf("list plugin settings: %v", err)
	}
	for _, row := range rows {
		if row.Key == "takeaway_rate_overrides" && row.ValueJSON != `"{}"` {
			t.Fatalf("expected nothing written on invalid input, got %s", row.ValueJSON)
		}
	}
}

func TestPluginSettingsAPI_POST_TypedTakeawayOverrides_OrphanEntryClearable(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	ctx := context.Background()
	seedPluginSetting(t, dp, "p1", "takeaway_rate_overrides", `{"tax_gone":500}`, "global")

	form := "setting_takeaway_typed=1&takeaway_pct_tax_gone="
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST: code %d body %s", rec.Code, rec.Body.String())
	}

	rows, err := data.NewPluginRepo(dp.Db).ListPluginSettings(ctx, "p1")
	if err != nil {
		t.Fatalf("list plugin settings: %v", err)
	}
	var stored string
	for _, row := range rows {
		if row.Key == "takeaway_rate_overrides" {
			stored = row.ValueJSON
		}
	}
	got := settingsGetRoundTrip(t, stored)
	if _, ok := got["tax_gone"]; ok {
		t.Fatalf("expected orphan entry cleared, got %+v (raw: %s)", got, stored)
	}
}

func TestPluginSettingsAPI_POST_TypedTakeawayOverrides_IgnoresUnknownTaxCodeID(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	ctx := context.Background()
	seedTaxCode(t, dp, "tax_19", "Standard VAT", 1900, nil)
	seedPluginSetting(t, dp, "p1", "takeaway_rate_overrides", `{}`, "global")

	// takeaway_pct_unknown_id doesn't match any active tax code or existing
	// orphan entry -- the form cannot invent an override entry. The known
	// field alongside it makes this test fail against code that never runs
	// the typed path at all (review finding: the unknown-only form was also
	// "ignored" by the pre-change code, asserting nothing).
	form := "setting_takeaway_typed=1&takeaway_pct_unknown_id=9&takeaway_pct_tax_19=7"
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST: code %d body %s", rec.Code, rec.Body.String())
	}

	rows, err := data.NewPluginRepo(dp.Db).ListPluginSettings(ctx, "p1")
	if err != nil {
		t.Fatalf("list plugin settings: %v", err)
	}
	var stored string
	for _, row := range rows {
		if row.Key == "takeaway_rate_overrides" {
			stored = row.ValueJSON
		}
	}
	got := settingsGetRoundTrip(t, stored)
	if _, ok := got["unknown_id"]; ok {
		t.Fatalf("expected the unknown tax_code_id ignored, got %+v (raw: %s)", got, stored)
	}
	if got["tax_19"] != 700 {
		t.Fatalf("expected the known tax code's override stored (tax_19=700), got %+v (raw: %s)", got, stored)
	}
}

// Regression for the ut-docs#190 review's BLOCKER: strconv.ParseFloat
// accepts NaN/Inf/overflowing exponents, and int(math.Round(x)) on those is
// implementation-defined — on amd64 it yields math.MinInt64, which the
// pre-fix code persisted into the live tax map with a success response
// (arm64 happened to round them to 0, which is why the original tests
// stayed green). All of these must be a 400 with nothing written.
func TestPluginSettingsAPI_POST_TypedTakeawayOverrides_NonFiniteAndOverflowRejected(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	ctx := context.Background()
	seedTaxCode(t, dp, "tax_19", "Standard VAT", 1900, nil)
	seedPluginSetting(t, dp, "p1", "takeaway_rate_overrides", `{}`, "global")

	for _, bad := range []string{"NaN", "nan", "Inf", "+Inf", "-Inf", "infinity", "1e300", "101", "-1", "0", "0.004",
		"1e1", "1,555", "100,01", "5%"} { // ut-docs#2974: exponent/over-precision/suffix refused by the integer grammar
		form := "setting_takeaway_typed=1&takeaway_pct_tax_19=" + url.QueryEscape(bad)
		req := httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", strings.NewReader(form))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnprocessableEntity { // ut-docs#4157
			t.Fatalf("input %q: expected 422, got %d body %s", bad, rec.Code, rec.Body.String())
		}
	}

	rows, err := data.NewPluginRepo(dp.Db).ListPluginSettings(ctx, "p1")
	if err != nil {
		t.Fatalf("list plugin settings: %v", err)
	}
	for _, row := range rows {
		if row.Key == "takeaway_rate_overrides" {
			if got := settingsGetRoundTrip(t, row.ValueJSON); len(got) != 0 {
				t.Fatalf("expected nothing written after rejected inputs, got %+v (raw: %s)", got, row.ValueJSON)
			}
		}
	}
}

// Regression for the ut-docs#190 review's lost-update finding: a form
// rendered before an entry existed (no takeaway_pct_* field for it at all)
// must PRESERVE that entry on save, not silently delete it — a concurrent
// writer (e.g. a catalog import merging into this same global row) may have
// added it after the page loaded. Present-but-blank remains an explicit
// removal (covered by ..._BlankClearsEntry).
func TestPluginSettingsAPI_POST_TypedTakeawayOverrides_AbsentFieldPreservesEntry(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	ctx := context.Background()
	seedTaxCode(t, dp, "tax_19", "Standard VAT", 1900, nil)
	// ut-docs#1676: same tax_codes.name UNIQUE collision as above.
	seedTaxCode(t, dp, "tax_7", "Reduced VAT (7%)", 700, nil)
	seedPluginSetting(t, dp, "p1", "takeaway_rate_overrides", `{"tax_19":700,"tax_7":500}`, "global")

	// The stale form carries a field for tax_19 only — tax_7's entry must
	// survive the save untouched.
	form := "setting_takeaway_typed=1&takeaway_pct_tax_19=8"
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST: code %d body %s", rec.Code, rec.Body.String())
	}

	rows, err := data.NewPluginRepo(dp.Db).ListPluginSettings(ctx, "p1")
	if err != nil {
		t.Fatalf("list plugin settings: %v", err)
	}
	for _, row := range rows {
		if row.Key == "takeaway_rate_overrides" {
			got := settingsGetRoundTrip(t, row.ValueJSON)
			if got["tax_19"] != 800 || got["tax_7"] != 500 {
				t.Fatalf("expected {tax_19:800, tax_7:500}, got %+v (raw: %s)", got, row.ValueJSON)
			}
		}
	}
}

// Regression for the ut-docs#190 review's partial-write finding: settings
// rows are written in key order, so a validation failure on the typed
// takeaway row used to land AFTER sibling keys sorting before it had
// already been upserted — half the form committed, no generation bump, no
// audit row. Validation now runs before any write: the whole POST must
// abort with the sibling setting untouched.
func TestPluginSettingsAPI_POST_TypedTakeawayOverrides_InvalidRateLeavesSiblingSettingsUnwritten(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	ctx := context.Background()
	seedTaxCode(t, dp, "tax_19", "Standard VAT", 1900, nil)
	// "api_endpoint" sorts before "takeaway_rate_overrides", so under the
	// old mid-loop abort it was already written when validation failed.
	seedPluginSetting(t, dp, "p1", "api_endpoint", "http://old.local", "global")
	seedPluginSetting(t, dp, "p1", "takeaway_rate_overrides", `{}`, "global")

	form := "setting_api_endpoint=http%3A%2F%2Fnew.local&setting_takeaway_typed=1&takeaway_pct_tax_19=150"
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity { // ut-docs#4157
		t.Fatalf("POST: expected 422, got %d body %s", rec.Code, rec.Body.String())
	}

	rows, err := data.NewPluginRepo(dp.Db).ListPluginSettings(ctx, "p1")
	if err != nil {
		t.Fatalf("list plugin settings: %v", err)
	}
	for _, row := range rows {
		if row.Key == "api_endpoint" {
			var v string
			if json.Unmarshal([]byte(row.ValueJSON), &v) == nil && v != "http://old.local" {
				t.Fatalf("sibling setting was written despite the aborted POST: %q", v)
			}
		}
	}
}

// Regression for the ut-docs#190 review's silent-clobber finding: a stored
// value that doesn't parse as a tax_code_id -> bp map (hand-edited raw
// JSON) must render as the RAW text input — visible and fixable — not as an
// all-blank typed editor whose next save would overwrite it.
func TestPluginSettingsPage_GET_UnparseableStoredValueFallsBackToRawInput(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	seedTaxCode(t, dp, "tax_19", "Standard VAT", 1900, nil)
	seedPluginSetting(t, dp, "p1", "takeaway_rate_overrides", `{oops`, "global")

	req := httptest.NewRequest(http.MethodGet, "/plugins/p1/settings", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET: code %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "setting_takeaway_typed") {
		t.Fatalf("expected raw-input fallback for an unparseable stored value, got the typed editor")
	}
	if !strings.Contains(body, `name="setting_takeaway_rate_overrides"`) {
		t.Fatalf("expected the raw text input rendering the stored value, body:\n%s", body)
	}
}

// --- ut-docs#946 (924 increment 4): raw err.Error() leaks now route through
// httpx.RenderError (ut-docs#1663 migrated these page-route sites off
// common.LogAndLocalizedError). Each test below forces a REAL failure (a
// dropped table or a read-only connection, never a mock/stub repo) at one
// specific call site and asserts the localized "plugins.error.server"
// copy appears while the raw SQL/Go error text does not.
//
// Line 308's fallback (a non-httpStatusError from parseTaxOverrides) is not
// covered by a forced-failure test: parseTaxOverrides' only non-nil error
// return is the httpStatusError value at its "invalid" branch, so that
// fallback is unreachable through this handler as coded today — same
// justified-skip reasoning increment 2's review accepted for
// buttons_api.go's four unreachable ui.NewRenderer sites. The call site is
// still fixed (routed through common.LogAndLocalizedError with the same
// plugins.error.server key) so it stays defensively correct if
// parseTaxOverrides is ever changed to return a different error type.

// ut-docs#1945: the GET handler's plain-setting unwrap used to be its own
// inline json.Unmarshal-into-string, a fourth copy of the logic
// unwrapSettingValue/data.DecodeMapSettingValue (ut-docs#1269) unifies
// elsewhere. It disagreed with the shared seam on a bare stored `null`:
// json.Unmarshal(`null`, &v) is a documented no-op leaving v == "", while
// DecodeMapSettingValue's leading-quote check leaves a non-string-JSON
// value (null included) untouched. Now routed through unwrapSettingValue,
// so a bare `null` renders as the literal text "null", not silently as "".
func TestPluginSettingsPage_GET_BareNullStoredValueMatchesSharedDecodeSeam(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	if err := data.NewPluginRepo(dp.Db).UpsertPluginSettingScoped(context.Background(), "p1", "endpoint_url", "null", "global", false); err != nil {
		t.Fatalf("seed bare-null plugin setting: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/plugins/p1/settings", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET: code %d body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `value="null"`) {
		t.Fatalf("expected the bare-null stored value to render as literal \"null\" (matching data.DecodeMapSettingValue), got:\n%s", body)
	}
}

func TestPluginSettingsPage_GET_ListFailureIsLocalized(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	if _, err := dp.Db.Exec(`DROP TABLE plugin_settings`); err != nil {
		t.Fatalf("drop plugin_settings: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "/plugins/p1/settings", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	want := httpx.T("en", "plugins.error.server")
	if !strings.Contains(body, want) {
		t.Fatalf("expected the localized message %q, got %q", want, body)
	}
	if strings.Contains(body, "no such table") {
		t.Fatalf("raw SQL error leaked into the response: %q", body)
	}
}

// catalogRepo.ListTaxCodes fails AFTER repo.ListPluginSettings has already
// succeeded and found a takeaway_rate_overrides row — dropping only
// tax_codes (leaving plugin_settings intact) isolates this call site
// (line 251) from the ListPluginSettings one (line 234) above.
func TestPluginSettingsPage_GET_TaxCodesFailureIsLocalized(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	seedPluginSetting(t, dp, "p1", "takeaway_rate_overrides", `{}`, "global")
	// ut-docs#1679: DROP TABLE tax_codes used to force this, but tax_codes
	// now has real incoming FKs that block the DROP under real migrations.
	// A closed *sql.DB forces the same generic repo-error path instead.
	dp.Db.Close()

	req := httptest.NewRequest(http.MethodGet, "/plugins/p1/settings", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	want := httpx.T("en", "plugins.error.server")
	if !strings.Contains(body, want) {
		t.Fatalf("expected the localized message %q, got %q", want, body)
	}
	if strings.Contains(body, "no such table") {
		t.Fatalf("raw SQL error leaked into the response: %q", body)
	}
}

func TestPluginSettingsAPI_POST_ListFailureIsLocalized(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	if _, err := dp.Db.Exec(`DROP TABLE plugin_settings`); err != nil {
		t.Fatalf("drop plugin_settings: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", strings.NewReader("setting_x=y"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	want := httpx.T("en", "plugins.error.server")
	if !strings.Contains(body, want) {
		t.Fatalf("expected the localized message %q, got %q", want, body)
	}
	if strings.Contains(body, "no such table") {
		t.Fatalf("raw SQL error leaked into the response: %q", body)
	}
}

// Same isolation approach as the GET test above, but on the POST path's
// own ListTaxCodes call (line 297), reached only when
// setting_takeaway_typed=1 is submitted.
func TestPluginSettingsAPI_POST_TaxCodesFailureIsLocalized(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	seedPluginSetting(t, dp, "p1", "takeaway_rate_overrides", `{}`, "global")
	// ut-docs#1679: see TestPluginSettingsPage_GET_TaxCodesFailureIsLocalized.
	dp.Db.Close()

	form := "setting_takeaway_typed=1&takeaway_pct_tax_19=7"
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	want := httpx.T("en", "plugins.error.server")
	if !strings.Contains(body, want) {
		t.Fatalf("expected the localized message %q, got %q", want, body)
	}
	if strings.Contains(body, "no such table") {
		t.Fatalf("raw SQL error leaked into the response: %q", body)
	}
}

// The batch save (SavePluginSettingsBatch, ut-docs#4157) fails on a read-only
// connection while the earlier ListPluginSettings/ListTaxCodes SELECTs and
// parseTaxOverrides validation all still succeed — isolates line 318.
func TestPluginSettingsAPI_POST_TypedWriteFailureIsLocalized(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	ctx := context.Background()
	seedTaxCode(t, dp, "tax_19", "Standard VAT", 1900, nil)
	seedPluginSetting(t, dp, "p1", "takeaway_rate_overrides", `{}`, "global")

	if _, err := dp.Db.ExecContext(ctx, `PRAGMA query_only = ON`); err != nil {
		t.Fatalf("set query_only: %v", err)
	}
	t.Cleanup(func() { _, _ = dp.Db.Exec(`PRAGMA query_only = OFF`) })

	form := "setting_takeaway_typed=1&takeaway_pct_tax_19=7"
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	want := httpx.T("en", "plugins.error.server")
	if !strings.Contains(body, want) {
		t.Fatalf("expected the localized message %q, got %q", want, body)
	}
	if strings.Contains(body, "readonly database") {
		t.Fatalf("raw SQL error leaked into the response: %q", body)
	}
}

// The plain (non-typed) settings write at line 346 fails on a read-only
// connection while ListPluginSettings still succeeds — a different branch
// of the same POST handler's write loop from the typed-overrides case
// above, exercised with no setting_takeaway_typed field at all.
func TestPluginSettingsAPI_POST_PlainWriteFailureIsLocalized(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	seedPluginSetting(t, dp, "p1", "endpoint_url", "https://old.example", "global")

	if _, err := dp.Db.Exec(`PRAGMA query_only = ON`); err != nil {
		t.Fatalf("set query_only: %v", err)
	}
	t.Cleanup(func() { _, _ = dp.Db.Exec(`PRAGMA query_only = OFF`) })

	form := "setting_endpoint_url=https%3A%2F%2Fnew.example"
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	want := httpx.T("en", "plugins.error.server")
	if !strings.Contains(body, want) {
		t.Fatalf("expected the localized message %q, got %q", want, body)
	}
	if strings.Contains(body, "readonly database") {
		t.Fatalf("raw SQL error leaked into the response: %q", body)
	}
}

// ADR-0082 (ut-docs#1739): a key the manifest declares `type: "secret"` but
// whose NAME matches no credential heuristic ("merchant_code") must be
// treated exactly like a heuristic secret by the page — masked on GET,
// sealed at rest on POST. The manifest is read from the plugin's on-disk
// install tree (paths.Plugins(id, version, "manifest.json")), which is the
// only place the declaration exists (plugin_settings has no type column).
func TestPluginSettingsPage_ManifestDeclaredSecretIsMaskedAndSealed(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	ctx := context.Background()

	pluginsRoot := t.TempDir()
	paths.Init(pluginsRoot)
	t.Cleanup(func() { paths.Init("") })
	version, ok, err := data.NewPluginRepo(dp.Db).GetActivePluginVersion(ctx, "p1")
	if err != nil || !ok {
		t.Fatalf("p1 active version: %q %v %v", version, ok, err)
	}
	manifestDir := paths.Plugins("p1", version)
	if err := os.MkdirAll(manifestDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(manifestDir, "manifest.json"), []byte(`{"id":"p1","name":"Plugin","version":"`+version+`","runtime":"none",
		"settings":[{"key":"merchant_code","type":"secret"},{"key":"endpoint_url"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if plugins.IsSecretSettingKey("merchant_code") {
		t.Fatal("test premise: merchant_code must NOT match the key-name heuristic")
	}
	// Seeded the way a pre-ADR-0082 row would be: plain JSON at rest.
	seedPluginSetting(t, dp, "p1", "merchant_code", "M-old", "global")
	seedPluginSetting(t, dp, "p1", "endpoint_url", "https://plugin.example/api", "global")

	req := httptest.NewRequest(http.MethodGet, "/plugins/p1/settings", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET: code %d body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "M-old") {
		t.Fatalf("a manifest-declared secret's value must never be sent to the page, got %q", body)
	}
	if !strings.Contains(body, `type="password" name="setting_merchant_code"`) {
		t.Fatalf("merchant_code must render as a masked password field, got %q", body)
	}
	if !strings.Contains(body, "https://plugin.example/api") {
		t.Fatalf("the undeclared sibling must still render plain, got %q", body)
	}

	form := strings.NewReader("setting_merchant_code=M-new&setting_endpoint_url=https://plugin.example/api")
	req = httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST: code %d body %s", rec.Code, rec.Body.String())
	}
	var raw string
	if err := dp.Db.QueryRowContext(ctx, `SELECT value_json FROM plugin_settings WHERE plugin_id = 'p1' AND key = 'merchant_code'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if !secrets.IsSealed(raw) || strings.Contains(raw, "M-new") {
		t.Fatalf("manifest-declared secret at rest = %q, want sealed", raw)
	}
	if got, found, err := data.NewPluginRepo(dp.Db).GetPluginSetting(ctx, "p1", "merchant_code"); err != nil || !found || got != `"M-new"` {
		t.Fatalf("GetPluginSetting = %q %v %v", got, found, err)
	}
	if err := dp.Db.QueryRowContext(ctx, `SELECT value_json FROM plugin_settings WHERE plugin_id = 'p1' AND key = 'endpoint_url'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if raw != `"https://plugin.example/api"` {
		t.Fatalf("undeclared sibling at rest = %q, want plain JSON", raw)
	}
}

// TestPluginSettingsAPI_POST_RefusesWriteWhenManifestUnreadable is the
// ut-docs#1739 review's blocker fix, reproduced and pinned as a regression
// test: a plugin with an active version whose manifest.json EXISTS but
// fails to parse (corrupt file, not merely absent — see
// plugins.InstalledManifest's doc comment for why "absent" stays a
// tolerated no-op) must refuse the write rather than silently store a
// possibly-manifest-declared-secret value in plaintext. Before the fix,
// this POST answered 200 and wrote merchant_code — a key the heuristic
// does not catch — as plain JSON.
func TestPluginSettingsAPI_POST_RefusesWriteWhenManifestUnreadable(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	ctx := context.Background()

	pluginsRoot := t.TempDir()
	paths.Init(pluginsRoot)
	t.Cleanup(func() { paths.Init("") })
	version, ok, err := data.NewPluginRepo(dp.Db).GetActivePluginVersion(ctx, "p1")
	if err != nil || !ok {
		t.Fatalf("p1 active version: %q %v %v", version, ok, err)
	}
	manifestDir := paths.Plugins("p1", version)
	if err := os.MkdirAll(manifestDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Deliberately malformed JSON — manifest.json EXISTS (unlike the
	// tolerated "absent" case) but cannot be parsed.
	if err := os.WriteFile(filepath.Join(manifestDir, "manifest.json"), []byte(`{not valid json`), 0o644); err != nil {
		t.Fatal(err)
	}
	if plugins.IsSecretSettingKey("merchant_code") {
		t.Fatal("test premise: merchant_code must NOT match the key-name heuristic")
	}
	seedPluginSetting(t, dp, "p1", "merchant_code", "M-old", "global")

	form := strings.NewReader("setting_merchant_code=M-new")
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("POST with an unparseable manifest: code %d body %s, want 500 (refused)", rec.Code, rec.Body.String())
	}

	var raw string
	if err := dp.Db.QueryRowContext(ctx, `SELECT value_json FROM plugin_settings WHERE plugin_id = 'p1' AND key = 'merchant_code'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if raw != `"M-old"` {
		t.Fatalf("refused write must leave the existing row untouched, got %q", raw)
	}
	if strings.Contains(raw, "M-new") {
		t.Fatalf("the new value must never reach the database when the manifest can't be resolved, got %q", raw)
	}
}

// ADR-0085 (ut-docs#1708): the AI plugin's api_key field carries a
// data-protection notice ABOVE its input — the operator reads what a hosted
// provider receives before they can type a key. It is specific to that one
// plugin's one key: every other plugin's api_key (p1's here) and the AI
// plugin's own non-secret settings render exactly as before.
func TestPluginSettingsPage_GET_AIPluginAPIKeyShowsHostedProviderNotice(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	seedAIPluginRows(t, dp.Db, true)
	seedPluginSetting(t, dp, AIPluginID, "provider", "self_hosted", "global")
	seedPluginSetting(t, dp, AIPluginID, "endpoint", "http://localhost:11434", "global")
	// A real value, not empty (review finding, ut-docs#1708): the empty seed
	// this test used before couldn't distinguish "masked" from "nothing to
	// leak in the first place". TestPluginSettingsPage_GET_RendersPlainValueAndMasksSecret
	// already proves the underlying isSecret/masking path generically; this
	// asserts the same property specifically for the AI plugin's own key.
	seedPluginSetting(t, dp, AIPluginID, "api_key", "sk-ant-should-never-render", "global")
	seedPluginSetting(t, dp, "p1", "api_key", "other-plugins-secret", "global")

	notice := httpx.T("en", "plugins.settings.ai.hosted_provider_notice")
	if notice == "" || notice == "plugins.settings.ai.hosted_provider_notice" {
		t.Fatalf("notice key must resolve to real copy in en.json, got %q", notice)
	}
	// html/template escapes the copy's apostrophes (&#39;) on the way out —
	// compare what the browser actually receives.
	notice = html.EscapeString(notice)

	req := httptest.NewRequest(http.MethodGet, "/plugins/"+AIPluginID+"/settings", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET AI plugin settings: code %d body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if n := strings.Count(body, notice); n != 1 {
		t.Fatalf("expected the hosted-provider notice exactly once (api_key only, not endpoint/provider), got %d in:\n%s", n, body)
	}
	noticeAt := strings.Index(body, notice)
	inputAt := strings.Index(body, `name="setting_api_key"`)
	if inputAt < 0 {
		t.Fatalf("expected the masked api_key input, got:\n%s", body)
	}
	if noticeAt > inputAt {
		t.Fatalf("the notice must render ABOVE the api_key input (notice at %d, input at %d)", noticeAt, inputAt)
	}
	if !strings.Contains(body, `type="password" name="setting_api_key"`) {
		t.Fatalf("api_key must still render masked, got:\n%s", body)
	}
	if strings.Contains(body, "sk-ant-should-never-render") {
		t.Fatal("the AI plugin's own api_key value must never render into the page")
	}

	// Another plugin's api_key is a plain secret field: no notice.
	req = httptest.NewRequest(http.MethodGet, "/plugins/p1/settings", nil)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET p1 settings: code %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), notice) {
		t.Fatal("the hosted-provider notice must only render for the AI plugin's api_key, not every plugin's secret field")
	}
}

// ut-docs#3126: an image_model off the licence-checked allow-list turns
// background removal off at resolve time; the generic settings editor has no
// per-plugin save-time validation, so the AI plugin's image_model field shows
// a plain hint above its input (never a modal). Allowed or empty: no hint.
func TestPluginSettingsPage_GET_AIImageModelUnsupportedHint(t *testing.T) {
	hint := httpx.T("en", "plugins.settings.ai.image_model_unsupported")
	if hint == "" || hint == "plugins.settings.ai.image_model_unsupported" {
		t.Fatalf("hint key must resolve to real copy in en.json, got %q", hint)
	}
	hint = html.EscapeString(hint)

	for _, tc := range []struct {
		model string
		want  bool
	}{
		{"bria-rmbg", true},
		{"isnet-general-use", true},
		{"birefnet-general-lite", false},
		{"u2netp", false},
		{"", false},
	} {
		t.Run("model="+tc.model, func(t *testing.T) {
			t.Setenv("UT_AUTH", "off")
			mux, dp := newPluginSettingsTestDeps(t)
			seedAIPluginRows(t, dp.Db, true)
			seedPluginSetting(t, dp, AIPluginID, "image_endpoint", "http://rembg.local:7000", "global")
			seedPluginSetting(t, dp, AIPluginID, "image_model", tc.model, "global")
			// Another plugin's same-named key never gets the hint.
			seedPluginSetting(t, dp, "p1", "image_model", "bria-rmbg", "global")

			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/plugins/"+AIPluginID+"/settings", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET: code %d body %s", rec.Code, rec.Body.String())
			}
			body := rec.Body.String()
			n := strings.Count(body, hint)
			if !tc.want {
				if n != 0 {
					t.Fatalf("model %q: hint must not render, got:\n%s", tc.model, body)
				}
				return
			}
			if n != 1 {
				t.Fatalf("model %q: want the hint exactly once, got %d in:\n%s", tc.model, n, body)
			}
			hintAt := strings.Index(body, hint)
			inputAt := strings.Index(body, `name="setting_image_model"`)
			if inputAt < 0 || hintAt > inputAt {
				t.Fatalf("hint must render ABOVE the image_model input (hint %d, input %d)", hintAt, inputAt)
			}
			if !strings.Contains(body, `<p class="muted">`+hint+`</p>`) {
				t.Fatalf("hint must be a plain muted paragraph, got:\n%s", body)
			}
			// The text input still shows the stored value so the shop can fix it.
			if !strings.Contains(body, `name="setting_image_model" value="`+tc.model+`"`) {
				t.Fatalf("image_model input must keep its value, got:\n%s", body)
			}

			rec = httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/plugins/p1/settings", nil))
			if strings.Contains(rec.Body.String(), hint) {
				t.Fatal("the hint is for the AI plugin's image_model only")
			}
		})
	}
}

// ut-docs#4095: image_endpoint is plain text on purpose (an `endpoint` type
// would grant the plugin http:lan egress), so save never checks it. A set
// value that is not a plain http(s) URL leaves the shop's own service unused
// — bgremove refuses it at resolve time — and the field shows a plain hint
// above its input. A valid URL (surrounding space trimmed, as the resolver
// does) or an empty value: no hint.
func TestPluginSettingsPage_GET_AIImageEndpointInvalidHint(t *testing.T) {
	hint := httpx.T("en", "plugins.settings.ai.image_endpoint_invalid")
	if hint == "" || hint == "plugins.settings.ai.image_endpoint_invalid" {
		t.Fatalf("hint key must resolve to real copy in en.json, got %q", hint)
	}
	hint = html.EscapeString(hint)

	for _, tc := range []struct {
		name, endpoint string
		want           bool
	}{
		{"no scheme", "192.168.1.20:7000", true},
		{"bare host", "rembg.local", true},
		{"ftp scheme", "ftp://rembg.local:7000", true},
		{"query", "http://rembg.local:7000/?x=1", true},
		{"valid", "http://rembg.local:7000", false},
		{"valid https path", "https://rembg.local/api", false},
		{"valid with spaces", "  http://192.168.1.20:7000  ", false},
		{"empty", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("UT_AUTH", "off")
			mux, dp := newPluginSettingsTestDeps(t)
			seedAIPluginRows(t, dp.Db, true)
			seedPluginSetting(t, dp, AIPluginID, "image_endpoint", tc.endpoint, "global")
			// Another plugin's same-named key never gets the hint.
			seedPluginSetting(t, dp, "p1", "image_endpoint", "rembg.local", "global")

			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/plugins/"+AIPluginID+"/settings", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET: code %d body %s", rec.Code, rec.Body.String())
			}
			body := rec.Body.String()
			n := strings.Count(body, hint)
			if !tc.want {
				if n != 0 {
					t.Fatalf("endpoint %q: hint must not render, got:\n%s", tc.endpoint, body)
				}
				if !strings.Contains(body, `name="setting_image_endpoint"`) {
					t.Fatalf("endpoint %q: the image_endpoint input must still render, got:\n%s", tc.endpoint, body)
				}
				return
			}
			if n != 1 {
				t.Fatalf("endpoint %q: want the hint exactly once, got %d in:\n%s", tc.endpoint, n, body)
			}
			hintAt := strings.Index(body, hint)
			inputAt := strings.Index(body, `name="setting_image_endpoint"`)
			if inputAt < 0 || hintAt > inputAt {
				t.Fatalf("hint must render ABOVE the image_endpoint input (hint %d, input %d)", hintAt, inputAt)
			}
			if !strings.Contains(body, `<p class="muted">`+hint+`</p>`) {
				t.Fatalf("hint must be a plain muted paragraph, got:\n%s", body)
			}
			// The text input still shows the stored value so the shop can fix it.
			if !strings.Contains(body, `name="setting_image_endpoint" value="`+tc.endpoint+`"`) {
				t.Fatalf("image_endpoint input must keep its value, got:\n%s", body)
			}

			rec = httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/plugins/p1/settings", nil))
			if strings.Contains(rec.Body.String(), hint) {
				t.Fatal("the hint is for the AI plugin's image_endpoint only")
			}
		})
	}
}

// seedPluginPermissions installs a plugin manifest declaring the given
// permissions (all starting ungranted), mirroring how a real install
// populates plugin_permissions — ListPluginPermissions reads that table,
// not the manifest directly, so a test must go through the same install
// path (internal/plugins.PersistManifest) rather than inserting rows by
// hand. Any name listed in granted is then explicitly granted.
func seedPluginPermissions(t *testing.T, db *sql.DB, pluginID string, permissions []string, granted ...string) {
	t.Helper()
	m := &plugins.Manifest{
		ID:          pluginID,
		Name:        pluginID,
		Version:     "1.0.0",
		Entrypoint:  "./test",
		Permissions: permissions,
	}
	if err := plugins.PersistManifest(context.Background(), db, m, plugins.InstallOptions{}); err != nil {
		t.Fatalf("persist manifest for %s: %v", pluginID, err)
	}
	for _, p := range granted {
		if err := plugins.GrantPermission(context.Background(), db, pluginID, p); err != nil {
			t.Fatalf("grant %s/%s: %v", pluginID, p, err)
		}
	}
}

func TestPluginSettingsPage_GET_RendersPermissionsWithGrantStatus(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	seedPluginPermissions(t, dp.Db, "p-perm", []string{"sales:read", "sales:write"}, "sales:read")

	req := httptest.NewRequest(http.MethodGet, "/plugins/p-perm/settings", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /plugins/p-perm/settings: code %d body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "sales:read") || !strings.Contains(body, "sales:write") {
		t.Fatalf("expected both declared permissions rendered, got:\n%s", body)
	}
	revokeAt := strings.Index(body, `data-perm-name="sales:read"`)
	grantAt := strings.Index(body, `data-perm-name="sales:write"`)
	if revokeAt < 0 || grantAt < 0 {
		t.Fatalf("expected an action button per permission, got:\n%s", body)
	}
	// sales:read is granted -> Revoke button; sales:write is not -> Grant button.
	if !strings.Contains(body[max(0, revokeAt-200):revokeAt+50], `data-perm-action="revoke"`) {
		t.Fatalf("expected sales:read (granted) to render a revoke action, got:\n%s", body)
	}
	if !strings.Contains(body[max(0, grantAt-200):grantAt+50], `data-perm-action="grant"`) {
		t.Fatalf("expected sales:write (not granted) to render a grant action, got:\n%s", body)
	}
}

// ut-docs#3553: the settings Permissions table shows the same plain-language
// description as the store page, as visible text under the raw name; a
// name core does not recognise renders the raw name only.
func TestPluginSettingsPage_GET_PermissionsShowPlainLanguageDescriptions(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	seedPluginPermissions(t, dp.Db, "p-desc", []string{"http:lan", "view:sales", "sales:read", "legacy.thing"}, "http:lan")

	req := httptest.NewRequest(http.MethodGet, "/plugins/p-desc/settings", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /plugins/p-desc/settings: code %d body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()

	for _, tc := range []struct{ perm, key string }{
		{"http:lan", "plugins.permissions.desc.http_lan"},
		{"view:sales", "plugins.permissions.desc.view"},
		// Owner 2026-12-22: every permission core recognises has words.
		{"sales:read", "plugins.permissions.desc.entity_read"},
	} {
		want := html.EscapeString(httpx.T("en", tc.key))
		if want == tc.key || want == "" {
			t.Fatalf("test setup: no English text for %s", tc.key)
		}
		nameAt := strings.Index(body, `<code dir="ltr">`+tc.perm+`</code>`)
		if nameAt < 0 {
			t.Fatalf("expected %s as <code dir=\"ltr\"> name, got:\n%s", tc.perm, body)
		}
		rowEnd := strings.Index(body[nameAt:], "</td>")
		cell := body[nameAt : nameAt+rowEnd]
		if !strings.Contains(cell, `<span class="perm-desc muted">`+want+`</span>`) {
			t.Fatalf("expected %s description %q in its name cell, got cell:\n%s", tc.perm, want, cell)
		}
	}

	// A stored name core does not recognise has no description: its name
	// cell renders the raw name only, no perm-desc line.
	const plainCell = `<td style="font-family:monospace">legacy.thing</td>`
	at := strings.Index(body, plainCell)
	if at < 0 {
		t.Fatalf("expected legacy.thing as a plain name cell %q, got:\n%s", plainCell, body)
	}
	cellEnd := strings.Index(body[at:], "</td>")
	if strings.Contains(body[at:at+cellEnd], "perm-desc") {
		t.Fatalf("legacy.thing has no description but rendered a perm-desc line:\n%s", body[at:at+cellEnd])
	}
}

func TestPluginSettingsPage_GET_NoPermissionsShowsEmptyState(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, _ := newPluginSettingsTestDeps(t)

	// p1 has no manifest with declared permissions in this test DB.
	req := httptest.NewRequest(http.MethodGet, "/plugins/p1/settings", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /plugins/p1/settings: code %d body %s", rec.Code, rec.Body.String())
	}
	want := httpx.T("en", "plugins.settings.permissions.none")
	if !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("expected the no-permissions empty state %q, got:\n%s", want, rec.Body.String())
	}
}

// The grant/revoke endpoints themselves (internal/pages/plugin_api.go) are
// pre-existing and already covered at the internal/plugins level
// (TestCheckPermission_Granted et al.) — this proves the new UI's own
// wiring: a grant via the real handler is reflected on the page's very
// next GET, end to end through plugins.ListPluginPermissions.
func TestPluginSettingsAPI_GrantThenPageShowsGrantedStatus(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	pluginMux, dp := newPluginSettingsTestDeps(t)
	seedPluginPermissions(t, dp.Db, "p-perm2", []string{"events:receive"})

	apiMux := http.NewServeMux()
	registerPluginAPI(apiMux, dp)

	postReq := httptest.NewRequest(http.MethodPost, "/api/plugins/permissions/grant",
		strings.NewReader("plugin_id=p-perm2&permission=events%3Areceive"))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postRec := httptest.NewRecorder()
	apiMux.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("POST grant: code %d body %s", postRec.Code, postRec.Body.String())
	}

	getReq := httptest.NewRequest(http.MethodGet, "/plugins/p-perm2/settings", nil)
	getRec := httptest.NewRecorder()
	pluginMux.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET after grant: code %d body %s", getRec.Code, getRec.Body.String())
	}
	body := getRec.Body.String()
	at := strings.Index(body, `data-perm-name="events:receive"`)
	if at < 0 {
		t.Fatalf("expected events:receive to render, got:\n%s", body)
	}
	if !strings.Contains(body[max(0, at-200):at+50], `data-perm-action="revoke"`) {
		t.Fatalf("expected events:receive to show as granted (revoke action) after the grant, got:\n%s", body)
	}
}

// ut-docs#2899: a setting-bound permission reads as words on the settings
// page, while grant/revoke still act on the raw permission string.
func TestPluginSettingsPage_GET_RendersSettingBoundPermissionInWords(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	seedPluginPermissions(t, dp.Db, "p-bound", []string{"net:@setting:endpoint_url"})

	req := httptest.NewRequest(http.MethodGet, "/plugins/p-bound/settings", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET: code %d", rec.Code)
	}
	body := rec.Body.String()
	label := httpx.T("en", "plugins.permissions.setting_bound")
	if label == "plugins.permissions.setting_bound" || !strings.Contains(body, label) {
		t.Fatalf("settings page missing the setting-bound label %q", label)
	}
	if !strings.Contains(body, "endpoint_url") {
		t.Errorf("settings page must name the setting the grant follows")
	}
	if !strings.Contains(body, `data-perm-name="net:@setting:endpoint_url"`) {
		t.Errorf("grant/revoke must still act on the raw permission string")
	}
}

// ut-docs#2899 review: next to a setting-bound permission the admin sees
// the address it CURRENTLY unlocks (a manifest default included), or "not
// set" — granting without seeing the target would be granting blind.
func TestPluginSettingsPage_GET_ShowsResolvedSettingBoundAddress(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	seedPluginPermissions(t, dp.Db, "p-bound", []string{"tcp:@setting:okc.host:okc.port", "net:@setting:endpoint_url", "net:@setting:backup_url"})
	seedPluginSetting(t, dp, "p-bound", "okc.host", "127.0.0.1", "global")
	seedPluginSetting(t, dp, "p-bound", "okc.port", "4711", "global")
	seedPluginSetting(t, dp, "p-bound", "endpoint_url", "https://ERP.lan:8443/hook?token=x", "global")

	req := httptest.NewRequest(http.MethodGet, "/plugins/p-bound/settings", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET: code %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `data-bound-target="127.0.0.1:4711"`) {
		t.Errorf("tcp setting-bound row must show the resolved 127.0.0.1:4711")
	}
	if !strings.Contains(body, `data-bound-target="erp.lan"`) {
		t.Errorf("net setting-bound row must show the endpoint URL's host erp.lan")
	}
	notSet := httpx.T("en", "plugins.permissions.setting_bound_not_set")
	if notSet == "plugins.permissions.setting_bound_not_set" || !strings.Contains(body, `data-bound-target="">`+notSet) {
		t.Errorf("an unset setting-bound target must read %q", notSet)
	}
}

// ut-docs#2899 review: the settings-saved audit row names WHICH keys
// changed (so a moved setting-bound grant is traceable), never their values.
func TestPluginSettingsAPI_POST_AuditRecordsChangedKeysNotValues(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	ctx := context.Background()
	seedPluginSetting(t, dp, "p1", "endpoint_url", "https://old.example", "global")
	seedPluginSetting(t, dp, "p1", "api_key", "original-secret", "global")
	seedPluginSetting(t, dp, "p1", "label", "same", "global")

	form := "setting_endpoint_url=https%3A%2F%2Fnew-host.example&setting_api_key=new-secret-value&setting_label=same"
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST: code %d body %s", rec.Code, rec.Body.String())
	}
	var raw string
	if err := dp.Db.QueryRowContext(ctx, `SELECT data_json FROM audit_log WHERE action = 'plugin_settings_saved'`).Scan(&raw); err != nil {
		t.Fatalf("query audit log: %v", err)
	}
	var got struct {
		Changed int      `json:"changed"`
		Keys    []string `json:"keys"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("audit data_json %q: %v", raw, err)
	}
	if got.Changed != 2 || strings.Join(got.Keys, ",") != "api_key,endpoint_url" {
		t.Fatalf("audit = %s, want changed 2 and keys [api_key endpoint_url]", raw)
	}
	for _, v := range []string{"new-host", "new-secret-value", "old.example", "original-secret"} {
		if strings.Contains(raw, v) {
			t.Fatalf("audit row must never carry setting values, found %q in %s", v, raw)
		}
	}
}

// takeawayInputTag reports whether the <input> carrying name="<name>" also
// contains attr (ut-docs#2974).
func takeawayInputTag(t *testing.T, body, name, attr string) bool {
	t.Helper()
	i := strings.Index(body, `name="`+name+`"`)
	if i < 0 {
		t.Fatalf("no input named %s", name)
	}
	start := strings.LastIndex(body[:i], "<input")
	end := i + strings.Index(body[i:], ">")
	return start >= 0 && strings.Contains(body[start:end], attr)
}

// ut-docs#2974: the takeaway override uses the shared comma-tolerant percent
// grammar (httpx.ParsePercentBP): "1,5" and "7.25" are accepted.
func TestPluginSettingsAPI_POST_TypedTakeawayOverrides_AcceptsDecimalComma(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	for _, c := range []struct {
		in   string
		want int
	}{{"1,5", 150}, {"7.25", 725}} {
		mux, dp := newPluginSettingsTestDeps(t)
		seedTaxCode(t, dp, "tax_19", "Standard VAT", 1900, nil)
		seedPluginSetting(t, dp, "p1", "takeaway_rate_overrides", `{}`, "global")
		form := "setting_takeaway_typed=1&takeaway_pct_tax_19=" + url.QueryEscape(c.in)
		req := httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", strings.NewReader(form))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%q: code %d body %s", c.in, rec.Code, rec.Body.String())
		}
		rows, err := data.NewPluginRepo(dp.Db).ListPluginSettings(context.Background(), "p1")
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Key == "takeaway_rate_overrides" {
				if got := settingsGetRoundTrip(t, row.ValueJSON); got["tax_19"] != c.want || len(got) != 1 {
					t.Fatalf("%q: stored %+v, want tax_19=%d", c.in, got, c.want)
				}
			}
		}
	}
}

// ut-docs#4086: out-of-range stored overrides must never prefill an input
// (a bad value blocked the whole form), must never be silently blank, and
// prefills use the locale's decimal separator.
func TestBuildTaxOverrideRows_OutOfRangeStoredIsBlankWithNotice(t *testing.T) {
	tcs := []data.TaxCodeView{{ID: "tax_a", Name: "A", RateBP: 1900}, {ID: "tax_b", Name: "B", RateBP: 700}}
	cases := []struct {
		stored string
		id     string
		orphan bool
		want   string
	}{
		{`{"gone":-500}`, "gone", true, "-5%"},
		{`{"gone":15000}`, "gone", true, "150%"},
		{`{"gone":0}`, "gone", true, "0%"},
		{`{"tax_a":0}`, "tax_a", false, "0%"},
		{`{"tax_a":-100}`, "tax_a", false, "-1%"},
		{`{"tax_a":10001}`, "tax_a", false, "100.01%"},
	}
	for _, c := range cases {
		rows, ok := buildTaxOverrideRows(c.stored, tcs, "en")
		if !ok {
			t.Fatalf("%s: not ok", c.stored)
		}
		found := false
		for _, r := range rows {
			if r.TaxCodeID != c.id {
				continue
			}
			found = true
			if r.Orphan != c.orphan || r.OverridePercent != "" || r.InvalidStoredPercent != c.want {
				t.Fatalf("%s: row %+v, want blank override + InvalidStoredPercent %q", c.stored, r, c.want)
			}
		}
		if !found {
			t.Fatalf("%s: row %s missing", c.stored, c.id)
		}
	}
}

func TestBuildTaxOverrideRows_ValidValuesAreLocalized(t *testing.T) {
	tb := int64(1050)
	tcs := []data.TaxCodeView{{ID: "tax_a", Name: "A", RateBP: 1925, TakeawayRateBP: &tb}}
	for _, c := range []struct{ locale, over, dine, ph string }{
		{"de", "7,5", "19,25\u00a0%", "10,5"},
		{"en", "7.5", "19.25%", "10.5"},
		// ut-docs#4281: the read-only dine-in rate is on-screen text with the
		// locale's sign and digits; the input values stay typeable.
		{"tr", "7,5", "%19,25", "10,5"},
		{"fa", "7.5", "\u06f1\u06f9\u066b\u06f2\u06f5\u066a", "10.5"},
	} {
		rows, _ := buildTaxOverrideRows(`{"tax_a":750}`, tcs, c.locale)
		r := rows[0]
		if r.OverridePercent != c.over || r.DineInPercent != c.dine || r.PlaceholderPercent != c.ph || r.InvalidStoredPercent != "" {
			t.Fatalf("%s: %+v", c.locale, r)
		}
	}
}

func TestBuildTaxOverrideRows_BoundariesAreValid(t *testing.T) {
	tcs := []data.TaxCodeView{{ID: "tax_a", Name: "A", RateBP: 1900}}
	rows, _ := buildTaxOverrideRows(`{"tax_a":10000,"gone":1}`, tcs, "en")
	if rows[0].OverridePercent != "100" || rows[0].InvalidStoredPercent != "" || rows[1].OverridePercent != "0.01" || rows[1].InvalidStoredPercent != "" {
		t.Fatalf("%+v", rows)
	}
}

func TestPluginSettingsAPI_POST_TypedTakeawayOverrides_LocalizedPrefillRoundTrips(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	seedTaxCode(t, dp, "tax_19", "Standard VAT", 1900, nil)
	seedPluginSetting(t, dp, "p1", "takeaway_rate_overrides", `{"tax_19":750}`, "global")
	rows, _ := buildTaxOverrideRows(`{"tax_19":750}`, []data.TaxCodeView{{ID: "tax_19", RateBP: 1900}}, "de")
	if rows[0].OverridePercent != "7,5" {
		t.Fatalf("prefill %q", rows[0].OverridePercent)
	}
	form := "setting_takeaway_typed=1&takeaway_pct_tax_19=" + url.QueryEscape(rows[0].OverridePercent)
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/p1/settings", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true") // the page posts with htmx (ut-docs#4157: a no-JS save redirects)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("code %d body %s", rec.Code, rec.Body.String())
	}
	stored, err := data.NewPluginRepo(dp.Db).ListPluginSettings(context.Background(), "p1")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range stored {
		if row.Key == "takeaway_rate_overrides" {
			if got := settingsGetRoundTrip(t, row.ValueJSON); got["tax_19"] != 750 || len(got) != 1 {
				t.Fatalf("stored %+v, want tax_19=750", got)
			}
		}
	}
}

func TestPluginSettingsPage_GET_InvalidStoredOverrideShowsNoticeAndNoBadValue(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	seedTaxCode(t, dp, "tax_19", "Standard VAT", 1900, nil)
	seedPluginSetting(t, dp, "p1", "takeaway_rate_overrides", `{"tax_19":0,"tax_gone":-500,"tax_big":15000}`, "global")
	req := httptest.NewRequest(http.MethodGet, "/plugins/p1/settings", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET: code %d body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, id := range []string{"tax_19", "tax_gone", "tax_big"} {
		if !strings.Contains(body, `id="takeaway-invalid-`+id+`"`) || !strings.Contains(body, `aria-describedby="takeaway-invalid-`+id+`"`) {
			t.Fatalf("missing invalid notice for %s: %s", id, body)
		}
	}
	for _, want := range []string{"Invalid takeaway rate: -5%", "Invalid takeaway rate: 150%", "Invalid takeaway rate: 0%"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in %s", want, body)
		}
	}
	for _, bad := range []string{`value="-5"`, `value="150"`, `value="0"`} {
		if strings.Contains(body, bad) {
			t.Fatalf("input carries out-of-range %s", bad)
		}
	}
}

// ut-docs#4448: an unsupported image_model only makes bgremove refuse the
// shop's own rembg service; the photo picker then falls back to the built-in
// on-device model (cutoutEngineBuiltin, ut-docs#4137). The hint must say so,
// like its image_endpoint_invalid sibling and the plugins help page, not
// claim background removal is off. Checked in every core locale.
func TestAIImageModelUnsupportedHint_SaysBuiltinStaysOn(t *testing.T) {
	if bgremove.New(bgremove.ImageConfig{Provider: bgremove.ImageProviderSelfHosted, Endpoint: "http://192.168.1.20:7000", Model: "bria-rmbg"}).CanCutout() {
		t.Fatal("precondition: an unsupported model must leave the shop's service unused")
	}
	en := httpx.T("en", "plugins.settings.ai.image_model_unsupported")
	if !strings.Contains(en, "built-in background removal") || strings.Contains(en, "stays off") {
		t.Errorf("en hint must say the till keeps its built-in background removal, got %q", en)
	}
	sibling := map[string]string{}
	for _, lang := range []string{"ar", "fa", "tr"} {
		sibling[lang] = httpx.T(lang, "plugins.settings.ai.image_endpoint_invalid")
	}
	// Each translation reuses its sibling's "keeps using its built-in
	// background removal" clause verbatim, so the two hints read alike.
	clause := map[string]string{
		"ar": "ويواصل استخدام إزالة الخلفية المدمجة",
		"fa": "همچنان از حذف پس‌زمینهٔ داخلی استفاده می‌کند",
		"tr": "yerleşik arka plan kaldırmayı kullanmaya devam eder",
	}
	for lang, c := range clause {
		if !strings.Contains(sibling[lang], c) {
			t.Fatalf("%s: sibling image_endpoint_invalid no longer carries %q; update this test", lang, c)
		}
		if got := httpx.T(lang, "plugins.settings.ai.image_model_unsupported"); !strings.Contains(got, c) {
			t.Errorf("%s hint must say the till keeps its built-in background removal (%q), got %q", lang, c, got)
		}
	}
}

// ut-docs#4281: a percent setting's min/max in a validation error is
// on-screen text, so it carries the locale's sign placement and digits.
func TestFormatSettingLimit_PercentIsLocaleDisplay(t *testing.T) {
	for locale, want := range map[string]string{
		"en": "50.00%",
		"de": "50,00\u00a0%",
		"tr": "%50,00",
		"fa": "\u06f5\u06f0\u066b\u06f0\u06f0\u066a",
	} {
		if got := formatSettingLimit(plugins.SettingTypePercent, 5000, locale); got != want {
			t.Errorf("%s: formatSettingLimit(percent, 5000) = %q, want %q", locale, got, want)
		}
	}
}

// ut-docs#5157: a secret sealed under a key this till does not hold (a
// phone/iCloud restore) says so under the field, in words, no modal.
func TestPluginSettingsPage_UnreadableSecretSaysEnterItAgain(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newPluginSettingsTestDeps(t)
	other := make([]byte, secrets.KeySize)
	for i := range other {
		other[i] = byte(i + 7)
	}
	foreign, err := secrets.Seal(other, []byte(`"sk-from-old-phone"`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.Exec(`INSERT INTO plugin_settings (id, plugin_id, key, value_json, scope) VALUES ('un1', 'p1', 'api_key', ?, 'global')`, foreign); err != nil {
		t.Fatal(err)
	}
	seedPluginSetting(t, dp, "p1", "endpoint_url", "https://plugin.example/api", "global")

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/plugins/p1/settings", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET: code %d body %s", rec.Code, rec.Body.String())
	}
	body := html.UnescapeString(rec.Body.String())
	const msg = "The saved value can't be read on this till (for example after restoring onto a new device). Enter it again."
	if strings.Count(body, msg) != 1 {
		t.Fatalf("want the message exactly once (for the unreadable field only), got %d in %s", strings.Count(body, msg), body)
	}
	if strings.Contains(body, "sk-from-old-phone") || strings.Contains(body, "sealed:") {
		t.Fatal("secret material reached the page")
	}
}
