package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8933: the first day of the week on /reports and its Day-end form.

func TestParseReportWindow_WeekStart(t *testing.T) {
	day := func(d int, hh int) time.Time { return time.Date(2026, 7, d, hh, 0, 0, 0, time.Local) } // fixed-date:ok injected anchor, no real-clock read
	cases := []struct {
		start   time.Weekday
		anchors []string // first, middle and last day of the week
		first   int      // day of July 2026
	}{
		{time.Sunday, []string{"2026-07-12", "2026-07-15", "2026-07-18"}, 12},   // fixed-date:ok injected anchor, no real-clock read
		{time.Monday, []string{"2026-07-13", "2026-07-15", "2026-07-19"}, 13},   // fixed-date:ok injected anchor, no real-clock read
		{time.Saturday, []string{"2026-07-11", "2026-07-15", "2026-07-17"}, 11}, // fixed-date:ok injected anchor, no real-clock read
	}
	for _, c := range cases {
		for _, a := range c.anchors {
			for biz, hh := range map[string]int{"": 0, "06:00": 6} {
				w := parseReportWindow(reqWithQuery(t, "?period=week&anchor="+a), biz, c.start)
				if !w.From.Equal(day(c.first, hh)) || !w.To.Equal(day(c.first+7, hh)) {
					t.Errorf("start %s anchor %s boundary %q: %v..%v, want %v..%v", c.start, a, biz, w.From, w.To, day(c.first, hh), day(c.first+7, hh))
				}
			}
		}
	}
}

func thisWeekChipActive(body, today string) bool {
	return regexp.MustCompile(`href="/reports\?period=week&(?:amp;)?anchor=` + today + `"\s+aria-current="true"`).MatchString(body)
}

// checkShopWeek asserts that /reports treats first..first+6 as "This week":
// the chip lights up for an anchor on the first day and not for the day before.
func checkShopWeek(t *testing.T, mux *http.ServeMux, shop string, start time.Weekday) {
	t.Helper()
	today := businessDateFor(reportNow(), 0, 0)
	first := today.AddDate(0, 0, -((int(today.Weekday()) - int(start) + 7) % 7))
	for anchor, want := range map[time.Time]bool{
		first:                   true,
		first.AddDate(0, 0, 6):  true,
		first.AddDate(0, 0, -1): false,
		first.AddDate(0, 0, 7):  false,
	} {
		rec := getReportsPage(t, mux, "?period=week&anchor="+anchor.Format("2006-01-02"))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", shop, rec.Code, rec.Body.String())
		}
		if got := thisWeekChipActive(rec.Body.String(), today.Format("2006-01-02")); got != want {
			t.Errorf("%s: anchor %s (%s): This week active = %v, want %v", shop, anchor.Format("2006-01-02"), anchor.Weekday(), got, want)
		}
	}
}

func TestReportsPage_ThisWeekChipFollowsCountry(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	for country, start := range map[string]time.Weekday{"QA": time.Sunday, "GB": time.Monday, "IR": time.Saturday} {
		setReportsCountry(t, dp, country)
		checkShopWeek(t, mux, country, start)
	}
}

func TestReportsPage_ExplicitWeekStartBeatsCountry(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	setReportsCountry(t, dp, "GB")
	if err := dp.Settings.Set(t.Context(), data.ReportsWeekStartKey, "sunday"); err != nil {
		t.Fatal(err)
	}
	checkShopWeek(t, mux, "GB set to Sunday", time.Sunday)
}

func TestReportsSalesTrend_WeekdayBarsStartOnWeekStart(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	// One sale on each of the last seven days, at noon.
	now := time.Now()
	for i := 1; i <= 7; i++ {
		at := time.Date(now.Year(), now.Month(), now.Day()-i, 12, 0, 0, 0, time.Local)
		if _, err := dp.Db.ExecContext(t.Context(), `INSERT INTO sales(id,receipt_no,status,sale_type,currency,subtotal,tax_total,total,created_at) VALUES(?,?,'completed','sale','GBP',100,0,100,?)`,
			"w"+at.Weekday().String(), "R-"+at.Weekday().String(), at.UTC().Format(time.RFC3339)); err != nil {
			t.Fatal(err)
		}
	}
	names := []string{"Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"}
	for country, want := range map[string][]string{
		"GB": names,
		"QA": append([]string{"Sunday"}, names[:6]...),
		"IR": append([]string{"Saturday", "Sunday"}, names[:5]...),
	} {
		setReportsCountry(t, dp, country)
		body := getReportsTab(t, mux, "sales-trend", "").Body.String()
		got := regexp.MustCompile(`>(Monday|Tuesday|Wednesday|Thursday|Friday|Saturday|Sunday)</td>`).FindAllStringSubmatch(body, -1)
		var days []string
		for _, m := range got {
			days = append(days, m[1])
		}
		if strings.Join(days, ",") != strings.Join(want, ",") {
			t.Errorf("%s: weekday bars %v, want %v", country, days, want)
		}
	}
}

func TestPostSettingsEOD_WeekStart_ValidatesAndPersists(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newEODAPITestMux(t)
	if _, err := dp.Db.ExecContext(t.Context(), `INSERT OR IGNORE INTO users(id, username, display_name, role) VALUES ('m1', 'm1', 'Mgr', 'manager')`); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"funday", "Sunday", "0"} {
		rec := postForm(mux, "/api/settings/eod", url.Values{"week_start": {bad}}, &mgrUser)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "week_start") {
			t.Errorf("week_start=%q: %d %q, want 400", bad, rec.Code, rec.Body.String())
		}
	}
	if got := mustSetting(t, dp, data.ReportsWeekStartKey); got != "" {
		t.Fatalf("a refused value was stored: %q", got)
	}
	for _, v := range []string{"sunday", ""} {
		rec := postForm(mux, "/api/settings/eod", url.Values{"week_start": {v}, "business_day_start": {"04:00"}}, &mgrUser)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("week_start=%q: %d %q", v, rec.Code, rec.Body.String())
		}
		if got := mustSetting(t, dp, data.ReportsWeekStartKey); got != v {
			t.Errorf("stored week start %q, want %q", got, v)
		}
	}
	var payload string
	if err := dp.Db.QueryRowContext(t.Context(), `SELECT data_json FROM audit_log WHERE action = 'eod_settings_changed' ORDER BY rowid DESC LIMIT 1`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload, `"week_start":""`) {
		t.Errorf("audit payload lacks week_start: %s", payload)
	}
}

func TestPostSettingsEOD_WeekStart_SurvivesElevation(t *testing.T) {
	mux, _ := newEODAPITestMux(t)
	req := auth.WithUser(httptest.NewRequest(http.MethodPost, "/api/settings/eod", strings.NewReader("time=21:45&week_start=saturday")), auth.User{ID: "some-cashier", Role: "cashier"})
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "elevation-dialog") {
		t.Fatalf("want the elevation prompt, got %d: %s", rec.Code, rec.Body.String())
	}
	if want := `<input type="hidden" name="week_start" value="saturday">`; !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("the retry form must replay %q, got: %s", want, rec.Body.String())
	}
}

func TestReportsTabs_EOD_WeekStartRoundTrips(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReportsPageTestDeps(t)
	selectRe := regexp.MustCompile(`(?s)<select name="week_start".*?</select>`)
	optionRe := regexp.MustCompile(`<option value="([a-z]*)"\s*(selected)?\s*>([^<]*)</option>`)
	read := func() (values []string, selected []string, first string) {
		t.Helper()
		sel := selectRe.FindString(getReportsTab(t, mux, "eod", "").Body.String())
		if sel == "" {
			t.Fatal("no week_start select on the Day-end tab")
		}
		for i, m := range optionRe.FindAllStringSubmatch(sel, -1) {
			values = append(values, m[1])
			if m[2] != "" {
				selected = append(selected, m[1]+"="+m[3])
			}
			if i == 0 {
				first = m[3]
			}
		}
		return values, selected, first
	}
	setReportsCountry(t, dp, "QA")
	values, selected, first := read()
	if got, want := strings.Join(values, ","), ","+strings.Join(data.WeekdayValues, ","); got != want {
		t.Errorf("options %q, want %q", got, want)
	}
	if strings.Join(selected, ";") != "=Usual for your country (Sunday)" {
		t.Errorf("unset QA selected %v", selected)
	}
	setReportsCountry(t, dp, "GB")
	if _, _, first = read(); first != "Usual for your country (Monday)" {
		t.Errorf("GB country option = %q", first)
	}
	for stored, want := range map[string]string{
		"saturday": "saturday=Saturday",
		"nonsense": "=Usual for your country (Monday)",
	} {
		if err := dp.Settings.Set(t.Context(), data.ReportsWeekStartKey, stored); err != nil {
			t.Fatal(err)
		}
		if _, selected, _ := read(); strings.Join(selected, ";") != want {
			t.Errorf("stored %q selected %v, want %s", stored, selected, want)
		}
	}
}

// A Monday shop's /reports week is what it was before week starts existed:
// the old arithmetic (Sunday counted as day 7), over two years of anchors.
func TestParseReportWindow_MondayMatchesOldArithmetic(t *testing.T) {
	start := time.Date(2023, 12, 25, 0, 0, 0, 0, time.Local)
	for offset := 0; offset < 800; offset++ {
		anchor := start.AddDate(0, 0, offset)
		wd := int(anchor.Weekday())
		if wd == 0 {
			wd = 7
		}
		m := anchor.AddDate(0, 0, -(wd - 1))
		from := time.Date(m.Year(), m.Month(), m.Day(), 6, 0, 0, 0, time.Local)
		w := parseReportWindow(reqWithQuery(t, "?period=week&anchor="+anchor.Format("2006-01-02")), "06:00", time.Monday)
		if !w.From.Equal(from) || !w.To.Equal(from.AddDate(0, 0, 7)) {
			t.Fatalf("anchor %s: %v..%v, want from %v", anchor.Format("2006-01-02"), w.From, w.To, from)
		}
	}
}

// Tester (ut-docs#8933): the PIN retry itself must store the chosen day, and
// the country option ("") must clear it again through the same path. The test
// above only proves the dialog replays the field.
func TestPostSettingsEOD_WeekStart_SavedAfterApproverPIN(t *testing.T) {
	mux, dp := newEODAPITestMux(t)
	_, blockedID := newElevationTestPrincipals(t, dp, "mgr-8933", "blocked-cashier-8933", "778899")
	post := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := auth.WithUser(httptest.NewRequest(http.MethodPost, "/api/settings/eod", strings.NewReader(body)), auth.User{ID: blockedID, Role: "cashier"})
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	// No PIN: the prompt, and nothing stored.
	if rec := post("time=21:45&week_start=saturday"); !strings.Contains(rec.Body.String(), "elevation-dialog") {
		t.Fatalf("want the elevation prompt, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := mustSetting(t, dp, data.ReportsWeekStartKey); got != "" {
		t.Fatalf("stored %q before any approval", got)
	}
	for _, v := range []string{"saturday", ""} {
		rec := post("time=21:45&week_start=" + v + "&override_pin=778899")
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "elevation-dialog") {
			t.Fatalf("week_start=%q with the approver's PIN: %d %s", v, rec.Code, rec.Body.String())
		}
		if got := mustSetting(t, dp, data.ReportsWeekStartKey); got != v {
			t.Errorf("after approval stored %q, want %q", got, v)
		}
	}
}

// Review (ut-docs#8933): the clocks may skip midnight on the day a week starts
// (the Azores, in Portugal, whose weeks start on Sunday: 2026-03-29). time.Date
// then answers 23:00 on Saturday, which moved the whole week a day back.
func TestCalendarWindow_MidnightSkippedByClockChange(t *testing.T) {
	for _, zone := range []string{"Atlantic/Azores", "Asia/Beirut", "Europe/Lisbon", "America/New_York"} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		var prevTo time.Time
		first := time.Date(2025, 12, 28, 0, 0, 0, 0, time.UTC) // fixed-date:ok a Sunday, injected anchor
		for i := 0; i < 371; i++ {
			anchor := first.AddDate(0, 0, i)
			sunday := anchor.AddDate(0, 0, -int(anchor.Weekday()))
			from, to := calendarWindow("week", anchor, 0, 0, time.Sunday, loc)
			if from.Format("2006-01-02") != sunday.Format("2006-01-02") || to.Format("2006-01-02") != sunday.AddDate(0, 0, 7).Format("2006-01-02") {
				t.Fatalf("%s, anchor %s: %v..%v, want the week of Sunday %s", zone, anchor.Format("2006-01-02"), from, to, sunday.Format("2006-01-02"))
			}
			// Weeks meet: no sale is in two weeks or in none.
			if i > 0 && i%7 == 0 && !from.Equal(prevTo) {
				t.Fatalf("%s: week of %s starts %v, the one before ended %v", zone, sunday.Format("2006-01-02"), from, prevTo)
			}
			prevTo = to
			noon := time.Date(anchor.Year(), anchor.Month(), anchor.Day(), 12, 0, 0, 0, loc)
			if got := businessDateFor(noon, 0, 0).Format("2006-01-02"); got != anchor.Format("2006-01-02") {
				t.Fatalf("%s: business date of %v = %s", zone, noon, got)
			}
		}
	}
}
