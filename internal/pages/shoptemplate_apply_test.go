package pages

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/shoptemplate"
	"github.com/universaltill/universal-till/internal/shoptemplate/shoptemplatetest"
)

// useSeedTemplates wires the template seam to the content the shipped
// templates carry for the order-type default: retail and service seed
// sale.order_type_prompt=off, cafe and hospitality seed nothing.
func useSeedTemplates(t *testing.T) {
	t.Helper()
	off := []shoptemplate.Seed{{Key: data.OrderTypePromptModeKey, Value: data.OrderTypePromptModeOff}}
	set := shoptemplatetest.TestSet(t,
		&shoptemplate.Template{Schema: 1, ID: "retail", Version: 1, ShopTypes: []string{"retail"}, Seed: off},
		&shoptemplate.Template{Schema: 1, ID: "service", Version: 1, ShopTypes: []string{"service"}, Seed: off},
		&shoptemplate.Template{Schema: 1, ID: "cafe", Version: 1, ShopTypes: []string{"cafe", "hospitality"}},
	)
	prev := shopTemplateFor
	shopTemplateFor = func(_ *common.Deps, st string) *shoptemplate.Resolved { return set.ForType(st) }
	t.Cleanup(func() { shopTemplateFor = prev; httpx.InitOrderTypePromptMode("top") })
}

func TestRetailAndServiceSeedOrderTypePromptOff(t *testing.T) {
	useSeedTemplates(t)
	for _, st := range []string{"retail", "service"} {
		_, _, d := newFullAuthDeps(t)
		httpx.InitOrderTypePromptMode("top")
		if err := saveSetupShopType(t.Context(), d, st); err != nil {
			t.Fatal(err)
		}
		if v, _, _ := d.Settings.Get(t.Context(), data.OrderTypePromptModeKey); v != data.OrderTypePromptModeOff {
			t.Fatalf("%s: %s = %q, want off", st, data.OrderTypePromptModeKey, v)
		}
		if !httpx.OrderTypeOff() {
			t.Fatalf("%s: live order-type mode not republished", st)
		}
		if v, _, _ := d.Settings.Get(t.Context(), shoptemplate.LedgerKey); v == "" {
			t.Fatalf("%s: no %s ledger", st, shoptemplate.LedgerKey)
		}
	}
}

func TestCafeAndHospitalityLeaveItUnset(t *testing.T) {
	useSeedTemplates(t)
	for _, st := range []string{"cafe", "hospitality"} {
		_, _, d := newFullAuthDeps(t)
		if err := saveSetupShopType(t.Context(), d, st); err != nil {
			t.Fatal(err)
		}
		if v, ok, _ := d.Settings.Get(t.Context(), data.OrderTypePromptModeKey); ok && v != "" {
			t.Fatalf("%s: %s = %q, want unset (default top)", st, data.OrderTypePromptModeKey, v)
		}
	}
}

func TestApplyShopTemplateKeepsExistingValueAndRunsOnce(t *testing.T) {
	useSeedTemplates(t)
	_, _, d := newFullAuthDeps(t)
	if err := d.Settings.Set(t.Context(), data.OrderTypePromptModeKey, data.OrderTypePromptModeAtPay); err != nil {
		t.Fatal(err)
	}
	applyShopTemplate(t.Context(), d, "retail")
	if v, _, _ := d.Settings.Get(t.Context(), data.OrderTypePromptModeKey); v != data.OrderTypePromptModeAtPay {
		t.Fatalf("restored value overwritten: %q, want at_pay", v)
	}
	// Owner clears it; a second type save must not re-seed (ledger exists).
	if err := d.Settings.Set(t.Context(), data.OrderTypePromptModeKey, ""); err != nil {
		t.Fatal(err)
	}
	applyShopTemplate(t.Context(), d, "retail")
	if v, _, _ := d.Settings.Get(t.Context(), data.OrderTypePromptModeKey); v != "" {
		t.Fatalf("second apply re-seeded %q", v)
	}
}

func TestApplyShopTemplateSatelliteWritesNothing(t *testing.T) {
	useSeedTemplates(t)
	_, _, d := newFullAuthDeps(t)
	if err := d.Settings.Set(t.Context(), "sync.primary_url", "http://primary.example"); err != nil {
		t.Fatal(err)
	}
	applyShopTemplate(t.Context(), d, "retail")
	if v, _, _ := d.Settings.Get(t.Context(), data.OrderTypePromptModeKey); v != "" {
		t.Fatalf("satellite seeded %q", v)
	}
	if v, _, _ := d.Settings.Get(t.Context(), shoptemplate.LedgerKey); v != "" {
		t.Fatalf("satellite wrote a ledger %q", v)
	}
}

func TestApplyShopTemplateNoTemplateIsNoOp(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	applyShopTemplate(t.Context(), d, "retail")
	if v, _, _ := d.Settings.Get(t.Context(), shoptemplate.LedgerKey); v != "" {
		t.Fatalf("ledger %q written with no template", v)
	}
}

// A satellite seeds only its own per-till theme from the template: no
// shop-wide key, no ledger (design section 3 point 4).
func TestApplyShopTemplateSatelliteSeedsOnlyPerTillTheme(t *testing.T) {
	set := shoptemplatetest.TestSet(t, &shoptemplate.Template{
		Schema: 1, ID: "retail", Version: 1, ShopTypes: []string{"retail"},
		Seed: []shoptemplate.Seed{
			{Key: data.OrderTypePromptModeKey, Value: data.OrderTypePromptModeOff},
			{Key: "theme", Value: "dark"},
		},
	})
	prev := shopTemplateFor
	shopTemplateFor = func(_ *common.Deps, st string) *shoptemplate.Resolved { return set.ForType(st) }
	t.Cleanup(func() { shopTemplateFor = prev })

	_, _, d := newFullAuthDeps(t)
	if err := d.Settings.Set(t.Context(), "sync.primary_url", "http://primary.example"); err != nil {
		t.Fatal(err)
	}
	applyShopTemplate(t.Context(), d, "retail")
	if v, _, _ := d.Settings.Get(t.Context(), "theme"); v != "dark" {
		t.Fatalf("satellite theme = %q, want dark", v)
	}
	if v, _, _ := d.Settings.Get(t.Context(), shoptemplate.ThemeSeededKey); v != "dark" {
		t.Fatalf("satellite theme marker = %q, want dark", v)
	}
	if v, _, _ := d.Settings.Get(t.Context(), data.OrderTypePromptModeKey); v != "" {
		t.Fatalf("satellite seeded shop-wide %s = %q", data.OrderTypePromptModeKey, v)
	}
	if v, _, _ := d.Settings.Get(t.Context(), shoptemplate.LedgerKey); v != "" {
		t.Fatalf("satellite wrote a ledger %q", v)
	}
}

// ut-docs#7908: a NEW service shop starts with "sell without tracking stock"
// ON and the category strip; both parsers read the seeded "true" (#4287), and
// a value the manager already set is never overwritten.
func TestServiceShopSeedsUntrackedStockAndStripOnce(t *testing.T) {
	set := shoptemplatetest.TestSet(t, &shoptemplate.Template{Schema: 1, ID: "service", Version: 1, ShopTypes: []string{"service"},
		Seed: []shoptemplate.Seed{
			{Key: data.KeyAllowNegativeInventory, Value: "true"},
			{Key: common.KeyBrowsingMode, Value: common.BrowsingModeStripOverflow},
		}})
	prev := shopTemplateFor
	shopTemplateFor = func(_ *common.Deps, st string) *shoptemplate.Resolved { return set.ForType(st) }
	t.Cleanup(func() { shopTemplateFor = prev })

	_, _, d := newFullAuthDeps(t)
	if err := saveSetupShopType(t.Context(), d, "service"); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := d.Settings.Get(t.Context(), data.KeyAllowNegativeInventory); v != "true" {
		t.Fatalf("%s = %q, want true", data.KeyAllowNegativeInventory, v)
	}
	if b, err := strconv.ParseBool("true"); err != nil || !b { // the parse LoadState and ShopStockUntracked use
		t.Fatalf("seeded spelling not parseable: %v", err)
	}
	if v, _, _ := d.Settings.Get(t.Context(), common.KeyBrowsingMode); v != common.BrowsingModeStripOverflow {
		t.Fatalf("%s = %q, want strip_overflow", common.KeyBrowsingMode, v)
	}

	// The manager turns tracking back on; choosing the type again must not
	// flip it (the ledger already exists).
	if err := d.Settings.Set(t.Context(), data.KeyAllowNegativeInventory, "false"); err != nil {
		t.Fatal(err)
	}
	if err := saveSetupShopType(t.Context(), d, "service"); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := d.Settings.Get(t.Context(), data.KeyAllowNegativeInventory); v != "false" {
		t.Fatalf("re-choosing the type overwrote the manager's value: %q", v)
	}
}

// An existing shop that already set the key explicitly keeps it when its type
// is chosen for the first time (a seed never overwrites a set value).
func TestServiceSeedNeverOverwritesExistingExplicitValue(t *testing.T) {
	set := shoptemplatetest.TestSet(t, &shoptemplate.Template{Schema: 1, ID: "service", Version: 1, ShopTypes: []string{"service"},
		Seed: []shoptemplate.Seed{{Key: data.KeyAllowNegativeInventory, Value: "true"}, {Key: common.KeyBrowsingMode, Value: common.BrowsingModeStripOverflow}}})
	prev := shopTemplateFor
	shopTemplateFor = func(_ *common.Deps, st string) *shoptemplate.Resolved { return set.ForType(st) }
	t.Cleanup(func() { shopTemplateFor = prev })
	_, _, d := newFullAuthDeps(t)
	_ = d.Settings.Set(t.Context(), data.KeyAllowNegativeInventory, "false")
	_ = d.Settings.Set(t.Context(), common.KeyBrowsingMode, common.BrowsingModeCategoryTabs)
	if err := saveSetupShopType(t.Context(), d, "service"); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := d.Settings.Get(t.Context(), data.KeyAllowNegativeInventory); v != "false" {
		t.Fatalf("explicit false overwritten: %q", v)
	}
	if v, _, _ := d.Settings.Get(t.Context(), common.KeyBrowsingMode); v != common.BrowsingModeCategoryTabs {
		t.Fatalf("explicit category_tabs overwritten: %q", v)
	}
}

// bootLikeInit runs the same boot persistence pages.Init does (LoadState, then
// SaveBootState), so a test starts from a till as it really is after boot.
func bootLikeInit(t *testing.T, d *common.Deps) {
	t.Helper()
	st := common.LoadState(t.Context(), d.Settings, d.Cfg)
	if err := common.SaveBootState(t.Context(), d.Settings, st); err != nil {
		t.Fatal(err)
	}
}

// ut-docs#7908 tester finding: the boot writer pre-wrote
// pos.allow_negative_inventory=false and sale.browsing_mode=category_tabs, so
// the apply-once seed saw "already set" and skipped both. A BOOTED, migrated
// DB (real embedded templates) must still be seeded by the wizard.
func TestBootedFreshTillWizardServiceSeedsStockAndStrip(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	useRealShopTemplates(t, d)
	bootLikeInit(t, d)
	if v, ok, _ := d.Settings.Get(t.Context(), data.KeyAllowNegativeInventory); ok {
		t.Fatalf("boot must not pre-write %s as a chosen value, got %q", data.KeyAllowNegativeInventory, v)
	}
	if v, ok, _ := d.Settings.Get(t.Context(), common.KeyBrowsingMode); ok {
		t.Fatalf("boot must not pre-write %s as a chosen value, got %q", common.KeyBrowsingMode, v)
	}
	rec := postForm(mux, "/api/setup", url.Values{
		"pin": {"482913"}, "pin_confirm": {"482913"},
		"country": {"GB"}, "currency": {"GBP"}, "tax_rate_pct": {"20"},
		"store_name": {"Corner Shop"}, "till_name": {"Till 1"}, "city": {"Leeds"},
		"shop_type": {"service"},
	}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("setup = %d: %s", rec.Code, rec.Body.String())
	}
	if v, _, _ := d.Settings.Get(t.Context(), data.KeyAllowNegativeInventory); v != "true" {
		t.Fatalf("%s = %q, want true", data.KeyAllowNegativeInventory, v)
	}
	if v, _, _ := d.Settings.Get(t.Context(), common.KeyBrowsingMode); v != common.BrowsingModeStripOverflow {
		t.Fatalf("%s = %q, want strip_overflow", common.KeyBrowsingMode, v)
	}
	led, _, _ := d.Settings.Get(t.Context(), shoptemplate.LedgerKey)
	for _, k := range []string{data.KeyAllowNegativeInventory, common.KeyBrowsingMode} {
		if !strings.Contains(led, k) {
			t.Fatalf("ledger %q does not record seeded %s", led, k)
		}
	}
}

// D1: the seed must reach LIVE state too, or the next unrelated SaveState
// writes the stale in-memory defaults over the seeded rows.
func TestWizardSeedRepublishedToLiveStateSurvivesUnrelatedSave(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	useRealShopTemplates(t, d)
	bootLikeInit(t, d)
	rec := postForm(mux, "/api/setup", url.Values{
		"pin": {"482913"}, "pin_confirm": {"482913"},
		"country": {"GB"}, "currency": {"GBP"}, "tax_rate_pct": {"20"},
		"store_name": {"Corner Shop"}, "till_name": {"Till 1"}, "city": {"Leeds"},
		"shop_type": {"service"},
	}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("setup = %d: %s", rec.Code, rec.Body.String())
	}
	st := d.CurrentState()
	if !st.AllowNegativeInventory || st.BrowsingMode != common.BrowsingModeStripOverflow {
		t.Fatalf("live state allowNeg=%v browsing=%q, want true/strip_overflow", st.AllowNegativeInventory, st.BrowsingMode)
	}
	if err := common.SaveState(t.Context(), d.Settings, d.CurrentState()); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := d.Settings.Get(t.Context(), data.KeyAllowNegativeInventory); v != "true" {
		t.Fatalf("%s = %q after unrelated save, want true", data.KeyAllowNegativeInventory, v)
	}
	if v, _, _ := d.Settings.Get(t.Context(), common.KeyBrowsingMode); v != common.BrowsingModeStripOverflow {
		t.Fatalf("%s = %q after unrelated save, want strip_overflow", common.KeyBrowsingMode, v)
	}
}

// A shop that already set the values (rows exist, as every shop that ever
// saved a setting has) is never flipped, even by a later boot.
func TestBootedShopWithExplicitValuesIsNeverFlipped(t *testing.T) {
	_, _, d := newFullAuthDeps(t)
	useRealShopTemplates(t, d)
	_ = d.Settings.Set(t.Context(), data.KeyAllowNegativeInventory, "false")
	_ = d.Settings.Set(t.Context(), common.KeyBrowsingMode, common.BrowsingModeCategoryTabs)
	bootLikeInit(t, d)
	if err := saveSetupShopType(t.Context(), d, "service"); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := d.Settings.Get(t.Context(), data.KeyAllowNegativeInventory); v != "false" {
		t.Fatalf("explicit value flipped: %q", v)
	}
	if v, _, _ := d.Settings.Get(t.Context(), common.KeyBrowsingMode); v != common.BrowsingModeCategoryTabs {
		t.Fatalf("explicit value flipped: %q", v)
	}
}

// An existing, booted shop (ledger present) that later changes its type never
// has stock tracking or the strip flipped silently: nothing is pre-ticked and
// applying with nothing ticked changes neither. (Whether a value is offered at
// all depends on the row: boot-written rows are owner-set and only kept.)
func TestExistingShopTypeChangeNeverSilentlyFlipsStockOrStrip(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	useRealShopTemplates(t, d)
	bootLikeInit(t, d)
	if err := saveSetupShopType(t.Context(), d, "retail"); err != nil { // the shop's first choice: writes the ledger
		t.Fatal(err)
	}
	rec := getAs(mux, "/api/settings/shop-type/preview?to=service", &mgrUser)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, k := range []string{data.KeyAllowNegativeInventory, common.KeyBrowsingMode} {
		if strings.Contains(body, `value="`+k+`" checked`) || strings.Contains(body, `value="`+k+`" `+"checked") {
			t.Fatalf("%s is pre-ticked", k)
		}
	}
	stChange(t, mux, "service")
	if v, _, _ := d.Settings.Get(t.Context(), data.KeyAllowNegativeInventory); v == "true" {
		t.Fatalf("type change silently flipped %s", data.KeyAllowNegativeInventory)
	}
}

// ut-docs#7908 review: a ticked suggestion written by the type-change handler
// (and its undo) must reach live state, or the next SaveState writes the stale
// in-memory value back over the row.
func TestShopTypeChangeAndUndoRepublishLiveStockState(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	useRealShopTemplates(t, d)
	bootLikeInit(t, d)
	if err := saveSetupShopType(t.Context(), d, "retail"); err != nil {
		t.Fatal(err)
	}
	stChange(t, mux, "service", data.KeyAllowNegativeInventory)
	if v, _, _ := d.Settings.Get(t.Context(), data.KeyAllowNegativeInventory); v != "true" {
		t.Fatalf("store = %q, want true (ticked)", v)
	}
	if !d.CurrentState().AllowNegativeInventory {
		t.Fatalf("live state AllowNegativeInventory false after ticked change")
	}
	if err := common.SaveState(t.Context(), d.Settings, d.CurrentState()); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := d.Settings.Get(t.Context(), data.KeyAllowNegativeInventory); v != "true" {
		t.Fatalf("following SaveState wrote %q back, want true", v)
	}

	rec := postForm(mux, "/api/settings/shop-type/undo", url.Values{}, &mgrUser)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("undo: %d %s", rec.Code, rec.Body.String())
	}
	if v, _, _ := d.Settings.Get(t.Context(), data.KeyAllowNegativeInventory); v == "true" {
		t.Fatalf("store after undo = %q, want unset/false", v)
	}
	if d.CurrentState().AllowNegativeInventory {
		t.Fatalf("live state still true after undo")
	}
	if err := common.SaveState(t.Context(), d.Settings, d.CurrentState()); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := d.Settings.Get(t.Context(), data.KeyAllowNegativeInventory); v == "true" {
		t.Fatalf("SaveState after undo wrote %q back, want not true", v)
	}
}

// ut-docs#8123, ADR-0254 §12: a shop-type apply logs every seeded setting
// under one group, source shop_type_apply, with the template id and version.
func TestApplyShopTemplateStampsSettingHistory(t *testing.T) {
	useSeedTemplates(t)
	_, _, d := newFullAuthDeps(t)
	applyShopTemplate(t.Context(), d, "retail")
	rows, err := d.Db.Query(`SELECT group_id, source, template_id, template_version, key
		FROM setting_change_log WHERE key = ?`, data.OrderTypePromptModeKey)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var g, src, tid, key string
		var tv int
		if err := rows.Scan(&g, &src, &tid, &tv, &key); err != nil {
			t.Fatal(err)
		}
		n++
		if g == "" || src != data.SettingSourceShopTypeApply || tid != "retail" || tv != 1 {
			t.Errorf("row = group %q source %q template %q v%d", g, src, tid, tv)
		}
	}
	if n != 1 {
		t.Fatalf("history rows for %s = %d, want 1", data.OrderTypePromptModeKey, n)
	}
	var groups int
	if err := d.Db.QueryRow(`SELECT COUNT(DISTINCT group_id) FROM setting_change_log WHERE source = 'shop_type_apply'`).Scan(&groups); err != nil || groups != 1 {
		t.Fatalf("distinct groups across the apply = %d (err %v), want 1", groups, err)
	}
}
