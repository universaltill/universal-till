package pages

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/selfupdate"
)

// stubFollowStage records the exact versions an additional till stages.
func stubFollowStage(t *testing.T, c *stageCalls, err error) *[]string {
	t.Helper()
	orig := autoUpdateStageVersion
	t.Cleanup(func() { autoUpdateStageVersion = orig })
	var got []string
	autoUpdateStageVersion = func(_ context.Context, v string) (string, error) {
		got = append(got, v)
		if err == nil {
			c.staged = v
		}
		return v, err
	}
	return &got
}

func waitStageDone(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for updateStage.isRunning() {
		if time.Now().After(deadline) {
			t.Fatal("stage never finished")
		}
		time.Sleep(time.Millisecond)
	}
}

// The download starts at once, inside the jitter wait and during a sale; the
// install waits for the jitter and then uses the staged copy, no download.
func TestFollowStage_DownloadsEarlyAndInstallsTheStagedCopy(t *testing.T) {
	dp := newFollowReplicaDeps(t, "1.4.0")
	applied := stubFollowSeams(t, "1.3.0", true, nil)
	c := stubStageSeams(t, nil)
	staged := stubFollowStage(t, c, nil)
	pinFollowJitter(t, 90*time.Second)
	dp.Engine.AddLineWithModifiers(pos.BasketLine{SKU: "sku-1", Name: "Coffee", Qty: 1, PriceCents: 250}, 1, nil)

	autoUpdateTick(t.Context(), dp, tickNow)
	waitStageDone(t)
	if len(*staged) != 1 || (*staged)[0] != "1.4.0" {
		t.Fatalf("staged %v, want exactly 1.4.0 at the first tick", *staged)
	}
	if len(*applied) != 0 || c.install != 0 {
		t.Fatalf("installed (apply %v, staged %d) before the jitter and with a sale open", *applied, c.install)
	}

	dp.Engine.Reset()
	autoUpdateTick(t.Context(), dp, tickNow.Add(90*time.Second))
	if c.install != 1 {
		t.Fatalf("staged installs = %d, want 1", c.install)
	}
	if len(*applied) != 0 {
		t.Fatalf("downloaded %v although the copy was staged", *applied)
	}
	if len(*staged) != 1 {
		t.Fatalf("staged again: %v", *staged)
	}
}

// A copy staged for another version is not the main till's: download it.
func TestFollowStage_WrongStagedVersionIsNotInstalled(t *testing.T) {
	dp := newFollowReplicaDeps(t, "1.4.0")
	applied := stubFollowSeams(t, "1.3.0", true, nil)
	c := stubStageSeams(t, nil)
	c.staged = "1.5.0"
	stubFollowStage(t, c, errors.New("offline"))

	autoUpdateTick(t.Context(), dp, tickNow)
	waitStageDone(t)
	if c.install != 0 {
		t.Fatal("installed a staged release that is not the main till's version")
	}
	if len(*applied) != 1 || (*applied)[0] != "1.4.0" {
		t.Fatalf("applied %v, want the ordinary ApplyVersion(1.4.0)", *applied)
	}
}

// A staged copy that fails its checks is removed: fetch the release afresh.
func TestFollowInstall_BadStageFallsBackToADownload(t *testing.T) {
	stubFollowSeams(t, "1.3.0", true, nil)
	var applied []string
	autoUpdateApplyVersion = func(_ context.Context, v string, _ func() bool) error { applied = append(applied, v); return nil }
	staged := "1.4.0"
	oV, oI := autoUpdateStagedVersion, autoUpdateInstallStaged
	t.Cleanup(func() { autoUpdateStagedVersion, autoUpdateInstallStaged = oV, oI })
	autoUpdateStagedVersion = func() string { return staged }
	autoUpdateInstallStaged = func(context.Context, func() bool) error { staged = ""; return errors.New("checksum mismatch") }

	if err := followInstall(t.Context(), "1.4.0", nil); err != nil {
		t.Fatal(err)
	}
	if len(applied) != 1 || applied[0] != "1.4.0" {
		t.Fatalf("applied %v, want a fresh ApplyVersion(1.4.0)", applied)
	}
	// A busy installer is not a bad stage.
	staged, applied = "1.4.0", nil
	autoUpdateInstallStaged = func(context.Context, func() bool) error { return selfupdate.ErrApplyInProgress }
	if err := followInstall(t.Context(), "1.4.0", nil); !errors.Is(err, selfupdate.ErrApplyInProgress) || len(applied) != 0 {
		t.Fatalf("err %v, applied %v: want the busy error and no download", err, applied)
	}
}

func TestFollowStage_NotWhenOffNotBehindOrFailed(t *testing.T) {
	t.Run("main till switched updates off", func(t *testing.T) {
		dp := newFollowReplicaDeps(t, "1.4.0")
		_ = dp.Settings.Set(t.Context(), keyAutoUpdateEnabled, "false")
		stubFollowSeams(t, "1.3.0", true, nil)
		c := stubStageSeams(t, nil)
		staged := stubFollowStage(t, c, nil)
		autoUpdateTick(t.Context(), dp, tickNow)
		waitStageDone(t)
		if len(*staged) != 0 {
			t.Fatalf("staged %v with automatic updates off", *staged)
		}
	})
	t.Run("already on the main till's version", func(t *testing.T) {
		dp := newFollowReplicaDeps(t, "1.3.0")
		stubFollowSeams(t, "1.3.0", true, nil)
		c := stubStageSeams(t, nil)
		staged := stubFollowStage(t, c, nil)
		autoUpdateTick(t.Context(), dp, tickNow)
		waitStageDone(t)
		if len(*staged) != 0 {
			t.Fatalf("staged %v when not behind", *staged)
		}
	})
	t.Run("a failed download backs off", func(t *testing.T) {
		dp := newFollowReplicaDeps(t, "1.4.0")
		stubFollowSeams(t, "1.3.0", true, nil)
		c := stubStageSeams(t, nil)
		staged := stubFollowStage(t, c, errors.New("offline"))
		autoUpdateTick(t.Context(), dp, tickNow)
		waitStageDone(t)
		autoUpdateTick(t.Context(), dp, tickNow.Add(time.Minute))
		waitStageDone(t)
		if len(*staged) != 1 {
			t.Fatalf("staged %d times within the backoff, want 1", len(*staged))
		}
	})
}
