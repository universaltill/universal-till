package pages

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/updates"
)

// ut-docs#6551 slice 3: the Android install window. The nightly step is a
// download in the shared update.auto_time slot (+ this till's own offset);
// the manager's install tap is not time-gated. AC1-AC5 pin existing
// behaviour (they pass before the change); AC7-AC9 are new.

// windowAt derives an instant on tickNow's day (or days later) so no new
// fixed date is written (ut-docs#5467).
func windowAt(day, h, m int) time.Time {
	y, mo, dd := tickNow.Date()
	return time.Date(y, mo, dd, h, m, 0, 0, time.UTC).AddDate(0, 0, day)
}

func windowDeps(t *testing.T, hhmm string) (*common.Deps, *fakePrefetcher, *int) {
	t.Helper()
	dp := newAutoUpdateTestDeps(t)
	_ = dp.Settings.Set(t.Context(), keyAutoUpdateEnabled, "true")
	_ = dp.Settings.Set(t.Context(), keyAutoUpdateTime, hhmm)
	fp, applyCalls := stubAndroidTick(t, updates.Status{Available: true}, updates.Status{Available: true}, true)
	return dp, fp, applyCalls
}

// The manager's tap is never time-gated (AC6).
func TestAndroidInstall_NotTimeGated(t *testing.T) {
	api, d := androidInstallMux(t)
	hhmm := time.Now().Add(12 * time.Hour).Format("15:04")
	_ = d.Settings.Set(t.Context(), keyAutoUpdateEnabled, "true")
	_ = d.Settings.Set(t.Context(), keyAutoUpdateTime, hhmm)
	if in, _ := autoUpdateSlot(time.Now(), hhmm, autoUpdateJitter(t.Context(), d)); in {
		t.Fatal("precondition: now must be outside the download window")
	}
	orig := androidInstallCheckNow
	androidInstallCheckNow = func(context.Context) updates.Status { return updates.Status{Available: true} }
	t.Cleanup(func() { androidInstallCheckNow = orig })

	rec := postForm(api, "/api/update/android-install", url.Values{}, &mgrUser)
	if rec.Code != http.StatusOK {
		t.Fatalf("install tap outside the window = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

func windowLine(t *testing.T, from, to string) string {
	t.Helper()
	tmpl := httpx.T("en", "settings.update.android.download_window")
	if tmpl == "settings.update.android.download_window" {
		t.Fatal("download_window key is missing from en.json")
	}
	return html.EscapeString(fmt.Sprintf(tmpl, from, to))
}

func pinJitter(t *testing.T, d time.Duration) {
	t.Helper()
	orig := autoUpdateJitter
	autoUpdateJitter = func(context.Context, *common.Deps) time.Duration { return d }
	t.Cleanup(func() { autoUpdateJitter = orig })
}

func TestSettingsPage_AndroidShowsDownloadWindow(t *testing.T) {
	pinJitter(t, 7*time.Minute)
	mux, _, d := newFullAuthDeps(t)
	_ = d.Settings.Set(t.Context(), keyAutoUpdateTime, "03:00")

	body := renderSettingsAs(t, mux, mgrUser, true)
	if !strings.Contains(body, `data-testid="update-android-window"`) {
		t.Fatal("no download-window line on a sideload Android till")
	}
	if !strings.Contains(body, windowLine(t, "03:07", "03:37")) {
		t.Fatalf("line text missing 03:07-03:37")
	}
	if !regexp.MustCompile(`(?s)<fieldset class="set-lock" data-lock-region="settings-update-schedule".*?data-testid="update-android-window".*?</fieldset>`).MatchString(body) {
		t.Fatal("the line must sit inside the settings-update-schedule fieldset")
	}
	if !strings.Contains(body, `aria-describedby="update-android-window"`) || !strings.Contains(body, `id="update-android-window"`) {
		t.Fatal("time input must be described by the line (aria-describedby + id)")
	}

	_ = d.Settings.Set(t.Context(), keyAutoUpdateTime, "23:50")
	body = renderSettingsAs(t, mux, mgrUser, true)
	if !strings.Contains(body, windowLine(t, "23:57", "00:27")) {
		t.Fatal("cross-midnight window 23:57-00:27 not rendered")
	}
}

func TestSettingsPage_AndroidDownloadWindowHidden(t *testing.T) {
	cases := []struct {
		name   string
		bridge bool
		setup  func(t *testing.T, d *common.Deps)
		follow bool
	}{
		{"bridge off", false, func(t *testing.T, d *common.Deps) {}, false},
		{"store channel", true, func(t *testing.T, d *common.Deps) {
			t.Cleanup(buildinfo.OverrideChannelForTest(buildinfo.ChannelPlay))
		}, false},
		{"replica", true, func(t *testing.T, d *common.Deps) {
			setReplicaSettings(t, d.Settings, "http://127.0.0.1:1", syncSettingsBearer)
		}, true},
		{"auto off", true, func(t *testing.T, d *common.Deps) {
			_ = d.Settings.Set(t.Context(), keyAutoUpdateEnabled, "false")
		}, false},
		{"invalid stored time", true, func(t *testing.T, d *common.Deps) {
			_ = d.Settings.Set(t.Context(), keyAutoUpdateTime, "25:99")
		}, false},
		{"legacy non-canonical time", true, func(t *testing.T, d *common.Deps) {
			_ = d.Settings.Set(t.Context(), keyAutoUpdateTime, "3:05")
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pinJitter(t, 7*time.Minute)
			mux, _, d := newFullAuthDeps(t)
			c.setup(t, d)
			body := renderSettingsAs(t, mux, mgrUser, c.bridge)
			if strings.Contains(body, `data-testid="update-android-window"`) {
				t.Fatal("download-window line rendered where it must be hidden")
			}
			if strings.Contains(body, `aria-describedby="update-android-window"`) {
				t.Fatal("dangling aria-describedby")
			}
			if c.follow && !strings.Contains(body, `data-testid="update-follows-main"`) {
				t.Fatal("replica must show the follow line instead")
			}
		})
	}
}

func TestPostSettingsUpdateSchedule_RefusesInvalidTimeWhenDisabled(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	dp := newEODTestDeps(t)
	mux := http.NewServeMux()
	registerUpdateAPI(mux, dp)
	_ = dp.Settings.Set(t.Context(), keyAutoUpdateTime, "04:00")
	_ = dp.Settings.Set(t.Context(), keyAutoUpdateEnabled, "")

	post := func(body string) int {
		return postForm(mux, "/api/settings/update-schedule", mustValues(t, body), nil).Code
	}
	if code := post("enabled=off&time=25:99"); code != http.StatusBadRequest {
		t.Fatalf("disabled + garbage time = %d, want 400", code)
	}
	if v, _, _ := dp.Settings.Get(t.Context(), keyAutoUpdateTime); v != "04:00" {
		t.Fatalf("refused save changed auto_time to %q", v)
	}
	if v, _, _ := dp.Settings.Get(t.Context(), keyAutoUpdateEnabled); v != "" {
		t.Fatalf("refused save changed auto_enabled to %q", v)
	}
	if code := post("enabled=off&time="); code != http.StatusNoContent {
		t.Fatalf("disabled + empty time = %d, want 204", code)
	}
	if code := post("enabled=off&time=02:00"); code != http.StatusNoContent {
		t.Fatalf("disabled + valid time = %d, want 204", code)
	}
	if v, _, _ := dp.Settings.Get(t.Context(), keyAutoUpdateTime); v != "02:00" {
		t.Fatalf("auto_time=%q, want 02:00", v)
	}
}

func mustValues(t *testing.T, q string) url.Values {
	t.Helper()
	v, err := url.ParseQuery(q)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
