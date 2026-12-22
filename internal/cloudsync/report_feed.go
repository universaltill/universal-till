package cloudsync

import (
	"context"
	"database/sql"
	"strings"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/reportlib"
)

// syncReportFeed asks the cloud for the shop's own report definitions
// (ut-docs#7947, ADR-0280, reportlib.Feed). Dark: a no-op unless
// reports.cloud_feed is "on". Each entry is checked by its SHA-256 over the
// till's authenticated link; signed reports come only as report plugins.
func syncReportFeed(ctx context.Context, cfg *config.Config, db *sql.DB) {
	m := enroll.Effective(cfg).Marketplace
	if m.EndpointURL == "" || m.MerchantToken == "" {
		return
	}
	f := reportlib.Feed{
		URL:      strings.TrimRight(m.EndpointURL, "/") + reportlib.FeedPath,
		Token:    m.MerchantToken,
		Client:   httpClient,
		Defs:     data.NewReportDefinitionsRepo(db),
		Settings: data.NewSettingsRepo(db),
	}
	n, err := f.SyncIfEnabled(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: report feed: %v (cached reports kept)", err)
		return
	}
	if n > 0 {
		logging.L().Infof("cloudsync: report feed: %d definitions stored", n)
	}
}
