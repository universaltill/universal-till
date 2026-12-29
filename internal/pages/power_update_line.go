package pages

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/selfupdate"
	"github.com/universaltill/universal-till/internal/updates"
)

// The Power panel's update line (ADR-0290, ut-docs#8701). It is always there:
// a shop that sees nothing cannot tell "up to date" from "cannot update".

type powerLineState string

const (
	lineReady          powerLineState = "ready"           // a button installs it
	lineGetting        powerLineState = "getting"         // downloading in the background
	lineInstalling     powerLineState = "installing"      // an install is under way
	lineRestartPending powerLineState = "restart_pending" // installed, the old one still runs
	lineCurrent        powerLineState = "current"
	lineMainCurrent    powerLineState = "main_current" // additional till, same version as its main till
	lineMainUnknown    powerLineState = "main_unknown" // additional till, main till's version not known
	lineAndroid        powerLineState = "android"      // Android asks a manager for a tap (ADR-0209)
	lineManual         powerLineState = "manual"       // newer version, but this install cannot replace itself
	lineStore          powerLineState = "store"        // an app store updates it (ADR-0194)
	lineNotReady       powerLineState = "not_ready"    // newer version, but its file for this system is not there yet
	lineNoFile         powerLineState = "no_file"      // newer version, but releases have no file for this system
	lineTestBuild      powerLineState = "test_build"
	lineChecksOff      powerLineState = "checks_off" // UT_UPDATE_CHECK=0
	lineNotChecked     powerLineState = "not_checked"
	lineOffline        powerLineState = "offline" // the last look got no answer
)

// powerLineKey is the sentence for each state. Each takes one version: the
// new one where there is one, else the running one; lineReady takes both.
var powerLineKey = map[powerLineState]string{
	lineReady:          "power.update.line.ready",
	lineGetting:        "power.update.line.getting",
	lineInstalling:     "power.update.line.installing",
	lineRestartPending: "power.update.line.restart_pending",
	lineCurrent:        "power.update.line.current",
	lineMainCurrent:    "power.update.line.main_current",
	lineMainUnknown:    "power.update.line.main_unknown",
	lineAndroid:        "power.update.line.android",
	lineManual:         "power.update.line.manual",
	lineStore:          "power.update.line.store",
	lineNotReady:       "power.update.line.not_ready",
	lineNoFile:         "power.update.line.no_file",
	lineTestBuild:      "power.update.line.test_build",
	lineChecksOff:      "power.update.line.checks_off",
	lineNotChecked:     "power.update.line.not_checked",
	lineOffline:        "power.update.line.offline",
}

// powerLineCalm: states nobody has to act on. The panel shows only the version
// and keeps the sentence behind "?".
var powerLineCalm = map[powerLineState]bool{
	lineCurrent: true, lineMainCurrent: true, lineMainUnknown: true, lineStore: true, lineNotReady: true,
	lineNoFile: true, lineTestBuild: true, lineChecksOff: true, lineNotChecked: true, lineOffline: true,
}

// Test seams.
var (
	powerLastCheck = updates.LastCheck
	powerCheckNow  = func(ctx context.Context) { updates.CheckNow(ctx) }
	powerStagingFn = updateStage.isRunning
)

// powerUpdateLine answers where the update stands on this till, and the
// version the sentence names. offer is powerUpdateOffer's answer.
func powerUpdateLine(ctx context.Context, d *common.Deps, offer powerOffer) (powerLineState, string) {
	running := powerRunningVersion()
	if !buildinfo.CurrentChannel().InAppUpdateAllowed() {
		return lineStore, running
	}
	st := autoUpdateCurrent()
	if v := autoUpdatePendingRestart(); v != "" {
		return lineRestartPending, normVersion(v)
	}
	replica, in := false, followInputs{}
	if d != nil && d.Settings != nil {
		in = followInputsOf(ctx, d)
		replica = in.Replica
	}
	latest := normVersion(st.Latest)
	if replica {
		latest = normVersion(in.Target)
	}
	if v, ok := powerInstalling(latest); ok {
		return lineInstalling, v
	}
	switch {
	case autoUpdateBuildVersion() == "dev", !replica && st.HeldBack:
		return lineTestBuild, running
	case offer.Version != "" && !offer.Staged && powerStagingFn():
		return lineGetting, offer.Version
	case offer.Version != "":
		return lineReady, offer.Version
	case !updates.Enabled():
		return lineChecksOff, running
	case replica && !releaseVersion(in.Target):
		return lineMainUnknown, running
	case replica && !followBehind(in):
		return lineMainCurrent, running
	case st.NoFile && fileNotReady(latest): // ut-docs#8981
		return lineNoFile, latest
	case fileNotReady(latest):
		return lineNotReady, latest
	case !replica && !st.Available:
		return powerNoNewerLine(st), running
	case selfupdate.InstallBridgeAvailable(autoUpdateGOOS):
		return lineAndroid, latest
	}
	return lineManual, latest
}

// powerNoNewerLine tells "up to date" from "could not look".
func powerNoNewerLine(st updates.Status) powerLineState {
	at, ok := powerLastCheck()
	switch {
	case at.IsZero():
		return lineNotChecked
	case !ok || st.Latest == "":
		return lineOffline
	}
	return lineCurrent
}

// powerInstalling reports a running install: this panel's own, or one started
// from the status bar, the nightly window or the main till.
func powerInstalling(latest string) (string, bool) {
	u := &powerUpdateRun
	u.Lock()
	running, v := u.running, u.version
	u.Unlock()
	if running {
		return v, true
	}
	switch updateProgressFn().Step {
	case selfupdate.PhaseIdle, selfupdate.PhaseFailed, "":
		return "", false
	}
	return latest, latest != ""
}

const (
	powerCheckEvery = 15 * time.Minute // an answered look is good for this long
	powerCheckRetry = time.Minute      // one without an answer
	powerCheckWait  = 1500 * time.Millisecond
)

var powerCheckMu sync.Mutex

// powerRefreshStatus looks for a newer version when the last look is old, so
// the panel does not say "up to date" from yesterday's answer. It waits only
// a moment: with no internet the panel still opens, and the look goes on.
func powerRefreshStatus(ctx context.Context, d *common.Deps) {
	if !updates.Enabled() || autoUpdateBuildVersion() == "dev" || d == nil || d.Settings == nil {
		return
	}
	// An additional till takes its main till's version, never the latest.
	if v, _, _ := d.Settings.Get(ctx, "sync.primary_url"); strings.TrimSpace(v) != "" {
		return
	}
	at, ok := powerLastCheck()
	every := powerCheckEvery
	if !ok {
		every = powerCheckRetry
	}
	if !at.IsZero() && time.Since(at) < every || !powerCheckMu.TryLock() {
		return
	}
	done := make(chan struct{})
	bg, wg, check := updateApplyBgCtx, updateApplyWG, powerCheckNow
	if wg != nil {
		wg.Add(1)
	}
	go func() {
		defer logging.RecoverAndLog("pages.powerRefreshStatus")
		if wg != nil {
			defer wg.Done()
		}
		defer powerCheckMu.Unlock()
		defer close(done)
		check(bg)
	}()
	select {
	case <-done:
	case <-time.After(powerCheckWait):
	case <-ctx.Done():
	}
}
