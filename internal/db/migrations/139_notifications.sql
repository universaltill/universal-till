-- 139_notifications.sql — ut-docs#6384 (ADR-0193, ADR-0176 §3): the till's
-- notification centre store. cloud_notices becomes notifications: the same
-- cloud rows (source 'cloud_notice') plus rows raised locally by this till
-- (updates, tips, ...). The table is rebuilt (precedent 132), not renamed
-- and altered, so no index keeps a cloud_notices name and the final schema
-- is in one place.
--
-- source: system|update|feedback|cloud_offer|cloud_notice|plugin.
-- kind + dedupe_key: one live row per (kind, key) for local rows (the
-- partial unique index); cloud rows are keyed by their cloud id.
-- msg_key/msg_params and target_route/target_params hold NO text and NO
-- path: the UI builds both from the kind registry (internal/notify), so a
-- row can never carry a link the till did not register.
-- expires_at: local rows without a TTL hold '9999-12-31T00:00:00.000000Z'.
-- Bounds (100 rows / 256 KiB) are enforced in internal/data.
--
-- Permission rename: notices.view -> notifications.view; every grant (and
-- every revoked 0) is copied, then the old action is deleted. role_permissions
-- goes first (it references permission_actions).
--
-- Safe on a database that already has data: a copy, a drop and two
-- permission rows, all in the runner's one transaction. Migrations are
-- frozen the moment they merge (ADR-0100).

CREATE TABLE IF NOT EXISTS notifications (
    id                  TEXT PRIMARY KEY,
    source              TEXT NOT NULL DEFAULT 'cloud_notice',
    kind                TEXT NOT NULL DEFAULT 'cloud.notice',
    dedupe_key          TEXT NOT NULL DEFAULT '',
    msg_key             TEXT NOT NULL DEFAULT '',
    msg_params          TEXT NOT NULL DEFAULT '',
    target_route        TEXT NOT NULL DEFAULT '',
    target_params       TEXT NOT NULL DEFAULT '',
    pinned              INTEGER NOT NULL DEFAULT 0,
    required_permission TEXT NOT NULL DEFAULT 'notifications.view',
    rev          INTEGER NOT NULL DEFAULT 0,
    sender_kind  TEXT NOT NULL DEFAULT '',
    sender_name  TEXT NOT NULL DEFAULT '',
    severity     TEXT NOT NULL,
    lang         TEXT NOT NULL DEFAULT '',
    title        TEXT NOT NULL DEFAULT '',
    body         TEXT NOT NULL DEFAULT '',
    link_json    TEXT NOT NULL DEFAULT '',
    starts_at    TEXT NOT NULL,
    expires_at   TEXT NOT NULL,
    created_at   TEXT NOT NULL,
    received_at  TEXT NOT NULL,
    read_at      TEXT,
    dismissed_at TEXT,
    acked_at     TEXT,
    toasted_at   TEXT,
    reported_at  TEXT
);
INSERT OR IGNORE INTO notifications
  (id, rev, sender_kind, sender_name, severity, lang, title, body, link_json, starts_at, expires_at,
   created_at, received_at, read_at, dismissed_at, acked_at, toasted_at, reported_at)
  SELECT id, rev, sender_kind, sender_name, severity, lang, title, body, link_json, starts_at, expires_at,
   created_at, received_at, read_at, dismissed_at, acked_at, toasted_at, reported_at FROM cloud_notices;
DROP TABLE cloud_notices;
CREATE INDEX IF NOT EXISTS idx_notifications_expires ON notifications (expires_at);
CREATE UNIQUE INDEX IF NOT EXISTS idx_notifications_kind_key ON notifications (kind, dedupe_key) WHERE source <> 'cloud_notice';
CREATE INDEX IF NOT EXISTS idx_notifications_badge ON notifications (read_at, dismissed_at, expires_at);

INSERT OR IGNORE INTO permission_actions (action) VALUES ('notifications.view');
INSERT OR IGNORE INTO role_permissions (role, action, granted)
  SELECT role, 'notifications.view', granted FROM role_permissions WHERE action = 'notices.view';
DELETE FROM role_permissions WHERE action = 'notices.view';
DELETE FROM permission_actions WHERE action = 'notices.view';
