package pages

import (
	"context"
	"errors"
	"fmt"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/reportlib"
	"github.com/universaltill/universal-till/reportspec"
)

// reportPluginHost installs the report plugins the report feed asks for
// (ADR-0280 §3.3, ut-docs#7947) through the till's one marketplace install
// path: download token, checksum, Ed25519, content digest, compatibility and
// the Local Plus check all run as for a store install.
type reportPluginHost struct{ d *common.Deps }

var _ reportlib.PluginHost = reportPluginHost{}

// errNotFeedReportPlugin refuses a bundle that is not the report plugin the
// feed named.
var errNotFeedReportPlugin = errors.New("not the report plugin the report feed named")

// AutoInstallAllowed: only the main till installs from the feed; an
// additional till mirrors its main till's plugins (plugin sync).
func (h reportPluginHost) AutoInstallAllowed(ctx context.Context) bool {
	return h.d.SyncPrimaryURL(ctx) == ""
}

func (h reportPluginHost) InstalledVersion(ctx context.Context, pluginID string) (string, bool, error) {
	return data.NewPluginRepo(h.d.Db).GetInstalledPluginVersion(ctx, pluginID)
}

func (h reportPluginHost) Install(ctx context.Context, p reportlib.FeedPlugin) error {
	_, err := cloudInstallPluginVersionChecked(ctx, h.d, p.ListingID, p.Version, reportPluginPreInstall(p.PluginID), false, nil)
	return err
}

func (h reportPluginHost) Uninstall(ctx context.Context, pluginID string) error {
	_, err := cloudRemovePlugin(ctx, h.d, pluginID)
	return err
}

// reportPluginPreInstall runs on the verified manifest before anything is
// written: the bundle must be a report plugin with the id the feed named.
func reportPluginPreInstall(pluginID string) plugins.PreInstallCheck {
	return func(_ context.Context, m *plugins.Manifest, _ string) error {
		if m == nil || m.ID != pluginID || m.CanonicalType != reportspec.PluginEntryType || m.Runtime != "none" {
			return fmt.Errorf("%w (%s)", errNotFeedReportPlugin, pluginID)
		}
		return nil
	}
}
