package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/langstats"
	"github.com/universaltill/universal-till/internal/localetag"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
)

// ut-docs#8880: a catalog language pack for a region ("ar-qa") is its own
// download next to the built-in base language, all the way from the list to
// the installed pack. The country code here is test data only.

const (
	arPackID   = "com.universaltill.language-ar"
	arQAPackID = "com.universaltill.language-ar-qa"
)

var arQASpec = basePluginSpec{CanonicalType: "language", Locale: "ar-qa"}

// newRegionalPackDeps: built-in ar; the catalog offers ar (higher version) and
// ar-QA.
func newRegionalPackDeps(t *testing.T) (*http.ServeMux, *common.Deps, *fakeMarketplace) {
	t.Helper()
	resetLangCatalogForTest(t)
	mux, d := newRealDBDeps(t)
	initTestPaths(t)
	mkt := newFakeMarketplace(t, map[string]string{"listing-lang-ar": arPackID, "listing-lang-ar-qa": arQAPackID})
	e := func(listing, id, version, loc string) marketplace.PluginSummary {
		return marketplace.PluginSummary{ID: id, ListingID: listing, Name: "Arabic", Version: version,
			CanonicalType: "language", TrustTier: "official", AvailableLocales: []string{loc}}
	}
	mkt.setCatalog(e("listing-lang-ar", arPackID, "1.0.0", "ar"), e("listing-lang-ar-qa", arQAPackID, "1.0.0", "ar-QA"))
	d.Cfg.Marketplace = mkt.config()
	return mux, d, mkt
}

func assertOnlyRegionalPack(t *testing.T, d *common.Deps) {
	t.Helper()
	repo := data.NewPluginRepo(d.Db)
	if ok, err := repo.PluginActive(t.Context(), arQAPackID); err != nil || !ok {
		t.Fatalf("the ar-qa pack is not installed (%v)", err)
	}
	if ok, _ := repo.PluginActive(t.Context(), arPackID); ok {
		t.Fatal("the general ar pack was installed instead of / as well as the picked one")
	}
}

func TestSettingsRegionalPackPickInstallsItAndSetsTheShopLocale(t *testing.T) {
	mux, d, _ := newRegionalPackDeps(t)
	settingsInstallableLanguages(t.Context(), d) // prime the catalog cache
	body := getSettingsAs(t, mux, mgrUser)
	if want := `<option value="ar-qa" data-install-locale="ar-qa">` + httpx.NativeLanguageName("ar-qa") + `</option>`; !strings.Contains(body, want) {
		t.Fatalf("Settings → Language does not offer %q", want)
	}
	if rec := postForm(mux, "/api/settings/save", url.Values{"locale": {"ar-qa"}}, &mgrUser); rec.Code != http.StatusNoContent {
		t.Fatalf("save = %d %s", rec.Code, rec.Body.String())
	}
	if pending, _ := loadPendingBasePlugins(t.Context(), d); !slices.Equal(pending, []basePluginSpec{arQASpec}) {
		t.Fatalf("pending = %+v, want the ar-qa spec", pending)
	}
	if chip := getLanguageChip(t, mux, &mgrUser); !strings.Contains(chip, `data-state="installing"`) {
		t.Fatalf("chip while queued = %s", chip)
	}
	basePluginRetryTick(t.Context(), d) // finished later
	assertOnlyRegionalPack(t, d)
	makeLocaleInstalled(t, "ar-qa")
	chip := getLanguageChip(t, mux, &mgrUser)
	if !strings.Contains(chip, `name="locale" value="ar-qa"`) {
		t.Fatalf("chip once installed = %s, want a save of ar-qa", chip)
	}
	postForm(mux, "/api/settings/save", url.Values{"locale": {"ar-qa"}}, &mgrUser)
	if v, _, _ := d.Settings.Get(t.Context(), common.KeyLocale); localetag.Normalize(v) != "ar-qa" {
		t.Fatalf("store.locale = %q, want ar-qa", v)
	}
}

func TestSetupWizardOffersAndInstallsTheRegionalPack(t *testing.T) {
	mux, d, _ := newRegionalPackDeps(t)
	body := getSetup(mux, "?lang=en", "").Body.String()
	if !strings.Contains(body, `name="locale" value="ar-qa"`) || !strings.Contains(body, httpx.NativeLanguageName("ar-qa")) {
		t.Fatalf("the wizard does not offer ar-qa:\n%s", body)
	}
	rec := postForm(mux, "/api/setup/language", url.Values{"locale": {"ar-qa"}}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/setup?lang=ar-qa" {
		t.Fatalf("install = %d → %q", rec.Code, rec.Header().Get("Location"))
	}
	assertOnlyRegionalPack(t, d)
}

// Queued and finished later on a shop whose country default is that tag: the
// retry installs the exact pack and the shop locale follows.
func TestQueuedRegionalPackSetsTheCountryDefaultLocale(t *testing.T) {
	_, d, _ := newRegionalPackDeps(t)
	ctx := t.Context()
	if _, err := d.Db.ExecContext(ctx, `INSERT INTO country_settings (code, name_key, currency, currency_symbol, tax_rate_bp, tax_inclusive, archive_min_days, is_builtin, updated_at, default_locale)
		VALUES ('QA', 'setup.country.other', 'QAR', '', 0, 1, 3650, 0, '1970-01-01T00:00:00Z', 'ar-QA')
		ON CONFLICT(code) DO UPDATE SET default_locale = excluded.default_locale`); err != nil {
		t.Fatal(err)
	}
	d.UpdateState(func(s *common.RuntimeState) { s.Country = "QA"; s.Locale = "en-US" })
	if err := addPendingBasePlugins(ctx, d, []basePluginSpec{arQASpec}); err != nil {
		t.Fatal(err)
	}
	basePluginRetryTick(ctx, d)
	assertOnlyRegionalPack(t, d)
	if v, _, _ := d.Settings.Get(ctx, common.KeyLocale); localetag.Normalize(v) != "ar-qa" {
		t.Fatalf("store.locale = %q, want ar-qa", v)
	}
}

// An explicit regional pick never installs a different region's or a general
// pack, and a plain pick prefers the plain pack.
func TestPickBaseListingExactTags(t *testing.T) {
	l := func(id, version, loc string) marketplace.PluginSummary {
		return marketplace.PluginSummary{ID: id, Version: version, CanonicalType: "language", AvailableLocales: []string{loc}}
	}
	pick := func(locale string, all ...marketplace.PluginSummary) string {
		if p := pickBaseListing(all, basePluginSpec{CanonicalType: "language", Locale: locale}, nil); p != nil {
			return p.ID
		}
		return ""
	}
	if got := pick("ar-qa", l("ar", "9.0.0", "ar"), l("qa", "1.0.0", "ar-QA")); got != "qa" {
		t.Errorf("ar-qa picked %q", got)
	}
	if got := pick("ar-qa", l("ar", "9.0.0", "ar"), l("sa", "1.0.0", "ar-SA")); got != "" {
		t.Errorf("ar-qa without its listing picked %q, want nothing", got)
	}
	if got := pick("pt", l("br", "9.0.0", "pt-BR"), l("pt", "1.0.0", "pt")); got != "pt" {
		t.Errorf("pt picked %q", got)
	}
}

// A regional sibling on the till is not the queued or ticked base language.
func TestPlainPickIsNotAnsweredByARegionalSibling(t *testing.T) {
	_, d := newRealDBDeps(t)
	makeLocaleInstalled(t, "pt-br")
	ctx := t.Context()
	if err := addPendingBasePlugins(ctx, d, []basePluginSpec{{CanonicalType: "language", Locale: "pt"}}); err != nil {
		t.Fatal(err)
	}
	if v := staffLanguageDownloadState(ctx, d, "pt"); v.State != "installing" {
		t.Errorf("staff chip = %q, want installing", v.State)
	}
	if err := d.Settings.Set(ctx, common.KeyLocaleSwitchPending, "pt@"+nowUnix()); err != nil {
		t.Fatal(err)
	}
	if v := pendingLanguageSwitch(ctx, d); v == nil || v.State != "installing" {
		t.Errorf("language chip = %+v, want installing", v)
	}
}

func TestStaffLanguagesDownloadARegionalPack(t *testing.T) {
	mux, d, _ := newRegionalPackDeps(t)
	settingsInstallableLanguages(t.Context(), d)
	rec := postForm(mux, "/ui/settings/staff-language-download", url.Values{"locale": {"ar-qa"}}, &mgrUser)
	if !strings.Contains(rec.Body.String(), `installing`) {
		t.Fatalf("download = %d %s", rec.Code, rec.Body.String())
	}
	if pending, _ := loadPendingBasePlugins(t.Context(), d); !slices.Equal(pending, []basePluginSpec{arQASpec}) {
		t.Fatalf("pending = %+v", pending)
	}
	if err := savePendingBasePlugins(t.Context(), d, nil); err != nil {
		t.Fatal(err)
	}
	httpx.SetDefaultLocale("en")
	rec = postForm(mux, "/api/settings/staff-languages", url.Values{"staff_locales": {"en", "ar-qa"}}, &mgrUser)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("save = %d %s", rec.Code, rec.Body.String())
	}
	if v, _, _ := d.Settings.Get(t.Context(), common.KeyStaffLocales); v != "en,ar-qa" {
		t.Fatalf("stored = %q, want en,ar-qa", v)
	}
	if pending, _ := loadPendingBasePlugins(t.Context(), d); !slices.Equal(pending, []basePluginSpec{arQASpec}) {
		t.Fatalf("pending after the save = %+v", pending)
	}
}

func TestStaffLanguageRowsOfferRegionalPacks(t *testing.T) {
	// pt_BR and zh_Hans have no plain base in the project.
	stats := []langstats.Lang{{Code: "ar", Name: "Arabic", Percent: 99}, {Code: "ar_QA", Name: "Arabic (Qatar)", Percent: 99},
		{Code: "en", Name: "English", Percent: 100}, {Code: "pt_BR", Name: "Portuguese (Brazil)", Percent: 99}, {Code: "zh_Hans", Name: "Chinese", Percent: 99}}
	offered := map[string]bool{"ar-qa": true, "pt-br": true, "zh-hans": true}
	rows := buildStaffLanguageRows(stats, []string{"ar", "en"}, offered, "en,ar-qa", "en")
	got := map[string]staffLangRow{}
	for _, r := range rows {
		got[r.Locale] = r
	}
	for _, c := range []string{"ar-qa", "pt-br", "zh-hans"} {
		if r := got[c]; !r.Offered || r.Variant {
			t.Errorf("%s row = %+v, want offered for download", c, r)
		}
	}
	if !got["ar-qa"].Checked || got["ar"].Checked {
		t.Errorf("ticked: ar-qa=%v ar=%v, want only the queued regional pack", got["ar-qa"].Checked, got["ar"].Checked)
	}
}

// ut-docs#8880: the kiosk picker hides the shop's own language's other
// variants (GET /self-order/language keeps the shop's variant for them).
func TestSelfOrderPickerHidesOtherVariantsOfTheShopLanguage(t *testing.T) {
	t.Cleanup(httpx.SnapshotStateForTests())
	codes := func(files []string, def string) string {
		fsys := fstest.MapFS{}
		for _, f := range files {
			fsys[f+".json"] = &fstest.MapFile{Data: []byte(`{"a":"x"}`)}
		}
		i, err := config.NewI18nFS(fsys, "en")
		if err != nil {
			t.Fatal(err)
		}
		httpx.InitI18n(i, def)
		var out []string
		for _, l := range selfOrderLanguages(def) {
			out = append(out, l.Code)
		}
		return strings.Join(out, ",")
	}
	for _, c := range []struct {
		files     []string
		def, want string
	}{
		{[]string{"ar", "ar-qa", "en"}, "ar-QA", "ar-qa,en"},
		{[]string{"ar", "ar-qa", "en"}, "en-US", "ar,ar-qa,en"},
		{[]string{"ar", "ar-qa"}, "ar-QA", ""},
	} {
		if got := codes(c.files, c.def); got != c.want {
			t.Errorf("shop %s with %v: buttons %q, want %q", c.def, c.files, got, c.want)
		}
	}
}

func nowUnix() string { return strconv.FormatInt(time.Now().Unix(), 10) }

// A failed foreground install is finished later, and the wizard stays in the
// regional language it was showing.
func TestSetupWizardQueuedRegionalPack(t *testing.T) {
	mux, d, mkt := newRegionalPackDeps(t)
	makeLocaleInstalled(t, "ar-sa")
	setupInstallableLanguages(t.Context(), d)
	url0 := d.Cfg.Marketplace.EndpointURL
	d.Cfg.Marketplace.EndpointURL = unreachableURL()
	req := httptest.NewRequest(http.MethodPost, "/api/setup/language", strings.NewReader("locale=ar-qa"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "ut_lang", Value: httpx.LocaleOverrideValue("ar-sa")})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if loc := rec.Header().Get("Location"); loc != "/setup?lang=ar-sa&install_pending=ar-qa" {
		t.Fatalf("failure redirect = %q", loc)
	}
	d.Cfg.Marketplace = mkt.config()
	if d.Cfg.Marketplace.EndpointURL != url0 {
		t.Fatal("fixture: marketplace endpoint changed")
	}
	basePluginRetryTick(t.Context(), d)
	assertOnlyRegionalPack(t, d)
}

// The device's language is not called missing while the wizard offers a
// regional pack of it.
func TestSetupWizardRegionalPackCountsForTheDeviceLanguage(t *testing.T) {
	resetLangCatalogForTest(t)
	mux, d := newRealDBDeps(t)
	mkt := newFakeMarketplace(t, nil)
	mkt.setCatalog(marketplace.PluginSummary{ID: "x", ListingID: "x", Version: "1.0.0", CanonicalType: "language", AvailableLocales: []string{"de-AT"}})
	d.Cfg.Marketplace = mkt.config()
	t.Setenv("LC_ALL", "")
	t.Setenv("LC_MESSAGES", "")
	t.Setenv("LANG", "de_AT.UTF-8")
	getSetup(mux, "", "")
	if v, _, _ := d.Settings.Get(t.Context(), "setup.detected_lang_unavailable"); v != "" {
		t.Fatalf("de recorded as unavailable (%q) although de-at is offered", v)
	}
}
