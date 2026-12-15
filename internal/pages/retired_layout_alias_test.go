package pages

import (
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/web/locales"
)

// ut-docs#7663: the service template's keys are core's (template.service.*);
// a language bundle installed before the rename still translates them.
func TestRetiredLayoutKeyAliases(t *testing.T) {
	want := map[string]string{
		"template.service.services":            "layout.salon.services",
		"template.service.settings_group":      "layout.salon.settings_group",
		"template.service.settings_group_desc": "layout.salon.settings_group_desc",
	}
	got := retiredLayoutKeyAliases()
	if len(got) != len(want) {
		t.Fatalf("aliases = %v, want %v", got, want)
	}
	for n, o := range want {
		if got[n] != o {
			t.Errorf("alias %s = %q, want %q", n, got[n], o)
		}
	}
	i, err := config.NewI18nFS(locales.FS, "en")
	if err != nil {
		t.Fatal(err)
	}
	for n := range want {
		if !i.Has(n) {
			t.Errorf("en.json has no %s", n)
		}
	}
	if i.Has("layout.salon.services") {
		t.Error("the old key must be gone from en.json")
	}
	i.SetPluginLocales(config.PluginLocales{FirstPartyFresh: map[string]map[string]string{
		"de": {"layout.salon.services": "Dienstleistungen"},
	}})
	i.SetKeyAliases(got)
	if v := i.T("de", "template.service.services"); v != "Dienstleistungen" {
		t.Errorf("an installed German bundle still carrying the old key renders %q", v)
	}
	if v := i.T("en", "template.service.services"); v != "Services" {
		t.Errorf("en = %q", v)
	}
}
