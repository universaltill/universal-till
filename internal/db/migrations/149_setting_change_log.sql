-- 149_setting_change_log.sql — ADR-0254 §12-14 (ut-docs#8123): append-only settings history.
-- Till-local, never synced, kept in backups. undone_by has no FOREIGN KEY: pruning may delete the target.
CREATE TABLE IF NOT EXISTS setting_change_log (
    id               INTEGER PRIMARY KEY AUTOINCREMENT,
    entry_id         TEXT    NOT NULL UNIQUE,
    at               TEXT    NOT NULL,
    group_id         TEXT    NOT NULL CHECK (group_id <> ''),
    scope            TEXT    NOT NULL CHECK (scope IN ('shop','till')),
    kind             TEXT    NOT NULL CHECK (kind IN ('setting','menu','settings','items','rail')),
    key              TEXT    NOT NULL,
    old_value        TEXT    CHECK (old_value IS NULL OR length(old_value) <= 256),
    new_value        TEXT    CHECK (new_value IS NULL OR length(new_value) <= 256),
    old_default      INTEGER NOT NULL DEFAULT 0 CHECK (old_default IN (0,1)),
    new_default      INTEGER NOT NULL DEFAULT 0 CHECK (new_default IN (0,1)),
    redacted         INTEGER NOT NULL DEFAULT 0 CHECK (redacted IN (0,1)),
    source           TEXT    NOT NULL CHECK (source IN ('user','remote','shop_type_apply','reset','template_version','undo','migration')),
    template_id      TEXT,
    template_version INTEGER,
    actor_role       TEXT    NOT NULL DEFAULT 'system',
    actor_ref        TEXT    NOT NULL DEFAULT '',
    undone_by        INTEGER,
    CHECK (redacted = 0 OR (old_value IS NULL AND new_value IS NULL))
);
CREATE INDEX IF NOT EXISTS idx_setting_change_log_at ON setting_change_log (at);
