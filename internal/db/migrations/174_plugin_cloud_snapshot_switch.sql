-- 174_plugin_cloud_snapshot_switch.sql — ut-docs#8637, ADR-0270 section 5.
-- Main till only: per declared snapshot, what the cloud must be told when
-- its upload is switched off on this till (the plugin's own setting, the
-- cloud:records permission, the plugin switched off or uninstalled).
--   armed   the upload was seen switched on (or a put was accepted): a
--           switch-off must delete the snapshot in the cloud.
--   pending a delete is owed; retry_at/tries are its own backoff. Cleared
--           when the cloud answered it (idle), or when a put of the same
--           snapshot was accepted (armed: that upload replaced the copy).
--   idle    the cloud answered the delete: nothing more until seen on.
-- No row: never seen. No payload: only which snapshot.
CREATE TABLE IF NOT EXISTS plugin_cloud_snapshot_switch (
    plugin_id  TEXT NOT NULL,
    name       TEXT NOT NULL,
    state      TEXT NOT NULL CHECK (state IN ('armed', 'pending', 'idle')),
    queued_at  TEXT NOT NULL DEFAULT '',
    retry_at   TEXT NOT NULL DEFAULT '',
    tries      INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (plugin_id, name)
) WITHOUT ROWID;
