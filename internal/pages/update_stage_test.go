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
	offline bool
}

func stubStageSeams(t *testing.T, stageErr error) *stageCalls {
	t.Helper()
	oSup, oStage, oVer, oInstall, oDiscard := autoUpdateStageSupported, autoUpdateStage,
		autoUpdateStagedVersion, autoUpdateInstallStaged, autoUpdateDiscardStaged
	oCheck, oSince := autoUpdateTryCheck, stageSince
	reset := func() {
		updateStage.mu.Lock()
		s := &updateStage
		s.running, s.nextTry, s.delay, s.satisfied = false, time.Time{}, 0, ""
		s.supportedAt = time.Time{}
		updateStage.mu.Unlock()
	}
	reset()
	t.Cleanup(func() {
		autoUpdateStageSupported, autoUpdateStage, autoUpdateStagedVersion, autoUpdateInstallStaged, autoUpdateDiscardStaged =
			oSup, oStage, oVer, oInstall, oDiscard
		autoUpdateTryCheck, stageSince = oCheck, oSince
		reset()
	})
	c := &stageCalls{stage: make(chan struct{}, 8)}
	autoUpdateStageSupported = func() bool { return true }
	autoUpdateStage = func(context.Context) (string, error) {
		c.stage <- struct{}{}
		return "", stageErr
	}
	autoUpdateStagedVersion = func() string { return c.staged }
	autoUpdateInstallStaged = func(context.Context, func() bool) error { c.install++; c.staged = ""; return nil }
	oPending := autoUpdatePendingRestart
	t.Cleanup(func() { autoUpdatePendingRestart = oPending })
	autoUpdatePendingRestart = func() string { return "" }
	autoUpdateDiscardStaged = func() { c.discard++; c.staged = "" }
	// Like the real one, a failed check answers with the cached status.
	autoUpdateTryCheck = func(ctx context.Context) (updates.Status, bool) {
		if c.offline {
			return autoUpdateCurrent(), false
		}
		return autoUpdateCheckNow(ctx), true
	}
	stageSince = func(time.Time) time.Duration { return 0 }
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
			c.offline = name == "offline"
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

// The cached status is up to a day old: a download that found a newer release
// than it names must not be repeated on every tick.
func TestStage_NoRepeatWhenTheReleaseFoundDiffersFromTheCache(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	stubAutoUpdateSeams(t, newer, newer, true, nil)
	c := stubStageSeams(t, nil)
	calls := make(chan struct{}, 8)
	autoUpdateStage = func(context.Context) (string, error) {
		calls <- struct{}{}
		c.staged = "0.2.62"
		return c.staged, nil
	}
	for i := range 3 {
		autoUpdateTick(t.Context(), dp, noon().Add(time.Duration(i)*time.Minute))
		c.stages(t)
	}
	if len(calls) != 1 {
		t.Fatalf("%d downloads, want 1", len(calls))
	}
}

// Offline, a cached status that disagrees with the stage proves nothing.
func TestStage_OfflineKeepsAStageTheCacheDisagreesWith(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	applies := stubAutoUpdateSeams(t, newer, newer, true, nil)
	c := stubStageSeams(t, errors.New("offline"))
	c.staged, c.offline = "0.2.62", true
	autoUpdateTick(t.Context(), dp, tickTime(3, 0))
	c.stages(t)
	autoUpdateTick(t.Context(), dp, tickTime(3, 1))
	if c.install != 1 || c.discard != 0 || *applies != 0 {
		t.Fatalf("install=%d discard=%d apply=%d", c.install, c.discard, *applies)
	}
}

func TestStage_NewerReleaseThatCannotBeFetchedInstallsTheStage(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	latest := updates.Status{Available: true, Latest: "0.2.63"}
	applies := stubAutoUpdateSeams(t, latest, latest, true, errors.New("download failed"))
	c := stubStageSeams(t, errors.New("download failed"))
	c.staged = newer.Latest
	autoUpdateTick(t.Context(), dp, tickTime(3, 0))
	c.stages(t)
	autoUpdateTick(t.Context(), dp, tickTime(3, 1))
	if *applies != 1 || c.install != 1 || c.discard != 0 {
		t.Fatalf("apply=%d install=%d discard=%d", *applies, c.install, c.discard)
	}
}

// A download that outlasts the window must not restart the till later in the
// day: the next window installs it, without downloading again.
func TestStage_DownloadFinishingAfterTheWindowWaitsForTheNextOne(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	applies := stubAutoUpdateSeams(t, newer, newer, true, nil)
	c := stubStageSeams(t, nil)
	release := make(chan struct{})
	downloads := 0
	autoUpdateStage = func(context.Context) (string, error) {
		downloads++
		<-release
		c.staged = newer.Latest
		return c.staged, nil
	}
	autoUpdateTick(t.Context(), dp, tickTime(3, 10))
	autoUpdateTick(t.Context(), dp, tickTime(3, 29))
	close(release)
	c.stages(t)
	autoUpdateTick(t.Context(), dp, tickTime(3, 31))
	autoUpdateTick(t.Context(), dp, tickTime(9, 0))
	if c.install != 0 {
		t.Fatal("installed outside the window")
	}
	autoUpdateTick(t.Context(), dp, tickTime(3, 0).Add(24*time.Hour))
	if c.install != 1 || *applies != 0 || downloads != 1 {
		t.Fatalf("install=%d apply=%d downloads=%d", c.install, *applies, downloads)
	}
}

func TestStage_DamagedStageIsDownloadedAfresh(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	applies := stubAutoUpdateSeams(t, newer, newer, true, nil)
	c := stubStageSeams(t, nil)
	c.staged = newer.Latest
	autoUpdateInstallStaged = func(context.Context, func() bool) error {
		c.staged = ""
		return errors.New("failed verification")
	}
	autoUpdateTick(t.Context(), dp, tickTime(3, 0))
	if *applies != 1 {
		t.Fatalf("apply=%d, want 1", *applies)
	}
}

func TestStage_SupportIsNotProbedOnEveryTick(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	stubAutoUpdateSeams(t, newer, newer, true, nil)
	c := stubStageSeams(t, nil)
	probes := 0
	autoUpdateStageSupported = func() bool { probes++; return false }
	for i := range 5 {
		autoUpdateTick(t.Context(), dp, noon().Add(time.Duration(i)*30*time.Second))
	}
	c.stages(t)
	if probes != 1 {
		t.Fatalf("%d probes, want 1", probes)
	}
}

func TestStage_BackoffCountsFromTheEndOfTheAttempt(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	stubAutoUpdateSeams(t, newer, newer, true, nil)
	c := stubStageSeams(t, errors.New("cut"))
	stageSince = func(time.Time) time.Duration { return 20 * time.Minute }
	autoUpdateTick(t.Context(), dp, noon())
	c.stages(t)
	autoUpdateTick(t.Context(), dp, noon().Add(21*time.Minute))
	if n := c.stages(t); n != 1 {
		t.Fatalf("%d downloads right after the failure, want 1", n)
	}
}

// Stopping the service during the newer release's download must not swap the
// staged one in on the way out.
func TestStage_ShutdownDoesNotFallBackToTheStage(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	latest := updates.Status{Available: true, Latest: "0.2.63"}
	stubAutoUpdateSeams(t, latest, latest, true, nil)
	c := stubStageSeams(t, errors.New("offline"))
	c.staged = newer.Latest
	ctx, cancel := context.WithCancel(t.Context())
	autoUpdateApply = func(context.Context, func() bool) error {
		cancel()
		return context.Canceled
	}
	autoUpdateTick(ctx, dp, tickTime(3, 0))
	c.stages(t)
	autoUpdateTick(ctx, dp, tickTime(3, 1))
	if ctx.Err() == nil || c.install != 0 {
		t.Fatal("installed during shutdown")
	}
}

func TestStage_NoDownloadWhileARestartIsPending(t *testing.T) {
	dp := newAutoUpdateTestDeps(t)
	stubAutoUpdateSeams(t, newer, newer, true, nil)
	c := stubStageSeams(t, nil)
	autoUpdatePendingRestart = func() string { return newer.Latest }
	autoUpdateTick(t.Context(), dp, noon())
	if n := c.stages(t); n != 0 {
		t.Fatalf("downloaded %d times with that release already installed", n)
	}
}
