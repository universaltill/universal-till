-- 141_sync_journal_failures.sql — ut-docs#7597 (FS-2a), ADR-0065 amendment 2026-12-02.
-- Main till only: one row per journaled sale that keeps failing to apply with an
-- error not on the quarantine allowlist, counted outside the failed apply's
-- transaction. Deleted when the sale applies or is quarantined, with its till,
-- or 30 days after its last failure. Holds no sale payload.
CREATE TABLE IF NOT EXISTS sync_journal_failures (
    sale_id         TEXT PRIMARY KEY,
    till_id         TEXT NOT NULL,
    first_failed_at TEXT NOT NULL,
    last_failed_at  TEXT NOT NULL,
    attempts        INTEGER NOT NULL DEFAULT 1 CHECK (attempts >= 1),
    last_error      TEXT NOT NULL DEFAULT ''
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_sync_journal_failures_till ON sync_journal_failures (till_id);
