package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shopoverrides"
)

// ut-docs#9076: a new cafe could not sell an item that has no stock record.

const neg9076 = data.KeyAllowNegativeInventory

// oldCafe9076 makes d a cafe set up by an earlier release: the type and the
// ledger exist, the template of that time did not seed the stock setting.
func oldCafe9076(t *testing.T, d *common.Deps) {
	t.Helper()
	if err := d.Settings.SetMany(t.Context(), map[string]string{
		common.KeyShopType:      "cafe",
		common.KeyBrowsingMode:  common.BrowsingModeStripOverflow,
		shopoverrides.LedgerKey: `{"id":"cafe","version":1,"seeded":{"sale.browsing_mode":"strip_overflow"},"at":"2026-12-20T00:00:00Z"}`,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestNewShopStockDefaultPerType_9076(t *testing.T) {
	for typ, want := range map[string]bool{"cafe": true, "hospitality": true, "service": true, "market_stall": true, "retail": false, "other": false} {
		t.Run(typ, func(t *testing.T) {
			mux, _, d := newFullAuthDeps(t)
			useRealShopTemplates(t, d)
			bootLikeInit(t, d)
			rec := postForm(mux, "/api/setup", url.Values{
				"pin": {"482913"}, "pin_confirm": {"482913"},
				"country": {"GB"}, "currency": {"GBP"}, "tax_rate_pct": {"20"},
				"store_name": {"Corner Shop"}, "till_name": {"Till 1"}, "city": {"Leeds"},
				"shop_type": {typ},
			}, nil)
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("setup = %d: %s", rec.Code, rec.Body.String())
			}
			if got := d.CurrentState().AllowNegativeInventory; got != want {
				t.Fatalf("live state = %v, want %v", got, want)
			}
			// An unrelated save and the next boot keep it.
			if err := common.SaveState(t.Context(), d.Settings, d.CurrentState()); err != nil {
				t.Fatal(err)
			}
			if got := common.LoadState(t.Context(), d.Settings, d.Cfg).AllowNegativeInventory; got != want {
				t.Fatalf("after a save and a boot = %v, want %v", got, want)
			}
			if got := stGet(t, d, neg9076) == "true"; got != want {
				t.Fatalf("stored row = %q, want on=%v", stGet(t, d, neg9076), want)
			}
		})
	}
}

// The real sale: the item has no stock record at all.
func TestTenderWithoutStockRecordPerShopType_9076(t *testing.T) {
	for typ, sells := range map[string]bool{"cafe": true, "hospitality": true, "market_stall": true, "retail": false, "other": false} {
		t.Run(typ, func(t *testing.T) {
			mux, dp := newFiscalSignDeps(t)
			useRealShopTemplates(t, dp)
			if _, err := dp.Db.Exec(`DELETE FROM inventory WHERE item_id = 'itm1'`); err != nil {
				t.Fatal(err)
			}
			if err := saveSetupShopType(t.Context(), dp, typ); err != nil {
				t.Fatal(err)
			}
			if _, err := dp.Engine.Scan("ABC"); err != nil {
				t.Fatal(err)
			}
			rec := postTender(t, mux, `{"payments":[{"method":"cash","amount":120}]}`)
			want := 0
			if sells {
				want = 1
			}
			if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != want {
				t.Fatalf("sales = %d, want %d: %s", n, want, rec.Body.String())
			}
			if refused := strings.Contains(rec.Body.String(), "Not enough stock"); refused == sells {
				t.Fatalf("refused = %v, want %v", refused, !sells)
			}
		})
	}
}

// An existing cafe is never flipped: not by a boot with the new template, not
// by choosing its own type again. One that never set a value is offered it
// under "Review recommended settings".
func TestExistingCafeKeepsItsStockValue_9076(t *testing.T) {
	for _, stored := range []string{"", "false"} {
		t.Run("stored="+stored, func(t *testing.T) {
			_, _, d := newFullAuthDeps(t)
			useRealShopTemplates(t, d)
			oldCafe9076(t, d)
			if stored != "" {
				stSet(t, d, neg9076, stored)
			}
			if err := d.Settings.SeedShopTypeDefaults(t.Context()); err != nil {
				t.Fatal(err)
			}
			bootLikeInit(t, d)
			if err := saveSetupShopType(t.Context(), d, "cafe"); err != nil {
				t.Fatal(err)
			}
			if got := stGet(t, d, neg9076); got != stored {
				t.Fatalf("stored = %q, want %q", got, stored)
			}
			if common.LoadState(t.Context(), d.Settings, d.Cfg).AllowNegativeInventory {
				t.Fatal("an existing cafe was switched")
			}
			plan, err := planShopTypeChange(t.Context(), d, "cafe", false)
			if err != nil {
				t.Fatal(err)
			}
			offered := false
			for _, v := range plan.preview.Values {
				offered = offered || (v.Key == neg9076 && v.Suggested == "true")
			}
			if offered != (stored == "") {
				t.Fatalf("offered in the review = %v with stored %q", offered, stored)
			}
		})
	}
}

// A value sent from my. before or after the type is chosen stays.
func TestCafeKeepsStockValueFromMy_9076(t *testing.T) {
	noop := func(*testing.T, *common.Deps) {}
	for name, tc := range map[string]struct {
		before, after func(*testing.T, *common.Deps)
	}{
		"my. first, then the type": {noop, func(t *testing.T, d *common.Deps) {
			if err := saveSetupShopType(t.Context(), d, "cafe"); err != nil {
				t.Fatal(err)
			}
		}},
		"new cafe, then my.": {func(t *testing.T, d *common.Deps) {
			if err := saveSetupShopType(t.Context(), d, "cafe"); err != nil {
				t.Fatal(err)
			}
			if stGet(t, d, neg9076) != "true" {
				t.Fatal("setup: a new cafe starts with the setting on")
			}
		}, noop},
		"existing cafe, then my.": {func(t *testing.T, d *common.Deps) { oldCafe9076(t, d) }, noop},
	} {
		t.Run(name, func(t *testing.T) {
			mux, _, d := newFullAuthDeps(t)
			useRealShopTemplates(t, d)
			tc.before(t, d)
			if _, err := cloudSetTillSetting(t.Context(), d, func(context.Context) {}, neg9076, "false", nil); err != nil {
				t.Fatal(err)
			}
			tc.after(t, d)
			bootLikeInit(t, d)
			if got := stGet(t, d, neg9076); got != "false" {
				t.Fatalf("the value from my. was replaced: %q", got)
			}
			if name == "my. first, then the type" {
				return
			}
			// A later move to another stock-free type leaves the shop's own value.
			stChange(t, mux, "hospitality")
			if got := stGet(t, d, neg9076); got != "false" {
				t.Fatalf("a type change replaced the value from my.: %q", got)
			}
		})
	}
}

// A change of type to a cafe moves the value like the change to a service shop
// does, also on a till whose cached table was filled by an earlier release;
// Undo takes it back.
func TestTypeChangeToCafeAndUndo_9076(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	useRealShopTemplates(t, d)
	if err := d.Settings.SeedShopTypeDefaults(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Db.Exec(`UPDATE shop_type_default SET value = 'false' WHERE setting_key = ? AND shop_type IN ('cafe','hospitality')`, neg9076); err != nil {
		t.Fatal(err)
	}
	if err := d.Settings.SeedShopTypeDefaults(t.Context()); err != nil { // the boot after the update
		t.Fatal(err)
	}
	bootLikeInit(t, d)
	if err := saveSetupShopType(t.Context(), d, "retail"); err != nil {
		t.Fatal(err)
	}
	stChange(t, mux, "cafe")
	if got := stGet(t, d, neg9076); got != "true" || !d.CurrentState().AllowNegativeInventory {
		t.Fatalf("after the change: row %q live %v, want on", got, d.CurrentState().AllowNegativeInventory)
	}
	if rec := postForm(mux, "/api/settings/shop-type/undo", url.Values{}, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("undo: %d %s", rec.Code, rec.Body.String())
	}
	if got := stGet(t, d, neg9076); got == "true" || d.CurrentState().AllowNegativeInventory {
		t.Fatalf("after undo: row %q live %v, want off", got, d.CurrentState().AllowNegativeInventory)
	}
}

// cloudSeed9076 caches the cloud's unedited copy (version 1) of an earlier
// till's matrix: false for cafe and hospitality.
func cloudSeed9076(t *testing.T, d *common.Deps) {
	t.Helper()
	if err := d.Settings.SeedShopTypeDefaults(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Settings.ReplaceCloudShopTypeDefaults(t.Context(), []data.ShopTypeDefault{
		{ShopType: "cafe", Key: neg9076, Value: "false", Version: 1},
		{ShopType: "hospitality", Key: neg9076, Value: "false", Version: 1},
	}); err != nil {
		t.Fatal(err)
	}
}

// An unedited cloud row never beats this release's own value: not in the
// review or the reset of a new cafe, and not in a change of type.
func TestUneditedCloudRowLosesToBuiltIn_9076(t *testing.T) {
	for _, tc := range []struct{ from, to string }{{"cafe", "hospitality"}, {"retail", "cafe"}} {
		t.Run(tc.from+" to "+tc.to, func(t *testing.T) {
			mux, _, d := newFullAuthDeps(t)
			useRealShopTemplates(t, d)
			cloudSeed9076(t, d)
			bootLikeInit(t, d)
			if err := saveSetupShopType(t.Context(), d, tc.from); err != nil {
				t.Fatal(err)
			}
			for _, reset := range []bool{false, true} {
				plan, err := planShopTypeChange(t.Context(), d, tc.from, reset)
				if err != nil {
					t.Fatal(err)
				}
				for _, v := range plan.preview.Values {
					if v.Key == neg9076 {
						t.Errorf("a new %s is offered %+v (reset %v)", tc.from, v, reset)
					}
				}
			}
			stChange(t, mux, tc.to)
			if got := stGet(t, d, neg9076); got != "true" || !d.CurrentState().AllowNegativeInventory {
				t.Errorf("after the change: row %q live %v, want on", got, d.CurrentState().AllowNegativeInventory)
			}
		})
	}
}

// The owner's own "off" survives a boot and a change of type.
func TestOwnersOffSurvivesTypeChange_9076(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	useRealShopTemplates(t, d)
	bootLikeInit(t, d)
	if err := saveSetupShopType(t.Context(), d, "cafe"); err != nil {
		t.Fatal(err)
	}
	postForm(mux, "/api/settings/allow-negative-inventory", url.Values{"enabled": {"false"}}, &mgrUser)
	bootLikeInit(t, d)
	stChange(t, mux, "hospitality")
	if got := stGet(t, d, neg9076); got != "false" || d.CurrentState().AllowNegativeInventory {
		t.Fatalf("row %q live %v, want off", got, d.CurrentState().AllowNegativeInventory)
	}
}

// Until the two new texts are translated, a language shows its own old refusal
// text, not English.
func TestStockRefusalFallsBackToTheOldTranslation_9076(t *testing.T) {
	chdirRoot(t)
	i18n, err := config.NewI18n(filepath.Join("web", "locales"), "en")
	if err != nil {
		t.Fatal(err)
	}
	i18n.SetKeyAliases(localeKeyAliases())
	old, _ := i18n.Lookup("en", "pos.toast.insufficient_stock")
	for _, key := range []string{"pos.toast.insufficient_stock_ask", "pos.toast.insufficient_stock_settings"} {
		if got := i18n.T("en", key); got == old || !strings.HasPrefix(got, old) {
			t.Errorf("en %s = %q", key, got)
		}
		for _, loc := range []string{"ar", "fa", "tr"} {
			if got := i18n.T(loc, key); strings.Contains(got, old) {
				t.Errorf("%s reads English for %s: %q", loc, key, got)
			}
		}
	}
	if got := localeKeyAliases()["template.service.services"]; got != retiredLayoutKeyAliases()["template.service.services"] {
		t.Errorf("the retired layout aliases are lost: %q", got)
	}
}

// The refusal says what to do: where the setting is for a person who may
// change settings, "ask a manager" for everyone else.
func TestStockRefusalSaysWhatToDo_9076(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	t.Setenv("UT_AUTH", "on")
	dp.AuthSvc = auth.NewService(dp.Db)
	setApplesInStock(t, dp, 0)
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	const where = `Settings, Selling, Stock`
	for _, tc := range []struct {
		user      auth.User
		has, lack string
	}{{mgrUser, where, "manager"}, {cashUser, "Ask a manager", "Settings"}} {
		req := httptest.NewRequest(http.MethodPost, "/api/pos/tender", strings.NewReader(`{"payments":[{"method":"cash","amount":120}]}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, auth.WithUser(req, tc.user))
		_, notice, ok := strings.Cut(rec.Body.String(), `id="toast-message"`)
		if !ok {
			t.Fatalf("%s: no notice (%d): %s", tc.user.Role, rec.Code, rec.Body.String())
		}
		notice, _, _ = strings.Cut(notice, "</div>")
		if !strings.Contains(notice, "Not enough stock to complete this sale") || !strings.Contains(notice, tc.has) || strings.Contains(notice, tc.lack) {
			t.Errorf("%s reads: %s", tc.user.Role, notice)
		}
		if tc.user.Role == "manager" && !strings.Contains(notice, "Sell items without tracking stock") {
			t.Errorf("the notice does not name the setting: %s", notice)
		}
	}
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 {
		t.Fatalf("sales = %d, want 0", n)
	}
}

// An existing stall is never switched by an update either.
func TestExistingStallKeepsItsStockValue_9076(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	useRealShopTemplates(t, d)
	if err := d.Settings.SetMany(t.Context(), map[string]string{
		common.KeyShopType:      "market_stall",
		common.KeyBrowsingMode:  common.BrowsingModeStripOverflow,
		shopoverrides.LedgerKey: `{"id":"market_stall","version":1,"seeded":{"sale.browsing_mode":"strip_overflow"},"at":"2026-12-20T00:00:00Z"}`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.Settings.SeedShopTypeDefaults(t.Context()); err != nil {
		t.Fatal(err)
	}
	bootLikeInit(t, d)
	if err := saveSetupShopType(t.Context(), d, "market_stall"); err != nil {
		t.Fatal(err)
	}
	if got := stGet(t, d, neg9076); got != "" || common.LoadState(t.Context(), d.Settings, d.Cfg).AllowNegativeInventory {
		t.Fatalf("an existing stall was switched: %q", got)
	}
}
