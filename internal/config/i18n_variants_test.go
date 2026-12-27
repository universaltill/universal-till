package config

import (
	"testing"
	"testing/fstest"

	"github.com/universaltill/universal-till/internal/msgfmt"
)

// ut-docs#8880: a regional language pack is one locale however its tag is
// spelled (any letter case, "-" or "_").

func variantI18n(t *testing.T, fallback string) *I18n {
	t.Helper()
	i, err := NewI18nFS(fstest.MapFS{
		"en.json": {Data: []byte(`{"a":"A","b":"B","c":"C","n":"{n, plural, one {# item} other {# items}}"}`)},
		"ar.json": {Data: []byte(`{"a":"ar-a","b":"ar-b"}`)},
	}, fallback)
	if err != nil {
		t.Fatal(err)
	}
	return i
}

func TestRegionalPackResolvesForAnySpelling(t *testing.T) {
	for _, layer := range []string{"fresh", "stale", "third"} {
		i := variantI18n(t, "ar-QA")
		m := map[string]map[string]string{"ar-qa": {"a": "qa-a", "n": "{n, plural, other {# qa}}"}}
		pl := PluginLocales{}
		switch layer {
		case "fresh":
			pl.FirstPartyFresh = m
		case "stale":
			pl.FirstPartyStale = m
		default:
			pl.ThirdParty = map[string]map[string]string{"AR_QA": {"a": "qa-a", "n": "{n, plural, other {# qa}}"}}
		}
		i.SetPluginLocales(pl)
		// A built-in string beats a stale/third-party pack only within the
		// same locale; the regional pack still comes before base "ar".
		for _, tag := range []string{"ar-QA", "ar-qa", "AR-Qa", "ar_QA"} {
			if got := i.T(tag, "a"); got != "qa-a" {
				t.Errorf("%s T(%q) = %q, want qa-a", layer, tag, got)
			}
			if got := i.T(tag, "b"); got != "ar-b" {
				t.Errorf("%s T(%q,b) = %q, want ar-b", layer, tag, got)
			}
			if got, ok := i.Lookup(tag, "a"); !ok || got != "qa-a" {
				t.Errorf("%s Lookup(%q) = %q,%v", layer, tag, got, ok)
			}
			if got := i.TM(tag, "n", map[string]any{"n": 2}, msgfmt.Options{}); got != "2 qa" {
				t.Errorf("%s TM(%q) = %q", layer, tag, got)
			}
			for _, e := range i.Entries(tag) {
				if e.Key == "a" && (e.Value != "qa-a" || e.Source != "plugin") {
					t.Errorf("%s Entries(%q) a = %+v", layer, tag, e)
				}
			}
		}
		if got := i.Available(); len(got) != 3 || got[1] != "ar-qa" {
			t.Errorf("%s Available() = %v, want [ar ar-qa en]", layer, got)
		}
	}
}

func TestShopOverridesKeepWorkingUnderAnySpelling(t *testing.T) {
	i := variantI18n(t, "en")
	i.SetShopOverrides(map[string]map[string]string{
		"ar-QA": {"a": "mine", "b": "old"},
		"ar-qa": {"b": "new"},
	})
	for _, tag := range []string{"ar-qa", "ar-QA", "ar_qa"} {
		if got := i.T(tag, "a"); got != "mine" {
			t.Errorf("T(%q,a) = %q, want mine", tag, got)
		}
		if got := i.T(tag, "b"); got != "new" {
			t.Errorf("T(%q,b) = %q, want the canonical spelling's value", tag, got)
		}
	}
	if got := i.T("ar", "a"); got != "ar-a" {
		t.Errorf("T(ar) = %q: a regional override must not leak to the base", got)
	}
}

func TestBuiltInFileWithMixedCaseName(t *testing.T) {
	i, err := NewI18nFS(fstest.MapFS{"pt-BR.json": {Data: []byte(`{"a":"oi"}`)}}, "en")
	if err != nil {
		t.Fatal(err)
	}
	if got := i.T("pt-br", "a"); got != "oi" {
		t.Errorf("T(pt-br) = %q", got)
	}
}

func TestTDoesNotAllocatePerCall(t *testing.T) {
	i := variantI18n(t, "ar-QA")
	for _, tag := range []string{"ar-qa", "ar-QA", "en-US"} {
		i.T(tag, "a")
		if n := testing.AllocsPerRun(100, func() { i.T(tag, "a") }); n != 0 {
			t.Errorf("T(%q) allocates %v per call", tag, n)
		}
	}
}

// ut-docs#8880: a regional pack arriving must not undo the shop's own wording
// for the base language; wording saved for the region itself still wins.
func TestShopBaseLanguageWordingBeatsARegionalPack(t *testing.T) {
	i := variantI18n(t, "en")
	i.SetShopOverrides(map[string]map[string]string{"ar": {"a": "shop-a", "b": "shop-b", "old.c": "shop-c"}, "ar-qa": {"b": "shop-qa-b"}})
	i.SetKeyAliases(map[string]string{"c": "old.c"})
	i.SetPluginLocales(PluginLocales{FirstPartyFresh: map[string]map[string]string{"ar-qa": {"a": "pack-a", "b": "pack-b", "c": "pack-c"}}})
	for key, want := range map[string]string{"a": "shop-a", "b": "shop-qa-b", "c": "shop-c"} {
		if got := i.T("ar-QA", key); got != want {
			t.Errorf("T(ar-QA, %q) = %q, want %q", key, got, want)
		}
	}
	for _, e := range i.Entries("ar-qa") {
		if e.Key == "a" && (e.Value != "shop-a" || e.Source != "shop") {
			t.Errorf("editor shows %q (%s), want what the till renders", e.Value, e.Source)
		}
	}
}
