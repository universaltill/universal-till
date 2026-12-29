package httpx

import (
	"testing"
	"testing/fstest"

	"github.com/universaltill/universal-till/internal/config"
)

// ut-docs#8880: regional packs in the language lists.

func TestNativeLanguageNameTellsVariantsApart(t *testing.T) {
	for code, want := range map[string]string{
		"ar":      "العربية",
		"ar-qa":   "العربية (قطر)",
		"ar-QA":   "العربية (قطر)",
		"ar_qa":   "العربية (قطر)",
		"pt":      "português",
		"pt-br":   "português (Brasil)",
		"en":      "English",
		"en-us":   "American English",
		"en-in":   "English (India)",
		"de":      "Deutsch",
		"zh-hans": "简体中文",
		"fa":      "فارسی",
		"tr":      "Türkçe",
	} {
		if got := NativeLanguageName(code); got != want {
			t.Errorf("NativeLanguageName(%q) = %q, want %q", code, got, want)
		}
	}
}

func TestPickersSelectTheRegionalPack(t *testing.T) {
	t.Cleanup(SnapshotStateForTests())
	i, err := config.NewI18nFS(fstest.MapFS{"en.json": {Data: []byte(`{"a":"A"}`)}, "ar.json": {Data: []byte(`{"a":"ar"}`)}}, "ar-QA")
	if err != nil {
		t.Fatal(err)
	}
	InitI18n(i, "ar-QA")
	call := func(name, locale string) string {
		return FuncsFor(locale)[name].(func() string)()
	}
	if got := call("defaultlocale", "en"); got != "ar" {
		t.Errorf("defaultlocale without the pack = %q, want ar", got)
	}
	if got := call("pickedlocale", "ar-QA"); got != "ar" {
		t.Errorf("pickedlocale without the pack = %q, want ar", got)
	}
	i.SetOverlays(map[string]map[string]string{"ar-qa": {"a": "qa"}})
	if got := call("defaultlocale", "en"); got != "ar-qa" {
		t.Errorf("defaultlocale = %q, want ar-qa", got)
	}
	if got := call("pickedlocale", "ar_QA"); got != "ar-qa" {
		t.Errorf("pickedlocale = %q, want ar-qa", got)
	}
	if got := call("pickedlocale", "de-DE"); got != "de-DE" {
		t.Errorf("pickedlocale of a language not installed = %q, want it unchanged", got)
	}
	if got := MatchLocale("ar_QA", AvailableLocales()); got != "ar-qa" {
		t.Errorf("MatchLocale(ar_QA) = %q", got)
	}
	if !InstalledLocale("ar-QA") {
		t.Error("InstalledLocale(ar-QA) = false")
	}
	if got := DefaultStaffLocale(); got != "ar-qa" {
		t.Errorf("DefaultStaffLocale = %q", got)
	}
}
