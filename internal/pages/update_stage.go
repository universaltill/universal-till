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
	"github.com/universaltill/universal-till/internal/updates"
)

// Test seams, as for autoUpdate* in update_api.go.
var (
	autoUpdateStageSupported = selfupdate.StageSupported
	autoUpdateStage          = selfupdate.Stage
	autoUpdateStagedVersion  = func() string { v, _ := selfupdate.StagedVersion(); return v }
	autoUpdateInstallStaged  = selfupdate.InstallStagedWhenIdle
	autoUpdateDiscardStaged  = selfupdate.DiscardStaged
	autoUpdateTryCheck       = updates.TryCheckNow
	stageSince               = time.Since
)

// A failed download is retried after 15 minutes, doubling up to 6 hours.
const (
	stageRetryFirst = 15 * time.Minute
	stageRetryMax   = 6 * time.Hour
	// A download the window had to wait for may still install this long
	// after the window last saw it running.
	stageLateGrace = time.Hour
)

type stageState struct {
	mu      sync.Mutex
	running bool
	nextTry time.Time
	delay   time.Duration
	wg      *sync.WaitGroup // the scheduler's shutdown drain; nil in tests

	satisfied   string // the cached Latest the last successful download answered
	supported   bool   // cached support probes: they write temp files
	supportedAt time.Time
	lateSlot    string // the window's date while it waits for a download
	lateUntil   time.Time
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
	if !enabled || !st.Available || st.Latest == "" || autoUpdateBuildVersion() == "dev" {
		return s.isRunning()
	}
	staged := autoUpdateStagedVersion()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return true
	}
	// The release found may differ from the cached Latest (checked daily):
	// do not ask again until the cached status changes.
	if staged != "" && (staged == st.Latest || s.satisfied == st.Latest) {
		return false
	}
	if now.Before(s.nextTry) || !s.canStage(now) {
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
		began := time.Now()
		defer func() { s.finish(err, now.Add(stageSince(began)), st.Latest) }()
		_, err = autoUpdateStage(ctx)
	}()
	return true
}

// canStage probes the install at most once per autoUpdateUnwritableTTL.
// The caller holds s.mu.
func (s *stageState) canStage(now time.Time) bool {
	if s.supportedAt.IsZero() || now.Sub(s.supportedAt) >= autoUpdateUnwritableTTL || now.Before(s.supportedAt) {
		s.supported, s.supportedAt = autoUpdateSupported() && autoUpdateStageSupported(), now
	}
	return s.supported
}

// waitForDownload notes that the window of slot found a download running.
func (s *stageState) waitForDownload(slot string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lateSlot, s.lateUntil = slot, now.Add(stageLateGrace)
}

// late is the window date still owed an install, if any.
func (s *stageState) late(now time.Time) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lateSlot, s.lateSlot != "" && now.Before(s.lateUntil)
}

func (s *stageState) clearLate() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lateSlot, s.lateUntil = "", time.Time{}
}

// installStagedRelease is the window's step when a release is on disk.
func installStagedRelease(ctx context.Context, staged string, idle func() bool) {
	log := logging.L()
	install := func() {
		if err := autoUpdateInstallStaged(ctx, idle); err != nil {
			log.Errorf("auto-update: %v", err)
		}
	}
	apply := func() error {
		err := autoUpdateApply(ctx, idle)
		if err != nil {
			log.Errorf("auto-update: %v", err)
		}
		return err
	}
	st, answered := autoUpdateTryCheck(ctx)
	switch {
	case !answered || st.Latest == staged: // offline installs what is on disk
		install()
		// The stage failed verification and was removed: download afresh.
		if answered && st.Available && autoUpdateStagedVersion() == "" {
			_ = apply()
		}
	case st.Available && updates.Newer(st.Latest, staged):
		if apply() != nil {
			install() // still an upgrade
		}
	default: // withdrawn
		autoUpdateDiscardStaged()
		if st.Available {
			_ = apply()
		}
	}
}

// finish records the outcome. A download cancelled or refused because an
// install took over is not a failure.
func (s *stageState) finish(err error, ended time.Time, latest string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running = false
	if err == nil {
		s.satisfied = latest
	}
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, selfupdate.ErrApplyInProgress) {
		s.delay, s.nextTry = 0, time.Time{}
		return
	}
	s.delay = min(max(s.delay*2, stageRetryFirst), stageRetryMax)
	s.nextTry = ended.Add(s.delay)
	logging.L().Warnf("auto-update: download failed, next try in %s: %v", s.delay, err)
}
