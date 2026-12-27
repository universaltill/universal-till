package data

import (
	"context"
	"slices"
	"time"
)

// The first day of the shop's week (ut-docs#8933): the shop's own choice, else
// the day usual in its country, else Monday. Resolved when read, so a till set
// up before the setting existed follows its country too.

// ReportsWeekStartKey holds one of WeekdayValues; "" is the country's default.
const ReportsWeekStartKey = "reports.week_start"

// WeekdayValues are the values of ReportsWeekStartKey, Monday first.
var WeekdayValues = []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"}

// ParseWeekday reads one of WeekdayValues, exactly as written there.
func ParseWeekday(v string) (time.Weekday, bool) {
	i := slices.Index(WeekdayValues, v)
	if i < 0 {
		return time.Sunday, false
	}
	return time.Weekday((i + 1) % 7), true
}

// countryWeekStarts lists the countries whose week does not start on Monday.
// Source: Unicode CLDR weekData (firstDay). QA is Sunday by card ut-docs#8933,
// matching its Sunday to Thursday working week, although CLDR says Saturday.
var countryWeekStarts = []struct {
	country string
	day     time.Weekday
}{
	{"US", time.Sunday},
	{"IN", time.Sunday},
	{"PK", time.Sunday},
	{"SA", time.Sunday},
	{"PT", time.Sunday},
	{"QA", time.Sunday},
	{"IR", time.Saturday},
}

// CountryWeekStart is the usual first day of the week in country; Monday for a
// country not listed.
func CountryWeekStart(country string) time.Weekday {
	code := normaliseCountryCode(country)
	for _, row := range countryWeekStarts {
		if row.country == code {
			return row.day
		}
	}
	return time.Monday
}

// ResolveWeekStart is setting when it names a day, else the country's default.
func ResolveWeekStart(setting, country string) time.Weekday {
	if d, ok := ParseWeekday(setting); ok {
		return d
	}
	return CountryWeekStart(country)
}

type settingGetter interface {
	Get(context.Context, string) (string, bool, error)
}

// ShopWeekStart reads the shop's first day of the week. A setting that cannot
// be read counts as unset.
func ShopWeekStart(ctx context.Context, s settingGetter) time.Weekday {
	get := func(key string) string {
		v, ok, err := s.Get(ctx, key)
		if err != nil || !ok {
			return ""
		}
		return v
	}
	return ResolveWeekStart(get(ReportsWeekStartKey), get(StoreCountrySettingsKey))
}
