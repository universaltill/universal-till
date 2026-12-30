package pages

import (
	"context"
	"time"

	"github.com/universaltill/universal-till/internal/androidupdate"
	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// androidNightInstallTick commits a verified APK in the scheduled window,
// after all restart blockers and the fresh update check have passed.
func androidNightInstallTick(ctx context.Context, d *common.Deps, now time.Time, enabled bool, hhmm string, offset time.Duration, lastAttempt string) {
	if !autoUpdateDue(now, enabled, hhmm, offset, lastAttempt) {
		return
	}
	if autoUpdateBuildVersion() == "dev" {
		return
	}
	current := autoUpdateCurrent()
	if !current.Available {
		return
	}
	if !buildinfo.CurrentChannel().InAppUpdateAllowed() {
		return
	}
	bridge := autoUpdatePrefetcher()
	if bridge == nil {
		return
	}
	if tillRestartBlocker(d) != "" {
		return
	}
	if !bridge.PrepareNightInstall(current.Latest) {
		return
	}
	fresh := autoUpdateCheckNow(ctx)
	if !fresh.Available {
		return
	}
	if fresh.Latest != current.Latest {
		return
	}
	if !autoUpdateIdle(d)() {
		return
	}
	_, slotDate := autoUpdateSlot(now, hhmm, offset)
	if err := d.Settings.Set(ctx, keyAutoUpdateLastAttempt, slotDate); err != nil {
		logging.L().Errorf("auto-update: android night install: record attempt: %v", err)
		return
	}
	if err := bridge.CommitNightInstall(); err != nil {
		logging.L().Errorf("auto-update: android night install: %v", err)
	}
}

// androidInstallGate answers the shell right before it replaces the app. Flag
// first, then the question: the same race closure as a restart.
func androidInstallGate(d *common.Deps) *androidupdate.InstallGate {
	idle := autoUpdateIdle(d)
	return &androidupdate.InstallGate{
		Claim: func() bool {
			if !beginTillRestart() {
				return false
			}
			if !idle() {
				endTillRestart()
				return false
			}
			return true
		},
		Release: endTillRestart,
		Newest:  func() string { return autoUpdateCurrent().Latest },
	}
}
