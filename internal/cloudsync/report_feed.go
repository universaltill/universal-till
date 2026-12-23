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

// syncReportFeed asks the cloud for the shop's own report definitions and
// the report plugins it wants on this till (ut-docs#7947, ADR-0280 §3.3,
// reportlib.Feed). Each definition is checked by its SHA-256 over the till's
// authenticated link; signed reports come only as report plugins, installed
// by host through the normal verified marketplace install.
func syncReportFeed(ctx context.Context, cfg *config.Config, db *sql.DB, host reportlib.PluginHost) {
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
		Host:     host,
	}
	n, err := f.Sync(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: report feed: %v (cached reports kept)", err)
		return
	}
	if n > 0 {
		logging.L().Infof("cloudsync: report feed: %d definitions stored", n)
	}
}
