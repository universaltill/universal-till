package data

import (
	"context"
	"errors"
	"testing"
	"time"
)

// ut-docs#8933: the first day of the week. Every built-in country needs a row
// here, so a new one forces a choice.
func TestCountryWeekStart_Table(t *testing.T) {
	want := map[string]time.Weekday{
		"GB": time.Monday, "DE": time.Monday, "FR": time.Monday, "ES": time.Monday,
		"IT": time.Monday, "NL": time.Monday, "TR": time.Monday, "AE": time.Monday,
		"US": time.Sunday, "IN": time.Sunday, "PK": time.Sunday, "SA": time.Sunday, "PT": time.Sunday,
		"IR": time.Saturday,
		// Not built in on main yet (ut-docs#8894).
		"QA": time.Sunday,
		// No country, an operator-made one, or "Other".
		"": time.Monday, "OTHER": time.Monday, "ZZ": time.Monday,
		" qa ": time.Sunday, "us": time.Sunday,
	}
	for _, c := range BuiltinCountryDefaults() {
		if _, ok := want[c.Code]; !ok {
			t.Errorf("built-in country %q has no first day of the week in this test: choose one", c.Code)
		}
	}
	for code, day := range want {
		if got := CountryWeekStart(code); got != day {
			t.Errorf("CountryWeekStart(%q) = %s, want %s", code, got, day)
		}
	}
}

func TestParseWeekday(t *testing.T) {
	days := []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday, time.Saturday, time.Sunday}
	if len(WeekdayValues) != len(days) {
		t.Fatalf("WeekdayValues = %v", WeekdayValues)
	}
	for i, v := range WeekdayValues {
		if d, ok := ParseWeekday(v); !ok || d != days[i] {
			t.Errorf("ParseWeekday(%q) = %s, %v, want %s", v, d, ok, days[i])
		}
	}
	for _, v := range []string{"", "Sunday", " monday", "sun", "0", "funday"} {
		if _, ok := ParseWeekday(v); ok {
			t.Errorf("ParseWeekday(%q) accepted", v)
		}
	}
}

func TestResolveWeekStart_SettingWins(t *testing.T) {
	cases := []struct {
		setting, country string
		want             time.Weekday
	}{
		{"", "GB", time.Monday},
		{"", "QA", time.Sunday},
		{"sunday", "GB", time.Sunday},
		{"monday", "QA", time.Monday},
		{"friday", "IR", time.Friday},
		{"Sunday", "GB", time.Monday}, // invalid falls back to the country
		{"nonsense", "QA", time.Sunday},
	}
	for _, c := range cases {
		if got := ResolveWeekStart(c.setting, c.country); got != c.want {
			t.Errorf("ResolveWeekStart(%q, %q) = %s, want %s", c.setting, c.country, got, c.want)
		}
	}
}

type weekStartSettings struct {
	v   map[string]string
	err map[string]error
}

func (s weekStartSettings) Get(_ context.Context, k string) (string, bool, error) {
	v, ok := s.v[k]
	return v, ok, s.err[k]
}

func TestShopWeekStart_CountryChangeKeepsExplicitChoice(t *testing.T) {
	ctx := context.Background()
	s := weekStartSettings{v: map[string]string{StoreCountrySettingsKey: "QA"}, err: map[string]error{}}
	if got := ShopWeekStart(ctx, s); got != time.Sunday {
		t.Fatalf("unset QA = %s", got)
	}
	s.v[StoreCountrySettingsKey] = "IR"
	if got := ShopWeekStart(ctx, s); got != time.Saturday {
		t.Fatalf("unset follows the country: %s", got)
	}
	s.v[ReportsWeekStartKey] = "wednesday"
	for _, c := range []string{"QA", "GB", ""} {
		s.v[StoreCountrySettingsKey] = c
		if got := ShopWeekStart(ctx, s); got != time.Wednesday {
			t.Errorf("explicit choice with country %q = %s", c, got)
		}
	}
	// A read error counts as unset.
	s.v[StoreCountrySettingsKey] = "QA"
	s.err[ReportsWeekStartKey] = errors.New("boom")
	if got := ShopWeekStart(ctx, s); got != time.Sunday {
		t.Errorf("setting read error = %s, want the country's day", got)
	}
	s.err[StoreCountrySettingsKey] = errors.New("boom")
	if got := ShopWeekStart(ctx, s); got != time.Monday {
		t.Errorf("both reads fail = %s, want Monday", got)
	}
}

func TestReportsWeekStart_IsShopWide(t *testing.T) {
	if SettingScope(ReportsWeekStartKey) != SettingShopWide {
		t.Fatal("the first day of the week is one choice for the whole shop")
	}
}
