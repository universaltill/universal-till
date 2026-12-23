package cloudsync

import (
	"context"
	"database/sql"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
)

// SelfTillID is the till key the sales rollups use for a sale that names
// neither a till nor a register (salesAggregateSelfTill). The till's own
// report library (ut-docs#7947) keys its rollups the same way, so the "till"
// a report shows is the one the cloud shows.
func SelfTillID(ctx context.Context, cfg *config.Config, db *sql.DB) (string, error) {
	return salesAggregateSelfTill(ctx, cfg, data.NewSettingsRepo(db))
}
