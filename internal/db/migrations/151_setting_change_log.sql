-- 149_setting_change_log.sql -- the shop's setting history (ADR-0254 decision 12,
-- ut-docs#8123; sync-ready per ADR-0255 for paid shops).
--
-- Append-only: rows are never updated except the undone_by back-link (the
-- entry_id of the undo row that reversed this one), which bumps rev. Written
-- only by the settings repository's one recorder, in the same transaction as the
-- setting itself. Never holds a secret or a personal value: a key in a denied
-- or personal family is recorded with redacted = 1 and no values.
--
-- entry_id is the stable cross-device id (the cloud's idempotency key); id is
-- a local autoincrement only. sync_state: 'local' (no upload; free and Local
-- shops, and paid shops until a class switch turns the upload on), 'pending'
-- (waiting in the outbox), 'sent'. old_value / new_value NULL with the
-- matching *_default = 1 means "no override: the shop type's default".
CREATE TABLE IF NOT EXISTS setting_change_log (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    entry_id         TEXT    NOT NULL UNIQUE,
    at               TEXT    NOT NULL,
    group_id         TEXT    NOT NULL DEFAULT '',
    scope            TEXT    NOT NULL DEFAULT 'shop',
    kind             TEXT    NOT NULL DEFAULT 'setting',
    key              TEXT    NOT NULL,
    old_value        TEXT,
    new_value        TEXT,
    old_default      INTEGER NOT NULL DEFAULT 0,
    new_default      INTEGER NOT NULL DEFAULT 0,
    redacted         INTEGER NOT NULL DEFAULT 0,
    source           TEXT    NOT NULL,
    template_id      TEXT    NOT NULL DEFAULT '',
    template_version INTEGER NOT NULL DEFAULT 0,
    actor_role       TEXT    NOT NULL DEFAULT '',
    actor_ref        TEXT    NOT NULL DEFAULT '',
    undone_by        TEXT    NOT NULL DEFAULT '',
    rev              INTEGER NOT NULL DEFAULT 1,
    sync_state       TEXT    NOT NULL DEFAULT 'local',
    updated_at       TEXT    NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_setting_change_log_at ON setting_change_log (at);
CREATE INDEX IF NOT EXISTS idx_setting_change_log_group ON setting_change_log (group_id);
