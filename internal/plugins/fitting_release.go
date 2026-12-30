package plugins

import (
	"context"
	"errors"
	"fmt"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
)

// ErrNoNewerRelease: the marketplace's newest release for this till is older
// than the installed one, which stays (ut-docs#8865).
var ErrNoNewerRelease = errors.New("the marketplace has no newer release of this plugin for this till")

// NoNewerReleaseMsgID is the translated message for ErrNoNewerRelease.
const NoNewerReleaseMsgID = "plugins.install.error.no_newer"

// tillTooOldCode is the marketplace's answer when no release, or not the exact
// one asked for, runs on the till version the request named.
const tillTooOldCode = "till_too_old"

// tokenRefusal makes the marketplace's till_too_old the till's own
// ErrTillTooOld, so both have one message and an additional till does not ask
// for that version again until it restarts. Any other error is unchanged.
func tokenRefusal(err error) error {
	var api *marketplace.APIError
	if errors.As(err, &api) && api.Code == tillTooOldCode {
		return fmt.Errorf("%w: %w", ErrTillTooOld, err)
	}
	return err
}

// refuseGoingBack refuses a release older than the installed one: its newer
// data may not be readable by the older code. A withdrawn installed release is
// the exception, going back is then the way out.
func (i *MarketplaceInstaller) refuseGoingBack(ctx context.Context, next *Manifest) error {
	repo := data.NewPluginRepo(i.db)
	cur, found, err := repo.GetInstalledPluginVersion(ctx, next.ID)
	if err != nil {
		return fmt.Errorf("read the installed version: %w", err)
	}
	if !found || compareVersions(next.Version, cur) >= 0 {
		return nil
	}
	if err := CheckNotRevoked(ctx, repo, nil, next.ID, cur); errors.Is(err, ErrRevokedRelease) {
		return nil
	} else if err != nil {
		return err
	}
	return fmt.Errorf("%w: %s has %s, offered %s", ErrNoNewerRelease, next.ID, cur, next.Version)
}
