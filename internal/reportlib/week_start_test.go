package reportlib

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/reportspec"
)

// ut-docs#8933: the report library's weeks follow the shop's first day.

// weekRig is a rig whose "now" is Wednesday 2026-07-15, with one sale on each
// side of the Sunday boundaries around it.
func weekRig(t *testing.T, country, setting string) rig {
	t.Helper()
	r := newRig(t)
	now := time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC) // fixed-date:ok injected clock, no real-clock read
	r.lib.Now, r.lib.Loc = func() time.Time { return now }, time.UTC
	s := data.NewSettingsRepo(r.d.DB)
	for k, v := range map[string]string{data.StoreCountrySettingsKey: country, data.ReportsWeekStartKey: setting} {
		if err := s.Set(context.Background(), k, v); err != nil {
			t.Fatal(err)
		}
	}
	r.exec(t, `INSERT INTO staff (id, name, sort) VALUES ('st-a', 'A', 1)`)
	for id, l := range map[string]struct {
		day   string
		total int64
	}{
		"sun5":  {"2026-07-05", 100}, // fixed-date:ok injected clock, no real-clock read
		"sat11": {"2026-07-11", 200}, // fixed-date:ok injected clock, no real-clock read
		"sun12": {"2026-07-12", 400}, // fixed-date:ok injected clock, no real-clock read
		"mon13": {"2026-07-13", 800}, // fixed-date:ok injected clock, no real-clock read
	} {
		r.line(t, id, "sale", l.day, "st-a", "A", 1, l.total)
	}
	return r
}

var weekShops = []struct {
	name, country, setting     string
	thisFrom, lastFrom, lastTo string
	thisNet, lastNet           int64
	weeks                      string // "key=net" for 2026-07-05..2026-07-13
}{
	{
		name: "QA", country: "QA",
		thisFrom: "2026-07-12", lastFrom: "2026-07-05", lastTo: "2026-07-11", // fixed-date:ok injected clock, no real-clock read
		thisNet: 1200, lastNet: 300,
		weeks: "2026-07-05=300,2026-07-12=1200", // fixed-date:ok injected clock, no real-clock read
	},
	{
		name: "GB", country: "GB",
		thisFrom: "2026-07-13", lastFrom: "2026-07-06", lastTo: "2026-07-12", // fixed-date:ok injected clock, no real-clock read
		thisNet: 800, lastNet: 600,
		weeks: "2026-06-29=100,2026-07-06=600,2026-07-13=800", // fixed-date:ok injected clock, no real-clock read
	},
	{
		name: "GB set to Sunday", country: "GB", setting: "sunday",
		thisFrom: "2026-07-12", lastFrom: "2026-07-05", lastTo: "2026-07-11", // fixed-date:ok injected clock, no real-clock read
		thisNet: 1200, lastNet: 300,
		weeks: "2026-07-05=300,2026-07-12=1200", // fixed-date:ok injected clock, no real-clock read
	},
}

func TestLibraryRun_WeekPresetsFollowShop(t *testing.T) {
	for _, c := range weekShops {
		r := weekRig(t, c.country, c.setting)
		for _, p := range []struct {
			preset, from, to string
			net              int64
		}{
			{"this_week", c.thisFrom, "2026-07-15", c.thisNet}, // fixed-date:ok injected clock, no real-clock read
			{"last_week", c.lastFrom, c.lastTo, c.lastNet},
		} {
			res, err := r.lib.Run(context.Background(), "builtin:sales_by_staff", RunArgs{Preset: p.preset})
			if err != nil {
				t.Fatal(err)
			}
			if res.Window.From != p.from || res.Window.To != p.to || res.Totals["net_sales_minor"] != p.net {
				t.Errorf("%s %s: %s..%s net %d, want %s..%s net %d", c.name, p.preset,
					res.Window.From, res.Window.To, res.Totals["net_sales_minor"], p.from, p.to, p.net)
			}
			// A Monday shop gets exactly the window the engine gave before.
			if c.name == "GB" {
				old, err := reportspec.ResolveWeek(p.preset, "", "", r.lib.Now(), time.UTC, false, 0)
				if err != nil || res.Window != old {
					t.Errorf("GB %s window %+v, want %+v (%v)", p.preset, res.Window, old, err)
				}
			}
		}
	}
}

func TestLibraryRun_GroupByWeekFollowsShop(t *testing.T) {
	for _, c := range weekShops {
		r := weekRig(t, c.country, c.setting)
		res, err := r.lib.Run(context.Background(), "builtin:sales_by_staff",
			RunArgs{From: "2026-07-05", To: "2026-07-13", GroupBy: "week"}) // fixed-date:ok injected clock, no real-clock read
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, row := range res.Rows {
			got = append(got, row.Dims["week"]+"="+strconv.FormatInt(row.Measures["net_sales_minor"], 10))
		}
		if strings.Join(got, ",") != c.weeks {
			t.Errorf("%s: %v, want %s", c.name, got, c.weeks)
		}
	}
}

func TestStaffLines_WeekFollowsShop(t *testing.T) {
	for _, c := range weekShops {
		r := weekRig(t, c.country, c.setting)
		lines, w, err := r.lib.StaffLines(context.Background(), "st-a", RunArgs{Preset: "last_week"})
		if err != nil {
			t.Fatal(err)
		}
		// GB last week holds Sat 11 and Sun 12; a Sunday week holds Sun 5 and Sat 11.
		if w.From != c.lastFrom || w.To != c.lastTo || len(lines) != 2 {
			t.Errorf("%s: %d lines, window %+v, want %s..%s", c.name, len(lines), w, c.lastFrom, c.lastTo)
		}
	}
}
