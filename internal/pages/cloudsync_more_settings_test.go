package pages

import (
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/notify"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#8963 (owner 2026-12-26: a shop manages everything from my.): the
// settings the till reported but refused are writable through
// set_till_setting, with the checks of the local form.

var moreSettings8963 = map[string]string{ // key -> what an untouched till reports
	"receipt.show_sku":               "false",
	"receipt.show_staff":             "false",
	"receipt.show_customer":          "false",
	"receipt.show_tax":               "true",
	"receipt.show_vat":               "true",
	"receipt.show_barcode":           "true",
	"receipt.show_logo":              "false",
	"receipt.show_tracking_qr":       "true",
	"reports.business_day_start":     "00:00",
	"reports.eod_enabled":            "false",
	"reports.eod_time":               "",
	"reports.eod_article_print_mode": "capped",
	"reports.eod_article_print_cap":  "30",
	"sell.ask_staff":                 "false",
	"customers.cashier_quick_add":    "false",
	"delivery.sound":                 "on",
	"delivery.unmapped_policy":       "reject",
	"registers.auto_retire_enabled":  "0",
	"registers.auto_retire_days":     "30",
	"printer.voucher_slip":           "false",
	"backup.retention_days":          "7",
	"notifications.enabled":          "false",
	"store.currency_display":         "auto",
}

func TestMoreSettings8963_WritableAndReportedAsApplied(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	httpx.InitOrderTypePromptMode(data.OrderTypePromptModeTop)
	got := remoteTillSettingsReport(t.Context(), dp)
	for key, want := range moreSettings8963 {
		e, ok := data.LookupAgentSetting(key)
		if !ok || !allowedRemoteTillSettingKeys[key] {
			t.Errorf("%s: my. cannot change it (registered=%v)", key, ok)
			continue
		}
		if e.MinTillVersion != "0.47.0" {
			t.Errorf("%s: min till version %q, want 0.47.0 so an older till is never asked", key, e.MinTillVersion)
		}
		if v, in := got[key]; !in || v != want {
			t.Errorf("%s: untouched till reports %q (present=%v), want %q", key, v, in, want)
		}
	}
}

// The defaults that are not a constant are reported as the till applies them.
func TestMoreSettings8963_ReportsDerivedDefaults(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	if err := dp.Settings.Set(ctx, common.KeyShopType, typeService); err != nil {
		t.Fatal(err)
	}
	httpx.InitOrderTypePromptMode(data.OrderTypePromptModeOff)
	t.Cleanup(func() { httpx.InitOrderTypePromptMode(data.OrderTypePromptModeTop) })
	got := remoteTillSettingsReport(ctx, dp)
	if got["customers.cashier_quick_add"] != "true" {
		t.Errorf("service shop quick add = %q, want true", got["customers.cashier_quick_add"])
	}
	if got["receipt.show_tracking_qr"] != "false" {
		t.Errorf("tracking code with the prompt off = %q, want false", got["receipt.show_tracking_qr"])
	}
}

func TestMoreSettings8963_TextMustMatchItsPattern(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	for _, bad := range []string{"", "5:00", "24:00", "05:60", "soon"} {
		for _, key := range []string{"reports.business_day_start", "reports.eod_time"} {
			if _, err := cloudSetTillSetting(ctx, dp, nil, key, bad, nil); err == nil {
				t.Errorf("%s=%q accepted", key, bad)
			}
			if v, found, _ := dp.Settings.Get(ctx, key); found {
				t.Errorf("%s=%q wrote %q", key, bad, v)
			}
		}
	}
	if _, err := cloudSetTillSetting(ctx, dp, nil, "reports.business_day_start", "05:00", nil); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := dp.Settings.Get(ctx, "reports.business_day_start"); v != "05:00" {
		t.Fatalf("stored %q", v)
	}
}

func TestMoreSettings8963_AppliesWithoutRestart(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	was := notify.CenterOn()
	t.Cleanup(func() { notify.SetCenterOn(was) })
	notify.SetCenterOn(false)
	if _, err := cloudSetTillSetting(ctx, dp, nil, "notifications.enabled", "true", nil); err != nil {
		t.Fatal(err)
	}
	if !notify.CenterOn() {
		t.Error("the notification centre stayed off until a restart")
	}
}

func TestMoreSettings8963_EODNeedsATimeFirst(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	if _, err := cloudSetTillSetting(ctx, dp, nil, "reports.eod_enabled", "true", nil); err == nil || !strings.Contains(err.Error(), "closing time") {
		t.Fatalf("switching on without a time: %v", err)
	}
	if v, _, _ := dp.Settings.Get(ctx, keyEODEnabled); v == "true" {
		t.Fatal("refused change was written")
	}
	if _, err := cloudSetTillSetting(ctx, dp, nil, "reports.eod_time", "23:00", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudSetTillSetting(ctx, dp, nil, "reports.eod_enabled", "true", nil); err != nil {
		t.Fatal(err)
	}
}

// A per-till key is accepted on an additional till; a shop-wide one is not.
func TestMoreSettings8963_AdditionalTill(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	if err := dp.Settings.Set(ctx, "sync.primary_url", "http://10.0.0.2:8080"); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudSetTillSettingCond(ctx, dp, nil, "delivery.sound", "off", nil, cloudsync.TillSettingCond{}); err != nil {
		t.Errorf("per-till key on an additional till: %v", err)
	}
	if _, err := cloudSetTillSettingCond(ctx, dp, nil, "receipt.show_sku", "true", nil, cloudsync.TillSettingCond{}); err == nil {
		t.Error("a shop-wide key was written on an additional till")
	}
}

func at8963(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// closes8963 runs the schedule minute by minute and lists the closes.
func closes8963(t *testing.T, from, to string, enabled bool, hhmm, carry string, last string) []string {
	t.Helper()
	var latest *time.Time
	if last != "" {
		v := at8963(t, last)
		latest = &v
	}
	var out []string
	for now := at8963(t, from); !now.After(at8963(t, to)); now = now.Add(time.Minute) {
		if eodDue(now, enabled, eodTimeToday(now, hhmm, carry), eodDoneToday(latest, now)) {
			v := now.Add(time.Second)
			latest = &v
			out = append(out, now.Format("2 15:04"))
		}
	}
	return out
}

// A schedule change from my. never closes at once in the middle of a trading
// day, never closes one day twice and never loses the day's close.
func TestEODCarry8963(t *testing.T) {
	cases := []struct {
		name           string
		now            string
		oldOn          bool
		oldTime        string
		newOn          bool
		newTime, start string
		done           bool
		lastClose      string
		want           []string // closes until day 12, 23:59
	}{
		{name: "later the same day", now: "2020-03-10 15:00", oldOn: true, oldTime: "22:00", newOn: true, newTime: "23:00",
			want: []string{"10 23:00", "11 23:00", "12 23:00"}},
		{name: "new time already passed, the old one still to come", now: "2020-03-10 21:00", oldOn: true, oldTime: "23:00", newOn: true, newTime: "20:00",
			want: []string{"10 23:00", "11 20:00", "12 20:00"}},
		{name: "to after midnight, same trading day", now: "2020-03-10 15:00", oldOn: true, oldTime: "23:00", newOn: true, newTime: "02:00", start: "05:00",
			want: []string{"11 02:00", "12 02:00"}},
		{name: "switched on after its time", now: "2020-03-10 15:00", newOn: true, newTime: "14:00",
			want: []string{"11 14:00", "12 14:00"}},
		{name: "switched on before its time", now: "2020-03-10 15:00", newOn: true, newTime: "22:00",
			want: []string{"10 22:00", "11 22:00", "12 22:00"}},
		{name: "today already closed", now: "2020-03-10 23:10", oldOn: true, oldTime: "23:00", newOn: true, newTime: "22:00", done: true, lastClose: "2020-03-10 23:01",
			want: []string{"11 22:00", "12 22:00"}},
		{name: "old close overdue", now: "2020-03-10 23:10", oldOn: true, oldTime: "23:00", newOn: true, newTime: "22:00",
			want: []string{"10 23:10", "11 22:00", "12 22:00"}},
		{name: "switched off", now: "2020-03-10 15:00", oldOn: true, oldTime: "23:00", newOn: false, newTime: "23:00"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			carry := eodCarryFor(at8963(t, c.now), eodSchedule{c.oldOn, c.oldTime}, "", eodSchedule{c.newOn, c.newTime}, c.start, c.done)
			got := closes8963(t, c.now, "2020-03-12 23:59", c.newOn, c.newTime, carry, c.lastClose)
			if strings.Join(got, ",") != strings.Join(c.want, ",") {
				t.Fatalf("closes %v, want %v (carry %q)", got, c.want, carry)
			}
		})
	}
}

// Two changes in one afternoon keep the close that was still to come.
func TestEODCarry8963_TwoChanges(t *testing.T) {
	now := at8963(t, "2020-03-10 21:00")
	first := eodCarryFor(now, eodSchedule{true, "23:00"}, "", eodSchedule{true, "20:00"}, "", false)
	second := eodCarryFor(now, eodSchedule{true, "20:00"}, first, eodSchedule{true, "19:00"}, "", false)
	got := closes8963(t, "2020-03-10 21:00", "2020-03-11 23:59", true, "19:00", second, "")
	if strings.Join(got, ",") != "10 23:00,11 19:00" {
		t.Fatalf("closes %v (first %q second %q)", got, first, second)
	}
	// Off and on again the same afternoon: still no close in mid-afternoon.
	skip := eodCarryFor(now, eodSchedule{false, "20:00"}, "", eodSchedule{true, "20:00"}, "", false)
	got = closes8963(t, "2020-03-10 21:00", "2020-03-11 23:59", true, "20:00", skip, "")
	if strings.Join(got, ",") != "11 20:00" {
		t.Fatalf("closes %v (skip %q)", got, skip)
	}
}

// The rule is really applied by the directive and read by the scheduler.
func TestEODCarry8963_ThroughTheDirective(t *testing.T) {
	dp := newCloudSyncTestDeps(t)
	ctx := t.Context()
	repo := data.NewPOSRepo(dp.Db)
	if time.Now().Format("15:04") == "00:00" {
		t.Skip("the first minute of the day has no earlier time")
	}
	if _, err := cloudSetTillSetting(ctx, dp, nil, keyEODTime, "00:00", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudSetTillSetting(ctx, dp, nil, keyEODEnabled, "true", nil); err != nil {
		t.Fatal(err)
	}
	eodSchedulerTick(ctx, dp, repo)
	latest, err := repo.LatestArchivedAt(ctx, "eod")
	if err != nil {
		t.Fatal(err)
	}
	if latest != nil {
		t.Fatal("switching the schedule on from my. closed the running day at once")
	}
}
