-- 174_plugin_cloud_snapshot_delete.sql — ut-docs#8637, ADR-0270 section 5.
-- Main till only: a snapshot the cloud holds that must be deleted there,
-- because its upload was switched off (the plugin's own setting, the
-- cloud:records permission, or the plugin switched off) or its plugin was
-- uninstalled. One row per (plugin, name) until the cloud confirmed the
-- delete. No payload: only which snapshot.
CREATE TABLE IF NOT EXISTS plugin_cloud_snapshot_delete (
    plugin_id  TEXT NOT NULL,
    name       TEXT NOT NULL,
    queued_at  TEXT NOT NULL,
    PRIMARY KEY (plugin_id, name)
) WITHOUT ROWID;
