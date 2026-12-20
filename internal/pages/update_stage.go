package pages

// Download early, install in the window (ut-docs#8493). The scheduler tick
// starts a background download as soon as a newer release is known; the
// window then installs what is already on disk. Android and additional tills
// keep their own paths.

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/selfupdate"
)

// Test seams, as for autoUpdate* in update_api.go.
var (
	autoUpdateStageSupported = selfupdate.StageSupported
	autoUpdateStage          = selfupdate.Stage
	autoUpdateStagedVersion  = func() string { v, _ := selfupdate.StagedVersion(); return v }
	autoUpdateInstallStaged  = selfupdate.InstallStagedWhenIdle
	autoUpdateDiscardStaged  = selfupdate.DiscardStaged
)

// A failed download is retried after 15 minutes, doubling up to 6 hours.
const (
	stageRetryFirst = 15 * time.Minute
	stageRetryMax   = 6 * time.Hour
)

type stageState struct {
	mu      sync.Mutex
	running bool
	nextTry time.Time
	delay   time.Duration
	wg      *sync.WaitGroup // the scheduler's shutdown drain; nil in tests
}

var updateStage stageState

func (s *stageState) isRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running
}

// autoUpdateStageTick starts a background download when one is wanted, and
// reports whether one is running.
func autoUpdateStageTick(ctx context.Context, enabled bool, now time.Time) bool {
	s := &updateStage
	st := autoUpdateCurrent()
	if !enabled || !st.Available || st.Latest == "" || autoUpdateBuildVersion() == "dev" ||
		!autoUpdateSupported() || !autoUpdateStageSupported() || autoUpdateStagedVersion() == st.Latest {
		return s.isRunning()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return true
	}
	if now.Before(s.nextTry) {
		return false
	}
	s.running = true
	wg := s.wg
	if wg != nil {
		wg.Add(1)
	}
	go func() {
		defer logging.RecoverAndLog("pages.autoUpdateStage")
		if wg != nil {
			defer wg.Done()
		}
		var err error = errors.New("download ended unexpectedly")
		defer func() { s.finish(err, now) }()
		_, err = autoUpdateStage(ctx)
	}()
	return true
}

// finish records the outcome. A download cancelled or refused because an
// install took over is not a failure.
func (s *stageState) finish(err error, started time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running = false
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, selfupdate.ErrApplyInProgress) {
		s.delay, s.nextTry = 0, time.Time{}
		return
	}
	s.delay = min(max(s.delay*2, stageRetryFirst), stageRetryMax)
	s.nextTry = started.Add(s.delay)
	logging.L().Warnf("auto-update: download failed, next try in %s: %v", s.delay, err)
}
