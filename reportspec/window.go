package reportspec

import (
	"time"
)

const dateLayout = "2006-01-02"

// Presets resolve against the shop's calendar day, in the shop's zone.
var presets = []string{
	"today", "yesterday", "this_week", "last_week", "this_month", "last_month",
	"last_7_days", "last_30_days", "last_90_days", "this_year", "last_year",
}

// Presets lists the window presets (a copy).
func Presets() []string { return append([]string(nil), presets...) }

// PresetValid reports whether p is a known preset.
func PresetValid(p string) bool { return contains(presets, p) }

// Window is a resolved, inclusive date range of shop calendar dates.
type Window struct {
	From, To string
	Zone     string // IANA name of the zone "today" was taken in
	Assumed  bool   // the zone was not known and UTC was used
}

// Resolve turns a preset or a custom from/to into a Window. now is an
// instant; loc is the shop's zone, so "today" is the shop's today, never the
// server's or the caller's. Weeks start on Monday. A custom range needs both
// dates, from <= to, no further than a day past today, at most MaxWindowDays.
func Resolve(preset, from, to string, now time.Time, loc *time.Location, assumed bool) (Window, error) {
	if loc == nil {
		loc, assumed = time.UTC, true
	}
	today := dayOf(now.In(loc))
	w := Window{Zone: loc.String(), Assumed: assumed}
	var f, t time.Time
	switch {
	case from != "" || to != "":
		if preset != "" || from == "" || to == "" {
			return Window{}, bad("give either a period, or both from and to")
		}
		var err error
		if f, err = parseDate("from", from); err != nil {
			return Window{}, err
		}
		if t, err = parseDate("to", to); err != nil {
			return Window{}, err
		}
		if t.After(today.AddDate(0, 0, 1)) {
			return Window{}, bad("to is in the future")
		}
	default:
		monday := today.AddDate(0, 0, -((int(today.Weekday()) + 6) % 7))
		switch preset {
		case "today":
			f, t = today, today
		case "yesterday":
			f = today.AddDate(0, 0, -1)
			t = f
		case "this_week":
			f, t = monday, today
		case "last_week":
			f, t = monday.AddDate(0, 0, -7), monday.AddDate(0, 0, -1)
		case "this_month":
			f, t = time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC), today
		case "last_month":
			first := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
			f, t = first.AddDate(0, -1, 0), first.AddDate(0, 0, -1)
		case "last_7_days":
			f, t = today.AddDate(0, 0, -6), today
		case "last_30_days":
			f, t = today.AddDate(0, 0, -29), today
		case "last_90_days":
			f, t = today.AddDate(0, 0, -89), today
		case "this_year":
			f, t = time.Date(today.Year(), 1, 1, 0, 0, 0, 0, time.UTC), today
		case "last_year":
			f, t = time.Date(today.Year()-1, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(today.Year()-1, 12, 31, 0, 0, 0, 0, time.UTC)
		default:
			return Window{}, bad("period: unknown")
		}
	}
	if t.Before(f) {
		return Window{}, bad("from must not be after to")
	}
	if int(t.Sub(f).Hours()/24)+1 > MaxWindowDays {
		return Window{}, bad("the period may span at most %d days", MaxWindowDays)
	}
	w.From, w.To = f.Format(dateLayout), t.Format(dateLayout)
	return w, nil
}

// dayOf is the calendar date of t as a UTC midnight, so date arithmetic has
// no DST.
func dayOf(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func parseDate(name, v string) (time.Time, error) {
	t, err := time.Parse(dateLayout, v)
	if err != nil || len(v) != len(dateLayout) {
		return time.Time{}, bad("%s must be a calendar date (YYYY-MM-DD)", name)
	}
	return t, nil
}
