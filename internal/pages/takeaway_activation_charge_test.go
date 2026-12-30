package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Switching the tax plugin on again, or changing its version, never changes
// what a takeaway sale is charged. Only the first install in a shop takes the
// saved rates, and it says so. All through the real handlers and the plugin.

const taxAt5 = 18 // 5 % inside EUR 3.80

func pluginPost(t *testing.T, fx *takeawayRealChainFixture, verb, body string) {
	t.Helper()
	mux := http.NewServeMux()
	registerPluginAPI(mux, fx.dp.dp)
	req := httptest.NewRequest(http.MethodPost, "/api/plugins/"+taxDePluginID+"/"+verb, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: %d (%s)", verb, rec.Code, rec.Body.String())
	}
}

func publishTaxVersion(t *testing.T, fx *takeawayRealChainFixture, version string) {
	t.Helper()
	fx.mkt.publishWasmTaxVersionWithSettings(t, "listing-taxov", taxDePluginID, version, buildTaxOverridesAskGuest(t),
		[]plugins.ManifestSetting{{Key: takeawayOverrides, DefaultValue: map[string]any{}, Scope: "global"}})
}

func setEntry(t *testing.T, fx *takeawayRealChainFixture, bp int) {
	t.Helper()
	repo := data.NewPluginRepo(fx.dp.dp.Db).OnSettingsChanged(func() { takeawayChargeChanged(fx.dp.dp.Db) })
	if _, err := repo.MergeAdditiveJSONMapSetting(t.Context(), taxDePluginID, takeawayOverrides, map[string]int{fx.taxID: bp}); err != nil {
		t.Fatal(err)
	}
}

func taxCodesPage(t *testing.T, fx *takeawayRealChainFixture) string {
	t.Helper()
	rec := httptest.NewRecorder()
	taxCodesMux(fx).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/catalog/tax-codes", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("tax codes page: %d (%s)", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

func TestTaxPlugin_NoLaterActivationMovesTheChargedRate(t *testing.T) {
	activations := map[string]func(t *testing.T, fx *takeawayRealChainFixture){
		"update": func(t *testing.T, fx *takeawayRealChainFixture) {
			publishTaxVersion(t, fx, "1.1.0")
			pluginPost(t, fx, "update", `{}`)
		},
		"disable and enable": func(t *testing.T, fx *takeawayRealChainFixture) {
			pluginPost(t, fx, "disable", ``)
			pluginPost(t, fx, "enable", ``)
		},
		"update and rollback": func(t *testing.T, fx *takeawayRealChainFixture) {
			publishTaxVersion(t, fx, "1.1.0")
			pluginPost(t, fx, "update", `{}`)
			pluginPost(t, fx, "rollback", `{"version":"1.0.0"}`)
		},
		"cloud install of a new version": func(t *testing.T, fx *takeawayRealChainFixture) {
			publishTaxVersion(t, fx, "1.1.0")
			fx.dp.install(t, "listing-taxov")
		},
	}
	for _, rate := range []struct {
		name    string
		entry   int // 0 = none
		tax     int64
		differs bool
	}{
		{"saved 7, no entry", 0, taxAt19, true},
		{"saved 7, charged 7", 700, taxAt7, false},
		{"saved 7, charged 5", 500, taxAt5, true},
	} {
		for name, activate := range activations {
			t.Run(name+"/"+rate.name, func(t *testing.T) {
				fx := newTakeawayRealChainFixture(t, false)
				if rate.entry > 0 {
					setEntry(t, fx, rate.entry)
				}
				if got := takeawayTax(t, fx); got != rate.tax {
					t.Fatalf("before: tax = %d, want %d", got, rate.tax)
				}
				activate(t, fx)
				if got := takeawayTax(t, fx); got != rate.tax {
					t.Errorf("after: tax = %d, want %d: the charged rate moved by itself", got, rate.tax)
				}
				if got := strings.Contains(taxCodesPage(t, fx), "data-takeaway-differs"); got != rate.differs {
					t.Errorf("the page shows a difference = %v, want %v", got, rate.differs)
				}
			})
		}
	}
}

// Removing the plugin and installing it again is no first install.
func TestTaxPlugin_ReinstallMovesNothing(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false)
	pluginPost(t, fx, "uninstall", ``)
	fx.dp.install(t, "listing-taxov") // the same version
	if got := takeawayTax(t, fx); got != taxAt19 {
		t.Errorf("tax = %d, want %d: a reinstall moved the charged rate", got, taxAt19)
	}
	if !strings.Contains(taxCodesPage(t, fx), "data-takeaway-differs") {
		t.Error("the page does not show the difference")
	}
}

// A shop whose plugin was installed once by a till before v0.47.0 has no audit
// row to tell. Nothing that happens to that plugin moves its charged rate.
func TestTaxPlugin_NothingMovesTheRateOfAnOlderInstall(t *testing.T) {
	forget := func(t *testing.T, fx *takeawayRealChainFixture) {
		t.Helper()
		if _, err := fx.dp.dp.Db.Exec(`DELETE FROM audit_log`); err != nil {
			t.Fatal(err)
		}
	}
	for name, act := range map[string]func(t *testing.T, fx *takeawayRealChainFixture){
		"update": func(t *testing.T, fx *takeawayRealChainFixture) {
			publishTaxVersion(t, fx, "1.1.0")
			pluginPost(t, fx, "update", `{}`)
		},
		"cloud update": func(t *testing.T, fx *takeawayRealChainFixture) {
			publishTaxVersion(t, fx, "1.1.0")
			fx.dp.install(t, "listing-taxov")
		},
		"off and on": func(t *testing.T, fx *takeawayRealChainFixture) {
			pluginPost(t, fx, "disable", ``)
			pluginPost(t, fx, "enable", ``)
		},
		"same version again": func(t *testing.T, fx *takeawayRealChainFixture) {
			fx.dp.install(t, "listing-taxov")
		},
		"removed, then a newer version": func(t *testing.T, fx *takeawayRealChainFixture) {
			pluginPost(t, fx, "uninstall", ``)
			forget(t, fx)
			publishTaxVersion(t, fx, "1.1.0")
			fx.dp.install(t, "listing-taxov")
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newTakeawayRealChainFixture(t, false)
			forget(t, fx)
			if _, err := fx.dp.dp.Db.Exec(`UPDATE plugins SET installed_at = '2026-10-01T10:00:00Z', updated_at = '2026-10-01T10:00:00Z'`); err != nil {
				t.Fatal(err)
			}
			act(t, fx)
			if got := takeawayTax(t, fx); got != taxAt19 {
				t.Errorf("tax = %d, want %d: the charged rate moved by itself", got, taxAt19)
			}
		})
	}
}

// After a restart the installer no longer knows what it installed, so the same
// version installs in full. A pre-install check takes the same full path.
func TestTaxPlugin_SameVersionAgainAfterARestart(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false)
	for _, q := range []string{`DELETE FROM audit_log`, `UPDATE plugins SET installed_at = '2026-10-01T10:00:00Z', updated_at = '2026-10-01T10:00:00Z'`} {
		if _, err := fx.dp.dp.Db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	ran := false
	pre := func(context.Context, *plugins.Manifest, string) error { ran = true; return nil }
	var err error
	withPaths(fx.dp.dataDir, func() {
		_, err = cloudInstallPluginVersionTiered(t.Context(), fx.dp.dp, "listing-taxov", "", pre, false, nil, true, "")
	})
	if err != nil || !ran {
		t.Fatalf("the full install did not run: %v %v", ran, err)
	}
	if got := takeawayTax(t, fx); got != taxAt19 {
		t.Errorf("tax = %d, want %d: a reinstall moved the charged rate", got, taxAt19)
	}
}

// Each trace of a removal is evidence on its own. A till before v0.47.0 left
// only plugin_uninstall.
func TestTaxPlugin_EachRemovalTraceStopsTheTakeover(t *testing.T) {
	for _, only := range []string{"plugin_removed", "plugin_uninstall"} {
		t.Run(only, func(t *testing.T) {
			fx := newTakeawayRealChainFixture(t, false)
			pluginPost(t, fx, "uninstall", ``)
			if _, err := fx.dp.dp.Db.Exec(`DELETE FROM audit_log WHERE entity_type = 'plugin' AND action <> ?`, only); err != nil {
				t.Fatal(err)
			}
			var left int
			if err := fx.dp.dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_type = 'plugin'`).Scan(&left); err != nil || left != 1 {
				t.Fatalf("%d %s rows (%v), want 1", left, only, err)
			}
			fx.dp.install(t, "listing-taxov") // the same version
			if got := takeawayTax(t, fx); got != taxAt19 {
				t.Errorf("tax = %d, want %d: a reinstall moved the charged rate", got, taxAt19)
			}
		})
	}
}

// An additional till takes the main till's rates by sync, not the saved ones.
func TestTaxPlugin_FirstInstallOnAnAdditionalTillTakesNothing(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	initTestPaths(t)
	mkt := newFakeMarketplace(t, map[string]string{})
	primary := newSyncPluginsPrimary(t, mkt)
	_ = pinnedCatalogThenPublishTaxDe(t, mkt, primary)
	if err := primary.dp.Settings.Set(t.Context(), "sync.primary_url", "http://127.0.0.1:1"); err != nil {
		t.Fatal(err)
	}
	var err error
	withPaths(primary.dataDir, func() {
		_, err = cloudSyncInstallPluginVersion(t.Context(), primary.dp, "listing-taxov", "1.0.0", false, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := storedTakeawayOverrides(t, primary); len(got) != 0 {
		t.Errorf("rates taken on an additional till: %v", got)
	}
}

// The first install takes the saved rates and shows what it charges, on the
// plugins page and on the tax codes page, and in the audit log.
func TestTaxPlugin_FirstInstallShowsWhatItCharges(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	initTestPaths(t)
	mkt := newFakeMarketplace(t, map[string]string{})
	primary := newSyncPluginsPrimary(t, mkt)
	taxID := pinnedCatalogThenPublishTaxDe(t, mkt, primary)
	installTaxDeViaHTTP(t, primary, "listing-taxov")
	if got := storedTakeawayOverrides(t, primary); got[taxID] != 700 {
		t.Fatalf("overrides = %v", got)
	}
	usePaths(t, primary.dataDir)
	mux := http.NewServeMux()
	registerTaxCodes(mux, primary.dp)
	registerPluginsPage(mux, primary.dp)
	for _, path := range []string{"/catalog/tax-codes", "/plugins"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if body := rec.Body.String(); !strings.Contains(body, `data-testid="takeaway-rates-taken"`) || !strings.Contains(body, "Imported 19% (takeaway 7%)") {
			t.Errorf("%s does not show the rates the install charges (%d)", path, rec.Code)
		}
	}
	var n int
	if err := primary.dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_type = 'plugin' AND entity_id = ? AND action = 'takeaway_rates_taken'`, taxDePluginID).Scan(&n); err != nil || n != 1 {
		t.Errorf("audit rows = %d (%v), want 1", n, err)
	}
}

// A person typed the rate while the plugin was off: it is their choice, and
// the plugin charges it once it is on.
func TestTaxCodeScreen_RateTypedWhileThePluginIsOff(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false)
	pluginPost(t, fx, "disable", ``)
	postOK(t, taxCodesMux(fx), "/api/catalog/tax-codes/update", taxCodeForm(fx.taxID, "Drinks", "19", "5"))
	if got := takeawayTax(t, fx); got != taxAt19 {
		t.Fatalf("plugin off: tax = %d", got)
	}
	pluginPost(t, fx, "enable", ``)
	if got := takeawayTax(t, fx); got != taxAt5 {
		t.Errorf("tax = %d, want %d", got, taxAt5)
	}
}

// The bus never asks a plugin without events:receive (a file import before its
// permissions are given, or one withdrawn later): it charges nothing, so
// neither the till nor the cloud may show its rate as charged.
func TestTaxPlugin_WithoutItsPermissionShowsNoChargedRate(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false)
	setEntry(t, fx, 700)
	revoke := httptest.NewRequest(http.MethodPost, "/api/plugins/permissions/revoke", strings.NewReader("plugin_id="+taxDePluginID+"&permission=events%3Areceive"))
	revoke.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux := http.NewServeMux()
	registerPluginAPI(mux, fx.dp.dp)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, revoke)
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke = %d %s", rec.Code, rec.Body)
	}
	if got := takeawayTax(t, fx); got != taxAt19 {
		t.Fatalf("tax = %d, want %d", got, taxAt19)
	}
	if r := taxCodeReport(t, fx, fx.taxID); r["takeaway_switch"] != false || r["takeaway_charged_bp"] != nil {
		t.Errorf("the report claims a charged rate: %v", r)
	}
	if missing, err := missingTaxRateSwitcher(t.Context(), fx.dp.dp, "DE"); err != nil || !missing {
		t.Errorf("missing switch notice = %v (%v), want it", missing, err)
	}
}

// The UK tax plugin holds the same hook but switches rates its own way: it
// does not declare takeaway_rate_overrides. Core writes nothing to it and
// refuses nothing on its behalf.
func TestTaxCodeScreen_HookOwnerWithoutTheSettingIsNoTakeawaySwitch(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	initTestPaths(t)
	mkt := newFakeMarketplace(t, map[string]string{})
	primary := newSyncPluginsPrimary(t, mkt)
	const other = "com.example.tax-eatin"
	mkt.publishWasmTaxVersionWithSettings(t, "listing-taxov", other, "1.0.0", buildTaxOverridesAskGuest(t),
		[]plugins.ManifestSetting{{Key: "eatin_rate_by_code", DefaultValue: map[string]any{}, Scope: "global"}})
	primary.install(t, "listing-taxov")
	usePaths(t, primary.dataDir)
	mux := http.NewServeMux()
	registerTaxCodes(mux, primary.dp)
	postOK(t, mux, "/api/catalog/tax-codes", taxCodeForm("", "Zero takeaway", "20", "0"))
	postOK(t, mux, "/api/catalog/tax-codes", taxCodeForm("", "Hot food", "20", "5"))
	if _, failed := mergeTakeawayOverrides(t.Context(), primary.dp.Db, map[string]int{"x": 500}); !failed {
		t.Error("the import merge found a rate switch to write to")
	}
	var rows, audits int
	db := primary.dp.Db
	if err := db.QueryRow(`SELECT COUNT(*) FROM plugin_settings WHERE key = 'takeaway_rate_overrides'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action LIKE 'takeaway_rate%'`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if rows != 0 || audits != 0 {
		t.Errorf("setting rows = %d, audit rows = %d, want none", rows, audits)
	}
}

// Sample data brings its own code; the shop's codes keep what they charge.
func TestSampleData_NeverMovesTheShopsOwnCodes(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false)
	if err := loadSampleData(t.Context(), fx.dp.dp.Db); err != nil {
		t.Fatal(err)
	}
	if got := takeawayTax(t, fx); got != taxAt19 {
		t.Errorf("tax = %d, want %d", got, taxAt19)
	}
	if got := storedTakeawayOverrides(t, fx.dp); got["tax_demo_cafe"] != 500 {
		t.Errorf("sample code not charged: %v", got)
	}
}

// A file whose rates match a code the shop already has gives its items that
// code; what the code charges stays, and the result says so. A code the
// import creates is charged as the file says.
func TestImport_MatchedCodeKeepsItsCharge(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false)
	mux := http.NewServeMux()
	registerImport(mux, fx.dp.dp)
	csv := "Name,SKU,Price,Tax rate,Takeaway tax\nLatte,T1,3.50,19,7\nSoup,T2,3.50,19,5\n"
	body, ct := multipartCSV(t, csv, map[string]string{"commit": "1", "confirm_currency": fx.dp.dp.CurrentState().Currency})
	req := httptest.NewRequest(http.MethodPost, "/api/import", body)
	req.Header.Set("Content-Type", ct)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("import: %d (%s)", rec.Code, rec.Body.String())
	}
	if got := takeawayTax(t, fx); got != taxAt19 {
		t.Errorf("tax = %d, want %d: the import moved an existing code", got, taxAt19)
	}
	if !strings.Contains(rec.Body.String(), "data-takeaway-kept") {
		t.Error("the import result does not say that a code charges another rate than the file")
	}
	var soup string
	if err := fx.dp.dp.Db.QueryRow(`SELECT tax_code_id FROM items WHERE sku = 'T2'`).Scan(&soup); err != nil {
		t.Fatal(err)
	}
	if got := storedTakeawayOverrides(t, fx.dp); got[soup] != 500 || len(got) != 1 {
		t.Errorf("overrides = %v, want only the new code at 500", got)
	}
}

// The settle buttons charge what they showed, or nothing.
func TestTaxCodeScreen_SettleRefusesAStalePage(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false) // saved 7, charged 19
	mux := taxCodesMux(fx)
	for _, body := range []string{
		"use=saved&saved_bp=500&charged_bp=1900&id=" + fx.taxID,
		"use=charged&saved_bp=700&charged_bp=500&id=" + fx.taxID,
		"use=saved&id=" + fx.taxID,
	} {
		if rec := posPostForm(mux, "/api/catalog/tax-codes/takeaway-charge", body); rec.Code != http.StatusConflict && rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want a refusal", body, rec.Code)
		}
	}
	if got := takeawayTax(t, fx); got != taxAt19 {
		t.Errorf("tax = %d, want %d", got, taxAt19)
	}
	page := taxCodesPage(t, fx)
	if !strings.Contains(page, strconv.Itoa(700)) || !strings.Contains(page, "saved_bp") {
		t.Error("the buttons do not carry the rates they show")
	}
}

// A plugin entry equal to the dine-in rate changes nothing while the two are
// equal. Raising the dine-in rate must not wake it up.
func TestTaxCodeScreen_NewDineInRateIsChargedOnTakeawayToo(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false)
	mux := taxCodesMux(fx)
	if _, err := fx.dp.dp.Db.Exec(`UPDATE tax_codes SET rate_basis_points = 700, takeaway_rate_basis_points = NULL WHERE id = ?`, fx.taxID); err != nil {
		t.Fatal(err)
	}
	setEntry(t, fx, 700)
	postOK(t, mux, "/api/catalog/tax-codes/update", taxCodeForm(fx.taxID, "Drinks", "19", ""))
	if got := takeawayTax(t, fx); got != taxAt19 {
		t.Errorf("tax = %d, want %d: takeaway kept the old rate", got, taxAt19)
	}
}

// Items on a deactivated code still sell at its rate, so its difference shows.
func TestTaxCodeScreen_DeactivatedCodeShowsItsDifference(t *testing.T) {
	fx := newTakeawayRealChainFixture(t, false)
	if _, err := fx.dp.dp.Db.Exec(`UPDATE tax_codes SET is_active = 0 WHERE id = ?`, fx.taxID); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(taxCodesPage(t, fx), "data-takeaway-differs") {
		t.Error("the difference of a deactivated code is hidden")
	}
}
