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
		return cur, false, tx.Commit()
	}
	rev = cur + 1
	if _, err := tx.ExecContext(ctx, `
INSERT INTO plugin_cloud_snapshot (plugin_id, name, rev, payload, bytes, queued_at)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (plugin_id, name) DO UPDATE SET
  rev = excluded.rev, payload = excluded.payload, bytes = excluded.bytes, queued_at = excluded.queued_at,
  last_refusal = '', refused_at = ''`,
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

// DeleteForPlugin drops every queued snapshot of a plugin (uninstall, or the
// feature switched off).
func (r *CloudSnapshotRepo) DeleteForPlugin(ctx context.Context, pluginID string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM plugin_cloud_snapshot WHERE plugin_id = ?`, pluginID)
	return err
}

// CloudSnapshot is one queued snapshot whose latest rev the cloud does not
// have yet. SentAt and RefusedAt are zero when it never happened.
type CloudSnapshot struct {
	PluginID, Name    string
	Rev               int64
	Payload           []byte
	SentAt, RefusedAt time.Time
}

// Pending lists the snapshots waiting for upload, oldest queued first.
func (r *CloudSnapshotRepo) Pending(ctx context.Context) ([]CloudSnapshot, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT plugin_id, name, rev, payload, sent_at, refused_at
FROM plugin_cloud_snapshot WHERE rev > sent_rev ORDER BY queued_at, plugin_id, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CloudSnapshot
	for rows.Next() {
		var s CloudSnapshot
		var sent, refused string
		if err := rows.Scan(&s.PluginID, &s.Name, &s.Rev, &s.Payload, &sent, &refused); err != nil {
			return nil, err
		}
		s.SentAt, _ = time.Parse(time.RFC3339, sent) // '' = never, the zero time
		s.RefusedAt, _ = time.Parse(time.RFC3339, refused)
		out = append(out, s)
	}
	return out, rows.Err()
}

// MarkSent records that the cloud holds rev. A newer rev queued while the
// upload ran stays pending.
func (r *CloudSnapshotRepo) MarkSent(ctx context.Context, pluginID, name string, rev int64, now time.Time) error {
	_, err := r.db.ExecContext(ctx, `
UPDATE plugin_cloud_snapshot SET sent_rev = ?, sent_at = ?, last_refusal = '', refused_at = ''
WHERE plugin_id = ? AND name = ?`, rev, recTS(now), pluginID, name)
	return err
}

// MarkRefused records the cloud's refusal code for rev; a newer put clears it.
func (r *CloudSnapshotRepo) MarkRefused(ctx context.Context, pluginID, name string, rev int64, code string, now time.Time) error {
	_, err := r.db.ExecContext(ctx, `
UPDATE plugin_cloud_snapshot SET last_refusal = ?, refused_at = ?
WHERE plugin_id = ? AND name = ? AND rev = ?`, code, recTS(now), pluginID, name, rev)
	return err
}
