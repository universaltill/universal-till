package cloudsync

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Upload of the plugin cloud snapshots queued by cloud_snapshot_put
// (ADR-0270 section 4, ut-docs#8637). Core knows no feature: it sends
// {plugin_id, plugin_version, name, rev, payload} and records the answer.
// Main till only (called from Tick's primary-only block), after the gate is
// re-run per row; off the sale path, never fails the tick.

const (
	pluginSnapshotPath = "/v1/stores/plugin-cloud/snapshot"
	// pluginSnapshotMinGap keeps one item inside the cloud's 12 uploads an
	// hour (ADR-0270 section 4).
	pluginSnapshotMinGap = 5 * time.Minute
	// pluginSnapshotRetryRefused: a refused rev is offered again after this,
	// since a plan, a switch or a release approval can change.
	pluginSnapshotRetryRefused = time.Hour
)

// snapshotGate answers whether a queued row may leave the till now, and under
// which installed plugin version.
type snapshotGate func(ctx context.Context, db *sql.DB, pluginID, name string) (version string, ok bool)

type pluginSnapshotUpload struct {
	PluginID      string          `json:"plugin_id"`
	PluginVersion string          `json:"plugin_version"`
	Name          string          `json:"name"`
	Rev           int64           `json:"rev"`
	Payload       json.RawMessage `json:"payload"`
}

func pushPluginSnapshots(ctx context.Context, cfg *config.Config, db *sql.DB) {
	sendPluginSnapshots(ctx, cfg, db, plugins.CloudSnapshotUploadAllowed, time.Now().UTC())
}

// sendPluginSnapshots: 2xx marks the rev sent; a 4xx about this item records
// the code and moves on; anything else (transport, auth, 408, 429, 5xx)
// stops the round and a later tick retries.
func sendPluginSnapshots(ctx context.Context, cfg *config.Config, db *sql.DB, gate snapshotGate, now time.Time) {
	repo := data.NewCloudSnapshotRepo(db)
	rows, err := repo.Pending(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: plugin snapshots: list: %v", err)
		return
	}
	if len(rows) == 0 {
		return
	}
	path := pluginSnapshotPath + "?store_id=" + url.QueryEscape(enroll.Effective(cfg).Marketplace.StoreID)
	for _, row := range rows {
		if now.Sub(row.SentAt) < pluginSnapshotMinGap || now.Sub(row.RefusedAt) < pluginSnapshotRetryRefused {
			continue
		}
		version, ok := gate(ctx, db, row.PluginID, row.Name)
		if !ok {
			continue
		}
		payload, err := json.Marshal(pluginSnapshotUpload{
			PluginID: row.PluginID, PluginVersion: version, Name: row.Name, Rev: row.Rev, Payload: row.Payload,
		})
		if err != nil { // the plugin's bytes are not JSON: the cloud could never take them
			markSnapshotRefused(ctx, repo, row, "not_json", now)
			continue
		}
		if _, err := post(ctx, cfg, path, payload); err != nil {
			var se *statusError
			if errors.As(err, &se) && pluginSnapshotRefused(se.StatusCode) {
				code := se.Code
				if code == "" {
					code = "http_" + strconv.Itoa(se.StatusCode)
				}
				markSnapshotRefused(ctx, repo, row, code, now)
				logging.L().Warnf("cloudsync: plugin snapshot %s/%s refused (%d %s)", row.PluginID, row.Name, se.StatusCode, code)
				continue
			}
			logging.L().Warnf("cloudsync: plugin snapshot %s/%s upload failed (will retry): %v", row.PluginID, row.Name, err)
			return
		}
		if err := repo.MarkSent(ctx, row.PluginID, row.Name, row.Rev, now); err != nil {
			logging.L().Warnf("cloudsync: plugin snapshots: mark sent: %v", err)
			return
		}
	}
}

// pluginSnapshotRefused: a status that is about this item, not about the till or
// the server's health.
func pluginSnapshotRefused(status int) bool {
	switch status {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusRequestTimeout, http.StatusTooManyRequests:
		return false
	}
	return status >= 400 && status < 500
}

func markSnapshotRefused(ctx context.Context, repo *data.CloudSnapshotRepo, row data.CloudSnapshot, code string, now time.Time) {
	if err := repo.MarkRefused(ctx, row.PluginID, row.Name, row.Rev, code, now); err != nil {
		logging.L().Warnf("cloudsync: plugin snapshots: mark refused: %v", err)
	}
}
