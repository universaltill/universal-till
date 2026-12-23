package data

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"time"
)

// Plugin cloud snapshots (ut-docs#8637, ADR-0270 sections 2 and 4): the
// latest snapshot a first-party plugin asked core to upload. All SQL for the
// queue lives here (guard-data-access.sh). Only the main till writes it, and
// only through cloud_snapshot_put; a snapshot is replaced whole by name.

// Bounds, tested.
const (
	// CloudSnapshotMaxBytes is the ADR-0270 section 1 cap of one snapshot.
	CloudSnapshotMaxBytes = 256 << 10
	// CloudSnapshotMaxPerPlugin: declared snapshots per plugin (ADR-0270 s1).
	CloudSnapshotMaxPerPlugin = 8
)

// CloudSnapshotGateClosed is the last_refusal of a queued rev core itself
// held back at upload time because the shop's gate was closed (ADR-0270
// section 3). It is the shop's choice, not a failure: Overdue leaves it out.
const CloudSnapshotGateClosed = "gate_closed"

// ErrCloudSnapshotTooLarge: a snapshot over CloudSnapshotMaxBytes.
var ErrCloudSnapshotTooLarge = errors.New("plugin cloud snapshot too large")

// CloudSnapshotRepo is the plugin cloud snapshot queue.
type CloudSnapshotRepo struct{ db *sql.DB }

// NewCloudSnapshotRepo returns the queue repo.
func NewCloudSnapshotRepo(db *sql.DB) *CloudSnapshotRepo { return &CloudSnapshotRepo{db: db} }

// CloudSnapshotStatus is cloud_records_status's row: counts and codes, never
// content.
type CloudSnapshotStatus struct {
	Name        string `json:"name"`
	Bytes       int    `json:"bytes"`
	Queued      int    `json:"queued"` // 1 while the latest rev is not sent, else 0
	LastSent    string `json:"last_sent"`
	LastRefusal string `json:"last_refusal"`
}

// Put queues payload as the snapshot (pluginID, name), replacing any queued
// version. The rev moves only when the bytes changed (an identical put is a
// no-op, so a plugin that re-puts on a timer uploads nothing). changed
// reports whether a new rev was queued.
func (r *CloudSnapshotRepo) Put(ctx context.Context, pluginID, name string, payload []byte, now time.Time) (rev int64, changed bool, err error) {
	if len(payload) > CloudSnapshotMaxBytes {
		return 0, false, ErrCloudSnapshotTooLarge
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	// A put passed the gate, so the upload is switched on again: a cloud
	// delete still pending for this snapshot is dropped (contract B2 rule 2);
	// the upload replaces whatever the cloud holds.
	if _, err := tx.ExecContext(ctx, `DELETE FROM plugin_cloud_snapshot_delete WHERE plugin_id = ? AND name = ?`, pluginID, name); err != nil {
		return 0, false, err
	}
	var cur int64
	var old []byte
	err = tx.QueryRowContext(ctx, `SELECT rev, payload FROM plugin_cloud_snapshot WHERE plugin_id = ? AND name = ?`,
		pluginID, name).Scan(&cur, &old)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM plugin_cloud_snapshot WHERE plugin_id = ?`, pluginID).Scan(&n); err != nil {
			return 0, false, err
		}
		if n >= CloudSnapshotMaxPerPlugin {
			return 0, false, ErrRecordQuota
		}
		cur = 0
	case err != nil:
		return 0, false, err
	case bytes.Equal(old, payload):
		// The put passed the gate just now, so a rev core held back while
		// the gate was closed is owed again. The cloud's own refusals stay.
		if _, err := tx.ExecContext(ctx, `
UPDATE plugin_cloud_snapshot SET last_refusal = '', refused_at = '', retry_at = ''
WHERE plugin_id = ? AND name = ? AND last_refusal = ?`, pluginID, name, CloudSnapshotGateClosed); err != nil {
			return 0, false, err
		}
		return cur, false, tx.Commit()
	}
	rev = cur + 1
	if _, err := tx.ExecContext(ctx, `
INSERT INTO plugin_cloud_snapshot (plugin_id, name, rev, payload, bytes, queued_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (plugin_id, name) DO UPDATE SET
  rev = excluded.rev, payload = excluded.payload, bytes = excluded.bytes, queued_at = excluded.queued_at,
  last_refusal = '', refused_at = '', retry_at = ''`,
		pluginID, name, rev, payload, len(payload), recTS(now)); err != nil {
		return 0, false, err
	}
	return rev, true, tx.Commit()
}

// Status lists this plugin's snapshots, by name.
func (r *CloudSnapshotRepo) Status(ctx context.Context, pluginID string) ([]CloudSnapshotStatus, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT name, bytes, CASE WHEN rev > sent_rev THEN 1 ELSE 0 END, sent_at, last_refusal
FROM plugin_cloud_snapshot WHERE plugin_id = ? ORDER BY name`, pluginID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CloudSnapshotStatus{}
	for rows.Next() {
		var s CloudSnapshotStatus
		if err := rows.Scan(&s.Name, &s.Bytes, &s.Queued, &s.LastSent, &s.LastRefusal); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// CloudSnapshotRef names one snapshot: no content.
type CloudSnapshotRef struct{ PluginID, Name string }

// DeleteForPlugin drops every queued snapshot of a plugin (uninstall). A
// snapshot the cloud holds (sent_rev > 0) gets a pending delete in the same
// transaction (ADR-0270 section 5: function snapshots are deleted).
func (r *CloudSnapshotRepo) DeleteForPlugin(ctx context.Context, pluginID string, now time.Time) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO plugin_cloud_snapshot_delete (plugin_id, name, queued_at)
SELECT plugin_id, name, ? FROM plugin_cloud_snapshot WHERE plugin_id = ? AND sent_rev > 0`, recTS(now), pluginID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM plugin_cloud_snapshot WHERE plugin_id = ?`, pluginID); err != nil {
		return err
	}
	return tx.Commit()
}

// SentSnapshots lists the snapshots the cloud holds now (a rev was sent and
// not withdrawn since): the ones a switch-off must delete there.
func (r *CloudSnapshotRepo) SentSnapshots(ctx context.Context) ([]CloudSnapshotRef, error) {
	return r.refs(ctx, `SELECT plugin_id, name FROM plugin_cloud_snapshot WHERE sent_rev > 0 ORDER BY plugin_id, name`)
}

// Withdraw handles a sent snapshot whose upload was switched off on this
// till (ADR-0270 section 5, contract B2 rule 1): in one transaction the
// queued row is dropped, so nothing more is uploaded, and a cloud delete is
// recorded. A later put starts a new row; its upload re-arms the delete.
func (r *CloudSnapshotRepo) Withdraw(ctx context.Context, pluginID, name string, now time.Time) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO plugin_cloud_snapshot_delete (plugin_id, name, queued_at) VALUES (?, ?, ?)`,
		pluginID, name, recTS(now)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM plugin_cloud_snapshot WHERE plugin_id = ? AND name = ?`, pluginID, name); err != nil {
		return err
	}
	return tx.Commit()
}

// PendingDeletes lists up to limit cloud deletes still owed, oldest first.
func (r *CloudSnapshotRepo) PendingDeletes(ctx context.Context, limit int) ([]CloudSnapshotRef, error) {
	return r.refs(ctx, `SELECT plugin_id, name FROM plugin_cloud_snapshot_delete ORDER BY queued_at, plugin_id, name LIMIT ?`, limit)
}

// DoneDelete records that the cloud no longer holds the snapshot.
func (r *CloudSnapshotRepo) DoneDelete(ctx context.Context, pluginID, name string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM plugin_cloud_snapshot_delete WHERE plugin_id = ? AND name = ?`, pluginID, name)
	return err
}

func (r *CloudSnapshotRepo) refs(ctx context.Context, q string, args ...any) ([]CloudSnapshotRef, error) {
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CloudSnapshotRef
	for rows.Next() {
		var ref CloudSnapshotRef
		if err := rows.Scan(&ref.PluginID, &ref.Name); err != nil {
			return nil, err
		}
		out = append(out, ref)
	}
	return out, rows.Err()
}

// CloudSnapshotQueued is one snapshot rev owed to the cloud.
type CloudSnapshotQueued struct {
	PluginID string
	Name     string
	Rev      int64
	Payload  []byte
}

// sendableWhere: the latest rev is not sent, and the cloud has not refused
// it, or refused it with a retry time that has come.
const cloudSnapshotSendableWhere = `rev > sent_rev AND (last_refusal = '' OR (retry_at != '' AND retry_at <= ?))`

// HasSendable reports whether any snapshot is owed now. Local read only.
func (r *CloudSnapshotRepo) HasSendable(ctx context.Context, now time.Time) (bool, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM plugin_cloud_snapshot WHERE `+cloudSnapshotSendableWhere+`)`,
		recTS(now)).Scan(&n)
	return n == 1, err
}

// Sendable lists up to limit snapshots owed now, oldest queued first.
func (r *CloudSnapshotRepo) Sendable(ctx context.Context, now time.Time, limit int) ([]CloudSnapshotQueued, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT plugin_id, name, rev, payload FROM plugin_cloud_snapshot
WHERE `+cloudSnapshotSendableWhere+`
ORDER BY queued_at, plugin_id, name LIMIT ?`, recTS(now), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CloudSnapshotQueued
	for rows.Next() {
		var q CloudSnapshotQueued
		if err := rows.Scan(&q.PluginID, &q.Name, &q.Rev, &q.Payload); err != nil {
			return nil, err
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// MarkSent records that the cloud took rev. A newer rev queued while rev was
// in flight stays owed (its rev is above sent_rev).
func (r *CloudSnapshotRepo) MarkSent(ctx context.Context, pluginID, name string, rev int64, now time.Time) error {
	_, err := r.db.ExecContext(ctx, `
UPDATE plugin_cloud_snapshot
SET sent_rev = ?, sent_at = ?,
    last_refusal = CASE WHEN rev = ? THEN '' ELSE last_refusal END,
    refused_at = CASE WHEN rev = ? THEN '' ELSE refused_at END,
    retry_at = CASE WHEN rev = ? THEN '' ELSE retry_at END
WHERE plugin_id = ? AND name = ? AND rev >= ? AND sent_rev < ?`,
		rev, recTS(now), rev, rev, rev, pluginID, name, rev, rev)
	return err
}

// MarkRefused records the cloud's refusal code for rev. A zero retryAt means
// this rev is never sent again; otherwise it is tried again once retryAt has
// come. Nothing is written when a newer rev was queued meanwhile.
func (r *CloudSnapshotRepo) MarkRefused(ctx context.Context, pluginID, name string, rev int64, code string, now, retryAt time.Time) error {
	retry := ""
	if !retryAt.IsZero() {
		retry = recTS(retryAt)
	}
	_, err := r.db.ExecContext(ctx, `
UPDATE plugin_cloud_snapshot SET last_refusal = ?, refused_at = ?, retry_at = ?
WHERE plugin_id = ? AND name = ? AND rev = ?`, code, recTS(now), retry, pluginID, name, rev)
	return err
}

// Overdue counts snapshots whose latest rev is not in the cloud and either
// was refused or has waited longer than grace: what the status chip shows.
func (r *CloudSnapshotRepo) Overdue(ctx context.Context, now time.Time, grace time.Duration) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM plugin_cloud_snapshot
WHERE rev > sent_rev AND last_refusal != ? AND (last_refusal != '' OR queued_at <= ?)`,
		CloudSnapshotGateClosed, recTS(now.Add(-grace))).Scan(&n)
	return n, err
}
