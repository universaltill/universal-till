package pages

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/updates"
)

type stageCalls struct {
	stage   chan struct{}
	install int
	discard int
	staged  string
}

func stubStageSeams(t *testing.T, stageErr error) *stageCalls {
	t.Helper()
	oSup, oStage, oVer, oInstall, oDiscard := autoUpdateStageSupported, autoUpdateStage,
		autoUpdateStagedVersion, autoUpdateInstallStaged, autoUpdateDiscardStaged
	reset := func() {
		updateStage.mu.Lock()
		updateStage.running, updateStage.nextTry, updateStage.delay = false, time.Time{}, 0
		updateStage.mu.Unlock()
	}
	reset()
	t.Cleanup(func() {
		autoUpdateStageSupported, autoUpdateStage, autoUpdateStagedVersion, autoUpdateInstallStaged, autoUpdateDiscardStaged =
			oSup, oStage, oVer, oInstall, oDiscard
		reset()
	})
	c := &stageCalls{stage: make(chan struct{}, 8)}
	autoUpdateStageSupported = func() bool { return true }
	autoUpdateStage = func(context.Context) (string, error) {
		c.stage <- struct{}{}
		return "", stageErr
	}
	autoUpdateStagedVersion = func() string { return c.staged }
	autoUpdateInstallStaged = func(context.Context, func() bool) error { c.install++; return nil }
	autoUpdateDiscardStaged = func() { c.discard++; c.staged = "" }
	return c
}

func (c *stageCalls) stages(t *testing.T) int {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for updateStage.isRunning() {
		if time.Now().After(deadline) {
			t.Fatal("stage never finished")
		}
		time.Sleep(time.Millisecond)
	}
	return len(c.stage)
}

var newer = updates.Status{Available: true, Latest: "0.2.61"}

// noon is well outside the default window.
func noon() time.Time { return tickTime(12, 0) }

func tickTime(h, m int) time.Time {
	n := time.Now()
	return time.Date(n.Year(), n.Month(), n.Day(), h, m, 0, 0, time.UTC)
}

func TestStage_DownloadsOutsideTheWindowEvenMidSale(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	applies := stubAutoUpdateSeams(t, newer, newer, true, nil)
	c := stubStageSeams(t, nil)
	dp.Engine.AddLineWithModifiers(pos.BasketLine{SKU: "sku-1", Name: "Coffee", Qty: 1, PriceCents: 250}, 1, nil)
	autoUpdateTick(t.Context(), dp, noon())
	if c.stages(t) != 1 || c.install != 0 || *applies != 0 {
		t.Fatalf("stage=%d install=%d apply=%d", c.stages(t), c.install, *applies)
	}
}

func TestStage_NotWhenAutoUpdateIsOffOrAlreadyStaged(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	stubAutoUpdateSeams(t, newer, newer, true, nil)
	c := stubStageSeams(t, nil)
	_ = dp.Settings.Set(t.Context(), keyAutoUpdateEnabled, "false")
	autoUpdateTick(t.Context(), dp, noon())
	_ = dp.Settings.Set(t.Context(), keyAutoUpdateEnabled, "true")
	c.staged = newer.Latest
	autoUpdateTick(t.Context(), dp, noon())
	if n := c.stages(t); n != 0 {
		t.Fatalf("staged %d times", n)
	}
}

func TestStage_FailureBacksOff(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	stubAutoUpdateSeams(t, newer, newer, true, nil)
	c := stubStageSeams(t, errors.New("offline"))
	for _, step := range []struct {
		after time.Duration
		want  int
	}{{0, 1}, {time.Minute, 1}, {stageRetryFirst, 2}, {stageRetryFirst * 2, 2}, {stageRetryFirst * 3, 3}} {
		autoUpdateTick(t.Context(), dp, noon().Add(step.after))
		if n := c.stages(t); n != step.want {
			t.Fatalf("after %s: %d downloads, want %d", step.after, n, step.want)
		}
	}
}

func TestStage_WindowInstallsTheStagedRelease(t *testing.T) {
	for name, check := range map[string]updates.Status{"online": newer, "offline": {}} {
		t.Run(name, func(t *testing.T) {
			dp := newAutoUpdateTestDeps(t)
			// Offline after a restart the cached status is empty.
			applies := stubAutoUpdateSeams(t, check, check, true, nil)
			c := stubStageSeams(t, nil)
			c.staged = newer.Latest
			autoUpdateTick(t.Context(), dp, tickTime(3, 0))
			autoUpdateTick(t.Context(), dp, tickTime(3, 1))
			if c.install != 1 || *applies != 0 {
				t.Fatalf("install=%d apply=%d, want 1 and 0", c.install, *applies)
			}
		})
	}
}

func TestStage_WindowNeverInstallsMidSale(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	stubAutoUpdateSeams(t, newer, newer, true, nil)
	c := stubStageSeams(t, nil)
	c.staged = newer.Latest
	dp.Engine.AddLineWithModifiers(pos.BasketLine{SKU: "sku-1", Name: "Coffee", Qty: 1, PriceCents: 250}, 1, nil)
	autoUpdateTick(t.Context(), dp, tickTime(3, 0))
	if c.install != 0 {
		t.Fatal("installed during a sale")
	}
}

// A stage that is no longer the latest release (superseded or withdrawn) is
// dropped, not installed.
func TestStage_WindowDropsASupersededStage(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	applies := stubAutoUpdateSeams(t, updates.Status{}, newer, true, nil)
	c := stubStageSeams(t, nil)
	c.staged = "0.2.62"
	autoUpdateTick(t.Context(), dp, tickTime(3, 0))
	if c.install != 0 || c.discard != 1 || *applies != 1 {
		t.Fatalf("install=%d discard=%d apply=%d", c.install, c.discard, *applies)
	}
}

// While the download runs, the window's one attempt is not spent.
func TestStage_WindowWaitsForARunningDownload(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	applies := stubAutoUpdateSeams(t, newer, newer, true, nil)
	c := stubStageSeams(t, nil)
	release := make(chan struct{})
	autoUpdateStage = func(context.Context) (string, error) {
		<-release
		c.staged = newer.Latest
		return c.staged, nil
	}
	autoUpdateTick(t.Context(), dp, tickTime(3, 0))
	if *applies != 0 || c.install != 0 {
		t.Fatalf("apply=%d install=%d during the download", *applies, c.install)
	}
	close(release)
	c.stages(t)
	autoUpdateTick(t.Context(), dp, tickTime(3, 1))
	if c.install != 1 || *applies != 0 {
		t.Fatalf("install=%d apply=%d after the download", c.install, *applies)
	}
}
