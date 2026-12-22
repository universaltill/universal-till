package data

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// ut-docs#7598, ADR-0239: the main till's journal epoch and cut. A main till
// restored from a backup rotates its epoch (JumpNumbersAfterRestore) and
// records the cut, the last activity the backup holds; an additional till that
// sees a new epoch re-queues what it pushed since the cut.
const (
	// JournalEpochEnabledKey: "1" makes the main till advertise its epoch.
	// Per till (sync.*); absent or anything else is off.
	JournalEpochEnabledKey = "sync.journal_epoch.enabled"
	// JournalEpochKey (main till): the current epoch, a uuid.
	JournalEpochKey = "sync.journal_epoch"
	// JournalEpochCutKey (main till): RFC3339 UTC time of the last activity
	// in the restored data, written together with a rotated epoch.
	JournalEpochCutKey = "sync.journal_epoch_cut"
	// SeenJournalEpochKey (additional till): the main till's epoch this till
	// has already acted on.
	SeenJournalEpochKey = "sync.seen_journal_epoch"

	// JournalEpochCutNoActivity is the cut of a backup with no sales and no
	// closes: every marker is later than it.
	JournalEpochCutNoActivity = "1970-01-01T00:00:00Z"
	// JournalEpochRequeueSkew is how far before the cut a replica starts
	// re-sending, to cover clock differences between the tills.
	JournalEpochRequeueSkew = 24 * time.Hour
	// JournalEpochFirstSightingWindow: a replica seeing a main till's epoch
	// for the first time acts on its cut only when the cut is this recent.
	JournalEpochFirstSightingWindow = 14 * 24 * time.Hour
)

// MainJournalEpochApplied is what ApplyMainJournalEpoch did.
type MainJournalEpochApplied struct {
	Applied  bool  // the seen epoch was stored by this call
	Requeued int64 // sales_pushed rows deleted
}

// rewindPushCursor moves a "<created_at>|<id>" push cursor back to since
// ("<since>|": an empty id sorts first) when its time is after since. An
// empty or unparsable cursor, or one at or before since, is left as it is.
func rewindPushCursor(cur string, since time.Time) (string, bool) {
	ts, _, ok := strings.Cut(cur, "|")
	if !ok {
		return "", false
	}
	at, err := time.Parse(time.RFC3339, ts)
	if err != nil || !at.After(since) {
		return "", false
	}
	return since.UTC().Format(time.RFC3339) + "|", true
}

// ApplyMainJournalEpoch stores epoch as sync.seen_journal_epoch and, when
// since is non-nil, deletes the sales_pushed markers with pushed_at >= since
// (those sales are sent again; the main till skips ones it holds) and
// rewinds the no-sale and cleared-basket push cursors to since, never
// forward. It is ONE transaction that first runs requireReplica
// (ErrNotReplica, nothing written) and compares the stored seen epoch with
// expectSeen: a mismatch writes nothing and returns Applied=false, because
// another path got there first.
func (r *POSRepo) ApplyMainJournalEpoch(ctx context.Context, expectSeen, epoch string, since *time.Time) (MainJournalEpochApplied, error) {
	var out MainJournalEpochApplied
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return out, fmt.Errorf("apply main journal epoch: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := requireReplica(ctx, tx); err != nil {
		return out, err
	}
	var seen string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT value FROM settings WHERE key = ?), '')`, SeenJournalEpochKey).Scan(&seen); err != nil {
		return out, fmt.Errorf("apply main journal epoch: read seen: %w", err)
	}
	if seen != expectSeen {
		return out, nil
	}
	now := time.Now().UTC()
	set := func(k, v string) error {
		_, err := tx.ExecContext(ctx, `
INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, k, v, now)
		return err
	}
	touched := []string{SeenJournalEpochKey}
	if since != nil {
		res, err := tx.ExecContext(ctx, `DELETE FROM sales_pushed WHERE pushed_at >= ?`, since.UTC().Format(time.RFC3339))
		if err != nil {
			return out, fmt.Errorf("apply main journal epoch: requeue: %w", err)
		}
		if out.Requeued, err = res.RowsAffected(); err != nil {
			return out, fmt.Errorf("apply main journal epoch: requeue count: %w", err)
		}
		for _, k := range []string{"sync.no_sale_push_cursor", "sync.cleared_basket_push_cursor", "sync.shrinkage_stock_push_cursor"} {
			var cur string
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT value FROM settings WHERE key = ?), '')`, k).Scan(&cur); err != nil {
				return out, fmt.Errorf("apply main journal epoch: read %s: %w", k, err)
			}
			if nv, ok := rewindPushCursor(cur, *since); ok {
				if err := set(k, nv); err != nil {
					return out, fmt.Errorf("apply main journal epoch: rewind %s: %w", k, err)
				}
				touched = append(touched, k)
			}
		}
	}
	if err := set(SeenJournalEpochKey, epoch); err != nil {
		return out, fmt.Errorf("apply main journal epoch: store seen: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return MainJournalEpochApplied{}, fmt.Errorf("apply main journal epoch: commit: %w", err)
	}
	for _, k := range touched {
		invalidateCachedSetting(r.db, k)
	}
	out.Applied = true
	return out, nil
}
