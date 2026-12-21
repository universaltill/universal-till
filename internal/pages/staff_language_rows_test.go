package pages

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/langstats"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
)

var weblateSample = []langstats.Lang{
	{Code: "ar", Name: "Arabic", Percent: 58.9}, {Code: "de", Name: "German", Percent: 100}, {Code: "el", Name: "Greek", Percent: 12},
	{Code: "en", Name: "English", Percent: 100}, {Code: "en_GB", Name: "English (United Kingdom)", Percent: 97.5}, {Code: "en_US", Name: "English (United States)", Percent: 96},
	{Code: "fr", Name: "French", Percent: 97}, {Code: "zh_Hans", Name: "Chinese (Simplified Han script)", Percent: 40},
}

func staffRowFor(rows []staffLangRow, loc string) (staffLangRow, bool) {
	for _, r := range rows {
		if r.Locale == loc {
			return r, true
		}
	}
	return staffLangRow{}, false
}

func TestStaffLanguageRows_EveryProjectLanguageWithPercentAndWhatYouCanDoWithIt(t *testing.T) {
	rows := buildStaffLanguageRows(weblateSample, []string{"ar", "de", "en"}, map[string]bool{"fr": true}, "de,en,fr", "de")
	if len(rows) != 8 {
		t.Fatalf("rows = %d (%+v), want 8: ar de el en fr zh plus the visible en-GB and en-US", len(rows), rows)
	}
	gb, ok := staffRowFor(rows, "en-GB")
	if !ok || gb.Name != "English (United Kingdom)" || gb.Percent != 97.5 || !gb.Variant || !gb.Same || !gb.Selectable() || gb.State() != "installed" || !gb.Checked {
		t.Errorf("en-GB = %+v, want a visible 97.5%% row that rides on English (not selectable on its own)", gb)
	}
	us, _ := staffRowFor(rows, "en-US")
	if us.Name != "English (United States)" || us.Percent != 96 || !us.Selectable() || us.State() != "installed" {
		t.Errorf("en-US = %+v", us)
	}
	de, _ := staffRowFor(rows, "de")
	if !de.Installed || !de.Default || !de.Checked || de.Percent != 100 {
		t.Errorf("de = %+v, want installed, default, ticked, 100%%", de)
	}
	ar, _ := staffRowFor(rows, "ar")
	if !ar.Installed || ar.Checked || !ar.Low || ar.Percent != 58.9 {
		t.Errorf("ar = %+v, want installed, not ticked, low (58.9%%)", ar)
	}
	fr, _ := staffRowFor(rows, "fr")
	if fr.Installed || !fr.Offered || !fr.Checked || fr.Low || !fr.Selectable() || fr.State() != "offered" {
		t.Errorf("fr = %+v, want offered for download, ticked (it was saved), not low (97%%)", fr)
	}
	el, _ := staffRowFor(rows, "el")
	if el.Installed || el.Offered || el.Checked || !el.Selectable() || el.State() != "unpublished" || !el.Low {
		t.Errorf("el = %+v, want shown at 12%%, selectable, and unpublished (ticking says so)", el)
	}
	zh, ok := staffRowFor(rows, "zh")
	if !ok || zh.Percent != 40 {
		t.Errorf("zh_Hans must appear as zh with 40%%, got %+v", zh)
	}
	en, _ := staffRowFor(rows, "en")
	if en.Percent != 100 {
		t.Errorf("en = %v%%, want the plain en row (100) not en_GB", en.Percent)
	}
}

func TestStaffLanguageRows_NoStatsMeansNoRowsAndUnsetDefaultsToEnglish(t *testing.T) {
	if rows := buildStaffLanguageRows(nil, []string{"en"}, nil, "", "en"); rows != nil {
		t.Fatalf("no statistics must give no rows, got %+v", rows)
	}
	rows := buildStaffLanguageRows(weblateSample, []string{"en", "de"}, nil, "", "de")
	if en, _ := staffRowFor(rows, "en"); !en.Checked {
		t.Error("an unset staff list means the default language plus English: en must be ticked")
	}
	if ar, _ := staffRowFor(rows, "ar"); ar.Checked {
		t.Error("ar must not be ticked by default")
	}
}

func TestStaffLanguagesSave_CatalogLanguageNotInstalledIsKeptAndUnknownRefused(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	t.Cleanup(resetSetupLanguageCatalog)
	c := &setupLangCatalogCache
	c.mu.Lock()
	c.fetched, c.lastSuccess, c.lastAttempt = true, time.Now(), time.Now()
	c.entries = []marketplace.PluginSummary{{ID: "l-fr", CanonicalType: "language", AvailableLocales: []string{"fr"}}}
	c.mu.Unlock()
	rec := postForm(mux, "/api/settings/staff-languages", url.Values{"staff_locales": {"en", "fr"}}, &mgrUser)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("save with a downloadable language = %d: %s", rec.Code, rec.Body.String())
	}
	if v, _, _ := d.Settings.Get(t.Context(), common.KeyStaffLocales); v != "en,fr" {
		t.Fatalf("staff locales = %q, want en,fr (fr kept until its pack arrives)", v)
	}
	if v, _, _ := d.Settings.Get(t.Context(), common.KeyLocaleSwitchPending); v != "" {
		t.Errorf("choosing a staff language must not switch the shop language, pending=%q", v)
	}
	if rec = postForm(mux, "/api/settings/staff-languages", url.Values{"staff_locales": {"en", "xx"}}, &mgrUser); rec.Code != http.StatusBadRequest {
		t.Fatalf("a language neither installed nor offered = %d, want 400", rec.Code)
	}
}

func TestStaffLanguageDownload_OfferedQueuesUnofferedIsUnavailableAndStatusFollowsTheQueue(t *testing.T) {
	mux, dp := customersRig(t)
	registerStaffLanguageDownload(mux, dp)
	t.Cleanup(resetSetupLanguageCatalog)
	c := &setupLangCatalogCache
	c.mu.Lock()
	c.fetched, c.lastSuccess, c.lastAttempt = true, time.Now(), time.Now()
	c.entries = []marketplace.PluginSummary{{ID: "l-fr", CanonicalType: "language", AvailableLocales: []string{"fr"}}}
	c.mu.Unlock()
	hdr := map[string]string{"Origin": "http://example.com"}
	rec := custDo(mux, http.MethodPost, "/ui/settings/staff-language-download", url.Values{"locale": {"fr"}}, hdr)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `data-state="installing"`) {
		t.Fatalf("offered pack = %d %s, want installing", rec.Code, rec.Body.String())
	}
	if rec = custDo(mux, http.MethodGet, "/ui/settings/staff-language-download?locale=fr", nil, nil); !strings.Contains(rec.Body.String(), `data-state="installing"`) {
		t.Fatalf("status while queued = %s", rec.Body.String())
	}
	rec = custDo(mux, http.MethodPost, "/ui/settings/staff-language-download", url.Values{"locale": {"el"}}, hdr)
	if !strings.Contains(rec.Body.String(), `data-state="unavailable"`) || !strings.Contains(rec.Body.String(), "Not published yet, try later") {
		t.Fatalf("unpublished pack = %s", rec.Body.String())
	}
	if rec = custDo(mux, http.MethodPost, "/ui/settings/staff-language-download", url.Values{"locale": {"fr"}}, map[string]string{"Origin": "http://evil.example"}); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site = %d", rec.Code)
	}
	_ = dp
}
