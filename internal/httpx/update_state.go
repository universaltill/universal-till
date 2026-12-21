package httpx

import (
	"github.com/universaltill/universal-till/internal/selfupdate"
	"github.com/universaltill/universal-till/internal/updates"
)

// UpdateState is what this till can do about a waiting update. It is the one
// source of truth for the status-bar chip (base.html) and the notification
// centre's update.available row (ADR-0193, ut-docs#6387), so the two can
// never disagree: the value is also the row's message variant.
type UpdateState string

// The states, in the order the chip has always tested them.
const (
	UpdateNone        UpdateState = ""           // no update waiting
	UpdateSelf        UpdateState = "can_update" // this install can swap itself
	UpdateAndroid     UpdateState = "android"    // the native shell drives the installer
	UpdateDownload    UpdateState = "download"   // a website download link is actionable
	UpdateBlocked     UpdateState = "blocked"    // auto-update is on but cannot apply here
	UpdateUnavailable UpdateState = "kiosk"      // updates cannot be installed from this kind of till
)

// Platform seams for the two predicates that had none (a test stubs them
// instead of asserting whatever runtime.GOOS it happens to run on).
var (
	UpdateCanSelf      = selfupdate.Supported
	UpdateDownloadLink = selfupdate.DownloadLinkActionableNow
	UpdateAutoStuck    = updates.AutoUpdateStuck
	// UpdateStagedChip: the downloaded update and its install time (ut-docs#8493).
	UpdateStagedChip = updates.CurrentStagedChip
	// UpdateLatest is the latest released version the last check saw ("" =
	// not checked yet or offline). CurrentUpdateState and the update row's
	// reconcile read it here, so a test stubs one seam production calls.
	UpdateLatest = func() string { return updates.Current().Latest }
)

// CurrentUpdateState returns the state and the latest version. The viewer-
// dependent Android branch (a cashier without Settings sees "ask a manager")
// stays a template decision: the state itself is viewer-free.
func CurrentUpdateState() (UpdateState, string) {
	if !UpdateAvailable() {
		return UpdateNone, ""
	}
	latest := UpdateLatest()
	switch {
	case UpdateCanSelf():
		return UpdateSelf, latest
	case UpdateInstallBridge():
		return UpdateAndroid, latest
	case UpdateDownloadLink():
		return UpdateDownload, latest
	case UpdateAutoStuck():
		return UpdateBlocked, latest
	}
	return UpdateUnavailable, latest
}
