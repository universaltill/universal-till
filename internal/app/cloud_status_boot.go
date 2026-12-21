package app

import (
	"context"
	"database/sql"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/plugins/marketplace"
)

// clearCloudHostedStatusAtBoot removes the install-status rows of
// cloud-hosted listings named by the cached catalogue snapshot (ut-docs#7769).
// A missing snapshot clears nothing; a failure is logged, never fatal.
func clearCloudHostedStatusAtBoot(ctx context.Context, db *sql.DB, repo *marketplace.CatalogRepository, cfg *config.Config, log bootLogger) {
	if repo == nil || db == nil {
		return
	}
	locale, arch := marketplace.TillCatalogKey(cfg.DefaultLocale)
	snap, _, err := repo.Get(locale, arch)
	if err != nil || snap == nil {
		return
	}
	n, err := plugins.ClearCloudHostedInstallStatus(ctx, db, snap)
	if err != nil {
		log.Errorf("clear cloud-hosted install status: %v", err)
		return
	}
	if n > 0 {
		log.Infof("cleared %d stale install-status row(s) of cloud-hosted plugins (ut-docs#7769)", n)
	}
}
