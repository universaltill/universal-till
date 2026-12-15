-- 144_staff_on_lines.sql — ut-docs#7941 (owner 2026-12-06): "who did it / who
-- sold it" is a line field, like any other. A shop keeps a small roster of
-- staff (NOT till users: no PIN, no login, no role), a sale line records which
-- staff member did that line, and each item can override the shop-wide
-- "ask who did it" setting (sell.ask_staff).
--
--   * staff: id, name, active (deactivated staff stay on past sale lines and
--     vanish from the picker), sort (picker order).
--   * sale_lines.staff_id / staff_name: the staff id AND a name snapshot, so
--     a till whose roster has not synced yet still shows the right name, and a
--     renamed or removed staff member does not rewrite history. NULL = no
--     staff on the line (every existing row).
--   * items.ask_staff: NULL = follow the shop setting, 1 = always ask,
--     0 = never ask. Nullable on purpose (unlike stock_untracked, which can
--     only switch an item OFF): a shop with the setting off may still ask for
--     a few items.
--
-- Additive; the archive twin gets the same columns so a transaction-history
-- reset keeps them. ADD COLUMN idempotence is supplied by the runner
-- (add_column_replay_test.go); the CREATE uses IF NOT EXISTS because the
-- fiscal signing-key tests rewind the ledger and re-run later migrations.
CREATE TABLE IF NOT EXISTS staff (
    id         TEXT PRIMARY KEY,
    name       TEXT NOT NULL,
    active     INTEGER NOT NULL DEFAULT 1,
    sort       INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now'))
);
ALTER TABLE sale_lines ADD COLUMN staff_id TEXT;
ALTER TABLE sale_lines ADD COLUMN staff_name TEXT;
ALTER TABLE sale_lines_archive ADD COLUMN staff_id TEXT;
ALTER TABLE sale_lines_archive ADD COLUMN staff_name TEXT;
ALTER TABLE items ADD COLUMN ask_staff INTEGER;
-- The LAN sales mirror (migration 094) copies lines to replica tills: the
-- read-only copy carries the staff too, so a replica's receipt and refund
-- show who did the line.
ALTER TABLE mirror_sale_lines ADD COLUMN staff_id TEXT;
ALTER TABLE mirror_sale_lines ADD COLUMN staff_name TEXT;
