package pages

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/updates"
)

// fixed-date:ok  far from the real clock, so the window math reads the same every day.
var chipDay = time.Date(2031, 3, 10, 0, 0, 0, 0, time.UTC)

func chipAt(h, m int) time.Time {
	return chipDay.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute)
}

func TestAutoUpdateNextWindow(t *testing.T) {
	d0, d1, dm1 := "2031-03-10", "2031-03-11", "2031-03-09"
	cases := []struct {
		name     string
		now      time.Time
		hhmm     string
		offset   time.Duration
		last     string
		wantAt   time.Time // zero: inside the window now
		wantSlot string
	}{
		{"before today's window", chipAt(1, 0), "03:00", 5 * time.Minute, "", chipAt(3, 5), d0},
		{"inside the window", chipAt(3, 10), "03:00", 5 * time.Minute, "", time.Time{}, d0},
		{"after the window", chipAt(4, 0), "03:00", 5 * time.Minute, "", chipAt(3, 5).AddDate(0, 0, 1), d1},
		{"today skipped", chipAt(1, 0), "03:00", 5 * time.Minute, d0, chipAt(3, 5).AddDate(0, 0, 1), d1},
		{"window spent while still open", chipAt(3, 10), "03:00", 5 * time.Minute, d0, chipAt(3, 5).AddDate(0, 0, 1), d1},
		{"an old attempt does not skip", chipAt(1, 0), "03:00", 0, dm1, chipAt(3, 0), d0},
		// 23:50 plus 20 minutes starts at 00:10 the next day.
		{"window past midnight, before it", chipAt(23, 0), "23:50", 20 * time.Minute, "", chipAt(0, 10).AddDate(0, 0, 1), d1},
		{"window past midnight, inside it", chipAt(0, 20), "23:50", 20 * time.Minute, "", time.Time{}, d0},
		{"no time set", chipAt(1, 0), "", 0, "", time.Time{}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			start, slot := autoUpdateNextWindow(c.now, c.hhmm, c.offset, c.last)
			if slot != c.wantSlot || !start.Equal(c.wantAt) {
				t.Fatalf("got %v %q, want %v %q", start, slot, c.wantAt, c.wantSlot)
			}
		})
	}
}

// The chip's slot is the one the scheduler spends: a skip must move it.
func TestAutoUpdateNextWindowAgreesWithTheScheduler(t *testing.T) {
	for _, now := range []time.Time{chipAt(1, 0), chipAt(3, 10), chipAt(3, 40), chipAt(23, 59)} {
		_, slot := autoUpdateNextWindow(now, "03:00", 5*time.Minute, "")
		in, schedSlot := autoUpdateSlot(now, "03:00", 5*time.Minute)
		if in && slot != schedSlot {
			t.Errorf("%v: chip slot %q, scheduler slot %q", now, slot, schedSlot)
		}
	}
}

func TestPublishStagedChip(t *testing.T) {
	c := stubStageSeams(t, nil)
	t.Cleanup(func() { updates.SetStagedChip(updates.StagedChip{}) })

	c.staged = "9.9.9"
	publishStagedChip(true, "03:00", 5*time.Minute, "", chipAt(1, 0))
	if got := updates.CurrentStagedChip(); got.Version != "9.9.9" || got.At != "03:05" {
		t.Fatalf("before the window: %+v", got)
	}
	publishStagedChip(true, "03:00", 5*time.Minute, "", chipAt(3, 10))
	if got := updates.CurrentStagedChip(); got.Version != "9.9.9" || got.At != "" {
		t.Fatalf("inside the window: %+v", got)
	}
	publishStagedChip(true, "03:00", 5*time.Minute, "", chipAt(1, 0))
	if got := updates.CurrentStagedChip(); got.Tomorrow {
		t.Fatalf("tonight's window is today: %+v", got)
	}
	publishStagedChip(true, "03:00", 5*time.Minute, "2031-03-10", chipAt(1, 0))
	if got := updates.CurrentStagedChip(); got.At != "03:05" || !got.Tomorrow {
		t.Fatalf("skipped tonight: the same time, but tomorrow: %+v", got)
	}
	publishStagedChip(true, "03:00", 5*time.Minute, "", chipAt(4, 0))
	if got := updates.CurrentStagedChip(); got.At != "03:05" || !got.Tomorrow {
		t.Fatalf("after tonight's window: %+v", got)
	}
	publishStagedChip(false, "03:00", 0, "", chipAt(1, 0))
	if got := updates.CurrentStagedChip(); got.Version != "" {
		t.Fatalf("automatic updates off must clear the chip: %+v", got)
	}
	c.staged = ""
	publishStagedChip(true, "03:00", 0, "", chipAt(1, 0))
	if got := updates.CurrentStagedChip(); got.Version != "" {
		t.Fatalf("nothing staged must clear the chip: %+v", got)
	}
	c.staged = "9.9.9"
	publishStagedChip(true, "", 0, "", chipAt(1, 0))
	if got := updates.CurrentStagedChip(); got.Version != "" {
		t.Fatalf("no update time must clear the chip: %+v", got)
	}
}

// "Install now" installs the downloaded copy, with no second download.
func TestUpdateApply_UsesTheStagedCopy(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	c := stubStageSeams(t, nil)
	c.staged = "9.9.9"
	oStaged := updateInstallStagedPrepare
	t.Cleanup(func() { updateInstallStagedPrepare = oStaged })
	staged, plain := 0, 0
	updateInstallStagedPrepare = func(context.Context, func() bool) (func() error, error) {
		staged++
		return func() error { return nil }, nil
	}
	mux := updateHarness(t, dp, func() {
		updateApplyPrepare = func(context.Context, func() bool) (func() error, error) {
			plain++
			return func() error { return nil }, nil
		}
	})
	if rec := postApply(mux); rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
	}
	if staged != 1 || plain != 0 {
		t.Fatalf("staged=%d plain=%d", staged, plain)
	}
}

// A stage older than the release now offered is not installed.
func TestUpdateApply_IgnoresAStaleStage(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	c := stubStageSeams(t, nil)
	c.staged = "9.9.8"
	oStaged := updateInstallStagedPrepare
	t.Cleanup(func() { updateInstallStagedPrepare = oStaged })
	updateInstallStagedPrepare = func(context.Context, func() bool) (func() error, error) {
		return nil, errors.New("installed a stale stage")
	}
	plain := 0
	mux := updateHarness(t, dp, func() {
		updateApplyPrepare = func(context.Context, func() bool) (func() error, error) {
			plain++
			return func() error { return nil }, nil
		}
	})
	if rec := postApply(mux); rec.Code != http.StatusAccepted || plain != 1 {
		t.Fatalf("status = %d plain=%d (%s)", rec.Code, plain, rec.Body.String())
	}
}

func skipWindow(mux *http.ServeMux, user *auth.User) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/update/skip-window", strings.NewReader(""))
	if user != nil {
		req = auth.WithUser(req, *user)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestSkipWindow_SkipsOneWindowAtATime(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	c := stubStageSeams(t, nil)
	c.staged = "9.9.9"
	t.Cleanup(func() { updates.SetStagedChip(updates.StagedChip{}) })
	oJit := autoUpdateJitter
	t.Cleanup(func() { autoUpdateJitter = oJit })
	autoUpdateJitter = func(context.Context, *common.Deps) time.Duration { return 0 }
	mux := updateHarness(t, dp)
	ctx := context.Background()
	_ = dp.Settings.Set(ctx, keyAutoUpdateTime, "03:00")

	first, slot1 := autoUpdateNextWindow(time.Now(), "03:00", 0, "")
	_ = first
	rec := skipWindow(mux, nil)
	if rec.Code != http.StatusNoContent || rec.Header().Get("HX-Refresh") != "true" {
		t.Fatalf("skip: %d refresh=%q (%s)", rec.Code, rec.Header().Get("HX-Refresh"), rec.Body.String())
	}
	if got, _, _ := dp.Settings.Get(ctx, keyAutoUpdateLastAttempt); got != slot1 {
		t.Fatalf("last attempt = %q, want the next window %q", got, slot1)
	}
	// The release is not skipped: still staged, chip now names the later time.
	if c.staged != "9.9.9" {
		t.Fatal("the stage was dropped")
	}
	if got := updates.CurrentStagedChip(); got.Version != "9.9.9" || got.At != "03:00" {
		t.Fatalf("chip = %+v", got)
	}
	// Skipping again skips the one after, not the same window twice.
	rec = skipWindow(mux, nil)
	got, _, _ := dp.Settings.Get(ctx, keyAutoUpdateLastAttempt)
	if rec.Code != http.StatusNoContent || got == slot1 || got == "" {
		t.Fatalf("second skip: %d last=%q first=%q", rec.Code, got, slot1)
	}
}

func TestSkipWindow_RefusedWhenAutomaticUpdatesAreOff(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	mux := updateHarness(t, dp)
	_ = dp.Settings.Set(context.Background(), keyAutoUpdateEnabled, "false")
	if rec := skipWindow(mux, nil); rec.Code != http.StatusConflict {
		t.Fatalf("status = %d", rec.Code)
	}
	if got, _, _ := dp.Settings.Get(context.Background(), keyAutoUpdateLastAttempt); got != "" {
		t.Fatalf("wrote %q", got)
	}
}

func TestSkipWindow_ManagerOnly(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	mux := updateHarness(t, dp)
	t.Setenv("UT_AUTH", "on")
	if rec := skipWindow(mux, &auth.User{ID: "u1", Role: "cashier"}); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier: %d", rec.Code)
	}
	if rec := skipWindow(mux, &auth.User{ID: "u2", Role: "manager"}); rec.Code != http.StatusNoContent {
		t.Fatalf("manager: %d", rec.Code)
	}
}
