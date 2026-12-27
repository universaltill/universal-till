package pages

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/selfupdate"
)

// "Update now" from my. (ut-docs#8963): the message only asks. The scheduler
// installs at the next moment nothing is open, never during a sale, a
// payment, a signature or an end of day, and only a checksum-verified release
// newer than this one: the message names no version and no address.

const (
	updateStartCurrent     = "update_start.error.already_current"
	updateStartNewerData   = "update_start.error.newer_data"
	updateStartUnsupported = "update_start.error.unsupported"
	updateStartOnTill      = "update_start.error.on_till"

	updateStartCheckTimeout = 30 * time.Second
)

// updateAsked is a main or standalone till's pending request. In memory on
// purpose, like followForced: one attempt per press, a restart forgets it.
var updateAsked atomic.Bool

// cloudStartUpdate applies start_update {device_id} and answers the version
// it will install. An additional till takes its main till's version.
func cloudStartUpdate(ctx context.Context, d *common.Deps, _ cloudsync.ShopSetupPayload) (string, error) {
	refuse := func(key, msg string) (string, error) { return "", &cloudsync.ReasonError{Key: key, Message: msg} }
	if !buildinfo.CurrentChannel().InAppUpdateAllowed() || selfupdate.InstallBridgeAvailable(autoUpdateGOOS) {
		return refuse(updateStartOnTill, "this till is updated on the device itself")
	}
	if !autoUpdateSupported() || autoUpdateBuildVersion() == "dev" {
		return refuse(updateStartUnsupported, "this till can't replace its own program")
	}
	target := ""
	if d.SyncPrimaryURL(ctx) != "" {
		in := followInputsOf(ctx, d)
		if !followBehind(in) {
			return refuse(updateStartCurrent, "this till already has its main till's version")
		}
		target = normVersion(in.Target)
		followForced.set(target)
	} else {
		checkCtx, cancel := context.WithTimeout(ctx, updateStartCheckTimeout)
		defer cancel()
		st := autoUpdateCheckNow(checkCtx)
		if st.HeldBack {
			return refuse(updateStartNewerData, "this till's data may be newer than the latest release")
		}
		if !st.Available {
			return refuse(updateStartCurrent, "this till already has the latest version")
		}
		target = st.Latest
		updateAsked.Store(true)
	}
	logging.L().Infof("auto-update: my. asked this till to update to v%s", target)
	auditCloudDirective(ctx, d, "till", "-", "update_requested", map[string]any{"target": target, "via": "cloud"})
	select {
	case followKick <- struct{}{}:
	default: // a kick is already pending
	}
	return target, nil
}
