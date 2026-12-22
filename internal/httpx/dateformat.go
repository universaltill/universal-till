package httpx

import (
	"strings"
	"time"
)

// dateLayout returns the Go reference-time layout for locale's date-
// ordering convention (ut-docs#1130). Table-driven, the same per-locale-
// family pattern as localeDigits/numberSeparators — keyed on the full tag
// where region changes the order (en-US is month-first; every other en
// variant, GB included, is day-first) and on base language otherwise.
// Covers every one of this product's unconditionally-preset country
// defaults (internal/data.BuiltinCountryDefaults), same coverage
// reasoning as numberSeparators' own doc comment. Defaults to
// day/month/year (slash-separated) for anything not listed — the
// convention most of this product's shipped locales (fa/ar, and GB/FR/
// ES/IT English/French/Spanish/Italian) already use, so only en-US
// (month-first) and de/tr (dot-separated) / nl (hyphen-separated) need
// an entry. Callers pass the tag through DateLocale first (the FormatDate*
// functions below do), so a bare language pick keeps the shop's region
// (ut-docs#5748).
func dateLayout(locale string) string {
	if strings.EqualFold(strings.ReplaceAll(locale, "_", "-"), "en-us") {
		return "01/02/2006"
	}
	switch baseLang(locale) {
	case "de", "tr":
		return "02.01.2006"
	case "nl":
		return "02-01-2006"
	default:
		return "02/01/2006"
	}
}

// baseLang is the lower-cased language part of a locale tag ("en-US" -> "en").
func baseLang(tag string) string {
	lang := strings.ToLower(tag)
	if i := strings.IndexAny(lang, "-_"); i > 0 {
		lang = lang[:i]
	}
	return lang
}

// DateLocale returns the locale tag whose date ORDER a date shown or
// printed in display should follow (ut-docs#5748). Date order is a shop
// property: a bare language pick ("en" from the staff menu, ?lang=,
// ut_lang, a kiosk customer pick) that is the shop locale's own language
// keeps the shop's region, so "en" on an en-US shop is month-first and on
// an en-GB shop day-first, and the screen and the paper agree. A display
// tag that carries its own region, or names another language, is used as
// given.
func DateLocale(display string) string {
	shop := DefaultLocale()
	if display == "" {
		return shop
	}
	if strings.ContainsAny(display, "-_") {
		return display
	}
	if strings.EqualFold(display, baseLang(shop)) {
		return shop
	}
	return display
}

// FormatDate renders t in the date-ordering convention of DateLocale(locale), with digit
// shape following locale the same way FormatMoney does (LocalizeDigits) —
// "2026-09-06" renders "06.09.2026" for de-DE, "۰۶/۰۹/۲۰۲۶" for fa.
func FormatDate(t time.Time, locale string) string {
	return LocalizeDigits(t.Format(dateLayout(DateLocale(locale))), locale)
}

// FormatMonth renders t's month and year in the order and separator of
// DateLocale(locale)'s date, without the day ("11/2026", "11.2026"), digit
// shape following locale: a report row for a whole month (ut-docs#7947).
func FormatMonth(t time.Time, locale string) string {
	l := dateLayout(DateLocale(locale))
	sep := l[2:3]
	return LocalizeDigits(t.Format("01"+sep+"2006"), locale)
}

// FormatDateLatin is FormatDate without digit-shape substitution — for
// contexts (ESC/POS receipt printing) that need Latin digits only in text
// mode, same reasoning as FormatMoneyPrint.
func FormatDateLatin(t time.Time, locale string) string {
	return t.Format(dateLayout(DateLocale(locale)))
}

// FormatDateTime renders t as FormatDate's date-ordering convention plus a
// 24-hour clock ("HH:MM"), space-separated, digit shape following locale
// the same way (ut-docs#1632) — for a per-event timestamp (a journal row,
// an audit entry, a filed bug report) where the time of day is part of
// what identifies the row, unlike FormatDate's date-only use (an invoice's
// issue date).
func FormatDateTime(t time.Time, locale string) string {
	return LocalizeDigits(t.Format(dateLayout(DateLocale(locale))+" 15:04"), locale)
}

// FormatDateTimeLatin is FormatDateTime without digit-shape substitution —
// same reasoning as FormatDateLatin.
func FormatDateTimeLatin(t time.Time, locale string) string {
	return t.Format(dateLayout(DateLocale(locale)) + " 15:04")
}

// ParseStoredTime parses a timestamp the way the till stores them: RFC 3339
// (what Go code writes), or SQLite's own datetime('now') layout
// "2006-01-02 15:04:05", which is UTC (what a column DEFAULT writes —
// tills.enrolled_at). The `datetime` template helpers accept both so one
// table never shows one raw and one localised (ut-docs#2742 review).
func ParseStoredTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.UTC); err == nil {
		return t, true
	}
	// A zone-less ISO stamp with optional fractional seconds (card_readers.last_used_at).
	if t, err := time.ParseInLocation("2006-01-02T15:04:05", s, time.UTC); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// ParseStoredDate parses a bare calendar date "2006-01-02" (what a legacy
// report_archive "eod" period holds) as midnight UTC. It is deliberately
// separate from ParseStoredTime: a date has no instant or clock, so callers
// render it with FormatDate and no Local() conversion, and the timestamp
// helpers never show a fake "00:00" (ut-docs#4691).
func ParseStoredDate(s string) (time.Time, bool) {
	t, err := time.Parse("2006-01-02", strings.TrimSpace(s))
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// FormatShortDateTime renders t as a bare 24-hour clock when it falls on
// now's calendar day (both compared in t's own location), else as
// FormatDateTime — for a status chip where "since 14:05" says it and a
// full date would crowd the bar (ut-docs#2742).
func FormatShortDateTime(t, now time.Time, locale string) string {
	now = now.In(t.Location())
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return LocalizeDigits(t.Format("15:04"), locale)
	}
	return FormatDateTime(t, locale)
}
