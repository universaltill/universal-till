package pages

import (
	"context"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/langstats"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
	"github.com/universaltill/universal-till/internal/settings"
)

// Switching a shop from a region back to the plain language still fetches the
// plain bundle; one that arrived and was removed stays removed.
func TestBuiltinLocaleBundleSwitchToTheGeneralLanguage(t *testing.T) {
	db := openRealSchemaPagesDB(t)
	st := settings.NewStore(db)
	d := &common.Deps{Db: db, Settings: st}
	ctx := t.Context()
	now := time.Now()
	calls, general, install := 0, false, ""
	orig := builtinBundleInstallFn
	builtinBundleInstallFn = func(_ context.Context, _ *common.Deps, _ basePluginSpec, accept func(*marketplace.PluginSummary) bool) error {
		calls++
		general = accept(&marketplace.PluginSummary{TrustTier: "official", AvailableLocales: []string{"ar"}})
		if install != "" {
			seedInstalledPluginManifest(t, db, install, "Arabic", "universaltill", "1.0.0", "language")
		}
		return nil
	}
	t.Cleanup(func() { builtinBundleInstallFn = orig })
	set := func(l string) {
		if err := st.Set(ctx, "store.locale", l); err != nil {
			t.Fatal(err)
		}
	}
	marker := func() string {
		v, _, _ := st.Get(ctx, keyBuiltinBundleChecked)
		return v
	}
	seedInstalledPluginManifest(t, db, "com.universaltill.language-ar-qa", "Arabic", "universaltill", "1.0.0", "language")
	set("ar-qa")
	installBuiltinLocaleBundle(ctx, d, now)
	set("ar")
	install = "com.universaltill.language-ar"
	installBuiltinLocaleBundle(ctx, d, now.Add(time.Hour))
	if calls != 1 || !general || marker() != "ar@done" {
		t.Fatalf("switch to ar: calls=%d general=%v marker=%q", calls, general, marker())
	}
	// Removed, then region and back again: never fetched again.
	if _, err := db.ExecContext(ctx, `DELETE FROM plugins`); err != nil {
		t.Fatal(err)
	}
	install = ""
	set("ar-qa")
	installBuiltinLocaleBundle(ctx, d, now.Add(48*time.Hour))
	if calls != 2 || general {
		t.Fatalf("regional look-up after a removal: calls=%d general=%v", calls, general)
	}
	set("ar")
	for i := range 3 {
		installBuiltinLocaleBundle(ctx, d, now.Add(time.Duration(100+48*i)*time.Hour))
	}
	if calls != 2 || marker() != "ar@done" {
		t.Fatalf("a removed general bundle: calls=%d marker=%q, want no look-up and ar@done", calls, marker())
	}
}

// ut-docs#8880: a shop on a regional tag gets the regional pack.

func TestPickBaseListingPrefersTheShopsRegion(t *testing.T) {
	l := func(id, version, loc string) marketplace.PluginSummary {
		return marketplace.PluginSummary{ID: id, Version: version, CanonicalType: "language", TrustTier: "official", AvailableLocales: []string{loc}}
	}
	all := []marketplace.PluginSummary{l("sa", "9.0.0", "ar-SA"), l("gen", "3.0.0", "ar"), l("qa", "1.0.0", "ar-QA")}
	spec := basePluginSpec{CanonicalType: "language", Locale: "ar", Prefer: "ar-qa"}
	pick := func(s basePluginSpec, all []marketplace.PluginSummary) string {
		if p := pickBaseListing(all, s, builtinBundleAccept(s, true)); p != nil {
			return p.ID
		}
		return ""
	}
	if got := pick(spec, all); got != "qa" {
		t.Errorf("regional shop picked %q, want qa", got)
	}
	if got := pick(spec, all[:2]); got != "gen" {
		t.Errorf("without a regional listing picked %q, want gen (never another region)", got)
	}
	if got := pick(basePluginSpec{CanonicalType: "language", Locale: "ar"}, all); got != "gen" {
		t.Errorf("plain ar shop picked %q, want gen", got)
	}
}

func TestInstallBuiltinLocaleBundleRegional(t *testing.T) {
	db := openRealSchemaPagesDB(t)
	st := settings.NewStore(db)
	d := &common.Deps{Db: db, Settings: st}
	ctx := t.Context()
	now := time.Now()
	lists := func(a func(*marketplace.PluginSummary) bool, loc string) bool {
		return a(&marketplace.PluginSummary{TrustTier: "official", AvailableLocales: []string{loc}})
	}
	var calls []basePluginSpec
	var general, regional bool
	var install string
	orig := builtinBundleInstallFn
	builtinBundleInstallFn = func(_ context.Context, _ *common.Deps, spec basePluginSpec, accept func(*marketplace.PluginSummary) bool) error {
		calls = append(calls, spec)
		general, regional = lists(accept, "ar"), lists(accept, "ar-QA")
		if install != "" {
			seedInstalledPluginManifest(t, db, install, "Arabic", "universaltill", "1.0.0", "language")
		}
		return nil
	}
	t.Cleanup(func() { builtinBundleInstallFn = orig })
	if err := st.Set(ctx, "store.locale", "ar-QA"); err != nil {
		t.Fatal(err)
	}
	// The general bundle only is published: it is taken.
	install = "com.universaltill.language-ar"
	installBuiltinLocaleBundle(ctx, d, now)
	if len(calls) != 1 || calls[0].Locale != "ar" || calls[0].Prefer != "ar-qa" || !general || !regional {
		t.Fatalf("first look-up: calls=%+v general=%v regional=%v", calls, general, regional)
	}
	// Within the day: nothing. A day later: only the regional one is wanted,
	// and a removed general bundle stays removed.
	installBuiltinLocaleBundle(ctx, d, now.Add(time.Hour))
	if _, err := db.ExecContext(ctx, `DELETE FROM plugins`); err != nil {
		t.Fatal(err)
	}
	install = "com.universaltill.language-ar-qa"
	installBuiltinLocaleBundle(ctx, d, now.Add(25*time.Hour))
	if len(calls) != 2 || general || !regional {
		t.Fatalf("second look-up: %d calls general=%v regional=%v", len(calls), general, regional)
	}
	installBuiltinLocaleBundle(ctx, d, now.Add(100*time.Hour))
	if v, _, _ := st.Get(ctx, keyBuiltinBundleChecked); len(calls) != 2 || v != "ar-qa@base:done" {
		t.Fatalf("after the regional bundle: %d calls, marker %q", len(calls), v)
	}
}

func TestShopLocaleForPickCanLeaveARegionalPack(t *testing.T) {
	avail := []string{"ar", "ar-qa", "en"}
	for _, c := range []struct{ picked, current, country, want string }{
		{"ar", "ar-QA", "ar-QA", "ar"},
		{"ar-qa", "ar-QA", "ar-QA", "ar-QA"},
		{"ar-qa", "ar", "ar-QA", "ar-QA"},
		{"en", "en-US", "en-US", "en-US"},
	} {
		if got := shopLocaleForPickInstalled(c.picked, c.current, c.country, true, avail); got != c.want {
			t.Errorf("pick %q on %q = %q, want %q", c.picked, c.current, got, c.want)
		}
	}
}

func TestStaffLanguageRowsKeepTheRegionalPack(t *testing.T) {
	stats := []langstats.Lang{{Code: "ar", Name: "Arabic", Percent: 99}, {Code: "en", Name: "English", Percent: 100}, {Code: "en_GB", Name: "English (UK)", Percent: 99}}
	rows := buildStaffLanguageRows(stats, []string{"ar", "ar-qa", "en", "en-gb"}, nil, "en", "ar-qa")
	got := map[string]staffLangRow{}
	for _, r := range rows {
		if _, dup := got[r.Locale]; dup {
			t.Errorf("two rows for %q", r.Locale)
		}
		got[r.Locale] = r
	}
	if r := got["ar-qa"]; !r.Installed || !r.Default || !r.Checked {
		t.Errorf("default regional pack row = %+v", r)
	}
	if got["ar"].Checked {
		t.Error("the general language is not chosen")
	}
	if r := got["en-gb"]; !r.Installed || r.Variant || !r.HasPercent {
		t.Errorf("installed variant row = %+v", r)
	}
}
