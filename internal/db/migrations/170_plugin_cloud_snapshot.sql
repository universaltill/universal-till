-- 170_plugin_cloud_snapshot.sql — ut-docs#8637, ADR-0270 section 2 and 4.
-- Main till only: the latest snapshot a first-party plugin asked core to
-- upload to its cloud host (cloud_snapshot_put). One row per (plugin, name):
-- a newer put replaces the queued bytes and moves rev; the upload step marks
-- sent_rev. Function snapshots are replaced, never kept as history. Rows are
-- deleted when the plugin is uninstalled or its feature is switched off.
-- The payload is sealed by the cloud on arrival; it never leaves this table
-- except through the upload.
CREATE TABLE IF NOT EXISTS plugin_cloud_snapshot (
    plugin_id    TEXT NOT NULL,
    name         TEXT NOT NULL,
    rev          INTEGER NOT NULL CHECK (rev >= 1),
    payload      BLOB NOT NULL,
    bytes        INTEGER NOT NULL,
    queued_at    TEXT NOT NULL,
    sent_rev     INTEGER NOT NULL DEFAULT 0,
    sent_at      TEXT NOT NULL DEFAULT '',
    last_refusal TEXT NOT NULL DEFAULT '',
    refused_at   TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (plugin_id, name)
) WITHOUT ROWID;
