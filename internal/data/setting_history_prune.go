package data

import (
	"context"
	"database/sql"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/logging"
)

// Retention of the settings history (ADR-0254 §13): rows older than 90 days go,
// but the newest 5,000 stay for at least 7 days; above 20,000 rows the oldest
// go regardless of age.
const (
	historyKeepDays    = 90
	historyKeepRows    = 5000
	historyFloorDays   = 7
	historyCeilingRows = 20000
	historyPruneEvery  = time.Hour
)

// SettingHistoryPruneResult is what one prune removed.
type SettingHistoryPruneResult struct {
	Deleted int64
	// Ceiling: the row ceiling was hit, so rows were removed regardless of age.
	Ceiling bool
}

// settingHistoryNow is a test seam for the prune throttle.
var settingHistoryNow = time.Now

var (
	historyPruneMu   sync.Mutex
	historyPruneLast = map[*sql.DB]time.Time{}
)

// PruneSettingHistory applies the retention rule once, in one transaction.
func PruneSettingHistory(ctx context.Context, db *sql.DB, now time.Time) (SettingHistoryPruneResult, error) {
	var res SettingHistoryPruneResult
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback()
	var n int64
	if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM setting_change_log`).Scan(&n); err != nil {
		return res, err
	}
	if n > historyCeilingRows {
		r, err := tx.ExecContext(ctx, `
DELETE FROM setting_change_log
WHERE id <= (SELECT id FROM setting_change_log ORDER BY id DESC LIMIT 1 OFFSET ?)`, historyCeilingRows)
		if err != nil {
			return res, err
		}
		d, _ := r.RowsAffected()
		res.Deleted += d
		res.Ceiling = true
		logging.L().Warnf("settings history: above %d rows, pruned %d regardless of age", historyCeilingRows, d)
	}
	d7 := now.UTC().AddDate(0, 0, -historyFloorDays).Format(settingHistoryTimeLayout)
	d90 := now.UTC().AddDate(0, 0, -historyKeepDays).Format(settingHistoryTimeLayout)
	r, err := tx.ExecContext(ctx, `
DELETE FROM setting_change_log
WHERE at < ?
  AND (at < ? OR id <= (SELECT id FROM setting_change_log ORDER BY id DESC LIMIT 1 OFFSET ?))`,
		d7, d90, historyKeepRows)
	if err != nil {
		return res, err
	}
	d, _ := r.RowsAffected()
	res.Deleted += d
	if err = tx.Commit(); err != nil {
		return res, err
	}
	return res, nil
}

// maybePruneSettingHistory prunes at most once an hour per database, after a
// committed write. Best effort: an error is logged, never returned.
func maybePruneSettingHistory(ctx context.Context, db *sql.DB) {
	now := settingHistoryNow()
	historyPruneMu.Lock()
	last, seen := historyPruneLast[db]
	if seen && now.Sub(last) < historyPruneEvery {
		historyPruneMu.Unlock()
		return
	}
	historyPruneLast[db] = now
	historyPruneMu.Unlock()
	if _, err := PruneSettingHistory(ctx, db, now); err != nil {
		if isNoHistoryTable(err) {
			return
		}
		logging.L().Warnf("settings history: prune failed: %v", err)
	}
}

// NoteSettingHistoryPruned records a prune done at startup, so the first write
// does not repeat it.
func NoteSettingHistoryPruned(db *sql.DB, at time.Time) {
	historyPruneMu.Lock()
	historyPruneLast[db] = at
	historyPruneMu.Unlock()
}

func resetSettingHistoryThrottle(db *sql.DB) {
	historyPruneMu.Lock()
	delete(historyPruneLast, db)
	historyPruneMu.Unlock()
}
