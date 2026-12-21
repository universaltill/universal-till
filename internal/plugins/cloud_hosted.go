package plugins

import (
	"context"
	"database/sql"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
)

// withoutCloudHosted removes the plugins whose installed manifest does not
// run on a till (hosts without "till", ADR-0169 section 3). A manifest that
// cannot be read keeps its row: the normal load path then fails it loudly
// (mark broken) exactly as before, rather than this filter hiding it.
func withoutCloudHosted(ctx context.Context, db *sql.DB, rows []data.InstalledPluginRow) []data.InstalledPluginRow {
	out := rows[:0:0]
	for _, row := range rows {
		if row.Runtime == "wasm" {
			if m, ok, err := InstalledManifest(ctx, db, row.ID); err == nil && ok && !m.RunsOnTill() {
				logging.L().Infof("plugin %s runs in the cloud (hosts %v); a till lists it but does not run it (ADR-0169)", row.ID, m.Hosts)
				continue
			} else if err == nil && ok && m.TestOnly {
				// ADR-0215 amendment item 10: a release till never runs a test_only plugin.
				logging.L().Infof("plugin %s is test_only; a release till does not run it", row.ID)
				continue
			}
		}
		out = append(out, row)
	}
	return out
}

// ClearCloudHostedInstallStatus deletes the failed install-status rows of
// every listing the catalogue snapshot marks cloud-hosted, at each boot: before
// ut-docs#7769 a till recorded "not compatible" for them, and a stale failed
// row must not outlive the fix (the heartbeat still reports failed rows to
// the cloud as errors). Active and non-cloud rows are untouched; a nil snapshot (no
// cached catalogue yet) clears nothing. Returns the rows removed.
func ClearCloudHostedInstallStatus(ctx context.Context, db *sql.DB, snap *marketplace.CatalogSnapshot) (int64, error) {
	if db == nil || snap == nil {
		return 0, nil
	}
	var ids []string
	for _, p := range snap.Plugins {
		if !p.IsCloudHosted() {
			continue
		}
		if p.ListingID != "" {
			ids = append(ids, p.ListingID)
		}
		if p.ID != "" && p.ID != p.ListingID {
			ids = append(ids, p.ID)
		}
	}
	return data.NewInstallStatusRepo(db).DeleteFailedForListings(ctx, ids)
}
