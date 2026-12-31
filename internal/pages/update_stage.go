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
	autoUpdateStageVersion   = selfupdate.StageVersion
	autoUpdateStagedVersion  = func() string { v, _ := selfupdate.StagedVersion(); return v }
	autoUpdateInstallStaged  = selfupdate.InstallStagedWhenIdle
	autoUpdateDiscardStaged  = selfupdate.DiscardStaged
	autoUpdateTryCheck       = updates.TryCheckNow
	stageSince               = time.Since
	autoUpdatePendingRestart = func() string {
		if s := selfupdate.CurrentStatus(); s.RestartPending {
			return s.Installed
		}
		return ""
	}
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

	satisfied   string // the cached Latest the last successful download answered
	supported   bool   // cached support probes: they write temp files
	supportedAt time.Time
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
	// Installed already, only the restart is still to come.
	if autoUpdatePendingRestart() == st.Latest {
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
	s.launch(ctx, now, st.Latest, autoUpdateStage)
	return true
}

// launch starts the background download. The caller holds s.mu and has
// checked that none is running.
func (s *stageState) launch(ctx context.Context, now time.Time, latest string, run func(context.Context) (string, error)) {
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
		defer func() { s.finish(err, now.Add(stageSince(began)), latest) }()
		updateStop.otherBegins()
		_, err = run(ctx)
	}()
}

// canStage probes the install at most once per autoUpdateUnwritableTTL.
// The caller holds s.mu.
func (s *stageState) canStage(now time.Time) bool {
	if s.supportedAt.IsZero() || now.Sub(s.supportedAt) >= autoUpdateUnwritableTTL || now.Before(s.supportedAt) {
		s.supported, s.supportedAt = autoUpdateSupported() && autoUpdateStageSupported(), now
	}
	return s.supported
}

// installStagedRelease is the window's step when a release is on disk.
func installStagedRelease(ctx context.Context, staged string, idle func() bool) {
	log := logging.L()
	install := func() error {
		err := autoUpdateInstallStaged(ctx, idle)
		if err != nil {
			log.Errorf("auto-update: %v", err)
		}
		return err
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
		// A failed install that also removed the stage means the files were
		// bad: download afresh. Success removes the stage too.
		if install() != nil && ctx.Err() == nil && answered && st.Available && autoUpdateStagedVersion() == "" {
			_ = apply()
		}
	case st.Available && updates.Newer(st.Latest, staged):
		if apply() != nil && ctx.Err() == nil {
			_ = install() // still an upgrade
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

// autoUpdateNextWindow is the first update window that has not ended and was
// not skipped: its start (the zero time while now is inside it) and its
// slot date, the value update.auto_last_attempt holds once it is spent or
// skipped. "" when the time is not set (ut-docs#8493).
func autoUpdateNextWindow(now time.Time, hhmm string, offset time.Duration, lastAttempt string) (start time.Time, slotDate string) {
	sched, err := time.Parse("15:04", hhmm)
	if err != nil {
		return time.Time{}, ""
	}
	startMin := (sched.Hour()*60 + sched.Minute() + int(offset/time.Minute)) % (24 * 60)
	for i := -1; i <= 2; i++ {
		day := now.AddDate(0, 0, i)
		s := time.Date(day.Year(), day.Month(), day.Day(), startMin/60, startMin%60, 0, 0, now.Location())
		if !s.Add(autoUpdateWindow).After(now) || s.Format("2006-01-02") == lastAttempt {
			continue
		}
		if s.After(now) {
			return s, s.Format("2006-01-02")
		}
		return time.Time{}, s.Format("2006-01-02")
	}
	return time.Time{}, ""
}

// publishStagedChip tells the status bar about a downloaded update and when
// it installs. Nothing staged, or automatic updates off, clears it.
func publishStagedChip(enabled bool, hhmm string, offset time.Duration, lastAttempt string, now time.Time) {
	staged := ""
	if enabled {
		staged = autoUpdateStagedVersion()
	}
	if staged == "" {
		updates.SetStagedChip(updates.StagedChip{})
		return
	}
	start, slot := autoUpdateNextWindow(now, hhmm, offset, lastAttempt)
	if slot == "" {
		updates.SetStagedChip(updates.StagedChip{})
		return
	}
	at, later := "", false
	if !start.IsZero() {
		at = start.Format("15:04")
		later = start.Format("2006-01-02") != now.Format("2006-01-02")
	}
	updates.SetStagedChip(updates.StagedChip{Version: staged, At: at, Tomorrow: later})
}

// followStageTick is the additional till's early download (ut-docs#8493
// slice 5): as soon as the main till runs a newer release, this till stages
// exactly that version, whatever the follow policy, the jitter wait, the
// nightly slot or an open sale say about when to install. Only the install
// waits (followTick). A failure is retried with the same backoff as the main
// till's download and is not recorded as a failed follow: the install step
// still downloads by itself.
func followStageTick(ctx context.Context, in followInputs, now time.Time) {
	target := normVersion(in.Target)
	if !followBehind(in) || !in.ChecksOn || in.AutoEnabled == "false" || !in.Supported ||
		autoUpdateBuildVersion() == "dev" {
		return
	}
	if failed, noEffect := followSettled(in); failed || noEffect {
		return
	}
	if autoUpdatePendingRestart() == target {
		return
	}
	staged := autoUpdateStagedVersion()
	s := &updateStage
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running || staged == target || s.satisfied == target {
		return
	}
	if now.Before(s.nextTry) || !s.canStage(now) {
		return
	}
	s.launch(ctx, now, target, func(ctx context.Context) (string, error) {
		return autoUpdateStageVersion(ctx, target)
	})
}
