package pages

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/powerctl"
	"github.com/universaltill/universal-till/internal/selfupdate"
)

// "Update and close" on the Power panel, and a downloaded update installed
// by itself when the till is closed or turned off (ADR-0290, ut-docs#8701).
//
// The update path itself is untouched: this file only decides whether an
// update is ready for this till, leaves a one-shot note (powerctl) saying
// what the NEW version should do once it runs, and starts the same update
// the status chip's "Install now" starts. The device is therefore closed or
// switched off only after the new version has started.

// powerOffer is the update this till could install now ("" Version: none).
type powerOffer struct {
	Version string
	Staged  bool // downloaded and on disk: installing needs no network
	Auto    bool // automatic updates are on for this till
	Replica bool // an additional till: Version is its main till's version
}

// Test seams.
var (
	powerUpdateOfferFn  = powerUpdateOffer
	powerUpdateStartFn  = powerUpdateStart
	powerNoteDir        = paths.DataDir
	powerRunningVersion = func() string { return buildinfo.Version }
	// powerAfterStartDelay lets the new version finish starting (and its
	// page load) before it closes or turns the device off.
	powerAfterStartDelay = 4 * time.Second
	// powerUpdateHold is when an accepted update gives up (the note the new
	// version reads is honoured for powerctl.AfterUpdateMaxAge, a little
	// longer). The till sells until the file is ready (powerInstallIdle).
	powerUpdateHold = 12 * time.Minute
	powerUpdatePoll = 2 * time.Second
)

// powerUpdateRun is this process's one "update, then close" attempt.
var powerUpdateRun struct {
	sync.Mutex
	running    bool
	version    string
	then       powerctl.AfterAction
	failedFor  string // a version that failed here: closing never retries it in this run
	failedErr  error
	held       bool                      // the install set the "going down" flag
	stop       context.CancelCauseFunc   // ends an update that is not installing yet
	afterStart *powerctl.AfterUpdateNote // the note this (new) process is acting on
}

// powerUpdateOffer answers "is a newer version ready for THIS till". A store
// build, Android (the shell installs, with a manager's tap: ADR-0209), a dev
// build and an install that cannot replace itself are never offered one. An
// additional till is offered exactly its main till's version, never a newer
// one (ADR-0114 section 5), so it can never get ahead of its main till.
func powerUpdateOffer(ctx context.Context, d *common.Deps) powerOffer {
	if d == nil || d.Settings == nil || !buildinfo.CurrentChannel().InAppUpdateAllowed() ||
		selfupdate.InstallBridgeAvailable(autoUpdateGOOS) || autoUpdateBuildVersion() == "dev" || !updateApplySupported() {
		return powerOffer{}
	}
	if autoUpdatePendingRestart() != "" { // installed already, only a restart is missing
		return powerOffer{}
	}
	get := func(key string) string {
		v, _, _ := d.Settings.Get(ctx, key)
		return strings.TrimSpace(v)
	}
	staged := autoUpdateStagedVersion()
	if get("sync.primary_url") != "" {
		in := followInputsOf(ctx, d)
		if !followBehind(in) || !in.ChecksOn {
			return powerOffer{}
		}
		target := normVersion(in.Target)
		if staged != target && fileNotReady(target) {
			return powerOffer{}
		}
		return powerOffer{Version: target, Staged: staged == target, Auto: in.AutoEnabled != "false", Replica: true}
	}
	enabled, _ := autoUpdateSchedule(get)
	st := autoUpdateCurrent()
	latest := ""
	if st.Available {
		latest = normVersion(st.Latest)
	}
	// The copy on disk, unless a newer release than that one is known.
	if staged != "" && (latest == "" || latest == staged) {
		return powerOffer{Version: staged, Staged: true, Auto: enabled}
	}
	if latest != "" {
		return powerOffer{Version: latest, Auto: enabled}
	}
	return powerOffer{}
}

// powerThen is what follows the update on this device: the strongest of turn
// off, close, or nothing more than the update's own restart.
func powerThen() powerctl.AfterAction {
	switch {
	case powerSupported(powerOff):
		return powerctl.AfterOff
	case powerSupported(powerClose):
		return powerctl.AfterClose
	}
	return powerctl.AfterRestart
}

// Why an update that was not installing yet was stopped.
var (
	errPowerSaleStarted = errors.New("a sale was started")
	errPowerOtherAction = errors.New("the till was restarted or closed instead")
)

// powerUpdateStop ends the running update unless its files are being swapped.
func powerUpdateStop(why error) {
	u := &powerUpdateRun
	u.Lock()
	defer u.Unlock()
	if u.running && !u.held && u.stop != nil {
		u.stop(why)
	}
}

// powerInstallIdle is the idle rule of an update from this panel. The install
// asks it when its verified file is ready: only then does the till go down
// (no basket edits), so no internet or a slow line never stops a sale. Flag
// first, then the question: the same race closure as a restart.
func powerInstallIdle(ctx context.Context, d *common.Deps, done <-chan struct{}) func() bool {
	idle := autoUpdateIdle(d)
	return func() bool {
		u := &powerUpdateRun
		u.Lock()
		defer u.Unlock()
		if u.held {
			return idle()
		}
		if ctx.Err() != nil || !beginTillRestart() {
			return false
		}
		u.held = true // before the question: a panic in it still releases the flag
		if !idle() {
			u.held = false
			endTillRestart()
			return false
		}
		go func() {
			defer logging.RecoverAndLog("power.hold")
			powerHoldGoingDown(done)
		}()
		return true
	}
}

// powerInstallsOnClose reports whether Close app / Turn off the device
// install the offered update first, with no extra press: automatic updates
// on, the release already on disk, and no failed try at it in this run.
func powerInstallsOnClose(o powerOffer) bool {
	if o.Version == "" || !o.Staged || !o.Auto {
		return false
	}
	u := &powerUpdateRun
	u.Lock()
	defer u.Unlock()
	return u.failedFor != o.Version
}

// powerUpdateStart starts the update in the background and returns once it
// is under way (an error: it did not start). A main or standalone till
// installs the downloaded copy, else downloads and verifies now, exactly as
// "Install now" does. An additional till asks its own follow rule for one
// more attempt at its main till's version, as the main till's "Update now"
// does: the scheduler stays the only place a replica installs from.
func powerUpdateStart(_ context.Context, d *common.Deps, o powerOffer) error {
	limit, cancel := context.WithTimeout(updateApplyBgCtx, powerUpdateHold)
	ctx, stop := context.WithCancelCause(limit)
	u := &powerUpdateRun
	u.Lock()
	u.stop = stop
	u.Unlock()
	if o.Replica {
		followForced.set(o.Version)
		select {
		case followKick <- struct{}{}:
		default:
		}
		go func() {
			defer logging.RecoverAndLog("power.follow")
			defer cancel()
			ended := false
			defer func() { powerFailUnlessEnded(o.Version, ended) }()
			powerWatchFollow(ctx, d, o.Version)
			ended = true
		}()
		return nil
	}
	prepare := updateApplyPrepare
	if o.Staged {
		prepare = updateInstallStagedPrepare
	}
	// Same idle rule as every other install: a refund or an end of day that
	// started since the PIN is waited for, and after powerUpdateHold the
	// attempt ends as failed and the till sells again.
	done := make(chan struct{})
	run, err := prepareStoppable(ctx, prepare, powerInstallIdle(ctx, d, done))
	if err != nil {
		cancel()
		return err
	}
	wg := updateApplyWG // read once: the goroutine outlives this call
	if wg != nil {
		wg.Add(1)
	}
	go func() {
		defer logging.RecoverAndLog("power.update")
		defer cancel()
		if wg != nil {
			defer wg.Done()
		}
		ended := false
		defer func() { powerFailUnlessEnded(o.Version, ended) }()
		err := func() error {
			defer close(done) // first: nothing may refresh the flag after it is released
			return run()
		}()
		ended = true
		if err != nil {
			if why := context.Cause(ctx); errors.Is(why, errPowerSaleStarted) || errors.Is(why, errPowerOtherAction) {
				err = why
			}
			if updateStop.wasStopped() {
				err = errUpdateStopped
			}
			powerUpdateFailed(o.Version, err)
		}
		// nil: the update restarts this process in a moment.
	}()
	return nil
}

// powerFailUnlessEnded runs deferred, before the goroutine's RecoverAndLog: a
// panic ends the update like any failure, so the panel says so and the till
// sells again, instead of "updating" with the basket shut until a time limit.
func powerFailUnlessEnded(version string, ended bool) {
	if !ended {
		powerUpdateFailed(version, errors.New("the update stopped unexpectedly"))
	}
}

// powerHoldGoingDown keeps the "going down" flag fresh while the update
// installs, so no sale can start under it, for at most powerUpdateHold.
func powerHoldGoingDown(stop <-chan struct{}) {
	deadline := time.Now().Add(powerUpdateHold)
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			if time.Now().After(deadline) || !tillRestarting() {
				return
			}
			tillRestartingSince.Store(tillRestartNow().UnixNano())
		}
	}
}

// powerWatchFollow reports a failed follow attempt on an additional till.
// The till sells meanwhile; a sale that starts ends the press (an install that
// already waits for a quiet moment still comes, as for any additional till,
// and then only restarts: the note is gone).
func powerWatchFollow(ctx context.Context, d *common.Deps, target string) {
	// Whatever ends this try ends the press: the scheduler must not restart
	// the till for it after the panel said it failed.
	defer func() {
		if followForced.get() == target {
			followForced.set("")
		}
	}()
	for {
		select {
		case <-ctx.Done():
			err := context.Cause(ctx)
			if errors.Is(err, context.DeadlineExceeded) {
				err = errors.New("follow: no result in time")
			}
			powerUpdateFailed(target, err)
			return
		case <-time.After(powerUpdatePoll):
		}
		if followForced.get() == target {
			continue // not acted on yet: the settings still tell of an older try
		}
		in := followInputsOf(updateApplyBgCtx, d)
		if normVersion(in.LastAttempted) != target {
			continue
		}
		if failed, _ := followSettled(in); failed {
			powerUpdateFailed(target, errors.New("follow: "+in.LastError))
			return
		}
	}
}

// powerUpdateBegin records the attempt (false: one is already running).
func powerUpdateBegin(version string, then powerctl.AfterAction) bool {
	u := &powerUpdateRun
	u.Lock()
	defer u.Unlock()
	if u.running {
		return false
	}
	u.running, u.version, u.then, u.failedErr, u.held, u.stop = true, version, then, nil, false, nil
	return true
}

// powerUpdateFailed ends a failed attempt: the note is removed so nothing
// closes later, the till is selling again, and closing leaves that version
// alone until the till restarts.
func powerUpdateFailed(version string, err error) {
	powerctl.ClearAfterUpdate(powerNoteDir())
	u := &powerUpdateRun
	u.Lock()
	held := u.held
	u.running, u.failedFor, u.failedErr, u.held, u.stop = false, version, err, false, nil
	stopped := errors.Is(err, errUpdateStopped)
	if stopped || errors.Is(err, errPowerSaleStarted) || errors.Is(err, errPowerOtherAction) {
		u.failedFor = "" // nothing is wrong with that version
	}
	if stopped { // asked for: nothing to tell
		u.failedErr = nil
	}
	u.Unlock()
	if held { // else the flag is somebody else's: a restart or a close
		endTillRestart()
	}
	if stopped {
		logging.L().Infof("power: update to v%s was stopped at the till", version)
		return
	}
	logging.L().Errorf("power: update to v%s before closing failed: %v", version, err)
}

// powerAfterUpdateRun is the new version's half: called once at start. It
// consumes the note and, when the note is young and names the version now
// running, does what it says after a short delay, unless someone is already
// selling. Anything else (an old note, another version, an unknown action)
// is dropped silently.
func powerAfterUpdateRun(d *common.Deps, posRepo *data.POSRepo) {
	note, ok := powerctl.TakeAfterUpdate(powerNoteDir(), powerRunningVersion(), time.Now())
	if !ok || note.Action == powerctl.AfterRestart {
		return
	}
	u := &powerUpdateRun
	u.Lock()
	u.afterStart = &note
	u.Unlock()
	act := func() {
		defer logging.RecoverAndLog("power.after_update")
		done := func() {
			u.Lock()
			u.afterStart = nil
			u.Unlock()
		}
		claimed, ended := false, false
		defer func() { // a panic: stay open and sell
			if ended {
				return
			}
			if claimed {
				endTillRestart()
			}
			done()
		}()
		a := powerClose
		if note.Action == powerctl.AfterOff {
			a = powerOff
		}
		if !powerSupported(a) || !beginTillRestart() {
			ended = true
			done()
			return
		}
		claimed = true
		if !autoUpdateIdle(d)() {
			ended = true
			endTillRestart()
			done()
			logging.L().Infof("power: v%s is running; not closing after the update, the till is in use", note.Version)
			return
		}
		action := "till_close"
		if a == powerOff {
			action = "till_poweroff"
		}
		if err := posRepo.InsertAudit(context.Background(), nil, note.By, "settings", "-", action,
			map[string]any{"platform": runtime.GOOS, "after_update": note.Version},
			time.Now().UTC().Format(time.RFC3339), ""); err != nil {
			logging.L().Errorf("power %s after update audit: %v", a, err)
		}
		var err error
		if a == powerOff {
			err = powerOffFn()
		} else {
			err = powerCloseFn()
		}
		ended = true
		if err != nil {
			logging.L().Errorf("power %s after update: %v", a, err)
			endTillRestart()
			done()
		}
	}
	if powerAfterStartDelay <= 0 {
		act()
		return
	}
	go func() {
		defer logging.RecoverAndLog("power.after_update")
		time.Sleep(powerAfterStartDelay)
		act()
	}()
}

// registerPowerUpdate adds the progress route the panel polls while an
// update installs and after the new version has started. It tells a
// signed-in session only versions and a state, so it needs no PIN.
func registerPowerUpdate(mux *http.ServeMux, d *common.Deps) {
	mux.HandleFunc("GET /api/power/update-status", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		p := updateProgressFn()
		waiting := updateBoxWaiting(locale, d, p.Step)
		canStop, stopped := updateDownloading(p.Step) && updateStop.canStop(), updateStop.wasStopped() // before u's lock
		u := &powerUpdateRun
		u.Lock()
		out := map[string]any{"state": "idle", "running_version": powerRunningVersion()}
		switch {
		case u.afterStart != nil:
			out["state"], out["version"], out["then"] = "finishing", u.afterStart.Version, string(u.afterStart.Action)
		case u.running:
			out["state"], out["version"], out["then"] = "updating", u.version, string(u.then)
			out["waiting"], out["can_stop"] = waiting, canStop
			if p.Step != selfupdate.PhaseIdle && p.Step != selfupdate.PhaseFailed {
				out["step"], out["bytes_done"], out["bytes_total"] = string(p.Step), p.BytesDone, p.BytesTotal
				out["attempt"], out["retrying"] = p.Attempt, p.Retrying
			}
		case u.failedErr != nil:
			out["state"], out["version"] = "failed", u.version
			out["message"] = powerFailureText(locale, u.failedErr) + " " + httpx.T(locale, "power.update.failed_stays")
		case stopped:
			out["state"] = "stopped"
		}
		u.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		writeTillRestartJSON(w, http.StatusOK, out, nil)
	})
}

// powerUpdateFailure is why this run's last try failed, in the operator's
// words ("" = none): the panel shows it until a new try or a restart.
func powerUpdateFailure(locale string) string {
	u := &powerUpdateRun
	u.Lock()
	defer u.Unlock()
	if u.failedErr == nil {
		return ""
	}
	return powerFailureText(locale, u.failedErr)
}

func powerFailureText(locale string, err error) string {
	if errors.Is(err, errPowerSaleStarted) || errors.Is(err, errPowerOtherAction) {
		return httpx.T(locale, "power.update.stopped_sale")
	}
	// The shared text for this names the status bar's button, not this panel's.
	var se *selfupdate.StepError
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &se) && se.Transient) {
		return httpx.T(locale, "power.update.no_answer")
	}
	return updateApplyErrorText(locale, err, updateRetryHint{})
}

// dayOpen reports whether the till has sales the next end-of-day run would
// close (the panel's "not closed yet" note). Never after today's close: a day
// is closed once, so the button could not do what the note asks. An error
// reads as "no note".
func dayOpen(ctx context.Context, d *common.Deps, posRepo *data.POSRepo) bool {
	now := time.Now()
	latest, err := posRepo.LatestArchivedAt(ctx, "eod")
	if err == nil && eodDoneToday(latest, now) {
		return false
	}
	open := false
	if err == nil {
		var from time.Time
		if from, err = eodWindowFrom(ctx, d, posRepo); err == nil {
			open, err = posRepo.HasSalesSince(ctx, from, now)
		}
	}
	if err != nil {
		logging.L().Warnf("power: day-open check: %v", err)
		return false
	}
	return open
}
