package pages

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

func importCafeCSV(t *testing.T, mux *http.ServeMux) string {
	t.Helper()
	body, ct := multipartCSV(t, cafeTaxCSV, map[string]string{"commit": "1"})
	req := httptest.NewRequest(http.MethodPost, "/api/import", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("commit: code %d body %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// ut-docs#7473 (ADR-0129 §2): the takeaway-rate import resolves the plugin by
// the tax.rate.ask hook it holds, not by the German plugin's id.
func TestImport_TakeawayOverridesGoToTheTaxRateAskOwner(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	dp := newImportTestDeps(t)
	initAuthTestI18n(t)
	const owner = "com.example.tax-elsewhere"
	seedInstalledPlugin(t, dp.Db, owner, "1.0.0")
	seedRateAskHook(t, dp.Db, owner)
	mux := http.NewServeMux()
	registerImport(mux, dp)

	importCafeCSV(t, mux)

	repo := data.NewPluginRepo(dp.Db)
	if _, ok, err := repo.GetPluginSetting(t.Context(), owner, "takeaway_rate_overrides"); err != nil || !ok {
		t.Fatalf("the tax.rate.ask owner %s got no takeaway_rate_overrides (ok=%v err=%v)", owner, ok, err)
	}
	if _, ok, _ := repo.GetPluginSetting(t.Context(), taxDePluginID, "takeaway_rate_overrides"); ok {
		t.Fatalf("a plugin never installed was written to by id")
	}
}

// A plugin carrying the German plugin's id but not the hook owns no rate
// switch: the import neither writes to it nor warns.
func TestImport_PluginIDWithoutTheHookIsNotTheRateSwitchOwner(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	dp := newImportTestDeps(t)
	initAuthTestI18n(t)
	seedInstalledPlugin(t, dp.Db, taxDePluginID, "1.0.0")
	mux := http.NewServeMux()
	registerImport(mux, dp)

	resp := importCafeCSV(t, mux)

	if _, ok, _ := data.NewPluginRepo(dp.Db).GetPluginSetting(t.Context(), taxDePluginID, "takeaway_rate_overrides"); ok {
		t.Fatal("takeaway_rate_overrides written to a plugin that holds no tax.rate.ask hook")
	}
	if strings.Contains(resp, "installed but disabled") || strings.Contains(resp, "could not be saved") {
		t.Fatalf("no owner: the summary must stay silent, got %s", resp)
	}
}

// A first install takes the rates for the hook owner only.
func TestTakeSavedRates_OnlyTheHookOwner(t *testing.T) {
	isolatePluginsDir(t)
	db := openRealSchemaPagesDB(t)
	const owner = "com.example.tax-elsewhere"
	seedInstalledPlugin(t, db, owner, "1.0.0")
	seedRateAskHook(t, db, owner)
	seedInstalledPlugin(t, db, taxDePluginID, "1.0.0") // right id, no hook
	bp := 700
	if _, err := data.NewCatalogRepo(db).CreateTaxCode(t.Context(), "19% (takeaway 7%)", 1900, &bp); err != nil {
		t.Fatal(err)
	}

	takeSavedRatesOnFirstInstall(t.Context(), &common.Deps{Db: db}, taxDePluginID)
	repo := data.NewPluginRepo(db)
	if _, ok, _ := repo.GetPluginSetting(t.Context(), owner, "takeaway_rate_overrides"); ok {
		t.Fatal("rates taken for a plugin that was not the one activated")
	}
	takeSavedRatesOnFirstInstall(t.Context(), &common.Deps{Db: db}, owner)
	if _, ok, err := repo.GetPluginSetting(t.Context(), owner, "takeaway_rate_overrides"); err != nil || !ok {
		t.Fatalf("owner got no rates on its first install (ok=%v err=%v)", ok, err)
	}
	if _, ok, _ := repo.GetPluginSetting(t.Context(), taxDePluginID, "takeaway_rate_overrides"); ok {
		t.Fatal("id-only plugin was written to")
	}
}
