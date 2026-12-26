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
	// powerUpdateHold is how long an accepted update may keep the till
	// "going down" (no basket edits) while it downloads and installs.
	// The install itself gives up at the same time (the note the new version
	// reads is honoured for powerctl.AfterUpdateMaxAge, a little longer).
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
	if o.Replica {
		followForced.set(o.Version)
		select {
		case followKick <- struct{}{}:
		default:
		}
		go powerWatchFollow(d, o.Version)
		return nil
	}
	prepare := updateApplyPrepare
	if o.Staged {
		prepare = updateInstallStagedPrepare
	}
	// Same idle rule as every other install: a refund or an end of day that
	// started since the PIN is waited for, and after powerUpdateHold the
	// attempt ends as failed and the till sells again.
	ctx, cancel := context.WithTimeout(updateApplyBgCtx, powerUpdateHold)
	run, err := prepare(ctx, autoUpdateIdle(d))
	if err != nil {
		cancel()
		return err
	}
	if updateApplyWG != nil {
		updateApplyWG.Add(1)
	}
	go func() {
		defer logging.RecoverAndLog("pages.powerUpdate")
		defer cancel()
		if updateApplyWG != nil {
			defer updateApplyWG.Done()
		}
		stop := make(chan struct{})
		go powerHoldGoingDown(stop)
		err := run()
		close(stop)
		if err != nil {
			powerUpdateFailed(o.Version, err)
		}
		// nil: the update restarts this process in a moment.
	}()
	return nil
}

// powerHoldGoingDown keeps the "going down" flag fresh while the update
// downloads and installs, so no sale can start under it, for at most
// powerUpdateHold.
func powerHoldGoingDown(stop <-chan struct{}) {
	defer logging.RecoverAndLog("pages.powerHoldGoingDown")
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
func powerWatchFollow(d *common.Deps, target string) {
	defer logging.RecoverAndLog("pages.powerWatchFollow")
	stop := make(chan struct{})
	defer close(stop)
	go powerHoldGoingDown(stop)
	// Whatever ends this try ends the press: the scheduler must not restart
	// the till for it after the panel said it failed.
	defer func() {
		if followForced.get() == target {
			followForced.set("")
		}
	}()
	deadline := time.Now().Add(powerUpdateHold)
	for time.Now().Before(deadline) {
		time.Sleep(powerUpdatePoll)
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
	powerUpdateFailed(target, errors.New("follow: no result in time"))
}

// powerUpdateBegin records the attempt (false: one is already running).
func powerUpdateBegin(version string, then powerctl.AfterAction) bool {
	u := &powerUpdateRun
	u.Lock()
	defer u.Unlock()
	if u.running {
		return false
	}
	u.running, u.version, u.then, u.failedErr = true, version, then, nil
	return true
}

// powerUpdateFailed ends a failed attempt: the note is removed so nothing
// closes later, the till is selling again, and closing leaves that version
// alone until the till restarts.
func powerUpdateFailed(version string, err error) {
	powerctl.ClearAfterUpdate(powerNoteDir())
	u := &powerUpdateRun
	u.Lock()
	u.running, u.failedFor, u.failedErr = false, version, err
	u.Unlock()
	endTillRestart()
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
		defer logging.RecoverAndLog("pages.powerAfterUpdate")
		done := func() {
			u.Lock()
			u.afterStart = nil
			u.Unlock()
		}
		a := powerClose
		if note.Action == powerctl.AfterOff {
			a = powerOff
		}
		if !powerSupported(a) || !beginTillRestart() {
			done()
			return
		}
		if !autoUpdateIdle(d)() {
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
		u := &powerUpdateRun
		u.Lock()
		out := map[string]any{"state": "idle", "running_version": powerRunningVersion()}
		switch {
		case u.afterStart != nil:
			out["state"], out["version"], out["then"] = "finishing", u.afterStart.Version, string(u.afterStart.Action)
		case u.running:
			out["state"], out["version"], out["then"] = "updating", u.version, string(u.then)
		case u.failedErr != nil:
			out["state"], out["version"] = "failed", u.failedFor
			out["message"] = updateApplyErrorText(locale, u.failedErr, updateRetryHint{}) + " " + httpx.T(locale, "power.update.failed_stays")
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
	return updateApplyErrorText(locale, u.failedErr, updateRetryHint{})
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
