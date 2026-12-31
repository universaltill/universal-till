package pages

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#9045: finishing set-up wakes the update scheduler once, so an online
// till gets its language pack within about a minute.

func drainPluginUpdateNudge() {
	for {
		select {
		case <-pluginUpdateNudge:
		default:
			return
		}
	}
}

// startNudgeScheduler runs the scheduler with tick in place of the real pass.
func startNudgeScheduler(t *testing.T, delay time.Duration, tick func()) {
	t.Helper()
	origDelay, origInterval, origTick := pluginUpdateCheckInitialDelay, pluginUpdateCheckInterval, pluginUpdateTickFn
	pluginUpdateCheckInitialDelay, pluginUpdateCheckInterval = delay, time.Hour
	pluginUpdateTickFn = func(context.Context, *common.Deps) { tick() }
	drainPluginUpdateNudge()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	StartPluginUpdateScheduler(ctx, &common.Deps{}, &wg)
	t.Cleanup(func() {
		cancel()
		wg.Wait()
		pluginUpdateCheckInitialDelay, pluginUpdateCheckInterval, pluginUpdateTickFn = origDelay, origInterval, origTick
		drainPluginUpdateNudge()
	})
}

func wantTick(t *testing.T, ticks <-chan struct{}, when string) {
	t.Helper()
	select {
	case <-ticks:
	case <-time.After(2 * time.Second):
		t.Fatalf("no tick %s", when)
	}
}

func TestPluginUpdateNudge_DuringAndAfterTheInitialDelay(t *testing.T) {
	t.Run("during", func(t *testing.T) {
		ticks := make(chan struct{}, 8)
		startNudgeScheduler(t, time.Hour, func() { ticks <- struct{}{} })
		nudgePluginUpdate()
		wantTick(t, ticks, "for a nudge during the initial delay")
		select {
		case <-ticks:
			t.Fatal("one nudge gave two ticks")
		case <-time.After(100 * time.Millisecond):
		}
	})
	t.Run("after", func(t *testing.T) {
		ticks := make(chan struct{}, 8)
		startNudgeScheduler(t, time.Millisecond, func() { ticks <- struct{}{} })
		wantTick(t, ticks, "after the initial delay")
		nudgePluginUpdate()
		wantTick(t, ticks, "for a nudge after the initial delay")
	})
}

func TestPluginUpdateNudge_NeverBlocks(t *testing.T) {
	drainPluginUpdateNudge()
	t.Cleanup(drainPluginUpdateNudge)
	nudgePluginUpdate()
	nudgePluginUpdate() // no scheduler is reading
}

func TestFinishingSetupNudgesThePluginUpdate(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	release := make(chan struct{})
	ticks := make(chan struct{}, 8)
	startNudgeScheduler(t, time.Hour, func() { ticks <- struct{}{}; <-release })
	t.Cleanup(func() { close(release) }) // before the scheduler's cleanup waits for it

	done := make(chan int, 1)
	go func() { done <- postForm(mux, "/api/setup", wizardForm7717(nil), nil).Code }()
	select {
	case code := <-done:
		if code != http.StatusSeeOther {
			t.Fatalf("finish = %d", code)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the wizard waited for the update tick")
	}
	wantTick(t, ticks, "after finishing set-up")
}

func TestRefusedSetupDoesNotNudge(t *testing.T) {
	mux, _, _ := newFullAuthDeps(t)
	drainPluginUpdateNudge()
	t.Cleanup(drainPluginUpdateNudge)
	postForm(mux, "/api/setup", wizardForm7717(map[string][]string{"pin_confirm": {"1111"}}), nil)
	if len(pluginUpdateNudge) != 0 {
		t.Fatal("a refused set-up nudged the update scheduler")
	}
}

// A failed cloud pairing must not try plugins: it would register a store the
// owner's re-pair then orphans.
func TestFailedCloudPairingDoesNotNudge(t *testing.T) {
	for _, fail := range []bool{false, true} {
		mux, _, _, nonce := cloudWizard(t)
		prev := commitCloudPairing
		if fail {
			commitCloudPairing = func(context.Context, *common.Deps, *enroll.FirstTillPairing) error {
				return enroll.ErrAttemptBusy
			}
		}
		t.Cleanup(func() { commitCloudPairing = prev })
		doCloudPair(mux, nonce, nil)
		drainPluginUpdateNudge()
		if rec := finalCloudPost(mux, nonce, nil); rec.Code != http.StatusSeeOther {
			t.Fatalf("finish = %d: %s", rec.Code, rec.Body.String())
		}
		if got, want := len(pluginUpdateNudge), map[bool]int{false: 1, true: 0}[fail]; got != want {
			t.Errorf("pairing failed=%v: %d nudges, want %d", fail, got, want)
		}
		drainPluginUpdateNudge()
	}
}

// A till already known to be offline is not nudged: the pass could only fail,
// and its catalogue look-up is a network attempt.
func TestOfflineSetupDoesNotNudge(t *testing.T) {
	mux, _, d := newFullAuthDeps(t)
	d.NetReach = unreachableMonitor(t)
	drainPluginUpdateNudge()
	t.Cleanup(drainPluginUpdateNudge)
	if rec := postForm(mux, "/api/setup", wizardForm7717(nil), nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("finish = %d: %s", rec.Code, rec.Body.String())
	}
	if len(pluginUpdateNudge) != 0 {
		t.Fatal("an offline set-up nudged the update scheduler")
	}
}
